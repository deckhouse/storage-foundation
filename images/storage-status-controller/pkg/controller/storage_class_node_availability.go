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
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/conditions"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/reconcileutil"
)

const (
	nodeAvailabilityControllerName = "storage-class-node-availability"

	// defaultProbePVCSize is used when a StorageClass doesn't carry
	// v1alpha1.ProbePVCSizeLabel.
	defaultProbePVCSize = "1Gi"

	// probePodPollInterval bounds how long a Reconcile that's just waiting on
	// an already-running probe pod goes before checking on it again. It's
	// independent of probeInterval/maxProbeDuration, which govern the probe
	// lifecycle itself, not how chatty this polling is.
	probePodPollInterval = 10 * time.Second

	probeContainerName    = "probe"
	probeVolumeName       = "probe-volume"
	probeVolumeMountPath  = "/probe-volume"
	probeTargetDirEnvName = "PROBE_TARGET_DIR"

	probeRunAsUserAndGroup = 64535
)

// StorageClassNodeAvailabilityReconciler periodically checks that a *specific node* can actually
// mount and use a volume of a given StorageClass, by creating a real PVC and
// a Pod pinned to that node via spec.nodeName. This is deliberately not
// implemented as a shared, rotating pool of PVCs:
// most storage classes use volumeBindingMode: WaitForFirstConsumer, which
// pins a PVC to whichever node its first consumer pod lands on -- a PVC that
// bound while probing node A can never be reused to probe node B, so a
// shared pool doesn't actually work for them. One persistent PVC per (node,
// StorageClass) pair, reused across probe cycles, is both simpler and
// correct for WFC classes.
type StorageClassNodeAvailabilityReconciler interface {
	reconcile.Reconciler
	HandleStorageClassWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
	HandleNodeWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
}

type storageClassNodeAvailabilityReconciler struct {
	probeNamespace         string
	client                 client.Client
	log                    logr.Logger
	probeInterval          time.Duration
	maxProbeDuration       time.Duration
	probeImage             string
	probePVCPendingTimeout time.Duration
}

func NewStorageClassNodeAvailabilityReconciler(
	c client.Client,
	log logr.Logger,
	probeInterval, maxProbeDuration time.Duration,
	probeImage, probeNamespace string,
	probePVCPendingTimeout time.Duration,
) StorageClassNodeAvailabilityReconciler {
	return &storageClassNodeAvailabilityReconciler{
		client:                 c,
		log:                    log,
		probeInterval:          probeInterval,
		maxProbeDuration:       maxProbeDuration,
		probeImage:             probeImage,
		probeNamespace:         probeNamespace,
		probePVCPendingTimeout: probePVCPendingTimeout,
	}
}

func AddStorageClassNodeAvailabilityReconcilerToManager(
	mgr manager.Manager,
	probeInterval, maxProbeDuration time.Duration,
	probeImage, probeNamespace string,
	probePVCPendingTimeout time.Duration,
) error {
	log := mgr.GetLogger().WithValues("controller", nodeAvailabilityControllerName)
	reconciler := NewStorageClassNodeAvailabilityReconciler(
		mgr.GetClient(), log, probeInterval, maxProbeDuration, probeImage, probeNamespace, probePVCPendingTimeout,
	).(*storageClassNodeAvailabilityReconciler)

	return builder.
		ControllerManagedBy(mgr).
		Named(nodeAvailabilityControllerName).
		For(&v1alpha1.StorageClassNodeAvailability{}).
		Owns(&corev1.Pod{}).
		WatchesMetadata(
			&storagev1.StorageClass{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleStorageClassWatch)).
		Watches(
			&corev1.Node{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleNodeWatch),
			builder.WithPredicates(predicate.Funcs{
				CreateFunc: func(_ event.CreateEvent) bool { return true },
				UpdateFunc: func(_ event.UpdateEvent) bool { return false },
				// Node deletion is handled by Kubernetes' garbage collector
				// via the Node owner reference set in
				// ensureStorageClassNodeAvailability, so there is nothing for
				// the handler to do. It must be filtered out explicitly:
				// predicate.Funcs treats a nil DeleteFunc as "pass", so
				// leaving it unset would hand delete events to
				// HandleNodeWatch, which would re-create a
				// StorageClassNodeAvailability for the node that just went
				// away.
				DeleteFunc:  func(_ event.DeleteEvent) bool { return false },
				GenericFunc: func(_ event.GenericEvent) bool { return false },
			})).
		Complete(reconciler)
}

// durationLabelOrDefault reads a time.ParseDuration-formatted override
// (v1alpha1.ProbeIntervalLabel or v1alpha1.MaxProbeDurationLabel) off a
// StorageClass, falling back to defaultValue if the label is absent or
// invalid.
func durationLabelOrDefault(storageClass storagev1.StorageClass, label string, defaultValue time.Duration, log logr.Logger) time.Duration {
	value := storageClass.Labels[label]
	if value == "" {
		return defaultValue
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		log.Error(err, "invalid duration label, using default", "label", label, "value", value, "storageClassName", storageClass.Name, "default", defaultValue)
		return defaultValue
	}
	return parsed
}

// HandleStorageClassWatch ensures a StorageClassNodeAvailability exists for
// every current node when a (non-skipped) StorageClass appears, and enqueues
// a reconcile for each. For a StorageClass that is gone it does the opposite:
// it enqueues the objects that already exist for it so Reconcile can clean
// them up.
func (r *storageClassNodeAvailabilityReconciler) HandleStorageClassWatch(ctx context.Context, object client.Object) (result []reconcile.Request) {
	log := r.log.V(1).WithValues("watch", "StorageClass")

	obj, ok := convertAndCheckObject[*metav1.PartialObjectMetadata](object, "StorageClass", log)
	if !ok {
		return
	}

	if obj.Name == "" {
		return
	}

	// This handler is wired without an event-type predicate, so it also runs
	// on delete events -- and the object handed to it is the StorageClass as
	// it looked before deletion, which reads exactly like a create. Ensuring
	// from that would re-create a StorageClassNodeAvailability per node for a
	// class that no longer exists, and Reconcile would then park each one
	// forever (its StorageClass can never come back under the same UID).
	// Confirmed live on storage-san-test: deleting two StorageClasses left 10
	// StorageClassNodeAvailability objects stuck False/Unreachable, one of
	// which had provisioned a fresh probe PVC after its class was gone.
	if gone, err := r.storageClassGone(ctx, obj.Name); err != nil {
		log.Error(err, "cannot get StorageClass", "storageClassName", obj.Name)
		return
	} else if gone {
		log.Info("StorageClass is gone, enqueueing its StorageClassNodeAvailability for cleanup", "storageClassName", obj.Name)
		return r.enqueueForStorageClass(ctx, obj.Name, log)
	}

	if isProbeSkipped(obj) {
		log.Info("StorageClass has skipProbe set, ignoring", "storageClassName", obj.Name)
		return
	}

	var nodeList corev1.NodeList
	if err := r.client.List(ctx, &nodeList); err != nil {
		log.Error(err, "cannot list Node")
		return
	}

	for _, node := range nodeList.Items {
		req, err := r.ensureStorageClassNodeAvailability(ctx, node.Name, node.UID, obj.Name, log)
		if err != nil {
			log.Error(err, "cannot ensure StorageClassNodeAvailability", "nodeName", node.Name, "storageClassName", obj.Name)
			continue
		}
		result = append(result, req)
	}

	return result
}

// storageClassGone reports whether the named StorageClass has been deleted or
// is on its way out. A live object with a DeletionTimestamp counts as gone:
// its finalizers may hold it for a while, and re-creating probe objects
// against it in the meantime just produces work that has to be undone.
func (r *storageClassNodeAvailabilityReconciler) storageClassGone(ctx context.Context, name string) (bool, error) {
	var storageClass storagev1.StorageClass
	err := r.client.Get(ctx, types.NamespacedName{Name: name}, &storageClass)
	switch {
	case k8errors.IsNotFound(err):
		return true, nil
	case err != nil:
		return false, err
	}
	return storageClass.DeletionTimestamp != nil, nil
}

// enqueueForStorageClass returns a reconcile request for every existing
// StorageClassNodeAvailability belonging to the named StorageClass.
func (r *storageClassNodeAvailabilityReconciler) enqueueForStorageClass(ctx context.Context, name string, log logr.Logger) (result []reconcile.Request) {
	var scnaList v1alpha1.StorageClassNodeAvailabilityList
	if err := r.client.List(ctx, &scnaList, client.MatchingLabels{v1alpha1.StorageClassNameLabel: name}); err != nil {
		log.Error(err, "cannot list StorageClassNodeAvailability", "storageClassName", name)
		return
	}

	for _, scna := range scnaList.Items {
		result = append(result, reconcile.Request{NamespacedName: types.NamespacedName{Name: scna.Name}})
	}

	return result
}

// HandleNodeWatch ensures a StorageClassNodeAvailability exists for every
// current (non-skipped) StorageClass when a node appears, and enqueues a
// reconcile for each.
func (r *storageClassNodeAvailabilityReconciler) HandleNodeWatch(ctx context.Context, object client.Object) (result []reconcile.Request) {
	log := r.log.V(1).WithValues("watch", "Node")

	node, ok := convertAndCheckObject[*corev1.Node](object, "Node", log)
	if !ok {
		return
	}

	var storageClassList storagev1.StorageClassList
	if err := r.client.List(ctx, &storageClassList); err != nil {
		log.Error(err, "cannot list StorageClass")
		return
	}

	for _, sc := range storageClassList.Items {
		if isProbeSkipped(&sc) {
			continue
		}
		req, err := r.ensureStorageClassNodeAvailability(ctx, node.Name, node.UID, sc.Name, log)
		if err != nil {
			log.Error(err, "cannot ensure StorageClassNodeAvailability", "nodeName", node.Name, "storageClassName", sc.Name)
			continue
		}
		result = append(result, req)
	}

	return result
}

// ensureStorageClassNodeAvailability creates the StorageClassNodeAvailability
// for (nodeName, storageClassName) if it doesn't already exist, owned by the
// Node so that removing the node lets Kubernetes' garbage collector remove it
// automatically.
//
// The StorageClass is deliberately *not* a second owner. The garbage
// collector deletes a dependent only once *all* of its owners are gone: while
// any owner is still alive it merely strips the dangling owner references. So
// a Node+StorageClass pair does not mean "delete when either goes away" (as
// this code previously assumed) -- deleting the StorageClass while the node
// lives on leaves the object behind untouched. Node removal is the one case
// the collector models correctly here; StorageClass removal is handled
// explicitly by Reconcile.
func (r *storageClassNodeAvailabilityReconciler) ensureStorageClassNodeAvailability(
	ctx context.Context,
	nodeName string, nodeUID types.UID,
	storageClassName string,
	log logr.Logger,
) (reconcile.Request, error) {
	spec := v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: nodeName, StorageClassName: storageClassName}
	name := spec.GenerateName()
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}

	var existing v1alpha1.StorageClassNodeAvailability
	err := r.client.Get(ctx, types.NamespacedName{Name: name}, &existing)
	if err == nil {
		return req, nil
	}
	if !k8errors.IsNotFound(err) {
		return reconcile.Request{}, err
	}

	scna := &v1alpha1.StorageClassNodeAvailability{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				v1alpha1.NodeNameLabel:         nodeName,
				v1alpha1.StorageClassNameLabel: storageClassName,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: corev1.SchemeGroupVersion.String(),
					Kind:       "Node",
					Name:       nodeName,
					UID:        nodeUID,
				},
			},
		},
		Spec: spec,
	}

	if err := r.client.Create(ctx, scna); err != nil && !k8errors.IsAlreadyExists(err) {
		return reconcile.Request{}, err
	}

	log.Info("Created StorageClassNodeAvailability", "name", name, "nodeName", nodeName, "storageClassName", storageClassName)
	return req, nil
}

// pruneStorageClassOwnerReference drops the StorageClass owner reference that
// a previous version of this controller added alongside the Node one.
//
// Leaving it in place would keep the *mirror* of the bug this controller was
// fixed for: with two owners the garbage collector waits for both, so
// deleting the *node* under such an object would not collect it either, and
// nothing enqueues it afterwards to notice. Pruning here rather than in the
// delete paths means the object's ownership ends up actually correct, so the
// collector handles node removal on its own -- and every existing object gets
// there within one probe cycle.
func (r *storageClassNodeAvailabilityReconciler) pruneStorageClassOwnerReference(
	ctx context.Context,
	scna *v1alpha1.StorageClassNodeAvailability,
) error {
	kept := make([]metav1.OwnerReference, 0, len(scna.OwnerReferences))
	for _, owner := range scna.OwnerReferences {
		if owner.Kind == "StorageClass" && owner.APIVersion == storagev1.SchemeGroupVersion.String() {
			continue
		}
		kept = append(kept, owner)
	}
	if len(kept) == len(scna.OwnerReferences) {
		return nil
	}

	scna.OwnerReferences = kept
	if err := r.client.Update(ctx, scna); err != nil {
		return fmt.Errorf("pruning the StorageClass owner reference from %q: %w", scna.Name, err)
	}

	r.log.Info("Pruned a stale StorageClass owner reference", "name", scna.Name)
	return nil
}

// Reconcile implements reconcile.Reconciler. A status write conflict (the
// agent and the controller update the same objects) is a quiet retry, not an
// error.
func (r *storageClassNodeAvailabilityReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	result, err := r.reconcileObject(ctx, req)
	return reconcileutil.QuietConflict(r.log, result, err)
}

// reconcileObject drives the probe lifecycle for one StorageClassNodeAvailability:
// start a probe pod when one is due, watch it to completion, record the
// result, and schedule the next probe.
func (r *storageClassNodeAvailabilityReconciler) reconcileObject(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("requestName", req.Name)

	var scna v1alpha1.StorageClassNodeAvailability
	if err := r.client.Get(ctx, req.NamespacedName, &scna); err != nil {
		if k8errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, err
	}

	if err := r.pruneStorageClassOwnerReference(ctx, &scna); err != nil {
		return reconcile.Result{}, err
	}

	var storageClass storagev1.StorageClass
	err := r.client.Get(ctx, types.NamespacedName{Name: scna.Spec.StorageClassName}, &storageClass)
	switch {
	case k8errors.IsNotFound(err):
		// Orphaned. Nothing else will remove it: the garbage collector only
		// acts once every owner is gone, and the sole owner is the Node,
		// which is still here (see ensureStorageClassNodeAvailability). Left
		// alone it would sit here forever holding its last probe result --
		// permanently red observability for a StorageClass that no longer
		// exists -- and keep its probe PVC, and hence a real volume on the
		// backend, alive with it.
		log.Info("StorageClass is gone, deleting StorageClassNodeAvailability", "storageClassName", scna.Spec.StorageClassName)
		if err := r.client.Delete(ctx, &scna); err != nil && !k8errors.IsNotFound(err) {
			return reconcile.Result{}, fmt.Errorf("deleting orphaned StorageClassNodeAvailability: %w", err)
		}
		return reconcile.Result{}, nil
	case err != nil:
		return reconcile.Result{}, err
	case isProbeSkipped(&storageClass):
		// skipProbe was set after this object was created. Stop probing, but
		// keep the object: a label flip might get reverted, and unlike the
		// deleted-StorageClass case above the thing it reports on is still
		// there. It goes away with its node, or with its class once that is
		// deleted and the branch above runs.
		return reconcile.Result{}, nil
	}

	if err := r.client.Get(ctx, types.NamespacedName{Name: scna.Spec.NodeName}, &corev1.Node{}); err != nil {
		if k8errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, err
	}

	probeInterval := durationLabelOrDefault(storageClass, v1alpha1.ProbeIntervalLabel, r.probeInterval, log)
	maxProbeDuration := durationLabelOrDefault(storageClass, v1alpha1.MaxProbeDurationLabel, r.maxProbeDuration, log)

	now := time.Now()

	pod, err := r.getProbePod(ctx, scna.Name)
	if err != nil {
		return reconcile.Result{}, err
	}

	if pod == nil {
		if due, remaining := isProbeDue(scna, probeInterval, now); !due {
			return reconcile.Result{RequeueAfter: remaining}, nil
		}
		if err := r.startProbe(ctx, &scna, storageClass, maxProbeDuration, now, log); err != nil {
			if errors.Is(err, errProbePVCDeleting) {
				log.V(1).Info("Probe PVC is still being deleted, waiting")
				return reconcile.Result{RequeueAfter: probePodPollInterval}, nil
			}
			return reconcile.Result{}, err
		}
		return reconcile.Result{RequeueAfter: probePodPollInterval}, nil
	}

	switch pod.Status.Phase {
	case corev1.PodSucceeded:
		return reconcile.Result{RequeueAfter: probeInterval}, r.finishProbe(ctx, &scna, pod, true, v1alpha1.ReadyReason, "", log)
	case corev1.PodFailed:
		return reconcile.Result{RequeueAfter: probeInterval}, r.finishProbe(ctx, &scna, pod, false, v1alpha1.FailureReason, podFailureMessage(pod), log)
	default:
		if probePodOverdue(pod, scna.Status.LastProbeTime, now, maxProbeDuration) {
			message := stalledProbePodMessage(ctx, r.client, r.probeNamespace, pod, maxProbeDuration)
			return reconcile.Result{RequeueAfter: probeInterval}, r.finishProbe(ctx, &scna, pod, false, v1alpha1.UnreachableReason, message, log)
		}
		return reconcile.Result{RequeueAfter: probePodPollInterval}, nil
	}
}

// isProbeDue reports whether enough time has passed since the last attempt
// (regardless of its outcome) to start a new one.
func isProbeDue(scna v1alpha1.StorageClassNodeAvailability, probeInterval time.Duration, now time.Time) (due bool, remaining time.Duration) {
	if scna.Status.LastProbeTime == nil {
		return true, 0
	}
	elapsed := now.Sub(scna.Status.LastProbeTime.Time)
	if elapsed >= probeInterval {
		return true, 0
	}
	return false, probeInterval - elapsed
}

func (r *storageClassNodeAvailabilityReconciler) getProbePod(ctx context.Context, name string) (*corev1.Pod, error) {
	var pod corev1.Pod
	err := r.client.Get(ctx, types.NamespacedName{Name: name, Namespace: r.probeNamespace}, &pod)
	if k8errors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &pod, nil
}

// startProbe ensures the (reused) probe PVC exists, creates the probe pod,
// and records that a probe was just attempted.
func (r *storageClassNodeAvailabilityReconciler) startProbe(
	ctx context.Context,
	scna *v1alpha1.StorageClassNodeAvailability,
	storageClass storagev1.StorageClass,
	maxProbeDuration time.Duration,
	now time.Time,
	log logr.Logger,
) error {
	if err := r.ensureProbePVC(ctx, scna, storageClass); err != nil {
		return fmt.Errorf("ensuring probe PVC: %w", err)
	}

	pod := r.buildProbePod(scna, maxProbeDuration)
	if err := r.client.Create(ctx, pod); err != nil && !k8errors.IsAlreadyExists(err) {
		return fmt.Errorf("creating probe pod: %w", err)
	}

	// A PVC reused from a previous cycle may have bound since this
	// StorageClassNodeAvailability's status was last written.
	r.updateVolumeHandle(ctx, scna, log)

	scna.Status.LastProbeTime = &metav1.Time{Time: now}
	if err := r.client.Status().Update(ctx, scna); err != nil {
		return fmt.Errorf("updating LastProbeTime: %w", err)
	}

	log.Info("Started probe", "nodeName", scna.Spec.NodeName, "storageClassName", scna.Spec.StorageClassName)
	return nil
}

// updateVolumeHandle sets scna.Status.VolumeHandle from the probe PVC's
// bound PersistentVolume, if it has one bound. This is the only
// cross-backend identifier this reconciler has for "which volume actually
// backs this probe" -- useful for an operator correlating a
// StorageClassNodeAvailability with the storage backend's own view of it.
// Left as-is (not cleared) when the PVC isn't bound yet, since a known
// value doesn't get less useful just because a later cycle can't
// re-confirm it immediately.
func (r *storageClassNodeAvailabilityReconciler) updateVolumeHandle(ctx context.Context, scna *v1alpha1.StorageClassNodeAvailability, log logr.Logger) {
	var pvc corev1.PersistentVolumeClaim
	if err := r.client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: r.probeNamespace}, &pvc); err != nil {
		return
	}
	if pvc.Status.Phase != corev1.ClaimBound || pvc.Spec.VolumeName == "" {
		return
	}

	var pv corev1.PersistentVolume
	if err := r.client.Get(ctx, types.NamespacedName{Name: pvc.Spec.VolumeName}, &pv); err != nil {
		log.Error(err, "cannot get bound PersistentVolume", "pvName", pvc.Spec.VolumeName)
		return
	}
	if pv.Spec.CSI == nil {
		return
	}

	scna.Status.VolumeHandle = pv.Spec.CSI.VolumeHandle
}

// probePVCOwnerReference makes the probe PVC a dependent of its
// StorageClassNodeAvailability, the same way buildProbePod already does for
// the probe pod. Without it the PVC -- and the real volume the backend
// provisioned for it -- outlives every object that knows what it was for.
// A cluster-scoped owner for a namespaced dependent is allowed; only the
// reverse is not.
func probePVCOwnerReference(scna *v1alpha1.StorageClassNodeAvailability) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: v1alpha1.SchemeGroupVersion.String(),
		Kind:       "StorageClassNodeAvailability",
		Name:       scna.Name,
		UID:        scna.UID,
	}
}

// adoptProbePVC backfills probePVCOwnerReference onto a probe PVC created
// before this controller set one. These PVCs are reused across probe cycles
// indefinitely, so without a backfill an upgraded controller would keep
// leaking exactly the PVCs that already exist -- every one of them, on every
// cluster running the previous version.
func (r *storageClassNodeAvailabilityReconciler) adoptProbePVC(
	ctx context.Context,
	scna *v1alpha1.StorageClassNodeAvailability,
	pvc *corev1.PersistentVolumeClaim,
) error {
	want := probePVCOwnerReference(scna)
	for _, owner := range pvc.OwnerReferences {
		if owner.UID == want.UID {
			return nil
		}
	}

	pvc.OwnerReferences = append(pvc.OwnerReferences, want)
	if err := r.client.Update(ctx, pvc); err != nil {
		return fmt.Errorf("adopting probe PVC %q: %w", pvc.Name, err)
	}

	r.log.Info("Adopted a probe PVC that had no owner reference", "pvcName", pvc.Name)
	return nil
}

// ensureProbePVC creates the PVC used to probe (scna.Spec.NodeName,
// scna.Spec.StorageClassName) if it doesn't exist yet. It is deliberately
// left alone between probe cycles otherwise (not deleted or recreated just
// because it's still Pending): for a volumeBindingMode: WaitForFirstConsumer
// StorageClass -- the common case -- the PVC binds to whichever node its
// first consumer pod lands on, and stays pinned there, which is exactly the
// property this reconciler wants (probe pods for this object are always
// scheduled on the same node anyway). The one exception is a PVC stuck
// Pending past probePVCPendingTimeout, recreated below.
func (r *storageClassNodeAvailabilityReconciler) ensureProbePVC(ctx context.Context, scna *v1alpha1.StorageClassNodeAvailability, storageClass storagev1.StorageClass) error {
	var existing corev1.PersistentVolumeClaim
	err := r.client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: r.probeNamespace}, &existing)
	if err == nil {
		if existing.DeletionTimestamp != nil {
			return errProbePVCDeleting
		}
		if existing.Status.Phase != corev1.ClaimPending || time.Since(existing.CreationTimestamp.Time) < r.probePVCPendingTimeout {
			return r.adoptProbePVC(ctx, scna, &existing)
		}
		// A PVC this old and still Pending isn't "waiting for its first
		// consumer" (startProbe creates that consumer pod every single
		// cycle) -- it's stuck. Seen live: an external-provisioner crash
		// mid-request (an apiserver connection blip) left its in-flight
		// PVC Pending indefinitely even after the provisioner itself
		// recovered, since nothing ever resubmitted that one request.
		// Recreating is safe either way: a StorageClass whose backend is
		// genuinely still unavailable just fails the same way again.
		r.log.Info("probe PVC stuck Pending past the timeout, recreating it",
			"pvcName", existing.Name, "storageClassName", storageClass.Name, "age", time.Since(existing.CreationTimestamp.Time))
		if err := r.client.Delete(ctx, &existing); err != nil && !k8errors.IsNotFound(err) {
			return fmt.Errorf("deleting stuck probe PVC %q: %w", existing.Name, err)
		}
	} else if !k8errors.IsNotFound(err) {
		return err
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
			Name:      scna.Name,
			Namespace: r.probeNamespace,
			Labels: map[string]string{
				v1alpha1.NodeNameLabel:         scna.Spec.NodeName,
				v1alpha1.StorageClassNameLabel: storageClass.Name,
			},
			OwnerReferences: []metav1.OwnerReference{probePVCOwnerReference(scna)},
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

	if err := r.client.Create(ctx, pvc); err != nil && !k8errors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

// buildProbePod builds the Pod spec for a single probe attempt. It is pinned
// to the target node via a nodeSelector on the (unique per node)
// kubernetes.io/hostname label, not spec.nodeName: setting spec.nodeName
// directly at creation time bypasses the kube-scheduler entirely, which is
// exactly the mechanism a volumeBindingMode: WaitForFirstConsumer
// StorageClass depends on -- the scheduler's VolumeBinding plugin is what
// stamps volume.kubernetes.io/selected-node onto the PVC as part of binding
// this pod, and that annotation is what tells the CSI provisioner it may
// start provisioning at all. Without it, a WFC PVC sits Pending forever
// regardless of backend health (confirmed live: every WFC probe PVC on
// storage-san-test had no selected-node annotation and no provisioner
// activity at all, while every Immediate-binding class provisioned or
// failed strictly on real backend health). It runs the minimal images/probe
// binary unprivileged, and is bounded by activeDeadlineSeconds as a
// kubelet-enforced backstop -- though the controller's own maxProbeDuration
// check in Reconcile is what actually catches a pod stuck Pending forever,
// since activeDeadlineSeconds only starts counting once a pod is observed
// Running.
func (r *storageClassNodeAvailabilityReconciler) buildProbePod(scna *v1alpha1.StorageClassNodeAvailability, maxProbeDuration time.Duration) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      scna.Name,
			Namespace: r.probeNamespace,
			Labels: map[string]string{
				v1alpha1.NodeNameLabel:         scna.Spec.NodeName,
				v1alpha1.StorageClassNameLabel: scna.Spec.StorageClassName,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: v1alpha1.SchemeGroupVersion.String(),
					Kind:       "StorageClassNodeAvailability",
					Name:       scna.Name,
					UID:        scna.UID,
				},
			},
		},
		Spec: corev1.PodSpec{
			NodeSelector: map[string]string{corev1.LabelHostname: scna.Spec.NodeName},
			// Going through the scheduler (above) means node taints now
			// apply, unlike spec.nodeName's unconditional placement -- this
			// probe's entire point is to test this specific node, so it
			// must still run there even if it's tainted (e.g. a
			// control-plane or storage-dedicated node).
			Tolerations:           []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
			RestartPolicy:         corev1.RestartPolicyNever,
			ActiveDeadlineSeconds: ptr.To(int64(maxProbeDuration.Seconds())),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: ptr.To(true),
				RunAsUser:    ptr.To(int64(probeRunAsUserAndGroup)),
				RunAsGroup:   ptr.To(int64(probeRunAsUserAndGroup)),
				// Without FSGroup, kubelet applies no ownership fixup to the
				// mounted volume at all -- most CSI drivers leave a fresh
				// volume root:root, so the probe's own non-root RunAsUser/
				// RunAsGroup above could never actually write to it. Set to
				// the same value so the volume's group ownership lines up
				// with the process that's about to write into it.
				FSGroup: ptr.To(int64(probeRunAsUserAndGroup)),
				// ensureProbePVC's own comment: the PVC is reused across probe
				// cycles (recreated only if stuck Pending past a timeout, not
				// routinely). OnRootMismatch skips the recursive chown/chmod
				// once the volume root already carries this FSGroup (every
				// ordinary cycle after the first) -- Always (the default)
				// would redo it every single time, needlessly slow for a
				// large or network-backed volume.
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
					// images/probe reports its actual failure reason on stderr, not to
					// /dev/termination-log (the default terminationMessagePath) -- without
					// FallbackToLogsOnError, podFailureMessage can never see it and every
					// real error collapses into the same generic "container exited with
					// code N" wrapper.
					TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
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
							ClaimName: scna.Name,
						},
					},
				},
			},
		},
	}
}

// finishProbe records the outcome of a completed probe pod and deletes it --
// its Succeeded/Failed status has already been read out into the condition,
// and leaving finished pods around indefinitely would just accumulate.
func (r *storageClassNodeAvailabilityReconciler) finishProbe(
	ctx context.Context,
	scna *v1alpha1.StorageClassNodeAvailability,
	pod *corev1.Pod,
	success bool,
	reason, message string,
	log logr.Logger,
) error {
	condition := metav1.Condition{Type: v1alpha1.ReadyCondition, Reason: reason, Message: message}
	if success {
		condition.Status = metav1.ConditionTrue
	} else {
		condition.Status = metav1.ConditionFalse
	}

	conditionChanged := conditions.SetConditionIfChanged(&scna.Status, condition)

	previousVolumeHandle := scna.Status.VolumeHandle
	r.updateVolumeHandle(ctx, scna, log)

	if conditionChanged || scna.Status.VolumeHandle != previousVolumeHandle {
		if err := r.client.Status().Update(ctx, scna); err != nil {
			return fmt.Errorf("updating StorageClassNodeAvailability status: %w", err)
		}
	}

	if err := r.client.Delete(ctx, pod); err != nil && !k8errors.IsNotFound(err) {
		return fmt.Errorf("deleting probe pod: %w", err)
	}

	log.Info("Finished probe", "success", success, "reason", reason, "message", message)
	return nil
}

// podFailureMessage extracts a human-readable reason from a failed probe
// pod for the condition message.
func podFailureMessage(pod *corev1.Pod) string {
	if pod.Status.Message != "" {
		return pod.Status.Message
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			if cs.State.Terminated.Message != "" {
				return cs.State.Terminated.Message
			}
			return fmt.Sprintf("container %q exited with code %d (%s)", cs.Name, cs.State.Terminated.ExitCode, cs.State.Terminated.Reason)
		}
	}
	return "probe pod failed"
}
