/*
Copyright 2025 Flant JSC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package dataexport

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	virtv1alpha2 "github.com/deckhouse/virtualization/api/core/v1alpha2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kubeerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/sds-common-lib/conditions"
	"github.com/deckhouse/sds-common-lib/logger"
	// dev1alpha1 "hello-world/api/v1alpha1"
	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	. "github.com/deckhouse/storage-foundation/common"
	"github.com/deckhouse/storage-foundation/common/config"
	"github.com/deckhouse/storage-foundation/common/publish"
	"github.com/deckhouse/storage-foundation/images/data-manager-controller/internal/controllers/readyevents"
)

type DataexportReconciler struct {
	Client client.Client
	Reader client.Reader
	Config *config.Options
	// Dynamic and RESTMapper drive the resource-agnostic snapshot export path: the target leaf is
	// any registered snapshot CR addressed by GroupKind, resolved to its SnapshotContent.dataRef
	// without compiling in domain types.
	Dynamic    dynamic.Interface
	RESTMapper meta.RESTMapper
	// Now returns the current time; it is injectable so tests can assert completionTimestamp
	// deterministically. Defaults to metav1.Now.
	Now func() metav1.Time
	// Recorder records an Event on the DataExport when its Ready condition moves. Nil records nothing.
	Recorder conditions.EventRecorder

	// userVolumeMu serializes taking a user's volume over (ensureExportPVReady) and returning it
	// (recoverUserPVC). Both change the user PVC and its PV in separate writes, and reconciles of different
	// DataExports run concurrently. Without it a DataExport being deleted could see a PV nobody holds yet
	// and then strip the annotation and the finalizer from the PVC another DataExport has just taken.
	userVolumeMu sync.Mutex
}

// dataExportRequeueInterval is the soft requeue delay used when a benign write conflict survives the
// update retry, so the reconcile is retried promptly without escalating to an error backoff.
const dataExportRequeueInterval = 10 * time.Second

// previousExportRequeueInterval is the delay before looking again whether the objects of the previous
// export are gone. It is short because clients wait only a few minutes for the export to become Ready.
const previousExportRequeueInterval = 2 * time.Second

// now returns the reconciler clock, defaulting to metav1.Now when unset.
func (r *DataexportReconciler) now() metav1.Time {
	if r.Now != nil {
		return r.Now()
	}
	return metav1.Now()
}

// pvRecoveryInfo holds validated PV annotation data needed for orphan cleanup and idempotency checks.
type pvRecoveryInfo struct {
	UserPVCNamespace      string
	UserPVCName           string
	DataExportNamespace   string
	DataExportName        string
	TargetKindShort       string
	HashSuffix            string
	OriginalReclaimPolicy corev1.PersistentVolumeReclaimPolicy
}

// annBindCompleted is set on a PVC by the PV controller of Kubernetes.
const annBindCompleted = "pv.kubernetes.io/bind-completed"

const (
	DataExportInProgressKey        = "storage-foundation.deckhouse.io/data-export-in-progress"
	DataExportRequestAnnotationKey = "storage-foundation.deckhouse.io/data-export-request"
	// foreignFinalizerKey on a user PVC is "true" if the finalizer was there before the export marked the PVC and
	// "false" if the export has set it. A DataImport puts a finalizer of the same name on its target PVC and
	// removes it itself. An older version of the module marked the PVC without this annotation.
	foreignFinalizerKey = "storage-foundation.deckhouse.io/data-export-foreign-finalizer"
	// LegacyDataExportRequestAnnotationKey is the pre-rename spelling of
	// DataExportRequestAnnotationKey (the key was renamed together with our API group).
	// RELEASED versions of the virtualization module read only this spelling, and the contract is
	// circular: we annotate the user PVC, virtualization answers with InUse=True/UsedForDataExport on
	// the VirtualDisk, and only then does waitVirtualDiskReadyForExport let us take the PV over. So on a
	// cluster whose virtualization does not know the new key, a disk export never starts at all.
	// Their main branch already accepts BOTH keys (commit 96af34088, helper IsDataExportRequested in
	// images/virtualization-artifact/pkg/common/annotations/annotations.go), so the legacy key is
	// written purely for clusters running virtualization without that commit. It may be dropped only
	// once no supported cluster runs a virtualization release without 96af34088.
	LegacyDataExportRequestAnnotationKey = "storage.deckhouse.io/data-export-request"

	SeverityWarning = "warning"
	SeverityError   = "error"
)

// dataExportRequestAnnotationKeys is the SINGLE source of truth for the data-export-request annotation
// spellings we maintain on the user PVC. Both ends derive from it — the write in
// prepareVirtualDiskForExportAndGetPVCName and the removal in
// removeUserPVCExportingAnnotationsAndFinalizer — so the set cannot drift between them (a key that is
// set but never removed would leave the user PVC marked as export-requested forever). Do not inline a
// second copy of this list.
var dataExportRequestAnnotationKeys = []string{
	DataExportRequestAnnotationKey,
	LegacyDataExportRequestAnnotationKey,
}

// Sentinel errors are used as typed markers so callers can distinguish failure
// categories with errors.Is without parsing message strings.
// mutateReadyByErr maps each sentinel to the corresponding Ready condition reason,
// making controller behavior explicit and testable.
var (
	ErrTargetNotFound   = errors.New("target not found")
	ErrTargetFailed     = errors.New("target failed")
	ErrTargetNotReady   = errors.New("target not ready")
	ErrPVConflict       = errors.New("pv conflict")
	ErrDeploymentFailed = errors.New("deployment failed")
	ErrCleanupFailed    = errors.New("cleanup failed")
	// ErrTerminal marks a reconcile error as un-retryable (an invalid spec / target). The deferred block
	// turns it into a terminal phase=Failed and stops requeueing. Transient errors (API/get failures) are
	// NOT wrapped and keep the object retryable (a permanently-pending export is legal, never GC'd).
	ErrTerminal = errors.New("terminal")
	// errPreviousExportTerminating marks an object left by a previous DataExport with the same generated
	// names that is still being deleted. It will be gone in a moment, so the export only has to wait.
	errPreviousExportTerminating = errors.New("an object of the previous export is still being deleted")
	// errDeploymentOfDataImport marks a Deployment that a DataImport of the same name, started by an older
	// version, holds under the name the export needs.
	errDeploymentOfDataImport = errors.New("the Deployment belongs to the DataImport of the same name, which an older version of the module started; the export starts when that import ends")
)

const readyMessage = "Server is ready and export started"

// setReadyMessage changes only the message of Ready=True: its status and reason are what clients wait for.
func setReadyMessage(dataExport *dev1alpha1.DataExport, message string) {
	ready := meta.FindStatusCondition(dataExport.Status.Conditions, string(ConditionReady))
	if ready != nil && ready.Status == metav1.ConditionTrue {
		ready.Message = message
	}
}

// clearPublicURL removes the public URL from the status together with the remark about it.
func clearPublicURL(dataExport *dev1alpha1.DataExport) {
	dataExport.Status.PublicURL = ""
	setReadyMessage(dataExport, readyMessage)
}

// waitPublicURLServing is replaced in tests, which have no ingress to ask.
var waitPublicURLServing = publish.WaitPublicURLServing

func (r *DataexportReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, err error) {
	logger := log.FromContext(ctx)
	logger.Info("Start reconciling DataExport resource")

	dataExport := &dev1alpha1.DataExport{}
	err = r.Client.Get(ctx, req.NamespacedName, dataExport)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			// DataExport resource not found, it may have been deleted after the event was received.
			logger.Info("DataExport resource not found, checking for orphaned resources")
			return ctrl.Result{}, errors.Join(
				r.removeOrphanPublicResources(ctx, req.Namespace, req.Name),
				r.removeOrphanResources(ctx, req.Namespace, req.Name),
			)
		}
		return ctrl.Result{}, fmt.Errorf("failed to get DataExport resource from cache: %w", err)
	}

	// Copy the original state before any mutations.
	// The reconcile body mutates dataExport in-memory throughout the entire cycle
	// (conditions, finalizers, status fields, etc.) without persisting intermediate states.
	// The deferred function collects all mutations at the end:
	//   1) mutateReadyByErr - translates reconcile errors into Ready condition reasons
	//   2) updateDataExport - diffs against the original snapshot and persists only real changes
	dataExportOrig := dataExport.DeepCopy()
	defer func() {
		mutateReadyByErr(dataExport, err)
		r.finalizeDataExportStatus(dataExport, err)
		updateErr := r.updateDataExport(ctx, dataExportOrig, dataExport)
		switch {
		case errors.Is(err, ErrTerminal):
			// Un-retryable failure, now recorded as phase=Failed. Do not requeue the error; surface only a
			// (retryable) status-write failure so the terminal status still gets persisted on retry.
			result = ctrl.Result{}
			err = updateErr
		case err != nil:
			// Retryable reconcile error: its backoff governs the requeue, so drop any stale RequeueAfter
			// and surface the update failure alongside the original error.
			result = ctrl.Result{}
			err = errors.Join(err, updateErr)
		case updateErr != nil && kubeerrors.IsConflict(updateErr):
			// updateDataExport already retried on conflict; a surviving conflict is benign — requeue soon
			// instead of escalating to an error backoff.
			result = ctrl.Result{RequeueAfter: dataExportRequeueInterval}
		case updateErr != nil:
			err = updateErr
		}
	}()

	// Migrate legacy objects onto the current single-condition (Ready) catalog before any status write:
	// pre-existing DataExports carry a stale "Expired" condition the narrowed CRD condition-type enum no
	// longer permits; leaving it in the atomic conditions list would fail enum validation on every write.
	StripConditionsNotIn(&dataExport.Status, ConditionReady)

	// Migrate a legacy Ready=True reason (PodReady) onto the current catalog (ServerReady): a
	// fully-provisioned DataExport reaches Case 5, which never rewrites the Ready reason, so without this a
	// migrated object would keep PodReady forever and the narrowed reason enum would reject every write.
	if ready := meta.FindStatusCondition(dataExport.Status.Conditions, string(ConditionReady)); ready != nil &&
		ready.Status == metav1.ConditionTrue && ready.Reason != string(ReasonServerReady) {
		ready.Reason = string(ReasonServerReady)
	}

	// Case 1: Resource marked for delete. Deletion takes precedence over validation so a terminally-invalid
	// object (phase=Failed from a bad spec/target) stays deletable and the garbage collector can reap it.
	// Nothing is provisioned for an invalid spec, so if the target cannot even be classified there is
	// nothing to restore — just drop our finalizer to unblock deletion.
	if dataExport.DeletionTimestamp != nil {
		logger.Info("Case 1: DataExport resource marked for delete")
		_, delTargetKindShort, delClassifyErr := classifyTargetRef(dataExport.Spec.TargetRef.Group, dataExport.Spec.TargetRef.Kind)
		if delClassifyErr != nil {
			logger.Info("DataExport target unclassifiable and nothing provisioned; dropping finalizer to allow deletion")
			RemoveFinalizer(ctx, r.Client, dataExport, dev1alpha1.StorageManagerFinalizerName)
			return ctrl.Result{}, nil
		}
		delNames := NewNamesFromShort(delTargetKindShort, dataExport.Spec.TargetRef.Name, dataExport.Namespace, dataExport.Name)
		if err := r.clearDataExportProviding(ctx, dataExport, delNames); err != nil {
			if errors.Is(err, ErrInvalidOriginalReclaimPolicy) {
				// PV was labeled as inconsistent (missing or corrupted original reclaimPolicy).
				// Stop reconcile without error or requeue — finalizer stays, admin must investigate.
				return ctrl.Result{}, nil
			}
			return ctrl.Result{}, fmt.Errorf("%w: failed to restore configuration before DE: %w", ErrCleanupFailed, err)
		}
		return ctrl.Result{}, nil
	}

	err = r.validateDataExportSpec(ctx, dataExport)
	if err != nil {
		logger.Error(err, "DataExport resource spec validation failed")
		if errors.Is(err, ErrTerminal) {
			// Genuine spec/target validation failure — terminal until the user corrects the spec. Record
			// Ready=ValidationFailed; the deferred maps ErrTerminal to phase=Failed and stops requeueing.
			meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
				Type:               string(ConditionReady),
				Status:             metav1.ConditionFalse,
				ObservedGeneration: dataExport.Generation,
				Reason:             string(ReasonValidationFailed),
				Message:            err.Error(),
			})
			return ctrl.Result{}, err
		}
		// Transient failure (e.g. an API error while probing the VirtualDisk CRD) — retry without marking
		// the object Failed; leave the Ready reason untouched.
		return ctrl.Result{}, err
	}

	// Resolve the GroupKind targetRef to a stable short kind (pvc/vd/snap) used for deterministic
	// resource naming and orphan recovery. Classification failures (e.g. a bare VolumeSnapshotContent)
	// are permanent spec errors, surfaced like validation failures.
	_, targetKindShort, classifyErr := classifyTargetRef(dataExport.Spec.TargetRef.Group, dataExport.Spec.TargetRef.Kind)
	if classifyErr != nil {
		logger.Error(classifyErr, "DataExport resource targetRef invalid")
		meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
			Type:               string(ConditionReady),
			Status:             metav1.ConditionFalse,
			ObservedGeneration: dataExport.Generation,
			Reason:             string(ReasonValidationFailed),
			Message:            classifyErr.Error(),
		})
		// An invalid/forbidden targetRef is terminal until the spec is corrected: the deferred maps
		// ErrTerminal to phase=Failed and stops requeueing.
		return ctrl.Result{}, fmt.Errorf("%w: %w", ErrTerminal, classifyErr)
	}
	generatedNames := NewNamesFromShort(targetKindShort, dataExport.Spec.TargetRef.Name, dataExport.Namespace, dataExport.Name)

	// Case 2: DataExport idle-TTL expired — the exporter pod reported serverState=IdleExpired (idle >=
	// spec.ttl with no in-flight download; the pod enforces the window via --ttl=spec.ttl), OR a legacy
	// object was already expired under the old condition-based mechanism (Ready=False/Expired). Terminal
	// Expired outcome: restore the exported PV/PVC and tear down. Deletion of the CR itself is left to the
	// garbage collector after the retention window (no "please delete it manually" — removal is automatic).
	if isDataExportExpired(dataExport) {
		logger.Info("Case 2: DataExport idle TTL expired")
		readyCond := meta.FindStatusCondition(dataExport.Status.Conditions, string(ConditionReady))
		// Guard against redundant condition updates: if Ready is already Expired, skip the
		// SetStatusCondition call to avoid a spurious lastTransitionTime bump on every reconcile.
		if readyCond == nil || readyCond.Reason != string(ReasonExpired) {
			meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
				Type:               string(ConditionReady),
				Status:             metav1.ConditionFalse,
				Reason:             string(ReasonExpired),
				Message:            "DataExport idle timeout expired",
				ObservedGeneration: dataExport.Generation,
			})
		}
		// Run the PV/PVC restore + teardown ONCE: clearDataExportProviding removes our finalizer when it
		// finishes, so gate on the finalizer still being present. Expired is a long-lived state (the CR is
		// kept for the GC), and clearDataExportProviding -> recoverUserPVC is NOT idempotent — re-running it
		// on an already-restored PV would mark the healthy PV inconsistent.
		if ContainsString(dataExport.Finalizers, dev1alpha1.StorageManagerFinalizerName) {
			err = r.clearDataExportProviding(ctx, dataExport, generatedNames)
			if err != nil {
				if errors.Is(err, ErrInvalidOriginalReclaimPolicy) {
					// PV was labeled as inconsistent (missing or corrupted original reclaimPolicy).
					// Stop reconcile without error or requeue — finalizer stays, admin must investigate.
					return ctrl.Result{}, nil
				}
				return ctrl.Result{}, fmt.Errorf("%w: failed to restore configuration before DE: %w", ErrCleanupFailed, err)
			}
		}
		return ctrl.Result{}, nil
	}

	// One-shot terminal (Failed): a DataExport that terminally failed validation is never re-provisioned
	// (VMOP model). Keep the body inert so a later resync (e.g. the VirtualDisk CRD appearing) does not
	// run Case 4 and detach the user PVC under a terminal phase, and so the GC clock (completionTimestamp,
	// stamped once) is not disturbed. Expired is handled by Case 2 above; a DataExport has no Completed
	// phase, so this only catches Failed.
	if Phase(dataExport.Status.Phase).IsTerminal() {
		logger.V(1).Info("DataExport is terminal, skipping reconcile", "phase", dataExport.Status.Phase)
		return ctrl.Result{}, nil
	}

	// Case 3: Newly create DataExport resource (has no Condition with type Ready)
	readyCond := meta.FindStatusCondition(dataExport.Status.Conditions, string(ConditionReady))
	switch {
	case readyCond == nil:
		logger.Info("Case 3: DataExport resource newly created")
		// Initialize the Ready condition so downstream cases (Expired check, mutateReadyByErr) always have
		// a defined state to work with. The finalizer is added here to ensure clearDataExportProviding
		// runs on deletion even if the controller restarts before implementation is complete.
		meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
			Type:               string(ConditionReady),
			Status:             metav1.ConditionFalse,
			Reason:             string(ReasonPending),
			Message:            "Started",
			ObservedGeneration: dataExport.Generation,
		})
		EnsureFinalizer(ctx, r.Client, dataExport, dev1alpha1.StorageManagerFinalizerName)
	// Case 4: DataExport resource needs to initial or continue implementation
	case readyCond.Status != metav1.ConditionTrue:
		logger.Info("Case 4: DataExport resource needs to initial or continue implementation")
		err = r.implementDataExportProviding(ctx, dataExport, generatedNames)
		if err != nil {
			// Both are resolved by the user or by another DataExport, so poll at a fixed pace: an error backoff
			// grows to minutes and would leave the export idle long after the volume is free.
			if errors.Is(err, ErrPVCValidationFailed) || errors.Is(err, ErrPVConflict) {
				reason := ReasonValidationFailed
				if errors.Is(err, ErrPVConflict) {
					reason = ReasonPVConflict
				}
				meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
					Type:               string(ConditionReady),
					Status:             metav1.ConditionFalse,
					Reason:             string(reason),
					Message:            err.Error(),
					ObservedGeneration: dataExport.Generation,
				})
				return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
			}
			if result, wait := waitForServerNames(ctx, dataExport, err); wait {
				return result, nil
			}
			var diskErr *virtualDiskNotReadyError
			if errors.As(err, &diskErr) {
				// The disk is released by the user, not by us, so poll at a fixed pace: an error backoff grows
				// to minutes and would leave the export idle long after the virtual machine has stopped.
				logger.Info("VirtualDisk cannot be exported yet", "reason", diskErr.Error())
				meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
					Type:               string(ConditionReady),
					Status:             metav1.ConditionFalse,
					Reason:             string(ReasonTargetNotReady),
					Message:            diskErr.Error(),
					ObservedGeneration: dataExport.Generation,
				})
				return ctrl.Result{RequeueAfter: dataExportRequeueInterval}, nil
			}
			return ctrl.Result{}, err
		}

	// Case 5: DataExport resource already implemented
	default:
		if err := r.reconcilePodReadyResources(ctx, dataExport, generatedNames); err != nil {
			if result, wait := waitForServerNames(ctx, dataExport, err); wait {
				return result, nil
			}
			return ctrl.Result{}, err
		}
		logger.V(1).Info("Case 5: DataExport resource providing already implemented")
	}

	return ctrl.Result{}, nil
}

// waitForServerNames reports what holds the names of the export and looks again at a fixed pace. It returns false
// for any other error.
func waitForServerNames(ctx context.Context, dataExport *dev1alpha1.DataExport, err error) (ctrl.Result, bool) {
	var reason ConditionReason
	var interval time.Duration
	switch {
	case errors.Is(err, errPreviousExportTerminating):
		reason, interval = ReasonPending, previousExportRequeueInterval
	case errors.Is(err, errDeploymentOfDataImport):
		reason, interval = ReasonDeploymentFailed, dataExportRequeueInterval
	default:
		return ctrl.Result{}, false
	}
	log.FromContext(ctx).Info("Waiting for the names of the export to become free", "reason", err.Error())
	meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
		Type:               string(ConditionReady),
		Status:             metav1.ConditionFalse,
		Reason:             string(reason),
		Message:            err.Error(),
		ObservedGeneration: dataExport.Generation,
	})
	clearPublicURL(dataExport)
	return ctrl.Result{RequeueAfter: interval}, true
}

// mutateReadyByErr maps known reconcile errors to Ready condition reasons.
// Called in defer after the reconcile body — translates sentinel errors (e.g. ErrTargetNotFound)
// into user-visible condition reasons without persisting; the caller (updateDataExport) handles persistence.
func mutateReadyByErr(dataExport *dev1alpha1.DataExport, reconcileErr error) {
	if reconcileErr == nil || dataExport == nil {
		return
	}

	// Keep terminal status stable in TTL/deletion cleanup flows.
	// Otherwise Ready can oscillate between Expired and CleanupFailed on each reconcile.
	if errors.Is(reconcileErr, ErrCleanupFailed) {
		readyCond := meta.FindStatusCondition(dataExport.Status.Conditions, string(ConditionReady))
		if readyCond != nil &&
			(readyCond.Reason == string(ReasonExpired) || readyCond.Reason == string(ReasonDeleted)) {
			return
		}
	}

	var reason ConditionReason
	switch {
	case errors.Is(reconcileErr, ErrCleanupFailed):
		reason = ReasonCleanupFailed
	case errors.Is(reconcileErr, ErrTargetNotFound):
		reason = ReasonTargetNotFound
	case errors.Is(reconcileErr, ErrTargetFailed):
		reason = ReasonTargetFailed
	case errors.Is(reconcileErr, ErrPVConflict):
		reason = ReasonPVConflict
	case errors.Is(reconcileErr, ErrTargetNotReady):
		reason = ReasonTargetNotReady
	case errors.Is(reconcileErr, ErrDeploymentFailed):
		reason = ReasonDeploymentFailed
	default:
		// Keep status unchanged for unknown/transient errors.
		return
	}

	meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
		Type:               string(ConditionReady),
		Status:             metav1.ConditionFalse,
		Reason:             string(reason),
		Message:            reconcileErr.Error(),
		ObservedGeneration: dataExport.Generation,
	})
}

// isDataExportExpired reports whether the export has terminally idle-expired: the exporter pod reported
// serverState=IdleExpired, or a legacy object was expired under the old condition-based mechanism
// (Ready=False/Expired). Recognizing the legacy form keeps a migrated pre-upgrade expired object terminal
// instead of re-provisioning it (which would re-detach the user PVC).
func isDataExportExpired(de *dev1alpha1.DataExport) bool {
	if ServerState(de.Status.ServerState) == ServerStateIdleExpired {
		return true
	}
	ready := meta.FindStatusCondition(de.Status.Conditions, string(ConditionReady))
	return ready != nil && ready.Status == metav1.ConditionFalse && ready.Reason == string(ReasonExpired)
}

// computeDataExportPhase derives the coarse-grained phase (a DataExport has no Completed phase). A
// terminal phase is STICKY, and terminal transitions are EXPLICIT: Failed only from an ErrTerminal
// reconcile error (never from an ambiguous condition reason like ValidationFailed that is also used for
// retryable failures), Expired from the idle signal. Precedence: deletion > sticky-terminal > expired >
// failed > ready > pending.
func computeDataExportPhase(de *dev1alpha1.DataExport, reconcileErr error) Phase {
	if de.DeletionTimestamp != nil {
		return PhaseTerminating
	}
	if Phase(de.Status.Phase).IsTerminal() {
		return Phase(de.Status.Phase)
	}
	if isDataExportExpired(de) {
		return PhaseExpired
	}
	if errors.Is(reconcileErr, ErrTerminal) {
		return PhaseFailed
	}
	if meta.IsStatusConditionTrue(de.Status.Conditions, string(ConditionReady)) {
		return PhaseReady
	}
	return PhasePending
}

// finalizeDataExportStatus computes phase and stamps completionTimestamp once. It runs in the deferred
// block after the reconcile body and mutateReadyByErr, so it always sees the definitive Ready condition
// (which the reconcile body already sets: Expired in Case 2, ValidationFailed on terminal errors). The
// controller is the sole writer of phase, completionTimestamp and the Ready condition.
func (r *DataexportReconciler) finalizeDataExportStatus(de *dev1alpha1.DataExport, reconcileErr error) {
	if de == nil {
		return
	}
	phase := computeDataExportPhase(de, reconcileErr)
	de.Status.Phase = string(phase)
	SetCompletionTimestampOnce(&de.Status, phase, r.now())
}

// updateDataExport persists the accumulated in-memory mutations (spec/metadata, status) at the end of
// Reconcile. Metadata and the status subresource are independent resources, so each gets its own API
// call. Both are wrapped in RetryOnConflict with a fresh GET: the exporter pod writes the pod-owned
// status fields (serverState, accessTimestamp, url, ca) concurrently (heartbeat every 30s), so a blind
// Status().Update off the reconcile-start snapshot would clobber a concurrent serverState=IdleExpired
// write. Instead the controller-owned status is re-applied onto the freshly read object while the
// pod-owned fields are carried over from the latest server-side state. A status write that moves Ready
// records an Event against the conditions it replaced, so a write that is retried or fails records none.
func (r *DataexportReconciler) updateDataExport(ctx context.Context, dataExportOld, dataExportNew *dev1alpha1.DataExport) error {
	if dataExportNew == nil || dataExportOld == nil {
		return nil
	}

	// The controller only ever changes its own finalizer (and status); it never writes spec/labels/
	// annotations. So the metadata write is reduced to reconciling that single finalizer onto the fresh
	// object, which avoids clobbering concurrent third-party edits (spec, labels, foregroundDeletion).
	// clearDataExportProviding zeroes Finalizers, so a removal here strips exactly our finalizer.
	wantFinalizer := ContainsString(dataExportNew.Finalizers, dev1alpha1.StorageManagerFinalizerName)
	needMeta := wantFinalizer != ContainsString(dataExportOld.Finalizers, dev1alpha1.StorageManagerFinalizerName)
	needStatus := !reflect.DeepEqual(dataExportOld.Status, dataExportNew.Status)
	if !needMeta && !needStatus {
		return nil
	}

	statusCopy := dataExportNew.Status.DeepCopy()
	key := types.NamespacedName{Namespace: dataExportNew.Namespace, Name: dataExportNew.Name}

	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh := &dev1alpha1.DataExport{}
		if err := r.Client.Get(ctx, key, fresh); err != nil {
			return err
		}

		if needMeta {
			fresh.Finalizers = ReconcileFinalizer(fresh.Finalizers, dev1alpha1.StorageManagerFinalizerName, wantFinalizer)
			if err := r.Client.Update(ctx, fresh); err != nil {
				return fmt.Errorf("update DataExport failed: %w", err)
			}
		}

		if needStatus {
			merged := statusCopy.DeepCopy()
			// Preserve the pod-owned status fields from the latest server-side object; the controller owns
			// everything else (the Ready condition, phase, completionTimestamp, publicURL, volumeMode).
			merged.URL = fresh.Status.URL
			merged.CA = fresh.Status.CA
			merged.AccessTimestamp = fresh.Status.AccessTimestamp
			merged.ServerState = fresh.Status.ServerState
			before := fresh.Status.Conditions
			fresh.Status = *merged
			if err := r.Client.Status().Update(ctx, fresh); err != nil {
				return fmt.Errorf("update DataExport status failed: %w", err)
			}
			readyevents.Record(r.Recorder, fresh, before, fresh.Status.Conditions)
		}

		return nil
	})
	// The object was deleted out from under us (finalizer just removed and Kubernetes finalized deletion,
	// or the GC deleted it): nothing left to persist — treat as success.
	return client.IgnoreNotFound(err)
}

func (r *DataexportReconciler) implementDataExportProviding(ctx context.Context, dataExport *dev1alpha1.DataExport, generatedNames Names) error {
	logger := log.FromContext(ctx)
	logger.Info("Start realizing DataExport", "target", dataExport.Spec.TargetRef.Name, "ttl", dataExport.Spec.TTL)

	var exportPVC *corev1.PersistentVolumeClaim
	// pv is fetched once during exportPVC creation and passed through to ensureExportPVReady
	// to avoid a redundant Get call. It is nil when exportPVC already exists (idempotent restart),
	// in which case ensureExportPVReady fetches PV from exportPVC.Spec.VolumeName.
	var pv *corev1.PersistentVolume
	var userPVCName string

	// Goes before anything is taken from the user: the volume must not wait for the previous export to stop
	// or for the DataImport of the same name to end.
	err := r.checkServerNamesFree(ctx, dataExport, generatedNames)
	if err != nil {
		return err
	}

	exportPVC, err = r.validateExportPVC(ctx, dataExport, generatedNames.ExportPVCName)
	if err != nil {
		return err
	}

	if exportPVC == nil {
		logger.Info("Export PVC not found for DataExport resource, creating new one", "exportPVC", generatedNames.ExportPVCName)

		switch generatedNames.TargetKindShort {
		case dev1alpha1.KindPVCShort:
			logger.V(1).Info("Export target kind", "kind", generatedNames.TargetKindShort)
			userPVCName = dataExport.Spec.TargetRef.Name
			exportPVC, pv, err = r.getExportPVCFromUserPVC(ctx, dataExport.Namespace, userPVCName, generatedNames.ExportPVCName, dataExport.Name)
			if err != nil {
				return fmt.Errorf("failed to process user PVC export: %w", err)
			}
		case dev1alpha1.KindVirtualDiskShort:
			logger.V(1).Info("Export target kind", "kind", generatedNames.TargetKindShort)
			exportPVC, pv, userPVCName, err = r.getExportPVCFromUserVirtualDisk(ctx, dataExport, generatedNames)
			if err != nil {
				return fmt.Errorf("failed to process user VirtualDisk export: %w", err)
			}

		case dev1alpha1.KindSnapshotShort:
			// Resource-agnostic snapshot path: any namespaced snapshot leaf (generic VolumeSnapshot,
			// VirtualDiskSnapshot, domain snapshot, ...) is exported the same way — resolve the leaf's
			// SnapshotContent.dataRef and provision the export PVC from the durable artifact via a VRR.
			logger.V(1).Info("Export target kind", "kind", generatedNames.TargetKindShort)
			exportPVC, err = r.getExportPVCFromSnapshot(ctx, dataExport, generatedNames)
			if err != nil {
				return fmt.Errorf("failed to process snapshot export: %w", err)
			}
		default:
			return fmt.Errorf("unknown export kind: %s", generatedNames.TargetKindShort)
		}

		logger.Info("Export PVC created for DataExport resource", "exportPVC", exportPVC.GetName())
	}

	// TODO: refactor this
	if userPVCName == "" {
		userPVCName, err = r.resolveUserPVCName(ctx, dataExport, generatedNames.TargetKindShort)
		if err != nil {
			return fmt.Errorf("failed to resolve user PVC name: %w", err)
		}
	}

	// Ensure PV has all required annotations/labels for orphan recovery.
	// This is needed for idempotency if controller restarts after exportPVC creation
	// but before PV was patched with tracking annotations.
	// pv may be nil if exportPVC already existed (idempotent restart).
	// ensureExportPVReady handles this case by fetching PV from exportPVC.Spec.VolumeName.
	//
	// The two kinds of target need this at opposite ends of the deployment. A live volume already has its
	// PV, and that PV is still claimed by the user's PVC: it has to be rebound to the export PVC BEFORE a
	// pod asks for it, or the export PVC stays Pending and the pod never schedules. A snapshot's PV does
	// not exist yet, and under a WaitForFirstConsumer storage class the provisioner will not create it
	// until a pod references the claim -- so for a snapshot the patch can only happen AFTER the deployment
	// is up.
	liveVolume := isLiveVolumeTarget(generatedNames.TargetKindShort)
	if liveVolume {
		if err := r.ensureExportPVReady(ctx, pv, exportPVC, generatedNames, dataExport, userPVCName); err != nil {
			return err
		}
	}

	// On an idempotent restart the export PVC comes from cache (validateExportPVC) without a VolumeMode
	// nil-check; for the snapshot path it is provisioned out-of-band by the external-provisioner, so guard
	// against a not-yet-shaped PVC and requeue instead of panicking.
	if exportPVC.Spec.VolumeMode == nil {
		return fmt.Errorf("export PVC %s has no volumeMode yet: %w", exportPVC.Name, ErrTargetNotReady)
	}
	dataExport.Status.VolumeMode = string(*exportPVC.Spec.VolumeMode)

	// create export deployment and wait for running

	var exportDeploy *appsv1.Deployment
	exportDeploy, err = r.validateExportDeploy(ctx, dataExport, generatedNames.DeployName)
	if err != nil {
		return err
	}
	if exportDeploy == nil {
		err = r.createDeployment(ctx, dataExport, exportPVC, generatedNames)
		if err != nil {
			return err
		}
	}

	if !liveVolume {
		if err := r.ensureExportPVReady(ctx, pv, exportPVC, generatedNames, dataExport, userPVCName); err != nil {
			return err
		}
	}

	// Ready=True is set here, after the PV carries its tracking metadata, and not inside the deployment
	// wait where it used to be. The ordering is what makes a crash recoverable: reaching Ready is the
	// signal that reconcile has nothing left to do, so if the controller dies between the deployment
	// coming up and the PV being patched, Ready is still not True, the next pass runs
	// implementDataExportProviding again, and ensureExportPVReady patches the PV idempotently. With Ready
	// set first, that pass never happens and the PV stays untracked for the life of the export.
	setConditionReadyServerReady(dataExport)

	if err := r.reconcilePublishResources(ctx, dataExport, generatedNames, true); err != nil {
		return err
	}

	return nil
}

// reconcilePodReadyResources is invoked on every reconcile iteration for a fully
// provisioned DataExport (Case 5) to keep ancillary resources in sync with the
// current spec. It re-evaluates the Publish toggle so that enabling or disabling
// external access takes effect without re-creating the DataExport object.
func (r *DataexportReconciler) reconcilePodReadyResources(ctx context.Context, dataExport *dev1alpha1.DataExport, generatedNames Names) error {
	// Drift repair: if the export Deployment was deleted mid-life (Case 5, Ready=True), downgrade readiness
	// so the next reconcile recreates it via Case 4. implementDataExportProviding reuses the still-present
	// export PVC (validateExportPVC returns it, so the user-PVC detach is NOT repeated) and recreates only
	// the missing Deployment. The phase goes Ready->Pending, never to a terminal outcome: downtime does not
	// burn the idle TTL, because the recreated exporter pod restarts its idle timer from scratch.
	//
	// Scope: only the Deployment is repaired here. The export PVC is intentionally NOT drift-checked — once
	// the user PV has been rebound onto the export PVC, that PVC cannot be recreated (its bound PV pins the
	// deleted PVC UID via claimRef), so treating its loss as drift would wedge the object in a permanent
	// ValidationFailed requeue loop. The CA Secret is (re)created by the exporter pod on start, so its loss
	// is repaired by the pod once the Deployment exists.
	deploy, err := r.getServerDeployment(ctx, generatedNames.DeployName)
	if err != nil {
		return err
	}
	if deploy == nil {
		log.FromContext(ctx).Info("DataExport server Deployment missing; re-provisioning", "deployment", generatedNames.DeployName)
		meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
			Type:               string(ConditionReady),
			Status:             metav1.ConditionFalse,
			Reason:             string(ReasonPending),
			Message:            "Server Deployment missing; re-provisioning",
			ObservedGeneration: dataExport.Generation,
		})
		clearPublicURL(dataExport)
		return nil
	}

	if err := checkExportDeployment(deploy); err != nil {
		return err
	}

	// One-time migration: stamp the owning-DataExport annotations onto a Deployment created before the
	// controller carried them on the Deployment object, so its watch maps a mid-life delete/change back to
	// this DataExport (createRequest reads these annotations) and drift-repair fires promptly rather than
	// only on the periodic resync.
	if err := r.ensureDeploymentTrackingAnnotations(ctx, deploy, dataExport); err != nil {
		return err
	}

	if err := r.reconcilePublishResources(ctx, dataExport, generatedNames, false); err != nil {
		return err
	}

	return nil
}

// getServerDeployment returns the export server Deployment, or (nil, nil) if it does not exist. It is a
// lightweight existence probe used for drift detection, without the blocking readiness poll of
// validateExportDeploy.
func (r *DataexportReconciler) getServerDeployment(ctx context.Context, deployName string) (*appsv1.Deployment, error) {
	deploy := &appsv1.Deployment{}
	// Past the cache, which may still show the Deployment of the export after a DataImport has taken its name.
	err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: deployName}, deploy)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get export deployment %s: %w", deployName, err)
	}
	return deploy, nil
}

// ensureDeploymentTrackingAnnotations back-fills the owning-DataExport annotations on an export Deployment
// that predates the controller stamping them (upgrade migration), so its watch can map its events back to
// the DataExport. It is a no-op once the annotations are present.
func (r *DataexportReconciler) ensureDeploymentTrackingAnnotations(ctx context.Context, deploy *appsv1.Deployment, dataExport *dev1alpha1.DataExport) error {
	if deploy.Annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey] == dataExport.Namespace &&
		deploy.Annotations[dev1alpha1.AnnotationStorageManagerNameKey] == dataExport.Name {
		return nil
	}
	patched := deploy.DeepCopy()
	if patched.Annotations == nil {
		patched.Annotations = map[string]string{}
	}
	patched.Annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey] = dataExport.Namespace
	patched.Annotations[dev1alpha1.AnnotationStorageManagerNameKey] = dataExport.Name
	if err := r.Client.Patch(ctx, patched, client.MergeFrom(deploy)); err != nil {
		return fmt.Errorf("failed to stamp tracking annotations on export deployment %s: %w", deploy.Name, err)
	}
	return nil
}

// reconcilePublishResources creates or removes the public Service and Ingress
// based on dataExport.Spec.Publish, keeping dataExport.Status.PublicURL consistent.
// When Publish is true, EnsurePublicURL is called and the resulting URL is written
// to status (skipped if the URL has not changed). When Publish is false, both
// resources are deleted and the status URL is cleared.
//
// checkAgain is set when the DataExport was not Ready: whether the URL in status had been checked is no longer
// known, because Ready said something else since then.
func (r *DataexportReconciler) reconcilePublishResources(ctx context.Context, dataExport *dev1alpha1.DataExport, generatedNames Names, checkAgain bool) error {
	serviceCfg, ingressCfg := r.makePublishConfigs(dataExport, generatedNames)

	if dataExport.Spec.Publish {
		// ensure Service and Ingress exist, get the resulting public URL
		publicURL, err := publish.EnsurePublicURL(ctx, r.Client, r.Reader, serviceCfg, ingressCfg)
		if errors.Is(err, publish.ErrTerminating) {
			return fmt.Errorf("%w: %w", errPreviousExportTerminating, err)
		}
		if err != nil {
			meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
				Type:               string(ConditionReady),
				Status:             metav1.ConditionFalse,
				Reason:             string(ReasonPublishFailed),
				Message:            err.Error(),
				ObservedGeneration: dataExport.Generation,
			})
			return fmt.Errorf("failed to ensure public URL: %w", err)
		}

		// skip status update if URL hasn't changed
		if dataExport.Status.PublicURL == publicURL && !checkAgain {
			return nil
		}

		// Clients start the transfer as soon as the URL appears, so it must already work by then.
		verification, err := waitPublicURLServing(ctx, r.Client, ingressCfg.IngressName, publicURL)
		if err != nil {
			if errors.Is(err, publish.ErrPublicURLNotServing) {
				clearPublicURL(dataExport)
			}
			meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
				Type:               string(ConditionReady),
				Status:             metav1.ConditionFalse,
				Reason:             string(ReasonPublishFailed),
				Message:            err.Error(),
				ObservedGeneration: dataExport.Generation,
			})
			return fmt.Errorf("failed to check public URL: %w", err)
		}

		dataExport.Status.PublicURL = publicURL
		if verification.Verified {
			setReadyMessage(dataExport, readyMessage)
		} else {
			log.FromContext(ctx).Info("Public URL is published without a check", "publicURL", publicURL, "reason", verification.Reason)
			setReadyMessage(dataExport, readyMessage+". "+verification.Message)
		}

		return nil
	}

	// Publish disabled: remove Service and Ingress.
	if err := r.removePublicResources(ctx, []client.Reader{r.Client, r.Reader}, dataExport.Namespace, dataExport.Name, generatedNames); err != nil {
		return fmt.Errorf("failed to delete public resources: %w", err)
	}
	clearPublicURL(dataExport)

	return nil
}

// resolveUserPVCName returns the actual user PVC name for the given DataExport.
// For PVC targets, TargetRef.Name is the PVC name directly.
// For VirtualDisk targets, TargetRef.Name is the VD name - the actual PVC name
// is resolved from VirtualDisk.Status.Target.PersistentVolumeClaim.
// For snapshot-based targets, returns empty string (no user PVC to protect).
func (r *DataexportReconciler) resolveUserPVCName(ctx context.Context, dataExport *dev1alpha1.DataExport, targetKindShort string) (string, error) {
	switch targetKindShort {
	case dev1alpha1.KindPVCShort:
		return dataExport.Spec.TargetRef.Name, nil
	case dev1alpha1.KindVirtualDiskShort:
		vd := &virtv1alpha2.VirtualDisk{}
		if err := r.Client.Get(ctx, types.NamespacedName{
			Namespace: dataExport.Namespace,
			Name:      dataExport.Spec.TargetRef.Name,
		}, vd); err != nil {
			return "", fmt.Errorf("failed to get VirtualDisk %s/%s: %w",
				dataExport.Namespace, dataExport.Spec.TargetRef.Name, err)
		}
		pvcName := vd.Status.Target.PersistentVolumeClaim
		if pvcName == "" {
			return "", fmt.Errorf("VirtualDisk %s/%s has no PVC name in status",
				dataExport.Namespace, dataExport.Spec.TargetRef.Name)
		}
		return pvcName, nil
	default:
		return "", nil
	}
}

// exportCORSAllowHeaders / exportCORSExposeHeaders are the ingress CORS header contract of the download
// endpoint. The client that needs it is the console, which downloads from status.publicURL with origin
// console.<domain>. `d8 data export` with publish reads the same publicURL, but CORS is enforced by
// browsers only: a CLI client sees every header regardless of these lists, so a successful CLI download
// says nothing about them being complete — that has to be checked from a browser.
//
// Downloads send nothing beyond the standard set — Range for chunked reads and Authorization are
// already part of it — so the allow-list is the baseline verbatim; it still has to be stated because
// the annotation replaces the controller default rather than extending it.
//
// The exposed list is everything the exporter answers with that a cross-origin reader would otherwise
// not see:
//   - Content-Disposition — the filename (export_block/handler.go for a raw device,
//     export_filesystem/handler.go for a file); unexposed, it silently degrades to a made-up name;
//   - Content-Range / Accept-Ranges — the range bookkeeping of http.ServeContent, which is how a
//     client verifies that a 206 covers the bytes it asked for;
//   - X-Attribute-* — the stat/hash attributes of a filesystem entry (mapAttributesToHeader in
//     export_filesystem/handler.go), needed to restore mode/owner and to verify content;
//   - X-LinkTarget — the target of a symlink, whose body is empty by design.
//
// X-Type is deliberately absent, though the exporter does set it on every filesystem response,
// including a HEAD of a single path (writeRequiredHeaders in export_filesystem/handler.go): clients take
// an entry's type from the "type" field of the directory-listing JSON instead — d8, the reference
// implementation this contract mirrors, never reads the header. Expose it once a client needs it.
const (
	exportCORSAllowHeaders  = publish.CORSStandardAllowHeaders
	exportCORSExposeHeaders = "Content-Disposition,Content-Range,Accept-Ranges,X-Attribute-Permissions,X-Attribute-Uid,X-Attribute-Gid,X-Attribute-Modtime,X-Attribute-Hash-Md5,X-LinkTarget"
)

func (r *DataexportReconciler) makePublishConfigs(dataExport *dev1alpha1.DataExport, generatedNames Names) (publish.HeadlessServiceCfg, publish.IngressCfg) {
	serviceCfg := publish.HeadlessServiceCfg{
		ServiceName:           types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: generatedNames.HeadlessServiceName},
		PodLabel:              generatedNames.PodLabel,
		LabelApplicationValue: dev1alpha1.LabelDataExportValue,
	}
	ingressCfg := publish.IngressCfg{
		IngressName:      types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: generatedNames.IngressResourceName},
		ServiceName:      types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: generatedNames.HeadlessServiceName},
		OriginIngress:    types.NamespacedName{Namespace: r.Config.OriginIngressNamespace, Name: OriginIngressName},
		TargetSecretName: IngressSecretName,
		Path:             fmt.Sprintf("/%s/%s/%s", dataExport.Namespace, generatedNames.TargetKindShort, generatedNames.TargetName),
		CorsAllowMethods: "GET, HEAD, OPTIONS",
		// The browser downloads cross-origin, so both directions need an explicit CORS mandate: the
		// baseline request headers (Authorization, Range) on the way in, and the response headers
		// carrying the filename, the range bookkeeping and the file attributes on the way back.
		CorsAllowHeaders:  exportCORSAllowHeaders,
		CorsExposeHeaders: exportCORSExposeHeaders,
	}

	return serviceCfg, ingressCfg
}

// ensureExportPVReady ensures that the PV backing the exportPVC has all required
// annotations and labels for orphan cleanup and tracking. This method provides
// idempotency when the controller restarts after exportPVC was created but before
// PV annotations were applied.
// If pv is nil (idempotent restart when exportPVC already exists), the PV is fetched
// from exportPVC.Spec.VolumeName.
// userPVCName is the resolved name of the actual user PVC (for VirtualDisk targets,
// this is the underlying PVC name from VD status, not the VD name).
func (r *DataexportReconciler) ensureExportPVReady(ctx context.Context, pv *corev1.PersistentVolume, exportPVC *corev1.PersistentVolumeClaim, generatedNames Names, dataExport *dev1alpha1.DataExport, userPVCName string) error {
	mode := pvPatchRebind
	if isLiveVolumeTarget(generatedNames.TargetKindShort) {
		r.userVolumeMu.Lock()
		defer r.userVolumeMu.Unlock()
	} else {
		mode = pvPatchTrackOnly
		// The snapshot export's PV is provisioned out-of-band from the snapshot artifact, and with a
		// WaitForFirstConsumer storage class that does not happen until a pod references the claim -- so
		// this runs after the deployment and the volume name arrives on the export PVC only once binding
		// completed. Re-read the claim rather than trusting the copy the caller carries, which predates
		// the binding.
		refreshed := &corev1.PersistentVolumeClaim{}
		if err := r.Reader.Get(ctx, client.ObjectKeyFromObject(exportPVC), refreshed); err != nil {
			return fmt.Errorf("failed to re-read export PVC %s: %w", exportPVC.Name, err)
		}
		exportPVC = refreshed
		// Not an error: the provisioner has not finished. Requeue and look again.
		if exportPVC.Spec.VolumeName == "" {
			return fmt.Errorf("export PVC %s is not bound to a volume yet: %w", exportPVC.Name, ErrTargetNotReady)
		}
		pv = nil // force the fetch below to use the name we just learned
	}

	// If PV was not passed (idempotent restart case), fetch it from exportPVC.
	if pv == nil {
		pvName := exportPVC.Spec.VolumeName
		if pvName == "" {
			return fmt.Errorf("export PVC has no volume name")
		}

		pv = &corev1.PersistentVolume{}
		if err := r.Client.Get(ctx, client.ObjectKey{Name: pvName}, pv); err != nil {
			if kubeerrors.IsNotFound(err) {
				return fmt.Errorf("export pvc volume %s not found", pvName)
			}

			log.FromContext(ctx).Error(err, "Failed to get PV", "pv", pvName)
			return err
		}
	}

	// Only a live-volume export has a user PVC to mark as being exported; a snapshot export detaches
	// nothing, and userPVCName is empty for it.
	if mode == pvPatchRebind {
		if err := r.yieldPVHeldByAnotherDataExport(ctx, pv, exportPVC, dataExport); err != nil {
			return err
		}
		if err := r.ensureUserPVCExportingAnnotationAndFinalizer(ctx, dataExport.Namespace, userPVCName, pv); err != nil {
			return err
		}
	}

	// Check if PV already has all required annotations with correct values.
	// The parsed result is not needed - only validation matters
	_, err := parsePVRecoveryInfo(pv, dataExport.Namespace, dataExport.Name)
	infoIsValid := err == nil

	// A rebound PV must also be in export-ready state: ReclaimPolicy=Retain protects data, ClaimRef binds
	// PV to exportPVC. A track-only PV is left alone in both respects, so its metadata is all there is to
	// check.
	specReady := true
	if mode == pvPatchRebind {
		specReady = pv.Spec.PersistentVolumeReclaimPolicy == corev1.PersistentVolumeReclaimRetain &&
			pv.Spec.ClaimRef != nil &&
			pv.Spec.ClaimRef.Name == exportPVC.Name &&
			pv.Spec.ClaimRef.UID == exportPVC.UID &&
			pv.Spec.ClaimRef.Namespace == exportPVC.Namespace
	}

	// If both annotations and spec are already correct, skip patching
	if infoIsValid && specReady {
		return nil
	}

	if err := r.patchPVLabelAnnotationsClaimRef(ctx, pv, exportPVC, dataExport, generatedNames, userPVCName, mode); err != nil {
		log.FromContext(ctx).Error(err, "Failed to patch PV", "pv", pv.Name)
		return err
	}

	return nil
}

// isLiveVolumeTarget reports whether the export target is a volume that exists in its own right -- a PVC or
// the PVC behind a VirtualDisk -- as opposed to a snapshot, which the export restores into a volume of its
// own. The two need opposite handling of the export PV, and the ordering of the export differs with them
// too: see implementDataExportProviding.
func isLiveVolumeTarget(targetKindShort string) bool {
	return targetKindShort == dev1alpha1.KindPVCShort || targetKindShort == dev1alpha1.KindVirtualDiskShort
}

func (r *DataexportReconciler) detachPVC(ctx context.Context, userPVC *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume, exportPVCName, dataExportName string) (*corev1.PersistentVolumeClaim, error) {
	// Check for conflicts before modifying PV
	if err := validatePVNotOwnedByAnotherDataExport(pv, userPVC.Namespace, dataExportName); err != nil {
		return nil, err
	}

	logger := log.FromContext(ctx)
	logger.Info("Detaching PVC from PV", "pvc", client.ObjectKeyFromObject(userPVC), "pv", pv.Name)
	// Temporary PVC for dataExport pod
	exportPVC := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      exportPVCName,
			Namespace: r.Config.ControllerNamespace,
			Labels: map[string]string{
				dev1alpha1.LabelApplicationKey: dev1alpha1.LabelDataExportValue,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			VolumeName:       pv.GetName(),
			VolumeMode:       userPVC.Spec.VolumeMode,
			StorageClassName: userPVC.Spec.StorageClassName,
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod},
			Resources:        userPVC.Spec.Resources,
		},
	}

	logger.Info("Creating export PVC for user PVC", "exportPVC", client.ObjectKeyFromObject(exportPVC), "pvc", client.ObjectKeyFromObject(userPVC))
	err := r.Client.Create(ctx, exportPVC)
	if err != nil {
		return nil, fmt.Errorf("failed to create export PVC: %w", err)
	}

	return exportPVC, nil
}

// patchPVLabelAnnotationsClaimRef patches the PV with:
// - ClaimRef pointing to exportPVC (to bind PV to export PVC)
// - Annotations for tracking original userPVC, DataExport name, and original reclaimPolicy
// - Label for cache filtering (only labeled PVs are cached) and orphan PV discovery
// - ReclaimPolicy set to Retain to protect data if exportPVC is accidentally deleted
// pvPatchMode says which of the two kinds of export PV is being patched, because they need different
// things done to them and only one of them is the user's data.
type pvPatchMode int

const (
	// pvPatchRebind is the live-volume export (PVC, VirtualDisk): the PV already exists and holds the
	// user's data, and the export works by taking it over -- the ClaimRef is repointed at the export PVC
	// and the reclaim policy is forced to Retain so that deleting the export PVC cannot destroy the
	// volume. Both are undone by restoreOriginalPVState when the export ends.
	pvPatchRebind pvPatchMode = iota
	// pvPatchTrackOnly is the snapshot export: the PV was provisioned for this export alone, from the
	// snapshot artifact via a VolumeRestoreRequest, and is already bound to the export PVC. Nothing about
	// the volume needs taking over, so only the tracking metadata is written. In particular the reclaim
	// policy is left as the storage class set it: the bytes also exist in the snapshot, so Retain would
	// protect a copy nobody needs at the price of a volume nothing deletes.
	pvPatchTrackOnly
)

func (r *DataexportReconciler) patchPVLabelAnnotationsClaimRef(ctx context.Context, pv *corev1.PersistentVolume, exportPVC *corev1.PersistentVolumeClaim, dataExport *dev1alpha1.DataExport, names Names, userPVCName string, mode pvPatchMode) error {
	updatedPv := pv.DeepCopy()

	if len(updatedPv.Annotations) == 0 {
		updatedPv.Annotations = make(map[string]string)
	}

	if len(updatedPv.Labels) == 0 {
		updatedPv.Labels = make(map[string]string)
	}

	if mode == pvPatchRebind {
		if claim := pv.Spec.ClaimRef; isClaimRefTo(claim, dataExport.Namespace, userPVCName) && claim.UID != "" {
			updatedPv.Annotations[dev1alpha1.AnnotationUserPVCUIDKey] = string(claim.UID)
		}
		updatedPv.Spec.ClaimRef = &corev1.ObjectReference{
			Namespace:       exportPVC.Namespace,
			Name:            exportPVC.Name,
			UID:             exportPVC.UID,
			ResourceVersion: exportPVC.ResourceVersion,
		}
	}

	// Used for tracking original userPVC
	updatedPv.Annotations[dev1alpha1.AnnotationUserPVCNamespaceKey] = dataExport.Namespace
	updatedPv.Annotations[dev1alpha1.AnnotationUserPVCNameKey] = userPVCName

	// This used for exportRequest func
	updatedPv.Annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey] = dataExport.Namespace
	updatedPv.Annotations[dev1alpha1.AnnotationStorageManagerNameKey] = dataExport.Name

	// This used for removing orphan resources
	updatedPv.Annotations[dev1alpha1.AnnotationPVTargetKindShortKey] = names.TargetKindShort
	updatedPv.Annotations[dev1alpha1.AnnotationPVHashSuffixKey] = names.HashSuffix

	// Record the reclaim policy the PV arrived with. Written in both modes even though only pvPatchRebind
	// changes the policy: parsePVRecoveryInfo treats a missing or unparseable value as an inconsistent PV
	// and refuses to clean up, and restoreOriginalPVState reads it back. In track-only mode it restores
	// the same value it recorded, which is the point -- the restore path needs no special case.
	// A PV this DataExport already holds has the temporary Retain, so what was recorded first is kept.
	info, infoErr := parsePVRecoveryInfo(pv, dataExport.Namespace, dataExport.Name)
	if mode == pvPatchRebind && infoErr == nil && pv.Spec.PersistentVolumeReclaimPolicy == corev1.PersistentVolumeReclaimRetain {
		updatedPv.Annotations[dev1alpha1.AnnotationOriginalReclaimPolicyKey] = string(info.OriginalReclaimPolicy)
	} else {
		updatedPv.Annotations[dev1alpha1.AnnotationOriginalReclaimPolicyKey] = string(pv.Spec.PersistentVolumeReclaimPolicy)
	}

	if mode == pvPatchRebind {
		// Set Retain to protect data during export
		updatedPv.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimRetain
	}

	// Add labels for efficient List queries with MatchingLabels
	updatedPv.Labels[dev1alpha1.LabelPVDataExporter] = "true"

	log.FromContext(ctx).Info("Patching PV for attach to export PVC", "pv", pv.Name, "exportPVC", client.ObjectKeyFromObject(exportPVC))
	err := r.Client.Patch(ctx, updatedPv, client.MergeFromWithOptions(pv, client.MergeFromWithOptimisticLock{}))
	if err != nil {
		return fmt.Errorf("failed to patch user PV: %w", err)
	}

	return nil
}

var ErrInvalidOriginalReclaimPolicy = errors.New("invalid original reclaim policy")

// parsePVRecoveryInfo reads and validates all data-export annotations from a PV.
// Returns error if any required annotation is missing, has an invalid value,
// or doesn't match the expected DataExport (deNS/deName).
func parsePVRecoveryInfo(pv *corev1.PersistentVolume, deNS, deName string) (*pvRecoveryInfo, error) {
	// No check userPVC name, because it can be empty (snapshot-based case)
	userPVCName := pv.Annotations[dev1alpha1.AnnotationUserPVCNameKey]
	originalReclaimPolicy := corev1.PersistentVolumeReclaimPolicy(pv.Annotations[dev1alpha1.AnnotationOriginalReclaimPolicyKey])

	// Check valid reclaim policy from annotations
	// Validate originalReclaimPolicy first: this is the only annotation whose absence
	// makes recovery impossible (we cannot restore PV in normal flow (clearDataExportProviding)
	// without knowing the original policy). ErrInvalidOriginalReclaimPolicy is handled specially
	// by callers to stop cleanup and label the PV as inconsistent, while other validation
	// errors allow recovery to proceed.
	switch originalReclaimPolicy {
	case corev1.PersistentVolumeReclaimRetain,
		corev1.PersistentVolumeReclaimDelete,
		corev1.PersistentVolumeReclaimRecycle:
		// Valid policy
	default:
		return nil, fmt.Errorf("%w: invalid PV reclaim policy: %v", ErrInvalidOriginalReclaimPolicy, originalReclaimPolicy)
	}

	if pv.Labels[dev1alpha1.LabelPVDataExporter] != "true" {
		return nil, fmt.Errorf("PV %s has invalid label %s", pv.Name, dev1alpha1.LabelPVDataExporter)
	}

	dataExportName := pv.Annotations[dev1alpha1.AnnotationStorageManagerNameKey]
	if dataExportName != deName {
		return nil, fmt.Errorf("PV %s has invalid annotation %s", pv.Name, dev1alpha1.AnnotationStorageManagerNameKey)
	}

	dataExportNamespace := pv.Annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey]
	if dataExportNamespace != deNS {
		return nil, fmt.Errorf("PV %s has invalid annotation %s", pv.Name, dev1alpha1.AnnotationStorageManagerNamespaceKey)
	}

	userPVCNamespace := pv.Annotations[dev1alpha1.AnnotationUserPVCNamespaceKey]
	if userPVCNamespace != deNS {
		return nil, fmt.Errorf("PV %s has invalid annotation %s", pv.Name, dev1alpha1.AnnotationUserPVCNamespaceKey)
	}

	targetKindShort := pv.Annotations[dev1alpha1.AnnotationPVTargetKindShortKey]
	hashSuffix := pv.Annotations[dev1alpha1.AnnotationPVHashSuffixKey]
	if err := ValidateHashAndTarget(targetKindShort, hashSuffix, deNS, deName); err != nil {
		return nil, err
	}

	return &pvRecoveryInfo{
		UserPVCNamespace:      userPVCNamespace,
		UserPVCName:           userPVCName,
		DataExportNamespace:   dataExportNamespace,
		DataExportName:        dataExportName,
		TargetKindShort:       targetKindShort,
		HashSuffix:            hashSuffix,
		OriginalReclaimPolicy: originalReclaimPolicy,
	}, nil
}

// handleInconsistentPV labels a PV as inconsistent when its data-export annotations
// are corrupted or it is in an unexpected state. The severity label helps administrators
// distinguish between cases:
//   - "warning": ClaimRef is nil or points to a PVC outside the controller namespace
//   - "error": ClaimRef points to a PVC in the controller namespace (likely our export PVC)
func (r *DataexportReconciler) handleInconsistentPV(ctx context.Context, pv *corev1.PersistentVolume) error {
	severity := SeverityWarning
	if pv.Spec.ClaimRef != nil && pv.Spec.ClaimRef.Namespace == r.Config.ControllerNamespace {
		severity = SeverityError
	}

	updatedPV := pv.DeepCopy()
	if len(updatedPV.Labels) == 0 {
		updatedPV.Labels = make(map[string]string)
	}
	updatedPV.Labels[dev1alpha1.LabelPVDataExporterInconsistent] = severity

	log.FromContext(ctx).Info("Labeling PV as inconsistent", "pv", pv.Name, "severity", severity)
	if err := r.Client.Patch(ctx, updatedPV, client.MergeFromWithOptions(pv, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("failed to label PV %s as inconsistent: %w", pv.Name, err)
	}

	return nil
}

// ensureUserPVCExportingAnnotationAndFinalizer marks the PVC the volume is taken from. A later PVC of the same name
// is not marked, because nothing would remove the finalizer from it when the export ends.
func (r *DataexportReconciler) ensureUserPVCExportingAnnotationAndFinalizer(ctx context.Context, namespace, name string, pv *corev1.PersistentVolume) error {
	userPVC := &corev1.PersistentVolumeClaim{}

	userPVCNamespacedName := types.NamespacedName{Namespace: namespace, Name: name}
	err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 3*time.Second, true, func(ctx context.Context) (bool, error) {
		err := r.Client.Get(ctx, userPVCNamespacedName, userPVC)
		if err != nil {
			return false, err
		}

		if !isOriginalUserPVC(userPVC, pv) {
			if isPVTrackedByDataExport(pv) {
				return true, nil
			}
			return false, fmt.Errorf("%w: PV %s does not belong to PVC %s", ErrPVCValidationFailed, pv.Name, userPVCNamespacedName)
		}

		// set annotation and finalizer
		hasAnnotation := userPVC.Annotations[DataExportInProgressKey] == "true"
		if !hasAnnotation {
			userPVC.Annotations[DataExportInProgressKey] = "true"
		}
		hasFinalizer := ContainsString(userPVC.Finalizers, dev1alpha1.StorageManagerFinalizerName)
		if hasFinalizer && !hasAnnotation {
			userPVC.Annotations[foreignFinalizerKey] = "true"
		}
		if !hasFinalizer {
			userPVC.Annotations[foreignFinalizerKey] = "false"
			userPVC.Finalizers = append(userPVC.Finalizers, dev1alpha1.StorageManagerFinalizerName)
		}

		if (!hasAnnotation) || (!hasFinalizer) {
			err = r.Client.Update(ctx, userPVC)
			if err != nil {
				// continue attempts
				return false, nil
			}
			return true, nil
		}
		return true, nil
	})
	if err != nil {
		return err
	}

	return nil
}

// restoreOriginalPVState restores PV to its original state after export is complete:
// 1) Restores original reclaimPolicy from annotation (if saved, else return error)
// 2) Removes all storage manager annotations and labels
func (r *DataexportReconciler) restoreOriginalPVState(ctx context.Context, pv *corev1.PersistentVolume) error {
	logger := log.FromContext(ctx)
	updatedPV := pv.DeepCopy()

	needUpdate, err := restorePVReclaimPolicy(updatedPV)

	if err != nil {
		return err
	}
	if needUpdate {
		logger.Info("Restoring reclaimPolicy for PV", "pv", pv.Name, "reclaimPolicy", updatedPV.Spec.PersistentVolumeReclaimPolicy)
	}

	if removePVExportMetadata(updatedPV) {
		needUpdate = true
	}

	if !needUpdate {
		logger.V(1).Info("PV already in original state, nothing to restore", "pv", pv.Name)
		return nil
	}

	logger.Info("Restoring PV to original state", "pv", pv.Name)
	if err := r.Client.Patch(ctx, updatedPV, client.MergeFromWithOptions(pv, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("failed to restore PV %s: %w", pv.Name, err)
	}

	logger.Info("Successfully restored PV to original state", "pv", pv.Name)
	return nil
}

// restorePVReclaimPolicy restores PV's reclaimPolicy from annotation.
// Returns true if PV was modified. Returns error if annotation is missing or invalid.
func restorePVReclaimPolicy(pv *corev1.PersistentVolume) (bool, error) {
	originalPolicy, exists := pv.Annotations[dev1alpha1.AnnotationOriginalReclaimPolicyKey]

	if !exists || originalPolicy == "" {
		return false, fmt.Errorf("PV %s does not have %s annotation with original reclaim policy", pv.Name, dev1alpha1.AnnotationOriginalReclaimPolicyKey)
	}

	// Validate the policy value
	switch corev1.PersistentVolumeReclaimPolicy(originalPolicy) {
	case corev1.PersistentVolumeReclaimRetain,
		corev1.PersistentVolumeReclaimDelete,
		corev1.PersistentVolumeReclaimRecycle:
		// Valid policy
	default:
		return false, fmt.Errorf("invalid original reclaimPolicy %q for PV %s", originalPolicy, pv.Name)
	}

	if pv.Spec.PersistentVolumeReclaimPolicy == corev1.PersistentVolumeReclaimPolicy(originalPolicy) {
		return false, nil
	}

	pv.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimPolicy(originalPolicy)

	return true, nil
}

func (r *DataexportReconciler) removeUserPVCExportingAnnotationsAndFinalizer(ctx context.Context, userPVC *corev1.PersistentVolumeClaim) error {
	if userPVC == nil {
		return fmt.Errorf("nil pointer for user PVC")
	}

	// Removal is symmetric to the write: every spelling of the data-export-request annotation set by
	// prepareVirtualDiskForExportAndGetPVCName comes off here, derived from the same
	// dataExportRequestAnnotationKeys list. This one function is the only removal point — all three
	// paths reach it (clearDataExportProviding on DataExport deletion and on TTL expiry, plus the
	// orphan path removeOrphanResources -> recoverOrphanedUserPVC).
	annotationsToRemove := make([]string, 0, 2+len(dataExportRequestAnnotationKeys))
	annotationsToRemove = append(annotationsToRemove, DataExportInProgressKey, foreignFinalizerKey)
	annotationsToRemove = append(annotationsToRemove, dataExportRequestAnnotationKeys...)

	userPVCNamespacedName := types.NamespacedName{Namespace: userPVC.Namespace, Name: userPVC.Name}
	err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 3*time.Second, true, func(ctx context.Context) (bool, error) {
		err := r.Client.Get(ctx, userPVCNamespacedName, userPVC)
		if err != nil {
			return false, err
		}

		ownFinalizer, err := r.isFinalizerOfExport(ctx, userPVC)
		if err != nil {
			return false, err
		}

		// remove annotation and finalizer
		hasAnnotation := false
		if userPVC.Annotations != nil {
			for _, annotation := range annotationsToRemove {
				if _, exists := userPVC.Annotations[annotation]; exists {
					hasAnnotation = true
					delete(userPVC.Annotations, annotation)
				}
			}
		}

		hasFinalizer := ownFinalizer && ContainsString(userPVC.Finalizers, dev1alpha1.StorageManagerFinalizerName)
		if hasFinalizer {
			userPVC.Finalizers = RemoveString(userPVC.Finalizers, dev1alpha1.StorageManagerFinalizerName)
		}

		if (hasAnnotation) || (hasFinalizer) {
			err = r.Client.Update(ctx, userPVC)
			if err != nil {
				// continue attempts
				return false, nil
			}
			return true, nil
		}
		return true, nil
	})
	if err != nil {
		return err
	}

	return nil
}

// isFinalizerOfExport reports whether the finalizer on the user PVC, if there is one, was set for an export.
func (r *DataexportReconciler) isFinalizerOfExport(ctx context.Context, userPVC *corev1.PersistentVolumeClaim) (bool, error) {
	if userPVC.Annotations[DataExportInProgressKey] != "true" {
		return false, nil
	}
	if foreign, recorded := userPVC.Annotations[foreignFinalizerKey]; recorded {
		return foreign != "true", nil
	}
	// An older version marked the PVC and did not record whose finalizer it is.
	heldByImport, err := r.isHeldByDataImport(ctx, userPVC)
	return !heldByImport, err
}

// isHeldByDataImport reports whether the PVC is the target of a DataImport that is still running or has not
// finished its cleanup. A new import protects the PVC before it saves its own finalizer.
func (r *DataexportReconciler) isHeldByDataImport(ctx context.Context, pvc *corev1.PersistentVolumeClaim) (bool, error) {
	name := pvc.Annotations[dev1alpha1.AnnotationStorageManagerNameKey]
	if name == "" || pvc.Annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey] != pvc.Namespace {
		return false, nil
	}
	dataImport := &dev1alpha1.DataImport{}
	key := types.NamespacedName{Namespace: pvc.Namespace, Name: name}
	if err := r.Reader.Get(ctx, key, dataImport); err != nil {
		if kubeerrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to get DataImport %s of PVC %s: %w", key, pvc.Name, err)
	}
	if dataImport.Spec.PvcTemplate == nil || dataImport.Spec.PvcTemplate.Name != pvc.Name {
		return false, nil
	}
	running := dataImport.DeletionTimestamp == nil && !Phase(dataImport.Status.Phase).IsTerminal()
	return running || ContainsString(dataImport.Finalizers, dev1alpha1.StorageManagerFinalizerName), nil
}

// validateExportPVC returns the export PVC, or nil if it does not exist. The names of a DataExport are the
// same each time it is created again, so the PVC may be the one of a previous export that is still being
// deleted. It is read past the cache, which may still show such a PVC as a healthy one.
func (r *DataexportReconciler) validateExportPVC(ctx context.Context, dataExport *dev1alpha1.DataExport, exportPVCName string) (*corev1.PersistentVolumeClaim, error) {
	exportPVC := &corev1.PersistentVolumeClaim{}
	err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: exportPVCName}, exportPVC)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get export PVC: %w", err)
	}
	// Goes before the check of the phase: the PV is returned to its user first, so such a PVC is often Lost.
	if exportPVC.DeletionTimestamp != nil {
		return nil, fmt.Errorf("export PVC %s: %w", exportPVCName, errPreviousExportTerminating)
	}
	if exportPVC.Status.Phase == corev1.ClaimLost {
		return nil, fmt.Errorf("export PVC for dataExport %s already exists and has status Lost", dataExport.GetName())
	}
	return exportPVC, nil
}

// checkServerNamesFree fails while an object that has to serve the export is being deleted or its Deployment
// belongs to a DataImport.
func (r *DataexportReconciler) checkServerNamesFree(ctx context.Context, dataExport *dev1alpha1.DataExport, names Names) error {
	deploy := &appsv1.Deployment{}
	if err := r.checkNotTerminating(ctx, deploy, "deployment", types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: names.DeployName}); err != nil {
		return err
	}
	if err := checkExportDeployment(deploy); err != nil {
		return err
	}
	if !dataExport.Spec.Publish {
		return nil
	}
	serviceCfg, ingressCfg := r.makePublishConfigs(dataExport, names)
	if err := r.checkNotTerminating(ctx, &corev1.Service{}, "service", serviceCfg.ServiceName); err != nil {
		return err
	}
	return r.checkNotTerminating(ctx, &networkingv1.Ingress{}, "ingress", ingressCfg.IngressName)
}

// checkNotTerminating reads the object past the cache and fails if it is being deleted.
func (r *DataexportReconciler) checkNotTerminating(ctx context.Context, obj client.Object, kind string, key types.NamespacedName) error {
	err := r.Reader.Get(ctx, key, obj)
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("failed to get %s %s: %w", kind, key, err)
	}
	if err == nil && obj.GetDeletionTimestamp() != nil {
		return fmt.Errorf("export %s %s: %w", kind, key.Name, errPreviousExportTerminating)
	}
	return nil
}

// checkExportDeployment fails if the Deployment cannot serve the export.
func checkExportDeployment(deploy *appsv1.Deployment) error {
	if deploy.DeletionTimestamp != nil {
		return fmt.Errorf("export deployment %s: %w", deploy.Name, errPreviousExportTerminating)
	}
	if IsForeign(deploy, dev1alpha1.LabelDataExportValue) {
		return fmt.Errorf("deployment %s: %w", deploy.Name, errDeploymentOfDataImport)
	}
	return nil
}

// validateExportDeploy waits for the export Deployment to start and returns it, or nil if it does not exist.
// It is read past the cache for the same reason as the export PVC: waiting for a Deployment that is already
// deleted would last until the timeout.
func (r *DataexportReconciler) validateExportDeploy(ctx context.Context, dataExport *dev1alpha1.DataExport, exportDeployName string) (*appsv1.Deployment, error) {
	exportDeploy := &appsv1.Deployment{}
	err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: exportDeployName}, exportDeploy)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get export deployment: %w", err)
	}

	if err := checkExportDeployment(exportDeploy); err != nil {
		return nil, err
	}

	err = r.waitingForDeploymentLaunch(ctx, dataExport, exportDeployName)
	if err != nil {
		return nil, err
	}
	return exportDeploy, nil
}

// Delete export deployment and export PVC (if exists)
// Patch PV for attach it back to user's PVC
// Delete the finalizer named by dev1alpha1.StorageManagerFinalizerName
func (r *DataexportReconciler) clearDataExportProviding(ctx context.Context, dataExport *dev1alpha1.DataExport, generatedNames Names) error {
	logger := log.FromContext(ctx)
	logger.Info("Start recovering configuration before DataExport")

	// The Service and the Ingress go first: returning the volume below may fail over and over, and the public
	// URL must not outlive the server. They are deleted whatever spec.publish says, because it may have been
	// switched off right before the deletion.
	publishErr := r.removePublicResources(ctx, []client.Reader{r.Reader}, dataExport.Namespace, dataExport.Name, generatedNames)

	// Remove deployment if exist
	logger.Info("Deleting export deployment", "deployment", generatedNames.DeployName)
	if _, err := DeleteDeployment(ctx, r.Client, r.Reader, r.Config.ControllerNamespace, generatedNames.DeployName, dev1alpha1.LabelDataExportValue); err != nil {
		return fmt.Errorf("error deletion export deployment: %w", err)
	}

	// Delete exportPVC
	logger.Info("Deleting export PVC", "exportPVC", generatedNames.ExportPVCName)
	exportPVC := &corev1.PersistentVolumeClaim{}
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: generatedNames.ExportPVCName}, exportPVC)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			logger.Info("Export PVC not found, nothing to delete. Continuing...", "exportPVC", generatedNames.ExportPVCName)
		} else {
			return fmt.Errorf("failed to get export PVC from cache: %w", err)
		}
	} else {
		err = r.Client.Delete(ctx, exportPVC)
		if err != nil {
			return fmt.Errorf("error deletion export PVC: %w", err)
		}
		logger.Info("Export PVC deleted", "exportPVC", generatedNames.ExportPVCName)
	}

	switch generatedNames.TargetKindShort {
	case dev1alpha1.KindPVCShort:
		logger.V(1).Info("Export target kind", "kind", generatedNames.TargetKindShort)
		// detach PVC from DataExport pod and patch PV for attach it back to user's PVC
		userPVCNamespace := dataExport.Namespace
		userPVCName := dataExport.Spec.TargetRef.Name
		err := r.recoverUserPVC(ctx, userPVCNamespace, userPVCName, dataExport.Name, nil)
		if err != nil {
			return fmt.Errorf("failed to return PVC to user: %w", err)
		}
		if err := r.returnTrackedVolumes(ctx, dataExport.Namespace, dataExport.Name); err != nil {
			return fmt.Errorf("failed to return the volume: %w", err)
		}

	case dev1alpha1.KindVirtualDiskShort:
		logger.V(1).Info("Export target kind", "kind", generatedNames.TargetKindShort)
		err := r.recoverUserVirtualDisk(ctx, dataExport)
		if err != nil {
			return fmt.Errorf("failed to clear virtual disk: %w", err)
		}
		if err := r.returnTrackedVolumes(ctx, dataExport.Namespace, dataExport.Name); err != nil {
			return fmt.Errorf("failed to return the volume: %w", err)
		}

	case dev1alpha1.KindSnapshotShort:
		// Snapshot export creates no user-PVC detach and no clone VS; the only owned out-of-band object
		// is the VolumeRestoreRequest that provisioned the export PVC. The export PVC itself is deleted
		// above; deleting the VRR releases the restore record (it also self-expires by TTL).
		logger.V(1).Info("Export target kind", "kind", generatedNames.TargetKindShort)
		if err := r.deleteVolumeRestoreRequest(ctx, dataExport, generatedNames); err != nil {
			return fmt.Errorf("failed to clear snapshot export VolumeRestoreRequest: %w", err)
		}

	default:
		return fmt.Errorf("unknown export kind: %s", generatedNames.TargetKindShort)
	}

	// Reported only now, so that a failure here does not keep the volume from its user.
	if publishErr != nil {
		return fmt.Errorf("failed to delete public resources: %w", publishErr)
	}
	clearPublicURL(dataExport)

	// delete CA secret
	logger.Info("Deleting CA secret for export target", "kind", generatedNames.TargetKindShort)
	secretName := types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: generatedNames.CASecretName}
	if _, err := DeleteCASecret(ctx, r.Client, r.Reader, secretName, dataExport.Status.CA, func(ctx context.Context) (bool, error) {
		dataImport, err := r.dataImportSharingNames(ctx, dataExport.Namespace, dataExport.Name, generatedNames)
		return dataImport != nil, err
	}); err != nil {
		return fmt.Errorf("error deletion data exporter CA secret: %w", err)
	}

	// Delete DataExoport finalizer
	if len(dataExport.Finalizers) > 0 {
		dataExport.Finalizers = []string{}
	}

	logger.Info("Recovering configuration before DataExport finished")
	return nil
}

var ErrPVCValidationFailed = errors.New("PVC validation failed")

// Validate PV for attach to DataExport pod:
// - PVC in working state: has status "Bound" and PV has references to PVC
// - PVC detached from consumering pods: no unfinished pods using the PVC, no volumeAttachment with status "True"
func (r *DataexportReconciler) validateUserPVCAndGetPV(ctx context.Context, pvc *corev1.PersistentVolumeClaim, dataExportName string) (*corev1.PersistentVolume, error) {
	pvName := pvc.Spec.VolumeName
	if pvName == "" {
		return nil, fmt.Errorf("%w: user's PVC %s does not contain VolumeName", ErrPVCValidationFailed, pvc.GetName())
	}

	pv := &corev1.PersistentVolume{}
	if err := r.Client.Get(ctx, client.ObjectKey{Name: pvName}, pv); err != nil {
		return nil, fmt.Errorf("failed to get PV %s: %w", pvName, err)
	}

	// Goes before the check of the PVC state: another DataExport that holds the PV makes the PVC Lost, and the
	// user has to see the reason and not its consequence.
	if err := validatePVNotOwnedByAnotherDataExport(pv, pvc.Namespace, dataExportName); err != nil {
		return nil, err
	}

	// Check condition: PVC has status "Bound" and PV has references to PVC
	if err := validateUserPVCInWorkingState(pvc, pv); err != nil {
		return nil, err
	}

	// Check condition: no pods, using PVC
	// All pods in namespace
	podList := &corev1.PodList{}
	if err := r.Reader.List(ctx, podList, client.InNamespace(pvc.Namespace)); err != nil {
		return nil, fmt.Errorf("failed to get podList: %w", err)
	}

	// Check for pods, using required PVC
	foundPods := podsUsingClaim(podList.Items, pvc.GetName())
	if len(foundPods) > 0 {
		foundPodsNames := make([]string, 0, len(foundPods))
		for _, pod := range foundPods {
			foundPodsNames = append(foundPodsNames, pod.GetName())
		}
		return nil, fmt.Errorf("%w: user's PVC isn't free because it's being occupied by pods %s", ErrPVCValidationFailed, strings.Join(foundPodsNames, ", "))
	}

	// Check condition: no volumeAttachment with status "True"
	// Get volumeAttachmentList. VolumeAttachment is cluster-scoped: the cache keeps it under no namespace, so
	// a list restricted to the PVC's namespace never returns one.
	vaList := &storagev1.VolumeAttachmentList{}
	if err := r.Client.List(ctx, vaList); err != nil {
		return nil, fmt.Errorf("failed to get volumeAttachmentList: %w", err)
	}

	// Find volumeAttachment for target PV
	targetPV := pv.GetName()
	var foundVAs []storagev1.VolumeAttachment
	for _, va := range vaList.Items {
		if (va.Spec.Source.PersistentVolumeName != nil) && (*va.Spec.Source.PersistentVolumeName == targetPV) && (va.Status.Attached) {
			foundVAs = append(foundVAs, va)
		}
	}
	if len(foundVAs) > 0 {
		foundVANames := make([]string, 0, len(foundVAs))
		for _, foundVA := range foundVAs {
			foundVANames = append(foundVANames, foundVA.GetName())
		}

		return nil, fmt.Errorf("%w: user's PV not free because has volumeAttachments with status True: %s", ErrPVCValidationFailed, strings.Join(foundVANames, ", "))
	}

	return pv, nil
}

// podsUsingClaim returns the pods that mount the claim and may still be using it. A pod in phase Succeeded or
// Failed has stopped its containers for good, so it no longer uses the volume even though its spec still names
// the claim; the kubelet unmounts the volume on its own, and for a driver that attaches, the VolumeAttachment
// check in validateUserPVCAndGetPV holds the export until that is done. A pod that is being deleted but has not
// finished still counts: its containers may be writing until they stop.
func podsUsingClaim(pods []corev1.Pod, claim string) []corev1.Pod {
	var using []corev1.Pod
	for _, pod := range pods {
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, volume := range pod.Spec.Volumes {
			if volume.PersistentVolumeClaim != nil && volume.PersistentVolumeClaim.ClaimName == claim {
				using = append(using, pod)
				break
			}
		}
	}
	return using
}

// Validate user's PVC+PV for attach to DataExport pod:
// - PVC has status "Bound"
// - PV has references to PVC
func validateUserPVCInWorkingState(pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume) error {
	// Check condition: PVC has status "Bound"
	if pvc.Status.Phase != corev1.ClaimBound {
		return fmt.Errorf("%w: user's PVC has status: %s, but expected status Bound", ErrPVCValidationFailed, pvc.Status.Phase)
	}

	// Check: PVC.Spec.VolumeName matches PV.Name
	if pvc.Spec.VolumeName == "" || pvc.Spec.VolumeName != pv.Name {
		return fmt.Errorf("%w: PVC volumeName %s does not match PV name %s",
			ErrPVCValidationFailed, pvc.Spec.VolumeName, pv.Name)
	}

	// Check condition: PV has references to PVC
	if pv.Spec.ClaimRef == nil {
		return fmt.Errorf("%w: user's PV does not contain ClaimRef", ErrPVCValidationFailed)
	}

	// Check ClaimRef: Name + Namespace must match
	ref := pv.Spec.ClaimRef
	if ref.Name != pvc.Name || ref.Namespace != pvc.Namespace {
		return fmt.Errorf("%w: PV ClaimRef does not match user's PVC (pvc=%s/%s, claimRef=%s/%s)",
			ErrPVCValidationFailed,
			pvc.Namespace, pvc.Name,
			ref.Namespace, ref.Name)
	}

	// Check UID if exists
	if pvc.UID != "" && ref.UID != "" && pvc.UID != ref.UID {
		return fmt.Errorf("%w: PV ClaimRef UID mismatch (pvc uid=%s, claimRef uid=%s)",
			ErrPVCValidationFailed, pvc.UID, ref.UID)
	}

	return nil
}

// setConditionReadyServerReady marks the export as serving. It is called once the deployment is up, the
// exporter has reported serverState=Ready AND the export PV carries its tracking metadata, because Ready is
// what tells the next reconcile there is nothing left to finish (see implementDataExportProviding).
//
// The Expired guard is carried over from where this lived before: an export whose idle window has already
// closed must not be flipped back to Ready by a late pass.
//
// It takes no context and returns no error because it does not talk to the API server: the condition is
// written to the in-memory object and persisted by the status updater at the end of Reconcile, which is how
// every other condition in this controller is written.
func setConditionReadyServerReady(dataExport *dev1alpha1.DataExport) {
	readyCond := meta.FindStatusCondition(dataExport.Status.Conditions, string(ConditionReady))
	if readyCond != nil && readyCond.Reason == string(ReasonExpired) {
		return
	}

	meta.SetStatusCondition(&dataExport.Status.Conditions, metav1.Condition{
		Type:               string(ConditionReady),
		Status:             metav1.ConditionTrue,
		Reason:             string(ReasonServerReady),
		Message:            readyMessage,
		ObservedGeneration: dataExport.Generation,
	})
}

// TODO: remove copy-paste, reuse common/deployment.go
func (r *DataexportReconciler) createDeployment(ctx context.Context, dataExport *dev1alpha1.DataExport, exportPVC *corev1.PersistentVolumeClaim, generatedNames Names) error {
	// Get dataExport image name from configMap
	cm := &corev1.ConfigMap{}
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: CongigMapName}, cm)
	if err != nil {
		return fmt.Errorf("failed to get ComfigMap from cache: %w", err)
	}
	dataExportPodImageName := cm.Data["image"]

	// Create deployment
	exportDeploy := appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Deployment",
			APIVersion: "apps/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      generatedNames.DeployName,
			Namespace: r.Config.ControllerNamespace,
			Labels: map[string]string{
				dev1alpha1.LabelApplicationKey: dev1alpha1.LabelDataExportValue,
			},
			// Carry the owning DataExport identity on the Deployment object itself (not just the pod
			// template) so the controller's Deployment watch maps a mid-life delete/change back to this
			// DataExport (createRequest reads these annotations) and drift-repair fires promptly.
			Annotations: map[string]string{
				dev1alpha1.AnnotationStorageManagerNamespaceKey: dataExport.Namespace,
				dev1alpha1.AnnotationStorageManagerNameKey:      dataExport.Name,
			},
		},
		Spec: makeExportDeploySpec(exportPVC.Spec.VolumeMode, dataExport, dataExportPodImageName, dataExport.Spec.TTL, r.Config.ControllerNamespace, r.Config.Loglevel, generatedNames),
	}

	err = r.Client.Create(ctx, &exportDeploy)
	if err != nil {
		return fmt.Errorf("failed to create DataExport deployment: %w", err)
	}
	log.FromContext(ctx).Info("DataExport deployment created", "deployment", generatedNames.DeployName)

	err = r.waitingForDeploymentLaunch(ctx, dataExport, generatedNames.DeployName)
	if err != nil {
		return err
	}

	return nil
}

func (r *DataexportReconciler) waitingForDeploymentLaunch(ctx context.Context, dataExport *dev1alpha1.DataExport, deployName string) error {
	logger := log.FromContext(ctx)

	// waiting for deployment launch
	err := wait.PollUntilContextTimeout(ctx, 5*time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		deploy := &appsv1.Deployment{}

		err := r.Client.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: deployName}, deploy)
		if err != nil {
			if kubeerrors.IsNotFound(err) {
				// Deployment not created yet, continie waiting
				return false, nil
			}
			return false, err
		}

		// Check deployment conditions
		for _, condition := range deploy.Status.Conditions {
			if condition.Type == appsv1.DeploymentProgressing && condition.Status == corev1.ConditionFalse {
				return false, fmt.Errorf("deployment %q is stuck: %s: %w", deployName, condition.Message, ErrDeploymentFailed)
			}
			if condition.Type == appsv1.DeploymentReplicaFailure && condition.Status == corev1.ConditionTrue {
				return false, fmt.Errorf("deployment %q has replica failure: %s: %w", deployName, condition.Message, ErrDeploymentFailed)
			}
		}

		// Check for all replicas started
		if deploy.Status.AvailableReplicas == *deploy.Spec.Replicas {
			// The deployment is up; wait for the exporter pod to report it is actually serving
			// (serverState=Ready, written by the pod once it is listening and its CA is published) before
			// flipping Ready=True/ServerReady. Re-read the DataExport so the serverState the pod just wrote
			// is observed inside this poll.
			fresh := &dev1alpha1.DataExport{}
			if getErr := r.Client.Get(ctx, types.NamespacedName{Namespace: dataExport.Namespace, Name: dataExport.Name}, fresh); getErr != nil {
				return false, getErr
			}
			if ServerState(fresh.Status.ServerState) != ServerStateReady {
				logger.V(1).Info("Deployment available; awaiting exporter serverState=Ready", "deployment", deployName)
				return false, nil
			}
			// The condition itself is set by the caller, after the export PV has been given its tracking
			// metadata -- see implementDataExportProviding for why the order matters. This poll only
			// establishes that the server is up.
			return true, nil
		}

		logger.V(1).Info("Waiting for deployment",
			"deployment", deployName,
			"availableReplicas", deploy.Status.AvailableReplicas,
			"replicas", *deploy.Spec.Replicas,
		)
		return false, nil
	})
	if err != nil && !errors.Is(err, ErrDeploymentFailed) {
		return fmt.Errorf("timed out waiting for deployment %q to become ready: %w: %w", deployName, ErrDeploymentFailed, err)
	}
	return err
}

func makeExportDeploySpec(pvMode *corev1.PersistentVolumeMode, dataExport *dev1alpha1.DataExport, dataExportPodImageName, ttl, controllerNamespace string, logLevel logger.Verbosity, generatedNames Names) appsv1.DeploymentSpec {
	deploySpec := appsv1.DeploymentSpec{
		Replicas: Int32Ptr(1),
		Selector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				dev1alpha1.LabelApplicationKey:                  dev1alpha1.LabelDataExportValue,
				dev1alpha1.LabelStorageManagerDeploymentNameKey: generatedNames.DeployName,
			},
		},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{
					dev1alpha1.LabelApplicationKey:                  dev1alpha1.LabelDataExportValue,
					dev1alpha1.LabelStorageManagerDeploymentNameKey: generatedNames.DeployName,
					SecurityPolicyExceptionLabelKey:                 ServerSecurityPolicyException,
				},
				Annotations: map[string]string{
					dev1alpha1.AnnotationStorageManagerNamespaceKey: dataExport.Namespace,
					dev1alpha1.AnnotationStorageManagerNameKey:      dataExport.Name,
				},
			},
			Spec: corev1.PodSpec{
				ServiceAccountName: ServiceAccountServer,
				ImagePullSecrets:   []corev1.LocalObjectReference{{Name: ImagePullSecretsName}},
				Containers:         makeContainerList(pvMode, dataExportPodImageName, ttl, dataExport.Namespace, dataExport.Name, controllerNamespace, logLevel, generatedNames),
				// Read-only for a live volume, read-write for a snapshot restore -- see makeVolumeList.
				Volumes: makeVolumeList(generatedNames.ExportPVCName, isLiveVolumeTarget(generatedNames.TargetKindShort)),
			},
		},
	}
	return deploySpec
}

func makeContainerList(pvMode *corev1.PersistentVolumeMode, image, ttl, dataExportNamespace, dataExportName, controllerNamespace string, logLevel logger.Verbosity, generatedNames Names) []corev1.Container {
	var containers []corev1.Container
	portArg := fmt.Sprintf("--port=%d", FileServerPort)
	ttlArg := fmt.Sprintf("--ttl=%s", ttl)
	dataExportNamespaceArg := fmt.Sprintf("--data-export-namespace=%s", dataExportNamespace)
	dataExportNameArg := fmt.Sprintf("--data-export-name=%s", dataExportName)
	exportTargetKindShortArg := fmt.Sprintf("--export-target-kind-short=%s", generatedNames.TargetKindShort)
	exportTargetNameArg := fmt.Sprintf("--export-target-name=%s", generatedNames.TargetName)
	dataExportCASecretNameArg := fmt.Sprintf("--data-export-ca-secret-name=%s", generatedNames.CASecretName)
	dataExportServiceNameArg := fmt.Sprintf("--data-export-service-name=%s", generatedNames.HeadlessServiceName)
	controllerNamespaceArg := fmt.Sprintf("--controller-namespace=%s", controllerNamespace)

	switch *pvMode {
	case corev1.PersistentVolumeBlock:
		containers = []corev1.Container{
			{
				Name:  "data-exporter",
				Image: image,
				Args:  []string{"--mode=block", "--path=/mnt/block-storage", portArg, ttlArg, dataExportNamespaceArg, dataExportNameArg, exportTargetKindShortArg, exportTargetNameArg, dataExportCASecretNameArg, dataExportServiceNameArg, controllerNamespaceArg},
				Env:   ServerEnv(logLevel),
				VolumeDevices: []corev1.VolumeDevice{
					{
						Name:       "export-pvc",
						DevicePath: "/mnt/block-storage",
					},
				},
				Ports:           []corev1.ContainerPort{{Name: "http", ContainerPort: FileServerPort}},
				SecurityContext: ServerSecurityContext(ServerModeExport, *pvMode),
			},
		}

	case corev1.PersistentVolumeFilesystem:
		containers = []corev1.Container{
			{
				Name:  "data-exporter",
				Image: image,
				Args:  []string{"--mode=filesystem", "--path=/mnt/filesystem-storage", portArg, ttlArg, dataExportNamespaceArg, dataExportNameArg, exportTargetKindShortArg, exportTargetNameArg, dataExportCASecretNameArg, dataExportServiceNameArg, controllerNamespaceArg},
				Env:   ServerEnv(logLevel),
				VolumeMounts: []corev1.VolumeMount{
					{
						Name:      "export-pvc",
						MountPath: "/mnt/filesystem-storage",
					},
				},
				Ports:           []corev1.ContainerPort{{Name: "http", ContainerPort: FileServerPort}},
				SecurityContext: ServerSecurityContext(ServerModeExport, *pvMode),
			},
		}
	}
	return containers
}

// makeVolumeList builds the exporter pod's volume list.
//
// readOnly is not a constant because the two kinds of export PV are not the same thing. A live-volume
// export serves the user's own volume, and mounting it read-only is the guarantee that an export cannot
// alter what it exports. A snapshot export serves a volume that was provisioned for this export alone, and
// there mounting read-only is not a guarantee but an obstacle: a filesystem freshly restored from a
// snapshot may carry a dirty journal, and a driver that has to replay it -- DRBD/replicated among them --
// cannot mount it read-only at all, so the exporter pod never starts. Nothing is lost by mounting it
// read-write, because the exporter only ever reads and the volume is discarded when the export ends.
func makeVolumeList(pvcName string, readOnly bool) []corev1.Volume {
	volumes := []corev1.Volume{
		{
			Name: "export-pvc",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: pvcName,
					ReadOnly:  readOnly,
				},
			},
		},
	}
	return volumes
}

func (r *DataexportReconciler) getExportPVCFromUserPVC(ctx context.Context, userPVCNameSpace, userPVCName, exportPVCName, dataExportName string) (*corev1.PersistentVolumeClaim, *corev1.PersistentVolume, error) {
	// Get user PVC // TODO: check the PV name in Lost state
	userPVC := &corev1.PersistentVolumeClaim{}
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: userPVCNameSpace, Name: userPVCName}, userPVC)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			return nil, nil, fmt.Errorf("user PVC %s/%s: %w: %w", userPVCNameSpace, userPVCName, ErrTargetNotFound, err)
		}
		return nil, nil, err
	}

	pv, err := r.validateUserPVCAndGetPV(ctx, userPVC, dataExportName)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to validate user PVC: %w", err)
	}

	if pv == nil {
		return nil, nil, fmt.Errorf("user PVC %s does not have a valid PersistentVolume", userPVC.GetName())
	}

	// Create export PVC
	exportPVC, err := r.detachPVC(ctx, userPVC, pv, exportPVCName, dataExportName)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to detach user PVC: %w", err)
	}

	return exportPVC, pv, nil
}

// recoverUserPVC restores the PV binding back to the user's PVC after export cleanup.
// pv may be nil when called from clearDataExportProviding (normal deletion flow),
// in which case PV is fetched via userPVC.Spec.VolumeName.
// pv is non-nil when the PV was found by its export metadata (returnTrackedVolumes, removeOrphanResources).
// Only then is a PVC that no longer exists handled: see releaseVolumeOfDeletedPVC.
//
// The PVC and the PV are read past the cache, because what is restored here decides whether the volume is
// deleted.
func (r *DataexportReconciler) recoverUserPVC(ctx context.Context, userPVCNamespace, userPVCName, dataExportName string, pv *corev1.PersistentVolume) error {
	r.userVolumeMu.Lock()
	defer r.userVolumeMu.Unlock()

	logger := log.FromContext(ctx)
	userPVCKey := types.NamespacedName{Namespace: userPVCNamespace, Name: userPVCName}
	logger.Info("Recovering user PVC", "pvc", userPVCKey)
	userPVC := &corev1.PersistentVolumeClaim{}
	err := r.Reader.Get(ctx, userPVCKey, userPVC)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			if pv != nil {
				return r.releaseVolumeOfDeletedPVC(ctx, pv, userPVCKey, dataExportName)
			}
			logger.Info("User PVC not found, nothing to recover", "pvc", userPVCKey)
			return nil // Nothing to recover, PVC does not exist
		}
		return fmt.Errorf("failed to get user PVC %s/%s: %w", userPVCNamespace, userPVCName, err)
	}

	// PV was not passed by caller (normal deletion flow via clearDataExportProviding).
	// Fetch it from userPVC.Spec.VolumeName.
	if pv == nil {
		pvName := userPVC.Spec.VolumeName
		if pvName == "" {
			// An export only ever takes over a bound PVC, so there is no volume to return. The PVC can still
			// carry the annotations written before the export got to the volume.
			logger.Info("User PVC is not bound to a volume, nothing to recover", "pvc", userPVCKey)
			return r.removeUserPVCExportingAnnotationsAndFinalizer(ctx, userPVC)
		}

		pv = &corev1.PersistentVolume{}
		err = r.Reader.Get(ctx, types.NamespacedName{Name: pvName}, pv)
		if kubeerrors.IsNotFound(err) {
			logger.Info("PV of the user PVC no longer exists, nothing to recover", "pv", pvName, "pvc", userPVCKey)
			return r.removeUserPVCExportingAnnotationsAndFinalizer(ctx, userPVC)
		}
		if err != nil {
			return fmt.Errorf("failed to get PV %s for user PVC %s: %w", pvName, userPVC.GetName(), err)
		}
	}

	// Several DataExports may name the same PVC, but only one of them holds its volume. The others never
	// changed the PV, and the annotations and the finalizer on the PVC now belong to the holder, which
	// removes them when it returns the volume. This DataExport therefore has nothing to undo.
	if holder, held := pvHeldByAnotherDataExport(pv, userPVCNamespace, dataExportName); held {
		logger.Info("PV is held by another DataExport, leaving the PV and the user PVC as they are", "pv", pv.Name, "pvc", userPVCKey, "holder", holder)
		return nil
	}

	// Idempotency / already-restored guard. recoverUserPVC is not otherwise re-runnable: a prior
	// successful run strips the export metadata from the PV LAST (restoreOriginalPVState removes the
	// original-reclaimPolicy annotation and the data-exporter label). If the controller crashed after that
	// restore but before persisting the finalizer removal, a re-run would find no original-reclaimPolicy
	// annotation and wrongly flag the healthy, already-restored PV as inconsistent (marking it and
	// stalling cleanup forever). The absence of our export metadata means the PV was already restored
	// (or never exported by us) — there is nothing to recover; just make the user PVC cleanup idempotent.
	if !isPVTrackedByDataExport(pv) {
		logger.Info("PV carries no export marker; user PVC already restored, ensuring cleanup", "pv", pv.Name, "pvc", userPVCKey)
		return r.removeUserPVCExportingAnnotationsAndFinalizer(ctx, userPVC)
	}

	// If the original reclaimPolicy annotation is missing or corrupted, recovery is impossible —
	// we cannot restore PV to its pre-export state without knowing the original policy.
	// Label the PV as inconsistent and stop. The finalizer stays on DataExport,
	// preventing its deletion until admin resolves the issue.
	if _, parseErr := parsePVRecoveryInfo(pv, userPVCNamespace, dataExportName); errors.Is(parseErr, ErrInvalidOriginalReclaimPolicy) {
		if labelErr := r.handleInconsistentPV(ctx, pv); labelErr != nil {
			return fmt.Errorf("failed to label inconsistent PV %s: %w", pv.Name, labelErr)
		}
		return fmt.Errorf("inconsistent PV %s: %w", pv.Name, ErrInvalidOriginalReclaimPolicy)
	}

	if !isOriginalUserPVC(userPVC, pv) {
		logger.Info("The PVC is not the one the volume was taken from, leaving it as it is", "pvc", userPVCKey, "pv", pv.Name)
		return r.releaseVolumeOfDeletedPVC(ctx, pv, userPVCKey, dataExportName)
	}

	// The volume is bound to the PVC first and gets its reclaim policy only after that. Once the export PVC is
	// gone, the PV may be Released, and external-provisioner deletes the volume of a Released PV with the policy
	// Delete without looking for the PVC. Both patches carry the resourceVersion, so a PV that has become
	// Released in between is a conflict.
	if claim := pv.Spec.ClaimRef; !isClaimRefTo(claim, userPVC.Namespace, userPVC.Name) || claim.UID != userPVC.UID {
		updatedPV := pv.DeepCopy()
		updatedPV.Spec.ClaimRef = &corev1.ObjectReference{
			Namespace:       userPVC.Namespace,
			Name:            userPVC.Name,
			UID:             userPVC.UID,
			ResourceVersion: userPVC.ResourceVersion,
		}
		if err := r.Client.Patch(ctx, updatedPV, client.MergeFromWithOptions(pv, client.MergeFromWithOptimisticLock{})); err != nil {
			return fmt.Errorf("recover user PVC: failed to patch user PV: %w", err)
		}
		logger.Info("PV returned to the user PVC", "pv", pv.Name, "pvc", userPVCKey)
		pv = updatedPV
	}
	if pv.Status.Phase != corev1.VolumeBound {
		return fmt.Errorf("PV %s is %q, waiting until Kubernetes binds it to PVC %s", pv.Name, pv.Status.Phase, userPVCKey)
	}

	// The reclaim policy is restored before the finalizer is removed from the PVC. The PVC may already be
	// deleted by its user, and then it disappears together with the finalizer: from that moment the policy
	// decides what happens to the volume.
	updatedPV := pv.DeepCopy()
	needUpdate, err := restorePVReclaimPolicy(updatedPV)
	if err != nil {
		return err
	}
	if needUpdate {
		err = r.Client.Patch(ctx, updatedPV, client.MergeFromWithOptions(pv, client.MergeFromWithOptimisticLock{}))
		if err != nil {
			return fmt.Errorf("recover user PVC: failed to restore the reclaim policy: %w", err)
		}
	}

	// If we reach here, user PVC is in working state. TODO: check if user PVC not in lost state
	err = r.removeUserPVCExportingAnnotationsAndFinalizer(ctx, userPVC)
	if err != nil {
		return err
	}

	logger.Info("User PVC is in working state, ready to be used again", "pvc", userPVCKey)

	// Remove annotations and labels from PV.
	// NOTE: This is intentionally a separate PV patch from ClaimRef rebinding above.
	// We cannot combine them because PV labels must be removed LAST:
	// - If we remove labels in the first patch and finalizer removal fails,
	//   we lose the ability to retry (no labels = no reconcile trigger).
	// - We cannot remove finalizers before rebinding PV because that would
	//   leave userPVC unprotected while PV is still bound to exportPVC.
	if err := r.removeExportMetadata(ctx, pv.Name, userPVCNamespace, dataExportName); err != nil {
		return fmt.Errorf("failed to remove annotations/labels from PV: %w", err)
	}

	logger.Info("Successfully removed annotations and labels from PV", "pv", pv.GetName())
	return nil
}

// removeExportMetadata ends the hold of the DataExport on the PV. The PV is read again on a conflict: the
// controllers of Kubernetes update it as soon as it is bound to another PVC, and it may even be deleted by now.
func (r *DataexportReconciler) removeExportMetadata(ctx context.Context, pvName, namespace, dataExportName string) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		pv := &corev1.PersistentVolume{}
		if err := r.Reader.Get(ctx, types.NamespacedName{Name: pvName}, pv); err != nil {
			return err
		}
		if _, held := pvHeldByAnotherDataExport(pv, namespace, dataExportName); held || !isPVTrackedByDataExport(pv) {
			return nil
		}
		return r.restoreOriginalPVState(ctx, pv)
	})
	return client.IgnoreNotFound(err)
}

// returnTrackedVolumes returns every volume that still carries the metadata of the DataExport. It finds what
// recoverUserPVC cannot reach from the target: the PVC, or the VirtualDisk that names it, no longer exists.
func (r *DataexportReconciler) returnTrackedVolumes(ctx context.Context, namespace, dataExportName string) error {
	pvList := &corev1.PersistentVolumeList{}
	if err := r.Reader.List(ctx, pvList, client.MatchingLabels{dev1alpha1.LabelPVDataExporter: "true"}); err != nil {
		return fmt.Errorf("failed to list PVs of DataExport %s/%s: %w", namespace, dataExportName, err)
	}
	var errs []error
	for i := range pvList.Items {
		pv := &pvList.Items[i]
		userPVCName := pv.Annotations[dev1alpha1.AnnotationUserPVCNameKey]
		if pv.Annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey] != namespace ||
			pv.Annotations[dev1alpha1.AnnotationStorageManagerNameKey] != dataExportName || userPVCName == "" {
			continue
		}
		errs = append(errs, r.recoverUserPVC(ctx, namespace, userPVCName, dataExportName, pv))
	}
	return errors.Join(errs...)
}

// releaseVolumeOfDeletedPVC finishes the export of a PVC that its user has deleted. The PV gets its reclaim
// policy back, and with Delete the volume is deleted, as it would have been without the export. That cannot be
// undone, so it requires proof that the volume belonged to a PVC that no longer exists: the UID recorded when
// the volume was taken over. Without the proof the PV keeps Retain, and an administrator decides.
//
// The caller has checked past the cache that the PVC does not exist or is not the original one.
func (r *DataexportReconciler) releaseVolumeOfDeletedPVC(ctx context.Context, pv *corev1.PersistentVolume, userPVC types.NamespacedName, dataExportName string) error {
	logger := log.FromContext(ctx).WithValues("pv", pv.Name, "pvc", userPVC)

	if pv.DeletionTimestamp != nil {
		logger.Info("PV of the deleted PVC is being deleted, leaving it as it is")
		return nil
	}
	info, err := parsePVRecoveryInfo(pv, userPVC.Namespace, dataExportName)
	if err != nil {
		logger.Error(err, "PV of the deleted PVC has inconsistent state, keeping its reclaim policy")
		return r.handleInconsistentPV(ctx, pv)
	}

	updatedPV := pv.DeepCopy()
	if info.OriginalReclaimPolicy != pv.Spec.PersistentVolumeReclaimPolicy {
		uid := types.UID(pv.Annotations[dev1alpha1.AnnotationUserPVCUIDKey])
		claim := pv.Spec.ClaimRef
		returned := isClaimRefTo(claim, userPVC.Namespace, userPVC.Name) && claim.UID == uid
		exported := isClaimRefTo(claim, r.Config.ControllerNamespace, ExportPVCNameForHash(info.TargetKindShort, info.HashSuffix))
		if uid == "" || (!returned && !exported) {
			logger.Info("Cannot prove that the volume belonged to the deleted PVC, keeping the PV with its data",
				"reclaimPolicy", pv.Spec.PersistentVolumeReclaimPolicy, "originalReclaimPolicy", info.OriginalReclaimPolicy)
			return nil
		}
		updatedPV.Spec.ClaimRef = &corev1.ObjectReference{Namespace: userPVC.Namespace, Name: userPVC.Name, UID: uid}
		updatedPV.Spec.PersistentVolumeReclaimPolicy = info.OriginalReclaimPolicy
	}
	removePVExportMetadata(updatedPV)

	logger.Info("The user PVC was deleted during the export, returning the PV to its original state",
		"reclaimPolicy", updatedPV.Spec.PersistentVolumeReclaimPolicy)
	err = r.Client.Patch(ctx, updatedPV, client.MergeFromWithOptions(pv, client.MergeFromWithOptimisticLock{}))
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("failed to release PV %s of the deleted PVC %s: %w", pv.Name, userPVC, err)
	}
	return nil
}

func isClaimRefTo(ref *corev1.ObjectReference, namespace, name string) bool {
	return ref != nil && ref.Namespace == namespace && ref.Name == name
}

// isOriginalUserPVC reports whether the PVC is the one the exported PV was taken from, and not a later one of
// the same name. An export started by an older version has no recorded UID; there the claimRef tells. While it
// still points to the export PVC, the PVC must have been bound to this volume: anyone can name the volume in a
// new PVC, but Kubernetes sets the annotation only after binding, and it could not bind a PVC to a volume held
// by the export.
//
// The UID counts only while an export holds the PV: an older version does not remove it when it returns the volume,
// and the volume may belong to another PVC by now.
func isOriginalUserPVC(pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume) bool {
	if uid := pv.Annotations[dev1alpha1.AnnotationUserPVCUIDKey]; uid != "" && isPVTrackedByDataExport(pv) {
		return string(pvc.UID) == uid
	}
	if ref := pv.Spec.ClaimRef; isClaimRefTo(ref, pvc.Namespace, pvc.Name) && ref.UID != "" {
		return pvc.UID == ref.UID
	}
	return pvc.Spec.VolumeName == pv.Name && pvc.Annotations[annBindCompleted] == "yes"
}

func (r *DataexportReconciler) getExportPVCFromUserVirtualDisk(ctx context.Context, dataExport *dev1alpha1.DataExport, generatedNames Names) (*corev1.PersistentVolumeClaim, *corev1.PersistentVolume, string, error) {
	userNamespace := dataExport.Namespace
	userVirtualDiskName := dataExport.Spec.TargetRef.Name

	logger := log.FromContext(ctx).WithValues("virtualDisk", types.NamespacedName{Namespace: userNamespace, Name: userVirtualDiskName})
	logger.Info("Processing user VirtualDisk export for DataExport resource")

	userPVCName, err := r.prepareVirtualDiskForExportAndGetPVCName(ctx, userNamespace, userVirtualDiskName)
	if err != nil {
		return nil, nil, "", fmt.Errorf("failed to prepare user VirtualDisk %s/%s for export: %w", userNamespace, userVirtualDiskName, err)
	}

	if err := r.waitVirtualDiskReadyForExport(ctx, userNamespace, userVirtualDiskName); err != nil {
		return nil, nil, "", fmt.Errorf("failed to check if VirtualDisk %s/%s is ready for export: %w", userNamespace, userVirtualDiskName, err)
	}

	logger.Info("User VirtualDisk is ready, using its PVC for export", "pvc", userPVCName)

	exportPVC, pv, err := r.getExportPVCFromUserPVC(ctx, userNamespace, userPVCName, generatedNames.ExportPVCName, dataExport.Name)
	return exportPVC, pv, userPVCName, err
}

func (r *DataexportReconciler) prepareVirtualDiskForExportAndGetPVCName(ctx context.Context, namespace, virtualDiskName string) (string, error) {
	log.FromContext(ctx).Info("Preparing user VirtualDisk for export", "virtualDisk", types.NamespacedName{Namespace: namespace, Name: virtualDiskName})

	// Fetch the VirtualDisk resource
	virtualDisk := &virtv1alpha2.VirtualDisk{}
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: virtualDiskName}, virtualDisk)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			return "", fmt.Errorf("VirtualDisk %s/%s: %w: %w", namespace, virtualDiskName, ErrTargetNotFound, err)
		}
		return "", fmt.Errorf("failed to get VirtualDisk %s/%s: %w", namespace, virtualDiskName, err)
	}

	// Check if the VirtualDisk has a valid PersistentVolumeClaim in status
	pvcName := virtualDisk.Status.Target.PersistentVolumeClaim
	if pvcName == "" {
		return "", newVirtualDiskNotReadyError(virtualDisk)
	}

	// Fetch the PVC to ensure it exists and is in a valid state
	pvc := &corev1.PersistentVolumeClaim{}
	err = r.Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: pvcName}, pvc)
	if err != nil {
		return "", fmt.Errorf("failed to get PVC %s/%s for user VirtualDisk %s/%s: %w", namespace, pvcName, namespace, virtualDiskName, err)
	}

	// Ensure the PVC carries the data-export-request annotation under EVERY spelling of the contract
	// (current + legacy, see dataExportRequestAnnotationKeys) in a SINGLE Update: ensureAnnotationsOnPVC
	// only mutates the object it is handed and persists it, so calling it once per key would mean one
	// Update per key and an extra write-conflict window on this hot path.
	requestAnnotations := make(map[string]string, len(dataExportRequestAnnotationKeys))
	for _, key := range dataExportRequestAnnotationKeys {
		requestAnnotations[key] = "true"
	}

	err = r.ensureAnnotationsOnPVC(ctx, pvc, requestAnnotations)
	if err != nil {
		return "", fmt.Errorf("failed to ensure DataExportRequest annotations %v on PVC %s/%s: %w", dataExportRequestAnnotationKeys, namespace, pvcName, err)
	}

	return pvcName, nil
}

func (r *DataexportReconciler) recoverUserVirtualDisk(ctx context.Context, dataExport *dev1alpha1.DataExport) error {
	userNamespace := dataExport.Namespace
	userVirtualDiskName := dataExport.Spec.TargetRef.Name
	logger := log.FromContext(ctx).WithValues("virtualDisk", types.NamespacedName{Namespace: userNamespace, Name: userVirtualDiskName})
	logger.Info("Recovering VirtualDisk for DataExport resource")
	userVirtualDisk := &virtv1alpha2.VirtualDisk{}
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: userNamespace, Name: userVirtualDiskName}, userVirtualDisk)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			logger.Info("User VirtualDisk not found, nothing to recover")
			return nil // Nothing to recover, VirtualDisk does not exist
		}
		return fmt.Errorf("failed to get user VirtualDisk %s/%s: %w", userNamespace, userVirtualDiskName, err)
	}

	userPVCName := userVirtualDisk.Status.Target.PersistentVolumeClaim

	// The data-export-request annotations are stripped by recoverUserPVC below (via
	// removeUserPVCExportingAnnotationsAndFinalizer) — no separate removal is needed here.
	return r.recoverUserPVC(ctx, userNamespace, userPVCName, dataExport.Name, nil)
}

func (r *DataexportReconciler) ensureAnnotationsOnPVC(ctx context.Context, pvc *corev1.PersistentVolumeClaim, annotationsToAdd map[string]string) error {
	if pvc == nil {
		return fmt.Errorf("PVC is nil, cannot ensure annotations")
	}

	if pvc.Annotations == nil {
		pvc.Annotations = make(map[string]string)
	}

	needUpdate := false

	for key, value := range annotationsToAdd {
		if pvc.Annotations[key] != value {
			pvc.Annotations[key] = value
			needUpdate = true
		}
	}

	if needUpdate {
		err := r.Client.Update(ctx, pvc)
		if err != nil {
			return fmt.Errorf("failed to update PVC %s/%s with annotation %+v: %w", pvc.Namespace, pvc.Name, annotationsToAdd, err)
		}
	}

	return nil
}

// validateDataExportSpec performs cheap, permanent-until-spec-change validation. With the GroupKind
// targetRef there is no kind allowlist: classifyTargetRef rejects structurally invalid / forbidden
// targets (e.g. a bare VolumeSnapshotContent), and only the live-VirtualDisk path needs a CRD presence
// pre-check (the snapshot path is generic and surfaces missing targets through Ready conditions).
// validateDataExportSpec performs cheap, permanent-until-spec-change validation. It returns an
// ErrTerminal-wrapped error for genuine spec/target problems (mapped to phase=Failed by the caller) and a
// plain (retryable) error for transient API failures — notably a failure to probe the VirtualDisk CRD,
// which must NOT be collapsed into "CRD does not exist" and fail a healthy export.
func (r *DataexportReconciler) validateDataExportSpec(ctx context.Context, dataExport *dev1alpha1.DataExport) error {
	cat, _, err := classifyTargetRef(dataExport.Spec.TargetRef.Group, dataExport.Spec.TargetRef.Kind)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrTerminal, err)
	}

	if cat == categoryLiveVirtualDisk {
		exists, err := r.isVirtualDiskCRDExists(ctx)
		if err != nil {
			// Transient API error probing the CRD — retryable, not a validation failure.
			return err
		}
		if !exists {
			return fmt.Errorf("%w: CRD %s does not exist in the cluster", ErrTerminal, virtv1alpha2.VirtualDiskKind)
		}
	}

	return nil
}

// isVirtualDiskCRDExists reports whether the VirtualDisk CRD is registered. A NotFound means it is
// genuinely absent (false, nil); any other error is transient and is propagated so the caller can retry
// instead of mistaking an API hiccup for an absent CRD.
func (r *DataexportReconciler) isVirtualDiskCRDExists(ctx context.Context) (bool, error) {
	crd := &apiextensionsv1.CustomResourceDefinition{}
	err := r.Reader.Get(ctx, types.NamespacedName{Name: dev1alpha1.VirtualDiskCRDName}, crd)
	if err != nil {
		if kubeerrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("checking for VirtualDisk CRD existence: %w", err)
	}
	return true, nil
}

// validatePVNotOwnedByAnotherDataExport checks if the PV is already being used
// by a different DataExport. This prevents conflicts when multiple DataExports
// attempt to export the same PVC simultaneously. Returns an error if the PV
// has storage manager annotations pointing to a different DataExport.
func validatePVNotOwnedByAnotherDataExport(pv *corev1.PersistentVolume, expectedNamespace, expectedName string) error {
	annotations := pv.Annotations

	if len(annotations) == 0 {
		return nil
	}

	currentName, hasName := annotations[dev1alpha1.AnnotationStorageManagerNameKey]
	currentNamespace, hasNS := annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey]

	if !hasNS && !hasName {
		return nil
	}

	if !hasNS || !hasName {
		return fmt.Errorf("PV %s has inconsistent storage manager annotations: %w", pv.Name, ErrPVConflict)
	}

	if currentName != expectedName || currentNamespace != expectedNamespace {
		return fmt.Errorf("PV %s is already owned by DataExport %s/%s: %w", pv.Name, currentNamespace, currentName, ErrPVConflict)
	}

	return nil
}

// pvHeldByAnotherDataExport reports whether the PV is taken over by a DataExport other than the given one,
// together with the DataExport its annotations name. When those do not name the given DataExport in full,
// the hash of the holder's namespace and name decides: with one of the annotations lost or damaged, the
// holder must still get its volume back, and no other export may touch it.
func pvHeldByAnotherDataExport(pv *corev1.PersistentVolume, namespace, name string) (types.NamespacedName, bool) {
	holder := types.NamespacedName{
		Namespace: pv.Annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey],
		Name:      pv.Annotations[dev1alpha1.AnnotationStorageManagerNameKey],
	}
	hash := pv.Annotations[dev1alpha1.AnnotationPVHashSuffixKey]
	if holder.Namespace == namespace && holder.Name == name {
		// A hash of someone else is damaged itself, unless the PV is bound to the export PVC named after it.
		return holder, hash != "" && hash != NewNames("", "", namespace, name).HashSuffix &&
			pv.Spec.ClaimRef != nil && strings.HasSuffix(pv.Spec.ClaimRef.Name, "-"+hash)
	}
	if hash != "" {
		return holder, hash != NewNames("", "", namespace, name).HashSuffix
	}
	return holder, (holder.Name != "" && holder.Name != name) || (holder.Namespace != "" && holder.Namespace != namespace)
}

// isPVTrackedByDataExport reports whether any DataExport has taken the PV over and not returned it yet. The
// label and the annotations are written and removed by the same patch; looking at all of them keeps a PV that
// lost only some recoverable.
func isPVTrackedByDataExport(pv *corev1.PersistentVolume) bool {
	return pv.Labels[dev1alpha1.LabelPVDataExporter] == "true" ||
		pv.Annotations[dev1alpha1.AnnotationStorageManagerNameKey] != "" ||
		pv.Annotations[dev1alpha1.AnnotationPVHashSuffixKey] != ""
}

// yieldPVHeldByAnotherDataExport stops a DataExport that created its export PVC but lost the PV to another
// DataExport of the same volume. Taking the PV anyway would cut off the holder and record its temporary
// Retain as the original reclaim policy. The export PVC is deleted so that the next attempt starts over and
// checks again that the user PVC is free; by then the holder may have returned the volume to its user.
func (r *DataexportReconciler) yieldPVHeldByAnotherDataExport(ctx context.Context, pv *corev1.PersistentVolume, exportPVC *corev1.PersistentVolumeClaim, dataExport *dev1alpha1.DataExport) error {
	holder, held := pvHeldByAnotherDataExport(pv, dataExport.Namespace, dataExport.Name)
	if !held {
		return nil
	}
	if err := r.Client.Delete(ctx, exportPVC); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("failed to delete export PVC %s of a PV held by DataExport %s: %w", exportPVC.Name, holder, err)
	}
	return fmt.Errorf("PV %s is already owned by DataExport %s: %w", pv.Name, holder, ErrPVConflict)
}

// removePVExportMetadata removes storage manager annotations and labels from PV.
// Returns true if any metadata was removed
func removePVExportMetadata(updatePV *corev1.PersistentVolume) bool {
	changed := false
	keysToRemove := []string{
		dev1alpha1.AnnotationUserPVCNamespaceKey,
		dev1alpha1.AnnotationUserPVCNameKey,
		dev1alpha1.AnnotationUserPVCUIDKey,
		dev1alpha1.AnnotationStorageManagerNamespaceKey,
		dev1alpha1.AnnotationStorageManagerNameKey,
		dev1alpha1.AnnotationPVTargetKindShortKey,
		dev1alpha1.AnnotationPVHashSuffixKey,
		dev1alpha1.AnnotationOriginalReclaimPolicyKey,
	}

	// Remove annotations
	for _, key := range keysToRemove {
		if _, exists := updatePV.Annotations[key]; exists {
			delete(updatePV.Annotations, key)
			changed = true
		}
	}

	// Remove labels
	if _, exists := updatePV.Labels[dev1alpha1.LabelPVDataExporter]; exists {
		delete(updatePV.Labels, dev1alpha1.LabelPVDataExporter)
		changed = true
	}

	return changed
}

// removeOrphanPublicResources deletes the Service and the Ingress left behind by a DataExport that no longer
// exists. The kind of its target is unknown by now, so every kind is checked.
func (r *DataexportReconciler) removeOrphanPublicResources(ctx context.Context, dataExportNamespace, dataExportName string) error {
	// Every deleted DataExport comes here, and almost none leaves anything: the cache answers that for free.
	readers := []client.Reader{r.Client, r.Reader}
	var errs []error
	for _, targetKindShort := range []string{dev1alpha1.KindPVCShort, dev1alpha1.KindVirtualDiskShort, dev1alpha1.KindSnapshotShort} {
		names := NewNamesFromShort(targetKindShort, "", dataExportNamespace, dataExportName)
		errs = append(errs, r.removePublicResources(ctx, readers, dataExportNamespace, dataExportName, names))
	}
	return errors.Join(errs...)
}

// removePublicResources deletes the Service and the Ingress of a DataExport. Those of a DataImport of the same
// name are kept.
func (r *DataexportReconciler) removePublicResources(ctx context.Context, readers []client.Reader, dataExportNamespace, dataExportName string, names Names) error {
	_, err := DeletePublicResources(ctx, r.Client, readers, SharedPublicResources{
		Service: types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: names.HeadlessServiceName},
		Ingress: types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: names.IngressResourceName},
		App:     dev1alpha1.LabelDataExportValue,
		OtherPublished: func(ctx context.Context) (bool, error) {
			dataImport, err := r.dataImportSharingNames(ctx, dataExportNamespace, dataExportName, names)
			return dataImport != nil && dataImport.Spec.Publish, err
		},
	})
	return err
}

// dataImportSharingNames returns the DataImport that has the same generated names, or nil.
func (r *DataexportReconciler) dataImportSharingNames(ctx context.Context, namespace, name string, names Names) (*dev1alpha1.DataImport, error) {
	if LegacyImportNames(namespace, name).DeployName != names.DeployName {
		return nil, nil
	}
	return LegacyDataImport(ctx, r.Reader, types.NamespacedName{Namespace: namespace, Name: name})
}

// removeOrphanResources handles cleanup when a DataExport is deleted while the controller
// was down. It finds orphaned PVs by label, reads recovery info from annotations, then:
// 1) Deletes orphaned deployment
// 2) Deletes orphaned exportPVC
// 3) Recovers userPVC (restores PV binding and original reclaimPolicy)
// This is triggered by the PV watch when DataExport is not found during reconciliation.
func (r *DataexportReconciler) removeOrphanResources(ctx context.Context, dataExportNamespace, dataExportName string) error {
	logger := log.FromContext(ctx)
	logger.Info("Starting cleanup of orphaned resources for deleted DataExport")

	// List PVs with data-exporter label. The cache now contains all PVs (no label filter),
	// so we must use MatchingLabels to filter only PVs managed by DataExport.
	pvList := &corev1.PersistentVolumeList{}
	if err := r.Reader.List(ctx, pvList, client.MatchingLabels{dev1alpha1.LabelPVDataExporter: "true"}); err != nil {
		return fmt.Errorf("failed to list PVs for orphan cleanup: %w", err)
	}

	for i := range pvList.Items {
		pv := &pvList.Items[i]

		// skip, its not orphaned PV
		if pv.Annotations[dev1alpha1.AnnotationStorageManagerNameKey] != dataExportName ||
			pv.Annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey] != dataExportNamespace {
			continue
		}

		logger.Info("Found orphaned PV for deleted DataExport", "pv", pv.Name)

		// Validate and extract recovery info from PV annotations.
		// If annotations are corrupted, label the PV as inconsistent and stop reconcile
		// instead of attempting cleanup with wrong values.
		pvInfo, err := parsePVRecoveryInfo(pv, dataExportNamespace, dataExportName)
		if err != nil {
			logger.Error(err, "PV has inconsistent state", "pv", pv.Name)
			if labelErr := r.handleInconsistentPV(ctx, pv); labelErr != nil {
				return fmt.Errorf("failed to label inconsistent PV %s: %w", pv.Name, labelErr)
			}
			return nil // Stop reconcile without error
		}

		// 1) Delete orphaned deployment
		if err := r.deleteOrphanedDeployment(ctx, pvInfo.TargetKindShort, pvInfo.HashSuffix); err != nil {
			return fmt.Errorf("failed to delete orphaned deployment: %w", err)
		}

		// 2) Delete orphaned exportPVC
		if err := r.deleteOrphanedExportPVCs(ctx, pvInfo.TargetKindShort, pvInfo.HashSuffix); err != nil {
			return fmt.Errorf("failed to delete orphaned export PVCs: %w", err)
		}

		// 3) Recover userPVC
		if err := r.recoverOrphanedUserPVC(ctx, pv, pvInfo.UserPVCNamespace, pvInfo.UserPVCName, dataExportName); err != nil {
			return fmt.Errorf("failed to recover user PVC: %w", err)
		}
	}

	logger.Info("Cleanup of orphaned resources complete")
	return nil
}

// recoverOrphanedUserPVC recovers the user PVC after orphan cleanup.
// For snapshot-based exports (VolumeSnapshot, VirtualDiskSnapshot), userPVCNamespace and
// userPVCName are empty because no user PVC was detached — we only need to clean PV annotations.
// For PVC/VirtualDisk exports, we restore the PV binding to the original user PVC.
func (r *DataexportReconciler) recoverOrphanedUserPVC(ctx context.Context, pv *corev1.PersistentVolume, userPVCNamespace, userPVCName, dataExportName string) error {
	// For snapshot-based exports, no user PVC was detached, so we only clean up PV annotations
	// Keyed on the name alone. The namespace annotation is written for every export, snapshot ones
	// included, so requiring both to be empty made this branch unreachable -- a snapshot orphan would have
	// fallen through to the live-volume path and gone looking for a PVC with an empty name. It could not
	// be observed until now only because a snapshot export's PV carried no tracking label at all, so
	// orphan discovery never reached it.
	if userPVCName == "" {
		log.FromContext(ctx).Info("No user PVC to recover (snapshot-based export), cleaning up PV annotations only", "pv", pv.Name)

		if err := r.restoreOriginalPVState(ctx, pv); err != nil {
			return fmt.Errorf("failed to remove storage manager annotations and labels from PV %s: %w", pv.Name, err)
		}

		return nil
	}

	if err := r.recoverUserPVC(ctx, userPVCNamespace, userPVCName, dataExportName, pv); err != nil {
		return fmt.Errorf("failed to recover user PVC %s/%s: %w", userPVCNamespace, userPVCName, err)
	}

	return nil
}

// deleteOrphanedDeployment deletes the data-exporter deployment that was created
// for the now-deleted DataExport. Uses targetRef and hashSuffix from PV annotations
// to reconstruct the deployment name.
func (r *DataexportReconciler) deleteOrphanedDeployment(ctx context.Context, targetKindShort, hashSuffix string) error {
	deployName := DeployNameForHash(targetKindShort, hashSuffix)
	deploy := &appsv1.Deployment{}
	if err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: deployName}, deploy); err != nil {
		if kubeerrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("failed to get deployment: %w", err)
	}

	switch deploy.Labels[dev1alpha1.LabelApplicationKey] {
	case dev1alpha1.LabelDataExportValue:
	case dev1alpha1.LabelDataImportValue:
		// It belongs to a DataImport of the same name and must not keep the volume from its user.
		return nil
	default:
		return fmt.Errorf("deployment %s/%s is not managed by data-exporter: missing or invalid app label", r.Config.ControllerNamespace, deployName)
	}

	if _, err := DeleteDeployment(ctx, r.Client, r.Reader, r.Config.ControllerNamespace, deployName, dev1alpha1.LabelDataExportValue); err != nil {
		return fmt.Errorf("failed to delete orphaned deployment %s/%s: %w", r.Config.ControllerNamespace, deployName, err)
	}

	return nil
}

// deleteOrphanedExportPVCs deletes the temporary export PVC that was created
// for the now-deleted DataExport. Uses targetRef and hashSuffix from PV annotations
// to reconstruct the PVC name.
func (r *DataexportReconciler) deleteOrphanedExportPVCs(ctx context.Context, targetKindShort, hashSuffix string) error {
	exportPVCName := ExportPVCNameForHash(targetKindShort, hashSuffix)
	exportPVC := &corev1.PersistentVolumeClaim{}

	if err := r.Client.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: exportPVCName}, exportPVC); err != nil {
		if kubeerrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("failed to get export PVC %s/%s: %w", r.Config.ControllerNamespace, exportPVCName, err)
	}

	label, exists := exportPVC.Labels[dev1alpha1.LabelApplicationKey]
	if !exists || label != dev1alpha1.LabelDataExportValue {
		return fmt.Errorf("export PVC %s/%s is not managed by data-exporter: missing or invalid app label", r.Config.ControllerNamespace, exportPVCName)
	}

	if err := r.Client.Delete(ctx, exportPVC); err != nil {
		if kubeerrors.IsNotFound(err) {
			return nil
		}

		return fmt.Errorf("failed to delete orphaned exportPVC %s/%s: %w", r.Config.ControllerNamespace, exportPVCName, err)
	}

	return nil
}
