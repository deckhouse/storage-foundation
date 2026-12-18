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

package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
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

const controllerName = "storage-class-availability"

type StorageClassAvailabilityReconciler interface {
	reconcile.Reconciler
	HandleStorageClassWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
	HandleNodeWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
	HandleStorageClassNodeAvailabilityWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
}

type storageClassAvailabilityReconciler struct {
	client client.Client
	log    logr.Logger
}

func NewStorageClassAvailabilityReconciler(client client.Client, log logr.Logger) StorageClassAvailabilityReconciler {
	return &storageClassAvailabilityReconciler{
		client: client,
		log:    log,
	}
}

func AddStorageClassAvailabilityReconcilerToManager(mgr manager.Manager) error {
	k8client := mgr.GetClient()
	log := mgr.GetLogger().WithValues("controller", controllerName)
	watchLog := log.V(1)
	reconciler := NewStorageClassAvailabilityReconciler(k8client, log).(*storageClassAvailabilityReconciler)

	return builder.
		ControllerManagedBy(mgr).
		Named(controllerName).
		WatchesMetadata(
			&storagev1.StorageClass{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleStorageClassWatch)).
		Watches(
			&corev1.Node{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleNodeWatch),
			builder.WithPredicates(predicate.Funcs{
				CreateFunc: func(_ event.CreateEvent) bool {
					log := watchLog.WithValues("watch", "Node", "event", "Create")
					log.Info("Node created event")
					return true
				},
				UpdateFunc: func(_ event.UpdateEvent) bool {
					// Ignore update events
					return false
				},
				DeleteFunc: func(_ event.DeleteEvent) bool {
					log := watchLog.WithValues("watch", "Node", "event", "Delete")
					log.Info("Node deleted event")
					return true
				},
				GenericFunc: func(_ event.GenericEvent) bool {
					// Ignore generic events
					return false
				},
			})).
		Watches(
			&v1alpha1.StorageClassNodeAvailability{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleStorageClassNodeAvailabilityWatch)).
		// The volume lifecycle check writes its conditions to the same
		// object; Ready aggregates them, so re-evaluate when they change.
		Watches(
			&v1alpha1.StorageClassAvailability{},
			handler.EnqueueRequestsFromMapFunc(func(_ context.Context, object client.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: object.GetName()}}}
			}),
			builder.WithPredicates(predicate.Funcs{
				CreateFunc:  func(event.CreateEvent) bool { return false },
				DeleteFunc:  func(event.DeleteEvent) bool { return false },
				GenericFunc: func(event.GenericEvent) bool { return false },
				UpdateFunc:  lifecycleConditionsChanged,
			})).
		Complete(reconciler)
}

// HandleStorageClassWatch handles watch events for StorageClass resources
func (s *storageClassAvailabilityReconciler) HandleStorageClassWatch(_ context.Context, object client.Object) (result []reconcile.Request) {
	log := s.log.V(1).WithValues("watch", "StorageClass")

	// Check if object is nil and perform type conversion
	obj, ok := convertAndCheckObject[*metav1.PartialObjectMetadata](object, "StorageClass", log)
	if !ok {
		return
	}

	if obj.Name == "" {
		log.Info("Name is empty. Return")
		return
	}

	log.Info("Enqueueing reconcile", "storageClassName", obj.Name)
	result = append(result, reconcile.Request{
		NamespacedName: types.NamespacedName{
			Name: obj.Name,
		},
	})

	return result
}

// HandleNodeWatch handles watch events for Node resources
func (s *storageClassAvailabilityReconciler) HandleNodeWatch(ctx context.Context, _ client.Object) (result []reconcile.Request) {
	log := s.log.V(1).WithValues("watch", "Node")
	log.Info("Adding all the storage classes")

	var storageClassList storagev1.StorageClassList
	err := s.client.List(ctx, &storageClassList)
	if err != nil {
		log.Error(err, "cannot list StorageClass")
		return
	}

	for _, storageClass := range storageClassList.Items {
		log.Info("Enqueueing reconcile", "storageClassName", storageClass.Name)
		result = append(result, reconcile.Request{
			NamespacedName: types.NamespacedName{
				Name: storageClass.Name,
			},
		})
	}

	return result
}

// HandleStorageClassNodeAvailabilityWatch handles watch events for StorageClassNodeAvailability resources
func (s *storageClassAvailabilityReconciler) HandleStorageClassNodeAvailabilityWatch(_ context.Context, object client.Object) (result []reconcile.Request) {
	log := s.log.V(1).WithValues("watch", "StorageClassNodeAvailability")

	// Check if object is nil and perform type conversion
	obj, ok := convertAndCheckObject[*v1alpha1.StorageClassNodeAvailability](object, "StorageClassNodeAvailability", log)
	if !ok {
		return
	}

	if obj.Spec.StorageClassName == "" {
		log.Info("Name is empty. Return")
		return
	}

	log.Info("Enqueueing reconcile", "storageClassName", obj.Spec.StorageClassName)
	result = append(result, reconcile.Request{
		NamespacedName: types.NamespacedName{
			Name: obj.Spec.StorageClassName,
		},
	})

	return result
}

// deleteStorageClassAvailability removes the StorageClassAvailability for a
// StorageClass that no longer exists. Absent is success: the point is that
// nothing is left reporting on a class that is gone.
func (s *storageClassAvailabilityReconciler) deleteStorageClassAvailability(
	ctx context.Context,
	name string,
	log logr.Logger,
) (reconcile.Result, error) {
	storageClassAvailability := v1alpha1.StorageClassAvailability{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := s.client.Delete(ctx, &storageClassAvailability); err != nil {
		if k8errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		log.Error(err, "cannot delete StorageClassAvailability")
		return reconcile.Result{}, err
	}

	log.Info("StorageClass is gone, deleted its StorageClassAvailability")
	return reconcile.Result{}, nil
}

// Reconcile implements reconcile.Reconciler. A status write conflict (the
// agent and the controller update the same objects) is a quiet retry, not an
// error.
func (s *storageClassAvailabilityReconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	result, err := s.reconcileObject(ctx, request)
	return reconcileutil.QuietConflict(s.log, result, err)
}

// reconcileObject does the work of Reconcile.
func (s *storageClassAvailabilityReconciler) reconcileObject(
	ctx context.Context,
	request reconcile.Request,
) (result reconcile.Result, err error) {
	log := s.log.WithValues("requestName", request.Name)
	log.Info("Reconciling")

	var storageClass storagev1.StorageClass
	getErr := s.client.Get(ctx, types.NamespacedName{Name: request.Name}, &storageClass)
	switch {
	case k8errors.IsNotFound(getErr):
		// The StorageClass this object summarizes is gone. Nothing else
		// removes it -- StorageClassAvailability used to be created with no
		// owner reference at all -- so it would sit here reporting Unknown
		// forever. Observed live on storage-san-test: two deleted
		// StorageClasses left two StorageClassAvailability objects stuck at
		// AvailableOnNodes=Unknown.
		return s.deleteStorageClassAvailability(ctx, request.Name, log)
	case getErr != nil:
		log.Error(getErr, "cannot get StorageClass")
		return result, getErr
	}

	if isProbeSkipped(&storageClass) {
		// Excluded from active probes: no per-node results will ever
		// arrive, so the summary would be Unknown forever.
		return s.deleteStorageClassAvailability(ctx, request.Name, log)
	}

	storageClassNodeAvailabilityList := v1alpha1.StorageClassNodeAvailabilityList{}
	err = s.client.List(
		ctx,
		&storageClassNodeAvailabilityList,
		client.MatchingLabels{v1alpha1.StorageClassNameLabel: request.Name},
	)
	if err != nil {
		log.Error(err, "cannot list StorageClassNodeAvailability")
		return
	}

	nodeAvailability := make(map[string]bool, len(storageClassNodeAvailabilityList.Items))
	for _, storageClassNodeAvailability := range storageClassNodeAvailabilityList.Items {
		log := log.WithValues(
			"storageClassNodeAvailabilityName", storageClassNodeAvailability.Name,
			"storageClassNodeAvailabilityNodeName", storageClassNodeAvailability.Spec.NodeName,
			"storageClassNodeAvailabilityStorageClassName", storageClassNodeAvailability.Spec.StorageClassName,
		)
		log.V(2).Info("")

		if storageClassNodeAvailability.Spec.StorageClassName != request.Name {
			log.V(1).Info("storage class name doesn't match label. Skipping")
			continue
		}

		switch {
		case conditions.IsTrue(&storageClassNodeAvailability.Status, v1alpha1.ReadyCondition):
			nodeAvailability[storageClassNodeAvailability.Spec.NodeName] = true
		case conditions.IsFalse(&storageClassNodeAvailability.Status, v1alpha1.ReadyCondition):
			nodeAvailability[storageClassNodeAvailability.Spec.NodeName] = false
		}
	}

	var nodeList corev1.NodeList
	err = s.client.List(ctx, &nodeList)
	if err != nil {
		log.Error(err, "cannot list StorageClass")
		return
	}

	unknownNodes := make([]string, 0, len(nodeList.Items))
	failedNodes := make([]string, 0, len(nodeList.Items))
	availableNodes := make([]string, 0, len(nodeList.Items))
	for _, node := range nodeList.Items {
		log := log.WithValues("nodeName", node.Name)
		available, known := nodeAvailability[node.Name]
		switch {
		case !known:
			unknownNodes = append(unknownNodes, node.Name)
			log.V(1).Info("Node availability is unknown")
			continue
		case !available:
			failedNodes = append(failedNodes, node.Name)
			log.V(1).Info("Node is not available")
		default:
			availableNodes = append(availableNodes, node.Name)
			log.V(1).Info("Node is available")
		}
	}

	var storageClassAvailability v1alpha1.StorageClassAvailability
	err = s.client.Get(ctx, types.NamespacedName{Name: request.Name}, &storageClassAvailability)
	needCreate := false
	if k8errors.IsNotFound(err) {
		needCreate = true
		storageClassAvailability = v1alpha1.StorageClassAvailability{
			ObjectMeta: metav1.ObjectMeta{
				Name: request.Name,
				// Single owner, so the garbage collector's "delete once every
				// owner is gone" rule reduces to what is wanted here: this
				// object exists only to summarize that StorageClass. The
				// explicit deletion above still carries the case where the
				// class was deleted before an upgraded controller ever
				// stamped this reference.
				OwnerReferences: []metav1.OwnerReference{
					{
						APIVersion: storagev1.SchemeGroupVersion.String(),
						Kind:       "StorageClass",
						Name:       storageClass.Name,
						UID:        storageClass.UID,
					},
				},
			},
			Spec: v1alpha1.StorageClassAvailabilitySpec{
				StorageClassName: request.Name,
			},
		}
	} else if err != nil {
		log.Error(err, "cannot get StorageClassAvailability")
		return
	}

	someNodeCondition := func() (allNodeCondition metav1.Condition) {
		allNodeCondition.Type = v1alpha1.StorageClassAvailableOnAllNodesCondition
		switch {
		case len(failedNodes) > 0:
			allNodeCondition.Status = metav1.ConditionFalse
			allNodeCondition.Reason = v1alpha1.FailureReason
		case len(unknownNodes) > 0:
			allNodeCondition.Status = metav1.ConditionUnknown
			allNodeCondition.Reason = v1alpha1.UnreachableReason
		default:
			allNodeCondition.Status = metav1.ConditionTrue
			allNodeCondition.Reason = v1alpha1.ReadyReason
		}
		return
	}()
	allNodeCondition := func() (someNodeCondition metav1.Condition) {
		someNodeCondition.Type = v1alpha1.StorageClassAvailableOnSomeNodesCondition
		switch {
		case len(availableNodes) > 0:
			someNodeCondition.Status = metav1.ConditionTrue
			someNodeCondition.Reason = v1alpha1.ReadyReason
		case len(unknownNodes) > 0:
			someNodeCondition.Status = metav1.ConditionUnknown
			someNodeCondition.Reason = v1alpha1.UnreachableReason
		default:
			someNodeCondition.Status = metav1.ConditionFalse
			someNodeCondition.Reason = v1alpha1.FailureReason
		}
		return
	}()

	if needCreate {
		err = s.client.Create(ctx, &storageClassAvailability)
		if err != nil {
			log.Error(err, "cannot create StorageClassAvailability")
			return
		}
	}

	statusChanged := conditions.SetConditionIfChanged(&storageClassAvailability.Status, someNodeCondition)

	if conditions.SetConditionIfChanged(&storageClassAvailability.Status, allNodeCondition) {
		statusChanged = true
	}

	readyCondition := buildStorageClassReadyCondition(
		&storageClassAvailability.Status, len(availableNodes), failedNodes, unknownNodes)
	if conditions.SetConditionIfChanged(&storageClassAvailability.Status, readyCondition) {
		statusChanged = true
	}

	if statusChanged {
		// Update status (for both create and update cases)
		err = s.client.Status().Update(ctx, &storageClassAvailability)
		if err != nil {
			log.Error(err, "cannot update StorageClassAvailability status")
		}
	}

	return
}

// maxListedNodes caps the node names listed in a condition message.
const maxListedNodes = 10

// formatNodes returns the sorted node names, at most maxListedNodes of them,
// followed by "and N more" when the list is cut. The input is not modified.
func formatNodes(nodes []string) string {
	sorted := slices.Clone(nodes)
	slices.Sort(sorted)
	if len(sorted) <= maxListedNodes {
		return strings.Join(sorted, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(sorted[:maxListedNodes], ", "), len(sorted)-maxListedNodes)
}

// buildStorageClassReadyCondition aggregates the StorageClass's availability
// into the Ready condition shown in the printer columns:
//   - False when no node has the class available (and none is undetermined),
//     or when the volume lifecycle check (present only if it is enabled)
//     reports create or delete failing; the message names the failing aspect;
//   - Unknown while no node has reported the class available and some node
//     has not reported yet, or there are no nodes at all;
//   - True when at least one node has the class available and the lifecycle
//     checks are not failing. Nodes where it is not available are listed in
//     the message but do not fail Ready: local or topology-limited classes
//     are legitimately available on a subset of nodes. The strict
//     "all nodes" signal is the StorageClassAvailableOnAllNodes condition.
//
// A lifecycle condition that is absent or Unknown does not block Ready: the
// delete check stays Unknown until a cycle has created something to delete.
func buildStorageClassReadyCondition(status *v1alpha1.StorageClassAvailabilityStatus, availableCount int, failedNodes, unknownNodes []string) metav1.Condition {
	condition := metav1.Condition{Type: v1alpha1.ReadyCondition}
	total := availableCount + len(failedNodes) + len(unknownNodes)

	if availableCount == 0 && len(failedNodes) > 0 && len(unknownNodes) == 0 {
		condition.Status = metav1.ConditionFalse
		condition.Reason = v1alpha1.FailureReason
		condition.Message = fmt.Sprintf("StorageClass is not available on any node: %s", formatNodes(failedNodes))
		return condition
	}

	for _, check := range []struct{ conditionType, aspect string }{
		{v1alpha1.CreateVolumeAvailableCondition, "volume creation"},
		{v1alpha1.DeleteVolumeAvailableCondition, "volume deletion"},
	} {
		if conditions.IsFalse(status, check.conditionType) {
			condition.Status = metav1.ConditionFalse
			condition.Reason = v1alpha1.FailureReason
			condition.Message = fmt.Sprintf("%s check is failing (%s condition is False)", check.aspect, check.conditionType)
			if c := conditions.Get(status, check.conditionType); c != nil && c.Message != "" {
				condition.Message += ": " + c.Message
			}
			return condition
		}
	}

	if availableCount == 0 {
		condition.Status = metav1.ConditionUnknown
		condition.Reason = v1alpha1.PendingReason
		if len(unknownNodes) > 0 {
			condition.Message = fmt.Sprintf("StorageClass availability is not yet determined on nodes: %s", formatNodes(unknownNodes))
		} else {
			condition.Message = "There are no nodes to determine StorageClass availability on"
		}
		return condition
	}

	condition.Status = metav1.ConditionTrue
	condition.Reason = v1alpha1.ReadyReason
	condition.Message = fmt.Sprintf("StorageClass is available on %d of %d nodes", availableCount, total)
	if len(failedNodes) > 0 {
		condition.Message += fmt.Sprintf("; not available on: %s", formatNodes(failedNodes))
	}
	if len(unknownNodes) > 0 {
		condition.Message += fmt.Sprintf("; not yet determined on: %s", formatNodes(unknownNodes))
	}
	return condition
}

// lifecycleConditionsChanged reports whether the status, reason or message of the volume
// lifecycle conditions differs between the old and new object.
func lifecycleConditionsChanged(e event.UpdateEvent) bool {
	oldSCA, okOld := e.ObjectOld.(*v1alpha1.StorageClassAvailability)
	newSCA, okNew := e.ObjectNew.(*v1alpha1.StorageClassAvailability)
	if !okOld || !okNew {
		return false
	}
	for _, conditionType := range []string{v1alpha1.CreateVolumeAvailableCondition, v1alpha1.DeleteVolumeAvailableCondition} {
		oldCondition, newCondition := conditions.Get(&oldSCA.Status, conditionType), conditions.Get(&newSCA.Status, conditionType)
		if (oldCondition == nil) != (newCondition == nil) {
			return true
		}
		if oldCondition != nil && (oldCondition.Status != newCondition.Status ||
			oldCondition.Reason != newCondition.Reason ||
			oldCondition.Message != newCondition.Message) {
			return true
		}
	}
	return false
}
