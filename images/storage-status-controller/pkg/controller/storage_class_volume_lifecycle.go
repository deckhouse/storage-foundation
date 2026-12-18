/*
Copyright 2026 Flant JSC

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

package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	resourcev1 "k8s.io/apimachinery/pkg/api/resource" // cspell:ignore resourcev
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/conditions"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/reconcileutil"
)

const (
	storageClassVolumeLifecycleControllerName = "storage-class-volume-lifecycle"

	volumeLifecycleObjectPrefix = "scl-"
)

// StorageClassVolumeLifecycleReconciler periodically checks that a StorageClass can actually
// provision AND reclaim a volume, by creating a real PVC and a consumer pod,
// then deleting both and confirming the storage system released the backing
// PersistentVolume. Results land on the existing StorageClassAvailability
// object's CreateVolumeAvailableCondition/DeleteVolumeAvailableCondition,
// alongside the per-node aggregate the other SCA reconciler already
// maintains.
//
// Ported from upmeter's VolumeLifecycle checker, with two deliberate
// simplifications its DaemonSet-agent model needed and this controller's
// single-replica-Deployment model doesn't:
//
//   - No ClusterLock/Lease: only one controller instance runs this, so there's
//     no "which agent gets to provision" question to answer.
//   - No separate "wait for claim Bound" / "wait for pod Running" phases, and
//     so no explicit WaitForFirstConsumer-vs-Immediate branching: the PVC and
//     the (unscheduled, no nodeName) pod are created together, exactly the way
//     StorageClassNodeAvailability already does it, and Kubernetes' own
//     WaitForFirstConsumer semantics bind the claim as a side effect of the pod
//     being scheduled. The only thing this reconciler watches for is whether
//     the pod reaches Succeeded within maxProbeDuration -- covering a stuck
//     WFC bind and a stuck attach/mount the same way.
//
// Unlike StorageClassNodeAvailability, the PVC and pod are deleted at the end
// of every cycle rather than reused -- the point of this check is proving
// deprovisioning works, not just that an already-bound volume is still usable.
// The claimed volume's name is remembered on the object itself
// (LastProvisionedVolumeName) until the next cycle confirms it is gone, so a
// controller restart between the two doesn't lose track of a volume that may
// never have been reclaimed -- upmeter's equivalent bookkeeping lives only in
// process memory.
type StorageClassVolumeLifecycleReconciler interface {
	reconcile.Reconciler
	HandleStorageClassWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
}

type storageClassVolumeLifecycleReconciler struct {
	probeNamespace string
	client         client.Client
	// apiReader reads straight from the API server. Every decision that ends
	// in deleting a probe object, recording a volume or starting a new cycle
	// is taken on what it reads: an informer cache that lags behind -- a
	// claim not seen yet, or still seen as unbound -- could otherwise forget a
	// volume or delete a claim in a state that was never recorded.
	apiReader        client.Reader
	log              logr.Logger
	probeInterval    time.Duration
	maxProbeDuration time.Duration
	probeImage       string
}

func NewStorageClassVolumeLifecycleReconciler(
	c client.Client,
	apiReader client.Reader,
	log logr.Logger,
	probeInterval, maxProbeDuration time.Duration,
	probeImage, probeNamespace string,
) StorageClassVolumeLifecycleReconciler {
	return &storageClassVolumeLifecycleReconciler{
		client:           c,
		apiReader:        apiReader,
		log:              log,
		probeInterval:    probeInterval,
		maxProbeDuration: maxProbeDuration,
		probeImage:       probeImage,
		probeNamespace:   probeNamespace,
	}
}

// AddStorageClassVolumeLifecycleReconcilerToManager registers the controller.
// It provisions and removes a real volume every cycle, so it is registered
// only through AddActiveProbesToManager, when the active checks are enabled;
// otherwise it is not registered and watches nothing at all.
func AddStorageClassVolumeLifecycleReconcilerToManager(
	mgr manager.Manager,
	probeInterval, maxProbeDuration time.Duration,
	probeImage, probeNamespace string,
) error {
	log := mgr.GetLogger().WithValues("controller", storageClassVolumeLifecycleControllerName)
	reconciler := NewStorageClassVolumeLifecycleReconciler(
		mgr.GetClient(), mgr.GetAPIReader(), log, probeInterval, maxProbeDuration, probeImage, probeNamespace,
	).(*storageClassVolumeLifecycleReconciler)

	return builder.
		ControllerManagedBy(mgr).
		Named(storageClassVolumeLifecycleControllerName).
		For(&v1alpha1.StorageClassAvailability{}).
		// The probe pod carries a plain (non-controller) owner reference, so
		// the watch has to match every owner, not only a controller one.
		Owns(&corev1.Pod{}, builder.MatchEveryOwner).
		WatchesMetadata(
			&storagev1.StorageClass{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleStorageClassWatch)).
		Complete(reconciler)
}

// HandleStorageClassWatch enqueues a reconcile for the StorageClassAvailability
// of the same name as the StorageClass. It doesn't create that object -- the
// other StorageClassAvailability reconciler already does, for every
// StorageClass -- this one only needs a name to react to.
func (r *storageClassVolumeLifecycleReconciler) HandleStorageClassWatch(_ context.Context, object client.Object) (result []reconcile.Request) {
	log := r.log.V(1).WithValues("watch", "StorageClass")

	obj, ok := convertAndCheckObject[*metav1.PartialObjectMetadata](object, "StorageClass", log)
	if !ok {
		return nil
	}
	if obj.Name == "" {
		return nil
	}

	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: obj.Name}}}
}

// Reconcile implements reconcile.Reconciler. A status write conflict (the
// agent and the controller update the same objects) is a quiet retry, not an
// error.
func (r *storageClassVolumeLifecycleReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	result, err := r.reconcileObject(ctx, req)
	return reconcileutil.QuietConflict(r.log, result, err)
}

func (r *storageClassVolumeLifecycleReconciler) reconcileObject(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("requestName", req.Name)

	var sca v1alpha1.StorageClassAvailability
	if err := r.client.Get(ctx, req.NamespacedName, &sca); err != nil {
		if k8errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, err
	}

	var storageClass storagev1.StorageClass
	if err := r.client.Get(ctx, types.NamespacedName{Name: sca.Spec.StorageClassName}, &storageClass); err != nil {
		if k8errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, err
	}

	if isProbeSkipped(&storageClass) {
		return reconcile.Result{}, nil
	}

	probeInterval := durationLabelOrDefault(storageClass, v1alpha1.ProbeIntervalLabel, r.probeInterval, log)
	maxProbeDuration := durationLabelOrDefault(storageClass, v1alpha1.MaxProbeDurationLabel, r.maxProbeDuration, log)

	now := time.Now()
	statusChanged := false

	// An existing probe pod is handled first. Once a cycle has started,
	// LastProbeTime is already recent, and the due-check below only decides
	// whether to START a new cycle -- it must not stand between an in-flight
	// pod and the code that checks its phase. The pod is also the marker of a
	// cycle that is not cleaned up yet: it is deleted last, after the outcome
	// is persisted and the claim is deleted, so as long as it exists, the next
	// Reconcile comes back here to finish the job. While it exists -- for
	// however long a finalizer keeps it -- no new cycle starts, but the volume
	// of the finished cycle is still checked below.
	cycleObjectsRemain := false
	pod, err := r.getLifecyclePod(ctx, storageClass.Name)
	if err != nil {
		return reconcile.Result{}, err
	}
	if pod != nil {
		cycleObjectsRemain = true
		if ownedByStorageClassAvailability(pod, &sca) {
			finished, err := r.finishLifecyclePod(ctx, &sca, pod, storageClass, maxProbeDuration, now, log)
			if err != nil {
				return reconcile.Result{}, err
			}
			if !finished {
				return reconcile.Result{RequeueAfter: probePodPollInterval}, nil
			}
		} else {
			// Not ours: never read its outcome and never delete it. A pod of
			// a previous StorageClassAvailability of the same name is
			// garbage-collected with its owner; until then, no new cycle.
			foreign := &foreignProbeObjectError{kind: "pod", namespace: pod.Namespace, name: pod.Name, why: "is not owned by this StorageClassAvailability"}
			statusChanged = conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
				Type: v1alpha1.CreateVolumeAvailableCondition, Status: metav1.ConditionUnknown,
				Reason: v1alpha1.UnreachableReason, Message: foreign.Error(),
			}) || statusChanged
		}
	}

	// A volume from a previous cycle that hasn't been confirmed reclaimed yet
	// blocks a new cycle from starting: provisioning another one while the
	// storage system may already be leaking them would only make the leak
	// worse, and would leave two volumes to explain instead of one.
	if !cycleObjectsRemain {
		changed, err := r.settleLeftoverClaim(ctx, &sca, storageClass.Name)
		if err != nil {
			return reconcile.Result{}, err
		}
		statusChanged = changed || statusChanged
	}
	if sca.Status.LastProvisionedVolumeName != "" {
		pv, err := r.getPersistentVolume(ctx, sca.Status.LastProvisionedVolumeName)
		switch {
		case err != nil:
			return reconcile.Result{}, err
		case pv == nil:
			sca.Status.LastProvisionedVolumeName = ""
			statusChanged = true
			conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
				Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionTrue,
				Reason: v1alpha1.ReadyReason, Message: "the volume of the previous cycle was reclaimed",
			})
			// Fall through: a new cycle may now be free to start, and any
			// status change from it is persisted together with this one.
		case pv.Spec.PersistentVolumeReclaimPolicy == corev1.PersistentVolumeReclaimRetain:
			// The volume keeps reclaimPolicy Retain -- the StorageClass was
			// switched to Retain while the cycle was provisioning, or the PV
			// was changed by hand. It is never reclaimed automatically, which
			// is not a failure of the storage system, but it was created by
			// the probe and has to be removed by hand; no new cycle until then.
			if conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
				Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionUnknown,
				Reason:  v1alpha1.UnreachableReason,
				Message: fmt.Sprintf("PersistentVolume %q of the previous cycle has reclaimPolicy Retain and is not reclaimed automatically: delete it by hand to let the check continue", pv.Name),
			}) {
				statusChanged = true
			}
			requeueAfter := probeInterval
			if cycleObjectsRemain {
				requeueAfter = probePodPollInterval
			}
			return reconcile.Result{RequeueAfter: requeueAfter}, r.persistIfChanged(ctx, &sca, statusChanged)
		default:
			// The PV outlives the deleted claim for a few seconds while the
			// provisioner deletes the backing volume; reporting that as a
			// failure would raise a false alarm every cycle. Wait until the
			// reclaim grace period is over before calling it a leak.
			if deadline := reclaimDeadline(&sca, pv, maxProbeDuration); now.Before(deadline) {
				// An already-reported result (True from earlier cycles, or
				// False from a real leak) is left alone so the condition does
				// not flap; only an unset condition gets a Pending marker.
				// A leftover Unreachable marker (the Retain text from before the
				// StorageClass was changed to Delete) is rewritten too.
				current := conditions.Get(&sca.Status, v1alpha1.DeleteVolumeAvailableCondition)
				if current == nil || current.Reason == v1alpha1.UnreachableReason {
					if conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
						Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionUnknown,
						Reason:  v1alpha1.PendingReason,
						Message: fmt.Sprintf("waiting for the volume %q of the previous cycle to be reclaimed", pv.Name),
					}) {
						statusChanged = true
					}
				}
				requeueAfter := min(probePodPollInterval, max(deadline.Sub(now), time.Second))
				return reconcile.Result{RequeueAfter: requeueAfter}, r.persistIfChanged(ctx, &sca, statusChanged)
			}

			message := fmt.Sprintf(
				"PersistentVolume %q (phase %s) outlived the claim it was provisioned for, the volume was not reclaimed",
				pv.Name, pv.Status.Phase)
			if conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
				Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionFalse,
				Reason: v1alpha1.FailureReason, Message: message,
			}) {
				statusChanged = true
			}
			requeueAfter := probeInterval
			if cycleObjectsRemain {
				requeueAfter = probePodPollInterval
			}
			return reconcile.Result{RequeueAfter: requeueAfter}, r.persistIfChanged(ctx, &sca, statusChanged)
		}
	}

	if cycleObjectsRemain {
		// The volume is accounted for, but the pod of the finished cycle (or
		// one that is not ours) is still there: wait for it to go.
		return reconcile.Result{RequeueAfter: probePodPollInterval}, r.persistIfChanged(ctx, &sca, statusChanged)
	}

	if sca.Status.LastProbeTime != nil {
		elapsed := now.Sub(sca.Status.LastProbeTime.Time)
		if elapsed < probeInterval {
			return reconcile.Result{RequeueAfter: probeInterval - elapsed}, r.persistIfChanged(ctx, &sca, statusChanged)
		}
	}

	// The gates below only decide whether a NEW cycle may start. They come
	// after the cycle already in progress was finished and its volume
	// checked: a cycle started before the StorageClass was switched to
	// Retain, or before the module went unready, is seen through and cleaned
	// up like any other.
	if reclaimPolicyOf(storageClass) == corev1.PersistentVolumeReclaimRetain {
		// A configuration, not a passing state: the check is off for this
		// StorageClass, and both conditions say so instead of keeping a
		// result that is no longer being refreshed.
		message := fmt.Sprintf("StorageClass %q has reclaimPolicy=Retain: probing would orphan the backing volume every cycle", storageClass.Name)
		statusChanged = setBothLifecycleConditions(&sca, metav1.ConditionUnknown, v1alpha1.UnreachableReason, message) || statusChanged
		return reconcile.Result{RequeueAfter: probeInterval}, r.persistIfChanged(ctx, &sca, statusChanged)
	}
	if ready, message, err := r.moduleReadyForProbe(ctx, storageClass); err != nil {
		return reconcile.Result{}, err
	} else if !ready {
		// A passing state: the last recorded outcome stays as it is -- it is
		// still the latest thing known about creating a volume -- and only a
		// condition with no outcome yet is marked.
		log.V(1).Info("Not starting a volume-lifecycle cycle", "reason", message)
		if current := conditions.Get(&sca.Status, v1alpha1.CreateVolumeAvailableCondition); current == nil || current.Status == metav1.ConditionUnknown {
			statusChanged = conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
				Type: v1alpha1.CreateVolumeAvailableCondition, Status: metav1.ConditionUnknown,
				Reason: v1alpha1.UnreachableReason, Message: message,
			}) || statusChanged
		}
		return reconcile.Result{RequeueAfter: probePodPollInterval}, r.persistIfChanged(ctx, &sca, statusChanged)
	}

	if err := r.startCycle(ctx, &sca, storageClass, maxProbeDuration, now, log); err != nil {
		var foreign *foreignProbeObjectError
		switch {
		case errors.Is(err, errProbePVCDeleting):
			// The PVC of the previous cycle is still going away. Wait;
			// the condition is left as it is rather than reported False.
			log.V(1).Info("Probe PVC of the previous cycle is still being deleted, waiting")
			return reconcile.Result{RequeueAfter: probePodPollInterval}, r.persistIfChanged(ctx, &sca, statusChanged)
		case errors.As(err, &foreign):
			log.Info("Not starting a volume-lifecycle cycle", "reason", foreign.Error())
			if conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
				Type: v1alpha1.CreateVolumeAvailableCondition, Status: metav1.ConditionUnknown,
				Reason: v1alpha1.UnreachableReason, Message: foreign.Error(),
			}) {
				statusChanged = true
			}
			return reconcile.Result{RequeueAfter: probePodPollInterval}, r.persistIfChanged(ctx, &sca, statusChanged)
		}
		return reconcile.Result{}, err
	}
	return reconcile.Result{RequeueAfter: probePodPollInterval}, r.persistIfChanged(ctx, &sca, true)
}

// finishLifecyclePod finishes the cycle of a probe pod owned by sca, or
// reports finished=false while the pod is still in flight. Finishing is a
// sequence of steps, each safe to repeat after a failure or a restart at any
// point before it:
//
//  1. The outcome of the pod is written to the status, together with the
//     pod's UID (LastRecordedProbePodUID) and the volume its claim is bound
//     to. A pod whose UID is already recorded is not judged again, so a pod
//     that is still being deleted -- a finalizer may keep it for any time --
//     cannot overwrite the outcome it was cut off with.
//  2. Only after that write succeeded the claim is deleted, with UID and
//     resourceVersion preconditions taken from the very read whose volume was
//     recorded. A claim that changed in between -- bound just now -- fails the
//     precondition, and the next Reconcile records it first.
//  3. The pod is deleted last, the same way, so while it exists the next
//     Reconcile comes back here.
//
// A failed write or delete returns before the next step: the pod is left in
// place, and nothing recorded is lost.
func (r *storageClassVolumeLifecycleReconciler) finishLifecyclePod(
	ctx context.Context,
	sca *v1alpha1.StorageClassAvailability,
	pod *corev1.Pod,
	storageClass storagev1.StorageClass,
	maxProbeDuration time.Duration,
	now time.Time,
	log logr.Logger,
) (bool, error) {
	changed := false
	var outcome *metav1.Condition
	if pod.UID == "" || sca.Status.LastRecordedProbePodUID != pod.UID {
		outcome = r.lifecyclePodOutcome(ctx, sca, pod, storageClass, maxProbeDuration, now)
		if outcome == nil {
			return false, nil
		}
		if conditions.SetConditionIfChanged(&sca.Status, *outcome) {
			changed = true
		}
		if pod.UID != "" {
			sca.Status.LastRecordedProbePodUID = pod.UID
			changed = true
		}
	}

	pvc, err := r.getLifecyclePVC(ctx, pod.Name)
	if err != nil {
		return true, err
	}
	deleteClaim := false
	if pvc != nil && ownedByStorageClassAvailability(pvc, sca) {
		trackChanged, blocked, err := r.trackClaimVolume(ctx, sca, pvc)
		if err != nil {
			return true, err
		}
		changed = changed || trackChanged
		if blocked {
			log.Info("The volume of the previous cycle is not confirmed reclaimed yet; keeping the claim and the pod of this cycle until it is",
				"recordedVolumeName", sca.Status.LastProvisionedVolumeName, "claimVolumeName", pvc.Spec.VolumeName)
		}
		deleteClaim = !blocked
		if blocked {
			if err := r.persistIfChanged(ctx, sca, changed); err != nil {
				return true, err
			}
			return true, nil
		}
	}

	if err := r.persistIfChanged(ctx, sca, changed); err != nil {
		return true, err
	}
	if outcome != nil {
		log.Info("Finished volume-lifecycle cycle", "status", outcome.Status, "reason", outcome.Reason, "message", outcome.Message,
			"volumeName", sca.Status.LastProvisionedVolumeName)
	}

	if deleteClaim {
		if err := r.deleteExactly(ctx, sca, pvc); err != nil {
			return true, fmt.Errorf("deleting volume-lifecycle PVC: %w", err)
		}
	}
	if err := r.deleteExactly(ctx, sca, pod); err != nil {
		return true, fmt.Errorf("deleting volume-lifecycle pod: %w", err)
	}
	return true, nil
}

// lifecyclePodOutcome judges a probe pod whose outcome is not recorded yet:
// Succeeded and Failed by their phase (also while the pod is being deleted:
// the phase is final), an overdue pod as cut off, and a pod that is being
// deleted before it finished as interrupted from outside -- the outcome of
// that cycle is unknown, which is reported as such rather than as a storage
// failure. Returns nil for a pod that is still in flight.
func (r *storageClassVolumeLifecycleReconciler) lifecyclePodOutcome(
	ctx context.Context,
	sca *v1alpha1.StorageClassAvailability,
	pod *corev1.Pod,
	storageClass storagev1.StorageClass,
	maxProbeDuration time.Duration,
	now time.Time,
) *metav1.Condition {
	outcome := &metav1.Condition{Type: v1alpha1.CreateVolumeAvailableCondition}
	switch {
	case pod.Status.Phase == corev1.PodSucceeded:
		outcome.Status, outcome.Reason = metav1.ConditionTrue, v1alpha1.ReadyReason
	case pod.Status.Phase == corev1.PodFailed:
		outcome.Status, outcome.Reason, outcome.Message = metav1.ConditionFalse, v1alpha1.FailureReason, podFailureMessage(pod)
	case pod.DeletionTimestamp != nil:
		outcome.Status, outcome.Reason = metav1.ConditionUnknown, v1alpha1.UnreachableReason
		outcome.Message = fmt.Sprintf("probe pod %q was deleted from outside before it finished, the outcome of the cycle is unknown", pod.Name)
	case probePodOverdue(pod, sca.Status.LastProbeTime, now, maxProbeDuration):
		outcome.Status, outcome.Reason = metav1.ConditionFalse, v1alpha1.UnreachableReason
		outcome.Message = stalledProbePodMessage(ctx, r.client, r.probeNamespace, pod, maxProbeDuration)
		if node := nodeWithoutDriver(ctx, r.client, pod, storageClass.Provisioner); node != "" {
			outcome.Message = fmt.Sprintf(
				"probe pod was placed on node %q, where CSI driver %q is not registered: the module does not run its node plugin there",
				node, storageClass.Provisioner)
		}
	default:
		return nil
	}
	return outcome
}

// moduleReadyForProbe reports whether the Deckhouse module serving the
// StorageClass's provisioner has all its components ready, with the reason
// when it has not. A provisioner no module is known to serve, or a module
// with no StorageModuleAvailability yet, does not hold the probe back.
func (r *storageClassVolumeLifecycleReconciler) moduleReadyForProbe(ctx context.Context, storageClass storagev1.StorageClass) (bool, string, error) {
	moduleName, known, err := moduleOfProvisioner(ctx, r.client, storageClass.Provisioner)
	if err != nil || !known {
		return true, "", err
	}
	var sma v1alpha1.StorageModuleAvailability
	err = r.client.Get(ctx, types.NamespacedName{Name: moduleName}, &sma)
	switch {
	case k8errors.IsNotFound(err):
		return true, "", nil
	case err != nil:
		return false, "", fmt.Errorf("getting StorageModuleAvailability %q: %w", moduleName, err)
	case !allComponentsReady(sma):
		return false, fmt.Sprintf("module %q components are not all ready, provisioning through it would only produce garbage", moduleName), nil
	}
	return true, "", nil
}

// reclaimDeadline is the moment until which a still-existing PersistentVolume
// of the previous cycle is considered "being reclaimed" rather than leaked:
// the time the claim was released plus maxProbeDuration. The release time is
// the PV's LastPhaseTransitionTime while it is Released. Otherwise (the PV is
// still Bound, or the provisioner does not set the field) the status does not
// record when the claim was deleted, so the latest it could have been is
// LastProbeTime + maxProbeDuration (a cycle is cut off after maxProbeDuration),
// and that is used as the release time. With no reference at all the grace is
// zero and the PV counts as leaked immediately.
func reclaimDeadline(sca *v1alpha1.StorageClassAvailability, pv *corev1.PersistentVolume, maxProbeDuration time.Duration) time.Time {
	switch {
	case pv.Status.Phase == corev1.VolumeReleased && pv.Status.LastPhaseTransitionTime != nil:
		return pv.Status.LastPhaseTransitionTime.Add(maxProbeDuration)
	case sca.Status.LastProbeTime != nil:
		return sca.Status.LastProbeTime.Add(2 * maxProbeDuration)
	default:
		return time.Time{}
	}
}

// persistIfChanged writes the StorageClassAvailability status if and only if
// something actually changed it. Return paths funnel through here so the
// checks of one Reconcile call share a single update; the one exception is
// finishing a cycle, whose outcome must be stored before the probe objects
// are deleted, and which may be followed by the reclaim check's own update.
func (r *storageClassVolumeLifecycleReconciler) persistIfChanged(ctx context.Context, sca *v1alpha1.StorageClassAvailability, changed bool) error {
	if !changed {
		return nil
	}
	if err := r.client.Status().Update(ctx, sca); err != nil {
		return fmt.Errorf("updating StorageClassAvailability status: %w", err)
	}
	return nil
}

// reclaimPolicyOf applies the API default: an unset reclaimPolicy is Delete.
func reclaimPolicyOf(storageClass storagev1.StorageClass) corev1.PersistentVolumeReclaimPolicy {
	if storageClass.ReclaimPolicy == nil {
		return corev1.PersistentVolumeReclaimDelete
	}
	return *storageClass.ReclaimPolicy
}

// allComponentsReady reports whether every condition on a
// StorageModuleAvailability is True. An object with no conditions yet (never
// probed) is not ready.
func allComponentsReady(sma v1alpha1.StorageModuleAvailability) bool {
	if len(sma.Status.Conditions) == 0 {
		return false
	}
	for _, condition := range sma.Status.Conditions {
		if condition.Status != metav1.ConditionTrue {
			return false
		}
	}
	return true
}

func setBothLifecycleConditions(sca *v1alpha1.StorageClassAvailability, status metav1.ConditionStatus, reason, message string) bool {
	changed := conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
		Type: v1alpha1.CreateVolumeAvailableCondition, Status: status, Reason: reason, Message: message,
	})
	if conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
		Type: v1alpha1.DeleteVolumeAvailableCondition, Status: status, Reason: reason, Message: message,
	}) {
		changed = true
	}
	return changed
}

func volumeLifecycleObjectName(storageClassName string) string {
	name := volumeLifecycleObjectPrefix + storageClassName
	const maxNameLength = 253
	if len(name) > maxNameLength {
		name = name[:maxNameLength]
	}
	return name
}

func (r *storageClassVolumeLifecycleReconciler) getLifecyclePod(ctx context.Context, storageClassName string) (*corev1.Pod, error) {
	var pod corev1.Pod
	err := r.apiReader.Get(ctx, types.NamespacedName{Name: volumeLifecycleObjectName(storageClassName), Namespace: r.probeNamespace}, &pod)
	if k8errors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &pod, nil
}

// foreignProbeObjectError reports an object that has the name of a
// volume-lifecycle probe object but is not this StorageClassAvailability's to
// use: owned by something else (or by nothing), or asking for another
// StorageClass. Such an object is never adopted, written to, or deleted; no
// probe starts while it exists.
type foreignProbeObjectError struct {
	kind, namespace, name, why string
}

func (e *foreignProbeObjectError) Error() string {
	return fmt.Sprintf("%s %s/%s has the name of the volume-lifecycle probe but %s, no probe is started while it exists",
		e.kind, e.namespace, e.name, e.why)
}

// startCycle creates the PVC and the consumer pod for a new provisioning
// cycle and records that a probe was just attempted. The caller persists
// LastProbeTime alongside any other status change from the same Reconcile
// call.
func (r *storageClassVolumeLifecycleReconciler) startCycle(
	ctx context.Context,
	sca *v1alpha1.StorageClassAvailability,
	storageClass storagev1.StorageClass,
	maxProbeDuration time.Duration,
	now time.Time,
	log logr.Logger,
) error {
	name := volumeLifecycleObjectName(storageClass.Name)

	if err := r.ensureLifecyclePVC(ctx, sca, name, storageClass); err != nil {
		return fmt.Errorf("ensuring volume-lifecycle PVC: %w", err)
	}

	pod := r.buildLifecyclePod(sca, name, storageClass.Name, maxProbeDuration)
	if err := r.client.Create(ctx, pod); err != nil {
		if !k8errors.IsAlreadyExists(err) {
			return fmt.Errorf("creating volume-lifecycle pod: %w", err)
		}
		existing, err := r.getLifecyclePod(ctx, storageClass.Name)
		if err != nil {
			return fmt.Errorf("getting volume-lifecycle pod: %w", err)
		}
		if existing != nil && !ownedByStorageClassAvailability(existing, sca) {
			return &foreignProbeObjectError{kind: "pod", namespace: existing.Namespace, name: existing.Name, why: "is not owned by this StorageClassAvailability"}
		}
	}

	sca.Status.LastProbeTime = &metav1.Time{Time: now}

	log.Info("Started volume-lifecycle cycle", "storageClassName", storageClass.Name)
	return nil
}

// ensureLifecyclePVC creates the PVC for one create/delete cycle. It is owned
// by the StorageClassAvailability, the same way buildLifecyclePod already owns
// the consumer pod: a cycle interrupted partway through -- the StorageClass
// deleted under it, say -- would otherwise strand the PVC, and the volume the
// backend provisioned for it, with nothing left that knows to clean it up.
//
// An existing PVC of that name is used only if it is owned by this very
// StorageClassAvailability (by UID) and asks for this StorageClass; anything
// else -- found up front or after losing a create race -- is reported as
// foreign and never mounted by the probe pod.
func (r *storageClassVolumeLifecycleReconciler) ensureLifecyclePVC(ctx context.Context, sca *v1alpha1.StorageClassAvailability, name string, storageClass storagev1.StorageClass) error {
	existing, err := r.getLifecyclePVC(ctx, name)
	if err != nil {
		return err
	}
	if existing != nil {
		return r.checkLifecyclePVC(sca, existing, storageClass.Name)
	}

	size := probePVCSize(&storageClass)
	if size == "" {
		size = defaultProbePVCSize
	}
	quantity, parseErr := resourcev1.ParseQuantity(size)
	if parseErr != nil {
		r.log.Error(parseErr, "invalid probePVCSize setting, using default", "value", size, "storageClassName", storageClass.Name, "default", defaultProbePVCSize)
		quantity = resourcev1.MustParse(defaultProbePVCSize)
	}

	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: r.probeNamespace,
			Labels: map[string]string{
				v1alpha1.StorageClassNameLabel: storageClass.Name,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: v1alpha1.SchemeGroupVersion.String(),
					Kind:       "StorageClassAvailability",
					Name:       sca.Name,
					UID:        sca.UID,
				},
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: &storageClass.Name,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: quantity,
				},
			},
		},
	}

	err = r.client.Create(ctx, pvc)
	switch {
	case err == nil:
		return nil
	case !k8errors.IsAlreadyExists(err):
		return err
	}
	existing, err = r.getLifecyclePVC(ctx, name)
	if err != nil {
		return err
	}
	if existing == nil {
		return fmt.Errorf("volume-lifecycle PVC %s/%s already exists but cannot be read back", r.probeNamespace, name)
	}
	return r.checkLifecyclePVC(sca, existing, storageClass.Name)
}

// checkLifecyclePVC decides whether an existing PVC of the probe name may be
// used for a new cycle.
func (r *storageClassVolumeLifecycleReconciler) checkLifecyclePVC(sca *v1alpha1.StorageClassAvailability, pvc *corev1.PersistentVolumeClaim, storageClassName string) error {
	if pvc.DeletionTimestamp != nil {
		return errProbePVCDeleting
	}
	if !ownedByStorageClassAvailability(pvc, sca) {
		return &foreignProbeObjectError{kind: "PVC", namespace: pvc.Namespace, name: pvc.Name, why: "is not owned by this StorageClassAvailability"}
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != storageClassName {
		return &foreignProbeObjectError{kind: "PVC", namespace: pvc.Namespace, name: pvc.Name, why: fmt.Sprintf("does not ask for StorageClass %q", storageClassName)}
	}
	return nil
}

// getLifecyclePVC reads the probe PVC from the API server; nil if there is none.
func (r *storageClassVolumeLifecycleReconciler) getLifecyclePVC(ctx context.Context, name string) (*corev1.PersistentVolumeClaim, error) {
	var pvc corev1.PersistentVolumeClaim
	err := r.apiReader.Get(ctx, types.NamespacedName{Name: name, Namespace: r.probeNamespace}, &pvc)
	switch {
	case k8errors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("getting volume-lifecycle PVC: %w", err)
	}
	return &pvc, nil
}

// getPersistentVolume reads a PersistentVolume from the API server; nil if
// there is none. "Gone" is what confirms a reclaim, so it must not come from
// a cache that has not seen the volume yet.
func (r *storageClassVolumeLifecycleReconciler) getPersistentVolume(ctx context.Context, name string) (*corev1.PersistentVolume, error) {
	var pv corev1.PersistentVolume
	err := r.apiReader.Get(ctx, types.NamespacedName{Name: name}, &pv)
	switch {
	case k8errors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("getting PersistentVolume %q: %w", name, err)
	}
	return &pv, nil
}

// buildLifecyclePod builds the consumer pod for one cycle. Unlike
// StorageClassNodeAvailability's probe pod, it carries no nodeName: the
// point of this check is that a volume can be provisioned somewhere in the
// cluster, not on a specific node, so the scheduler is left to pick.
func (r *storageClassVolumeLifecycleReconciler) buildLifecyclePod(sca *v1alpha1.StorageClassAvailability, name, storageClassName string, maxProbeDuration time.Duration) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: r.probeNamespace,
			Labels: map[string]string{
				v1alpha1.StorageClassNameLabel: storageClassName,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: v1alpha1.SchemeGroupVersion.String(),
					Kind:       "StorageClassAvailability",
					Name:       sca.Name,
					UID:        sca.UID,
				},
			},
		},
		Spec: corev1.PodSpec{
			RestartPolicy:         corev1.RestartPolicyNever,
			ActiveDeadlineSeconds: ptr.To(int64(maxProbeDuration.Seconds())),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: ptr.To(true),
				RunAsUser:    ptr.To(int64(probeRunAsUserAndGroup)),
				RunAsGroup:   ptr.To(int64(probeRunAsUserAndGroup)),
				// A freshly provisioned volume is usually root:root; without
				// FSGroup the non-root probe cannot write to it and the
				// create check fails on every StorageClass.
				FSGroup:             ptr.To(int64(probeRunAsUserAndGroup)),
				FSGroupChangePolicy: ptr.To(corev1.FSGroupChangeOnRootMismatch),
				SeccompProfile: &corev1.SeccompProfile{
					Type: corev1.SeccompProfileTypeRuntimeDefault,
				},
			},
			Containers: []corev1.Container{
				{
					Name:  probeContainerName,
					Image: r.probeImage,
					Env: []corev1.EnvVar{
						{Name: probeTargetDirEnvName, Value: probeVolumeMountPath},
					},
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resourcev1.MustParse("10m"),
							corev1.ResourceMemory: resourcev1.MustParse("16Mi"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceMemory: resourcev1.MustParse("32Mi"),
						},
					},
					SecurityContext: &corev1.SecurityContext{
						AllowPrivilegeEscalation: ptr.To(false),
						ReadOnlyRootFilesystem:   ptr.To(true),
						Capabilities: &corev1.Capabilities{
							Drop: []corev1.Capability{"ALL"},
						},
					},
					VolumeMounts: []corev1.VolumeMount{
						{Name: probeVolumeName, MountPath: probeVolumeMountPath},
					},
				},
			},
			Volumes: []corev1.Volume{
				{
					Name: probeVolumeName,
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: name,
						},
					},
				},
			},
		},
	}
}

// trackClaimVolume makes sure the volume a probe claim is bound to is
// recorded in LastProvisionedVolumeName before the claim is deleted, so the
// next cycle waits until that volume is reclaimed. It works on one read of
// the claim -- the same one the caller then deletes under its
// resourceVersion -- and only changes sca in memory.
//
// It never replaces a recorded volume that still exists: if the claim is
// bound to another volume while the recorded one is not confirmed reclaimed
// yet, it reports blocked, and the caller keeps both the claim and the pod
// until the recorded volume is gone. A volume whose PersistentVolume does not
// exist (any more) is not recorded: there is nothing left to wait for, and
// recording it again would undo a reclaim already confirmed.
func (r *storageClassVolumeLifecycleReconciler) trackClaimVolume(ctx context.Context, sca *v1alpha1.StorageClassAvailability, pvc *corev1.PersistentVolumeClaim) (changed, blocked bool, err error) {
	volumeName := pvc.Spec.VolumeName
	recorded := sca.Status.LastProvisionedVolumeName
	if volumeName == "" || volumeName == recorded {
		return false, false, nil
	}

	pv, err := r.getPersistentVolume(ctx, volumeName)
	if err != nil || pv == nil {
		return false, false, err
	}

	if recorded != "" {
		previous, err := r.getPersistentVolume(ctx, recorded)
		if err != nil {
			return false, false, err
		}
		if previous != nil {
			return false, true, nil
		}
		conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
			Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ReadyReason, Message: "the volume of the previous cycle was reclaimed",
		})
	}

	sca.Status.LastProvisionedVolumeName = volumeName
	// An existing True/False result stays until the reclaim is confirmed or
	// the grace expires: resetting it to Unknown every cycle would flap the
	// condition (and Ready with it).
	if conditions.Get(&sca.Status, v1alpha1.DeleteVolumeAvailableCondition) == nil {
		conditions.SetConditionIfChanged(&sca.Status, metav1.Condition{
			Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionUnknown,
			Reason: v1alpha1.PendingReason, Message: "verifying the backing volume was reclaimed",
		})
	}
	return true, false, nil
}

// settleLeftoverClaim deals with a probe claim still there after the pod of
// its cycle is gone; it reports whether it changed sca's status.
//
//   - Bound to the recorded volume and not deleted yet (the pod vanished
//     before its claim was deleted): it would keep the volume bound forever
//     and get reported as a leak, so it is deleted, with UID and
//     resourceVersion preconditions.
//   - Being deleted already -- a finalizer may keep it: it can still get
//     bound late, to a volume provisioned for it in the meantime. While it
//     exists, that volume is recorded like any other (trackClaimVolume), so
//     the next cycle waits for it too. The claim itself keeps a new cycle
//     from starting (errProbePVCDeleting).
//
// Anything else -- a claim not owned by sca, or a live claim bound to
// another volume or to nothing (a cycle whose pod was deleted before its
// outcome was recorded) -- is left alone.
//
// What this cannot cover: a provisioning call that the external provisioner
// completes after the claim is gone. The resulting volume is bound to no
// claim of this check and is not tracked; deleting such a volume is the
// provisioner's job, not something the preconditions on the claim's delete
// can prevent.
func (r *storageClassVolumeLifecycleReconciler) settleLeftoverClaim(ctx context.Context, sca *v1alpha1.StorageClassAvailability, storageClassName string) (bool, error) {
	pvc, err := r.getLifecyclePVC(ctx, volumeLifecycleObjectName(storageClassName))
	if err != nil || pvc == nil || !ownedByStorageClassAvailability(pvc, sca) {
		return false, err
	}
	if pvc.DeletionTimestamp != nil {
		changed, _, err := r.trackClaimVolume(ctx, sca, pvc)
		return changed, err
	}
	if pvc.Spec.VolumeName == "" || pvc.Spec.VolumeName != sca.Status.LastProvisionedVolumeName {
		return false, nil
	}
	if err := r.deleteExactly(ctx, sca, pvc); err != nil {
		return false, fmt.Errorf("deleting volume-lifecycle PVC: %w", err)
	}
	return false, nil
}

// deleteExactly deletes obj if it is owned by sca and not being deleted
// already, with UID and resourceVersion preconditions: it deletes exactly the
// version that was read and acted on, not one recreated under the same name
// or changed (a claim bound, say) in between. A failed precondition is a
// Conflict, retried quietly by the next Reconcile on a fresh read. An object
// that is already gone is not an error.
func (r *storageClassVolumeLifecycleReconciler) deleteExactly(ctx context.Context, sca *v1alpha1.StorageClassAvailability, obj client.Object) error {
	if !ownedByStorageClassAvailability(obj, sca) || obj.GetDeletionTimestamp() != nil {
		return nil
	}
	preconditions := client.Preconditions{}
	if uid := obj.GetUID(); uid != "" {
		preconditions.UID = &uid
	}
	if rv := obj.GetResourceVersion(); rv != "" {
		preconditions.ResourceVersion = &rv
	}
	if err := r.client.Delete(ctx, obj, preconditions); err != nil && !k8errors.IsNotFound(err) {
		return err
	}
	return nil
}

// ownedByStorageClassAvailability reports whether obj carries an owner
// reference to exactly this StorageClassAvailability (same name and UID).
func ownedByStorageClassAvailability(obj metav1.Object, sca *v1alpha1.StorageClassAvailability) bool {
	for _, owner := range obj.GetOwnerReferences() {
		gv, err := schema.ParseGroupVersion(owner.APIVersion)
		if err != nil || gv.Group != v1alpha1.SchemeGroupVersion.Group {
			continue
		}
		if owner.Kind == "StorageClassAvailability" && owner.Name == sca.Name && owner.UID == sca.UID {
			return true
		}
	}
	return false
}

// nodeWithoutDriver names the node a probe pod was placed on when the CSI
// driver of the class is not registered there, distinguishing "the node this
// pod landed on has no node plugin" from "the storage system itself is
// broken" -- the two look identical from the pod sitting in ContainerCreating.
// Returns "" when the pod isn't scheduled, the CSINode can't be read, or the
// driver is registered.
func nodeWithoutDriver(ctx context.Context, c client.Client, pod *corev1.Pod, provisioner string) string {
	if provisioner == "" || pod.Spec.NodeName == "" {
		return ""
	}

	var node storagev1.CSINode
	if err := c.Get(ctx, types.NamespacedName{Name: pod.Spec.NodeName}, &node); err != nil {
		return ""
	}

	for _, driver := range node.Spec.Drivers {
		if driver.Name == provisioner {
			return ""
		}
	}

	return pod.Spec.NodeName
}
