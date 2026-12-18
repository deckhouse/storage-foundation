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

	virtapi "github.com/deckhouse/virtualization/api/core/v1alpha2" // cspell:ignore virtapi
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	volumehelpers "k8s.io/component-helpers/storage/volume"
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

const ProcessVirtualDiskMounts = false
const vaaControllerName = "volume-attachment-availability"

var volumeAttachmentGVK = schema.GroupVersionKind{
	Group:   "storage.k8s.io",
	Version: "v1",
	Kind:    "VolumeAttachment",
}

type volumeAttachmentAvailabilityReconciler struct {
	client client.Client
	log    logr.Logger
}

type VolumeAttachmentAvailabilityReconciler interface {
	reconcile.Reconciler

	HandlePersistentVolumeClaimWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
	HandleVirtualMachineWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
	HandleVirtualDiskWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
	HandleVolumeAttachmentWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
	HandlePersistentVolumeWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
	HandleNodeWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
	HandleCSIDriverWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
}

var _ VolumeAttachmentAvailabilityReconciler = (*volumeAttachmentAvailabilityReconciler)(nil)

// NewVolumeAttachmentAvailabilityReconciler creates a new reconciler for VolumeAttachmentAvailability resources.
// It takes a Kubernetes client and logger as parameters and returns a VolumeAttachmentAvailabilityReconciler.
func NewVolumeAttachmentAvailabilityReconciler(
	client client.Client,
	log logr.Logger,
) VolumeAttachmentAvailabilityReconciler {
	return &volumeAttachmentAvailabilityReconciler{
		client: client,
		log:    log,
	}
}

// AddVolumeAttachmentAvailabilityReconcilerToManager adds the VolumeAttachmentAvailability reconciler to the manager.
// It configures the reconciler to watch VolumeAttachmentAvailability resources and handle reconciliation.
//
// It creates the VAA if it actively used on node. There are two cases:
//
//  1. VolumeAttachment.Status.Attached
//
//     - VAA{nodeName: VolumeAttachment.Spec.NodeName, pvName: VolumeAttachment.Spec.Source.PersistentVolumeName}
//
//  2. VirtualMachine.Status.BlockDeviceRefs[].Attached:
//
//     - VirtualMachine.Status.BlockDeviceRef => VirtualDisk{Name: blockDeviceRef.Name, Namespace: virtualMachine.Namespace}
//
//     - VirtualDisk.Status.Target.PersistentVolumeClaim => PVC{Namespace: virtualMachine.Namespace, VirtualDisk.Status.Target.PersistentVolumeClaim}
//
//     - VAA{nodeName: VirtualMachine.Status.Node, pvName: PVC.Spec.VolumeName}
//
// There is a shortcut we can use VirtualMachineBlockDeviceAttachment:
//
//   - Labeled by virtualMachineDiskName and virtualMachineName
//
//   - VirtualMachineBlockDeviceAttachment.Status.Phase == 'Attached'
func AddVolumeAttachmentAvailabilityReconcilerToManager(mgr manager.Manager) error {
	k8client := mgr.GetClient()
	log := mgr.GetLogger().WithValues("controller", vaaControllerName)
	reconciler := NewVolumeAttachmentAvailabilityReconciler(k8client, log)

	b := builder.
		ControllerManagedBy(mgr).
		Named(vaaControllerName).
		For(&v1alpha1.VolumeAttachmentAvailability{}).
		Watches(
			&storagev1.VolumeAttachment{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleVolumeAttachmentWatch),
		).
		Watches(
			&corev1.PersistentVolume{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandlePersistentVolumeWatch),
			builder.WithPredicates(predicate.NewPredicateFuncs(func(object client.Object) bool {
				pv := object.(*corev1.PersistentVolume)
				return pv.Name != ""
			}))).
		Watches(
			&storagev1.CSIDriver{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleCSIDriverWatch),
			builder.WithPredicates(csiDriverWatchPredicate)).
		Watches(
			&corev1.Node{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleNodeWatch),
			builder.WithPredicates(predicate.Funcs{
				CreateFunc: func(_ event.CreateEvent) bool {
					// Only watch for specific node events if needed
					return true
				},
				UpdateFunc: func(_ event.UpdateEvent) bool {
					// Watch for node updates (like deletion timestamp)
					return false
				},
				DeleteFunc: func(_ event.DeleteEvent) bool {
					// Watch for node deletions
					return true
				},
				GenericFunc: func(_ event.GenericEvent) bool {
					// Ignore generic events
					return false
				},
			}))

	if ProcessVirtualDiskMounts {
		b = b.Watches(
			&corev1.PersistentVolumeClaim{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandlePersistentVolumeClaimWatch),
		).
			Watches(
				&virtapi.VirtualMachine{},
				handler.EnqueueRequestsFromMapFunc(reconciler.HandleVirtualMachineWatch),
			).
			Watches(
				&virtapi.VirtualDisk{},
				handler.EnqueueRequestsFromMapFunc(reconciler.HandleVirtualDiskWatch),
			)
	}

	return b.Complete(reconciler)
}

// Reconcile implements reconcile.Reconciler. A status write conflict (the
// agent and the controller update the same objects) is a quiet retry, not an
// error.
func (v *volumeAttachmentAvailabilityReconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	result, err := v.reconcileObject(ctx, request)
	return reconcileutil.QuietConflict(v.log, result, err)
}

// reconcileObject does the work of Reconcile.
// It reconciles VolumeAttachmentAvailability resources by updating their Ready condition
// based on volume attachment and mounting status.
//
//nolint:unparam // keeps the reconcile.Reconciler result so Reconcile can pass it through QuietConflict
func (v *volumeAttachmentAvailabilityReconciler) reconcileObject(
	ctx context.Context,
	request reconcile.Request,
) (result reconcile.Result, err error) {
	log := v.log.WithValues("requestName", request.Name, "requestNamespace", request.Namespace)
	log.Info("Reconciling VolumeAttachmentAvailability")

	var vaa v1alpha1.VolumeAttachmentAvailability
	err = v.client.Get(ctx, request.NamespacedName, &vaa)
	if err != nil {
		if client.IgnoreNotFound(err) != nil {
			log.Error(err, "unable to fetch VolumeAttachmentAvailability")
			return reconcile.Result{}, err
		}
		// Object not found, return without error
		return reconcile.Result{}, nil
	}

	// Check if VAA has valid persistent volume name
	if vaa.Spec.PersistentVolumeName == "" {
		log.Info("VAA has empty persistent volume name, deleting invalid VAA resource")
		err = v.client.Delete(ctx, &vaa)
		if err != nil && !k8errors.IsNotFound(err) {
			log.Error(err, "failed to delete VAA resource with empty persistent volume name")
			return reconcile.Result{}, err
		}
		log.Info("Successfully deleted VAA resource with empty persistent volume name")
		return reconcile.Result{}, nil
	}

	// Check if VAA has valid node name
	if vaa.Spec.NodeName == "" {
		log.Info("VAA has empty node name, deleting invalid VAA resource")
		err = v.client.Delete(ctx, &vaa)
		if err != nil && !k8errors.IsNotFound(err) {
			log.Error(err, "failed to delete VAA resource with empty node name")
			return reconcile.Result{}, err
		}
		log.Info("Successfully deleted VAA resource with empty node name")
		return reconcile.Result{}, nil
	}

	// Check if the node is being deleted
	var node corev1.Node
	err = v.client.Get(ctx, types.NamespacedName{Name: vaa.Spec.NodeName}, &node)
	if k8errors.IsNotFound(err) {
		// Node not found or being deleted - delete VAA
		log.Info("Node not found, deleting VAA resource",
			"nodeName", vaa.Spec.NodeName)
		err = v.client.Delete(ctx, &vaa)
		if err != nil && !k8errors.IsNotFound(err) {
			log.Error(err, "failed to delete VAA resource during node deletion")
			return reconcile.Result{}, err
		}
		log.Info("Successfully deleted VAA resource during node deletion")
		return reconcile.Result{}, nil
	} else if err != nil {
		log.Error(err, "cannot get node", "nodeName", vaa.Spec.NodeName)
		return reconcile.Result{}, err
	}

	// Check if the PersistentVolume is being deleted
	var pv corev1.PersistentVolume
	err = v.client.Get(ctx, types.NamespacedName{Name: vaa.Spec.PersistentVolumeName}, &pv)
	if k8errors.IsNotFound(err) {
		// PV not found or being deleted - delete VAA
		log.Info("PersistentVolume not found, deleting VAA resource",
			"pvName", vaa.Spec.PersistentVolumeName)
		err = v.client.Delete(ctx, &vaa)
		if err != nil && !k8errors.IsNotFound(err) {
			log.Error(err, "failed to delete VAA resource during PersistentVolume deletion")
			return reconcile.Result{}, err
		}
		log.Info("Successfully deleted VAA resource during PersistentVolume deletion")
		return reconcile.Result{}, nil
	} else if err != nil {
		log.Error(err, "cannot get PersistentVolume", "pvName", vaa.Spec.PersistentVolumeName)
		return reconcile.Result{}, err
	}

	// A volume whose driver needs no attach step (CSIDriver.attachRequired=false)
	// and a volume that is not CSI at all (local path, hostPath, NFS) never get a
	// VolumeAttachment, so the mount observed by the agent is the only signal.
	attachRequired, err := v.isAttachRequired(ctx, &pv)
	if err != nil {
		log.Error(err, "cannot determine whether the volume needs an attachment", "pvName", pv.Name)
		return reconcile.Result{}, err
	}

	isAttached := true
	if attachRequired {
		isAttached, err = v.isVolumeAttachedOnNode(ctx, vaa.Spec.PersistentVolumeName, vaa.Spec.NodeName, log)
		if err != nil {
			log.Error(err, "cannot check Virtualization Attachment status for VAA cleanup")
			return reconcile.Result{}, err
		}
	}

	// Only delete VAA if the volume is not attached (or, without an attach step,
	// the agent has scanned the mounts and found none) AND no mounted condition.
	// This allows VAAs with mounted conditions to remain even if not attached (for visibility).
	// Without an attach step an unknown mount state keeps the VAA: the agent
	// has not scanned yet, which says nothing about the volume being unused.
	if (attachRequired && !isAttached && !conditions.IsTrue(&vaa.Status, v1alpha1.MountedCondition)) ||
		(!attachRequired && conditions.IsFalse(&vaa.Status, v1alpha1.MountedCondition)) {
		// No attached VolumeAttachment and no mounted condition - delete VAA
		log.Info("Volume is neither attached nor mounted, deleting VAA resource",
			"pvName", vaa.Spec.PersistentVolumeName,
			"nodeName", vaa.Spec.NodeName,
			"attachRequired", attachRequired)
		err = v.client.Delete(ctx, &vaa)
		if err != nil && !k8errors.IsNotFound(err) {
			log.Error(err, "failed to delete VAA resource when the volume is neither attached nor mounted")
			return reconcile.Result{}, err
		}
		log.Info("Successfully deleted VAA resource when the volume is neither attached nor mounted")
		return reconcile.Result{}, nil
	}

	statusChanged := conditions.SetConditionIfChanged(&vaa.Status, v.createActiveVAAReadyCondition(&vaa.Status, isAttached, log))
	// Update the Ready condition based on other conditions

	// Update PVC reference from PV ClaimRef
	if v.updatePVClaimRef(&vaa.Status, &pv, log) {
		statusChanged = true
	}

	// Define all known condition types
	allKnownConditions := []string{
		v1alpha1.ReadyCondition,
		v1alpha1.StorageBackendReadyCondition,
		v1alpha1.MountReadyCondition,
		v1alpha1.MountedCondition,
		v1alpha1.MountWritableCondition,
		v1alpha1.VolumeSpaceAvailableCondition,
		// v1alpha1.CreateVolumeAvailableCondition,
		// v1alpha1.DeleteVolumeAvailableCondition,
		// v1alpha1.StorageClassAvailableOnSomeNodesCondition,
		// v1alpha1.StorageClassAvailableOnAllNodesCondition,
	}

	// Remove unknown conditions and log warnings
	if v.removeUnknownConditions(&vaa.Status, allKnownConditions, log) {
		statusChanged = true
	}

	// Update attachments status field with currently attached resources
	attachmentsChanged, err := v.updateAttachments(ctx, &vaa.Status, vaa.Spec.PersistentVolumeName, vaa.Spec.NodeName, log)
	if err != nil {
		log.Error(err, "failed to update attachments")
		return reconcile.Result{}, err
	}
	if attachmentsChanged {
		statusChanged = true
	}

	// Update labels to ensure they are current
	labelsChanged := vaa.UpdateLabels()
	log.V(1).Info("Label update check", "labelsChanged", labelsChanged)

	if statusChanged {
		log.V(1).Info("Status changed, updating")
		// Update the VAA status
		err = v.client.Status().Update(ctx, &vaa)
		if err != nil {
			log.Error(err, "failed to update VAA status")
			return reconcile.Result{}, err
		}
	} else {
		log.V(1).Info("Status is not changed")
	}

	// Update metadata if labels changed
	if labelsChanged {
		log.V(1).Info("Metadata changed, updating", "labelsChanged", labelsChanged)
		err = v.client.Update(ctx, &vaa)
		if err != nil {
			log.Error(err, "failed to update VAA metadata")
			return reconcile.Result{}, err
		}
	} else {
		log.V(1).Info("Metadata is not changed")
	}

	log.Info("Successfully reconciled VolumeAttachmentAvailability")
	return reconcile.Result{}, nil
}

// createActiveVAAReadyCondition updates the Ready condition for active VAAs (those with attached VolumeAttachment or mounted condition)
func (v *volumeAttachmentAvailabilityReconciler) createActiveVAAReadyCondition(
	vaaStatus *v1alpha1.VolumeAttachmentAvailabilityStatus,
	isAttached bool,
	log logr.Logger,
) metav1.Condition {
	// Use the passed attachment status to determine Ready condition

	readyCondition := metav1.Condition{
		Type: v1alpha1.ReadyCondition,
	}
	// Handle cases where volume is not attached
	if !isAttached {
		if conditions.IsTrue(vaaStatus, v1alpha1.MountedCondition) {
			// Volume is mounted but not attached - this is an inconsistent state, Ready should be Unknown
			log.Info("Inconsistent state: volume is mounted but not attached")
			readyCondition.Status = metav1.ConditionUnknown
			readyCondition.Reason = v1alpha1.PendingReason
			readyCondition.Message = "Volume is mounted but not attached - inconsistent state"
			return readyCondition
		}
		// Volume is not attached and not mounted (or mounted status unknown)
		log.V(1).Info("Volume is not attached")
		readyCondition.Status = metav1.ConditionUnknown
		readyCondition.Reason = v1alpha1.PendingReason
		readyCondition.Message = "Volume is not attached"
		return readyCondition
	}

	// Volume is attached, check mounted condition
	if !conditions.IsTrue(vaaStatus, v1alpha1.MountedCondition) {
		if conditions.IsFalse(vaaStatus, v1alpha1.MountedCondition) {
			log.V(1).Info("Volume is attached but not mounted")
			readyCondition.Status = metav1.ConditionFalse
			readyCondition.Reason = v1alpha1.PendingReason
			readyCondition.Message = "Volume is attached but not mounted"
			return readyCondition
		}

		log.V(1).Info("Volume is attached but mounting status is unknown")

		readyCondition.Status = metav1.ConditionUnknown
		readyCondition.Reason = v1alpha1.PendingReason
		readyCondition.Message = "Volume is not yet mounted on this node"
		return readyCondition
	}

	// Define the conditions that contribute to the Ready status
	// These are the conditions that the agent processes
	contributingConditions := []string{
		v1alpha1.StorageBackendReadyCondition,
	}
	optionalContributingConditions := []string{
		v1alpha1.MountReadyCondition,
		v1alpha1.MountWritableCondition,
		v1alpha1.VolumeSpaceAvailableCondition,
	}

	// Check if we have any contributing conditions
	hasContributingConditions := false
	allTrue := true
	anyFalse := false

	for _, conditionType := range contributingConditions {
		if condition := conditions.Get(vaaStatus, conditionType); condition != nil {
			hasContributingConditions = true
			switch condition.Status {
			case metav1.ConditionTrue:
				// Continue checking other conditions
			case metav1.ConditionFalse:
				allTrue = false
				anyFalse = true
			case metav1.ConditionUnknown:
				allTrue = false
			}
		}
	}

	for _, conditionType := range optionalContributingConditions {
		if condition := conditions.Get(vaaStatus, conditionType); condition != nil {
			switch condition.Status {
			case metav1.ConditionTrue:
				// Continue checking other conditions
			case metav1.ConditionFalse:
				allTrue = false
				anyFalse = true
			case metav1.ConditionUnknown:
				// It's optional, so it's fine if it's missing
			}
		}
	}

	// Determine Ready status based on contributing conditions
	switch {
	case !hasContributingConditions:
		// No contributing conditions found, set to Unknown
		readyCondition.Status = metav1.ConditionUnknown
		readyCondition.Reason = v1alpha1.PendingReason
		readyCondition.Message = "No contributing conditions found"
	case anyFalse:
		// At least one condition is False, Ready is False
		readyCondition.Status = metav1.ConditionFalse
		readyCondition.Reason = v1alpha1.PendingReason
		readyCondition.Message = "One or more contributing conditions are not ready"
	case allTrue:
		// All conditions are True, Ready is True
		readyCondition.Status = metav1.ConditionTrue
		readyCondition.Reason = v1alpha1.ReadyReason
		readyCondition.Message = "All contributing conditions are ready"
	default:
		// Mixed state (some Unknown, some True), Ready is Unknown
		readyCondition.Status = metav1.ConditionUnknown
		readyCondition.Reason = v1alpha1.PendingReason
		readyCondition.Message = "Some contributing conditions are unknown"
	}

	return readyCondition
}

// csiDriverWatchPredicate lets through the creation and deletion of a CSIDriver
// and a change of its attachRequired, the only field the attach decision reads.
var csiDriverWatchPredicate = predicate.Funcs{
	CreateFunc: func(_ event.CreateEvent) bool { return true },
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldDriver, okOld := e.ObjectOld.(*storagev1.CSIDriver)
		newDriver, okNew := e.ObjectNew.(*storagev1.CSIDriver)
		return okOld && okNew && !ptr.Equal(oldDriver.Spec.AttachRequired, newDriver.Spec.AttachRequired)
	},
	DeleteFunc:  func(_ event.DeleteEvent) bool { return true },
	GenericFunc: func(_ event.GenericEvent) bool { return false },
}

// persistentVolumeCSIDriver returns the CSI driver that serves the volume: the
// driver of a CSI source, or, for an in-tree volume that Kubernetes has handed
// over to CSI migration, the driver named by the migration annotation. It
// returns "" for a volume no CSI driver is known to serve.
func persistentVolumeCSIDriver(pv *corev1.PersistentVolume) string {
	if pv.Spec.CSI != nil {
		return pv.Spec.CSI.Driver
	}
	return pv.Annotations[volumehelpers.AnnMigratedTo]
}

// isAttachRequired tells whether the volume goes through the attach step.
//
// A volume served by a CSI driver (CSI source, or a migrated in-tree volume) is
// decided by its CSIDriver: attachRequired defaults to true, and a driver
// without a CSIDriver object is treated the same way, as Kubernetes does. A
// migrated volume gets a VolumeAttachment like a native CSI one: the
// VolumeAttachment's spec.source.persistentVolumeName is the original PV name
// (its metadata.name is not), which is what the lookup matches.
//
// For a volume no driver is known to serve, only the sources that are
// attach-less by nature (hostPath, local, native NFS) are treated as such; every other
// source, including an in-tree volume whose migration annotation has not been
// set yet, keeps the attach requirement, so a mount alone never makes it Ready.
// Such hostPath, local and NFS volumes only get a VAA when something creates one:
// the agent does not discover them on its own.
//
// A failed lookup is an error, not an answer, so a transient API failure never
// deletes a VAA.
func (v *volumeAttachmentAvailabilityReconciler) isAttachRequired(ctx context.Context, pv *corev1.PersistentVolume) (bool, error) {
	driverName := persistentVolumeCSIDriver(pv)
	if driverName == "" {
		return pv.Spec.HostPath == nil && pv.Spec.Local == nil && pv.Spec.NFS == nil, nil
	}
	var driver storagev1.CSIDriver
	err := v.client.Get(ctx, types.NamespacedName{Name: driverName}, &driver)
	if k8errors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("getting CSIDriver %q: %w", driverName, err)
	}
	return driver.Spec.AttachRequired == nil || *driver.Spec.AttachRequired, nil
}

func (v *volumeAttachmentAvailabilityReconciler) isVolumeAttachedOnNode(
	ctx context.Context,
	pvName, nodeName string,
	log logr.Logger,
) (bool, error) {
	isAttached, err := v.isVolumeAttachedOnNodeByVolumeAttachment(ctx, pvName, nodeName, log)
	if err != nil {
		return false, fmt.Errorf("checking if attached by VolumeAttachment: %w", err)
	}

	if ProcessVirtualDiskMounts && !isAttached {
		isAttached, err = v.isVolumeAttachedOnNodeByVirtualization(ctx, pvName, nodeName, log)
		if err != nil {
			return false, fmt.Errorf("checking if attached by Virtualization: %w", err)
		}
	}
	return isAttached, nil
}

// isVolumeAttachedOnNode checks if the volume is attached to this node via VolumeAttachment
func (v *volumeAttachmentAvailabilityReconciler) isVolumeAttachedOnNodeByVolumeAttachment(
	ctx context.Context,
	pvName, nodeName string,
	log logr.Logger,
) (bool, error) {
	var vaList storagev1.VolumeAttachmentList
	err := v.client.List(ctx, &vaList)
	if err != nil {
		log.Error(err, "cannot list VolumeAttachments")
		return false, err
	}

	for _, va := range vaList.Items {
		// Check if this VolumeAttachment is for our PV
		if va.Spec.Source.PersistentVolumeName != nil &&
			*va.Spec.Source.PersistentVolumeName == pvName &&
			va.Spec.NodeName == nodeName {
			// Only consider attached VolumeAttachments
			if va.Status.Attached {
				return true, nil
			}
		}
	}

	log.V(1).Info("No attached VolumeAttachment found for PV", "pvName", pvName)
	return false, nil
}

// isVolumeAttachedOnNodeByVirtualization checks if the volume is attached to this node via virtualization
func (v *volumeAttachmentAvailabilityReconciler) isVolumeAttachedOnNodeByVirtualization(ctx context.Context, pvName, nodeName string, log logr.Logger) (bool, error) {
	log = log.WithValues("pvName", pvName, "nodeName", nodeName)
	var vmList virtapi.VirtualMachineList
	err := v.client.List(ctx, &vmList)
	if err != nil {
		log.Error(err, "can't list VirtualMachines")
		return false, fmt.Errorf("listing VirtualMachines: %w", err)
	}

	// Remove all from other nodes
	vmList.Items = slices.DeleteFunc(vmList.Items, func(vm virtapi.VirtualMachine) bool {
		return vm.Status.Node != nodeName
	})

	log.V(1).Info("Virtual machine list filtered by node", "virtualMachineCount", len(vmList.Items))

	for _, virtualMachine := range vmList.Items {
		log := log.WithValues("virtualMachine", virtualMachine)
		for _, blockDeviceRef := range virtualMachine.Status.BlockDeviceRefs {
			log := log.WithValues("blockDeviceRef", blockDeviceRef)
			if !blockDeviceRef.Attached {
				log.V(1).Info("Not attached. Skipping")
				continue
			}

			if blockDeviceRef.Kind != virtapi.VirtualDiskKind {
				log.V(1).Info("Unexpected Kind. Skipping")
				continue
			}

			var virtualDisk virtapi.VirtualDisk
			err = v.client.Get(
				ctx,
				types.NamespacedName{Name: blockDeviceRef.Name, Namespace: virtualMachine.Namespace},
				&virtualDisk,
			)
			if err != nil {
				log.Error(err, "can't get VirtualDisk")
				continue
			}
			log = log.WithValues("virtualDisk", virtualDisk)

			var pvc corev1.PersistentVolumeClaim
			err = v.client.Get(ctx, types.NamespacedName{
				Namespace: virtualMachine.Namespace,
				Name:      virtualDisk.Status.Target.PersistentVolumeClaim,
			}, &pvc)
			if err != nil {
				log.Error(err, "can't get PersistentVolumeClaim")
				continue
			}
			log = log.WithValues("pvc", pvc)

			if pvc.Spec.VolumeName == pvName {
				log.V(1).Info("Attachment found by virtualization")
				return true, nil
			}
		}
	}
	log.V(1).Info("No attachment found by Virtualization", "pvName", pvName)
	return false, nil
}

// removeUnknownConditions removes any conditions that are not in the known conditions list and logs warnings
func (v *volumeAttachmentAvailabilityReconciler) removeUnknownConditions(
	vaaStatus *v1alpha1.VolumeAttachmentAvailabilityStatus,
	knownConditions []string,
	log logr.Logger,
) bool {
	// Create a map from the known conditions list for efficient lookup
	knownConditionTypes := make(map[string]bool)
	for _, conditionType := range knownConditions {
		knownConditionTypes[conditionType] = true
	}

	changed := false

	// Use slices.DeleteFunc to remove conditions that are not in the known conditions list
	vaaStatus.Conditions = slices.DeleteFunc(vaaStatus.Conditions, func(condition metav1.Condition) bool {
		// Check if condition type is not in the known conditions list
		if !knownConditionTypes[condition.Type] {
			log.Info("Found unknown condition type, will be removed",
				"conditionType", condition.Type,
				"conditionStatus", condition.Status,
				"conditionReason", condition.Reason,
				"conditionMessage", condition.Message)
			changed = true
			return true
		}

		return false
	})
	return changed
}

// updatePVClaimRef updates the PVCRef field based on the PV's ClaimRef
func (v *volumeAttachmentAvailabilityReconciler) updatePVClaimRef(
	vaaStatus *v1alpha1.VolumeAttachmentAvailabilityStatus,
	pv *corev1.PersistentVolume,
	log logr.Logger,
) bool {
	// Set PVC fields based on PV ClaimRef
	if pv.Spec.ClaimRef != nil {
		if pv.Spec.ClaimRef == vaaStatus.PVCRef {
			return false
		}
		vaaStatus.PVCRef = pv.Spec.ClaimRef.DeepCopy()
		log.V(1).Info("Set PVC fields from PV ClaimRef",
			"pvcName", vaaStatus.PVCRef.Name,
			"pvcNamespace", vaaStatus.PVCRef.Namespace)
	} else {
		if vaaStatus.PVCRef == nil {
			return false
		}
		vaaStatus.PVCRef = nil
		log.V(1).Info("Cleared PVC fields - no ClaimRef")
	}
	return true
}

// getAttachedVolumeAttachments returns all attached VolumeAttachments for the given PV and node
func (v *volumeAttachmentAvailabilityReconciler) getAttachedVolumeAttachments(
	ctx context.Context,
	pvName, nodeName string,
	log logr.Logger,
) ([]storagev1.VolumeAttachment, error) {
	var vaList storagev1.VolumeAttachmentList
	err := v.client.List(ctx, &vaList)
	if err != nil {
		log.Error(err, "cannot list VolumeAttachments")
		return nil, err
	}

	attachedVAs := []storagev1.VolumeAttachment{}
	for _, va := range vaList.Items {
		// Check if this VolumeAttachment is for our PV and node
		if va.Spec.Source.PersistentVolumeName != nil &&
			*va.Spec.Source.PersistentVolumeName == pvName &&
			va.Spec.NodeName == nodeName {
			// Only include attached VolumeAttachments
			if va.Status.Attached {
				attachedVAs = append(attachedVAs, va)
			}
		}
	}

	log.V(1).Info("Found attached VolumeAttachments",
		"pvName", pvName,
		"nodeName", nodeName,
		"count", len(attachedVAs))
	return attachedVAs, nil
}

// updateAttachments updates the Attachments status field with references to all currently attached resources
// (e.g., VolumeAttachment, VirtualDisk).
// Returns true if the status field changed, false otherwise.
func (v *volumeAttachmentAvailabilityReconciler) updateAttachments(
	ctx context.Context,
	vaaStatus *v1alpha1.VolumeAttachmentAvailabilityStatus,
	pvName, nodeName string,
	log logr.Logger,
) (bool, error) {
	// Get all attached VolumeAttachments for this VAA
	attachedVAs, err := v.getAttachedVolumeAttachments(ctx, pvName, nodeName, log)
	if err != nil {
		return false, fmt.Errorf("getting attached VolumeAttachments: %w", err)
	}

	// Convert VolumeAttachments to ObjectReferences
	newRefs := make([]corev1.ObjectReference, 0, len(attachedVAs))
	for _, va := range attachedVAs {
		ref := corev1.ObjectReference{
			APIVersion: "storage.k8s.io/v1",
			Kind:       "VolumeAttachment",
			Name:       va.Name,
			UID:        va.UID,
		}
		newRefs = append(newRefs, ref)
	}

	// Compare with current status
	currentRefs := vaaStatus.AttachmentRefs
	if len(currentRefs) == len(newRefs) {
		// Create a map of current UIDs for quick lookup
		currentUIDs := make(map[types.UID]bool)
		for _, ref := range currentRefs {
			currentUIDs[ref.UID] = true
		}

		// Check if all new refs are in current refs
		allMatch := true
		for _, ref := range newRefs {
			if !currentUIDs[ref.UID] {
				allMatch = false
				break
			}
		}

		if allMatch {
			log.V(1).Info("Attachments status is already up to date",
				"attachedCount", len(attachedVAs))
			return false, nil
		}
	}

	// Update the status field
	vaaStatus.AttachmentRefs = newRefs
	log.Info("Updated Attachments status",
		"previousCount", len(currentRefs),
		"newCount", len(newRefs),
		"attachedVACount", len(attachedVAs))
	return true, nil
}

// HandlePersistentVolumeClaimWatch handles watch events for PersistentVolumeClaim resources
//
// Here we handle only VirtualDisk cases because only in this case PVC in dependency chain
func (v *volumeAttachmentAvailabilityReconciler) HandlePersistentVolumeClaimWatch(
	ctx context.Context,
	object client.Object,
) (result []reconcile.Request) {
	log := v.log.V(1).WithValues("watch", "PersistentVolumeClaim")

	if object == nil {
		log.Error(nil, "received nil object in PersistentVolumeClaim watch handler")
		return
	}

	pvc, ok := object.(*corev1.PersistentVolumeClaim)
	if !ok {
		log.Error(nil, "object is not a PersistentVolumeClaim", "objectType", fmt.Sprintf("%T", object))
		return
	}
	log = log.WithValues("pvc", pvc)

	nodeNames := make(map[string]struct{}, 0)
	var vdList virtapi.VirtualDiskList
	err := v.client.List(ctx, &vdList)
	if err != nil {
		log.Error(err, "Can't list VirtualDisks")
	} else {
		for _, virtualDisk := range vdList.Items {
			log := log.WithValues("virtualDisk", virtualDisk)
			if virtualDisk.Status.Target.PersistentVolumeClaim != pvc.Name {
				continue
			}
			if virtualDisk.Namespace != pvc.Namespace {
				continue
			}
			for _, vmRef := range virtualDisk.Status.AttachedToVirtualMachines {
				var virtualMachine virtapi.VirtualMachine
				err = v.client.Get(ctx, types.NamespacedName{
					Namespace: virtualDisk.Namespace,
					Name:      vmRef.Name,
				}, &virtualMachine)

				if err != nil {
					log.Error(err, "can't get VirtualMachine")
					continue
				}

				log = log.WithValues("virtualMachine", virtualMachine)

				log.V(1).Info("Found VolumeAttachment")
				nodeNames[virtualMachine.Status.Node] = struct{}{}
			}
		}
	}

	for nodeName := range nodeNames {
		result = append(result, v.createReconcileRequest(v1alpha1.VolumeAttachmentAvailabilitySpec{
			PersistentVolumeName: pvc.Spec.VolumeName,
			NodeName:             nodeName,
		}.GenerateVAAName()))
	}

	return
}

// HandleVirtualMachineWatch handles watch events for VirtualMachine resources
func (v *volumeAttachmentAvailabilityReconciler) HandleVirtualMachineWatch(ctx context.Context, object client.Object) (result []reconcile.Request) {
	log := v.log.V(1).WithValues("watch", "VirtualMachine")

	// Check if object is nil and perform type conversion
	virtualMachine, ok := convertAndCheckObject[*virtapi.VirtualMachine](object, "VirtualMachine", log)
	if !ok {
		return
	}
	log = log.WithValues("virtualMachine", virtualMachine)

	for _, blockDeviceRef := range virtualMachine.Status.BlockDeviceRefs {
		log := log.WithValues("blockDeviceRef", blockDeviceRef)

		if blockDeviceRef.Kind != virtapi.VirtualDiskKind {
			log.Info("Unexpected Kind. Skipping")
			continue
		}

		// Get VirtualDisk
		var virtualDisk virtapi.VirtualDisk
		err := v.client.Get(
			ctx,
			types.NamespacedName{
				Namespace: virtualMachine.Namespace,
				Name:      blockDeviceRef.Name,
			},
			&virtualDisk,
		)
		if err != nil {
			log.Error(err, "Can't get VirtualDisk")
			continue
		}

		// Get PVC
		var pvc corev1.PersistentVolumeClaim
		err = v.client.Get(
			ctx,
			types.NamespacedName{
				Name:      virtualDisk.Status.Target.PersistentVolumeClaim,
				Namespace: virtualDisk.Namespace,
			},
			&pvc,
		)
		if err != nil {
			log.Error(err, "Can't get pvc")
			continue
		}
		log = log.WithValues("pvc", pvc)

		// Create VAA spec and name
		vaaSpec := v1alpha1.VolumeAttachmentAvailabilitySpec{
			NodeName:             virtualMachine.Status.Node,
			PersistentVolumeName: pvc.Spec.VolumeName,
		}
		vaaName := vaaSpec.GenerateVAAName()
		log = log.WithValues("vaaSpec", vaaSpec, "vaaName", vaaName)

		// Create VAA resource
		vaa := v1alpha1.VolumeAttachmentAvailability{
			Spec: vaaSpec,
			ObjectMeta: metav1.ObjectMeta{
				Name: vaaName,
			},
		}
		_ = vaa.UpdateLabels()

		if blockDeviceRef.Attached {
			err := v.client.Create(ctx, &vaa)
			switch {
			case k8errors.IsAlreadyExists(err):
				log.Info("Already exists and mounted. Scheduling reconcile")
				result = append(result, v.createReconcileRequest(vaaName))
			case err != nil:
				log.Error(err, "Can't create VolumeAttachmentAvailability")
			default:
				log.Info("VolumeAttachmentAvailability is created. Scheduling reconcile")
				result = append(result, v.createReconcileRequest(vaaName))
			}
		} else {
			log.Info("Not mounted. Scheduling reconcile")
			result = append(result, v.createReconcileRequest(vaaName))
		}
	}

	return result
}

// HandleVirtualDiskWatch handles watch events for VirtualDisk resources
func (v *volumeAttachmentAvailabilityReconciler) HandleVirtualDiskWatch(
	ctx context.Context,
	object client.Object,
) (result []reconcile.Request) {
	log := v.log.V(1).WithValues("watch", "VirtualDisk")

	// Check if object is nil and perform type conversion
	virtualDisk, ok := convertAndCheckObject[*virtapi.VirtualDisk](object, "VirtualDisk", log)
	if !ok {
		return
	}
	log = log.WithValues("virtualDisk", virtualDisk)

	for _, attachedVirtualMachine := range virtualDisk.Status.AttachedToVirtualMachines {
		log := log.WithValues("attachedVirtualMachine", attachedVirtualMachine)

		// Looking for virtual machines to find out the node
		var virtualMachine virtapi.VirtualMachine
		err := v.client.Get(ctx,
			types.NamespacedName{
				Name:      attachedVirtualMachine.Name,
				Namespace: virtualDisk.Namespace,
			},
			&virtualMachine)
		if err != nil {
			log.Error(err, "Can't find VirtualMachine")
			continue
		}
		log = log.WithValues("virtualMachine", virtualMachine)

		// Get PVC
		var pvc corev1.PersistentVolumeClaim
		err = v.client.Get(
			ctx,
			types.NamespacedName{
				Name:      virtualDisk.Status.Target.PersistentVolumeClaim,
				Namespace: virtualDisk.Namespace,
			},
			&pvc,
		)
		if err != nil {
			log.Error(err, "Can't find pvc")
			continue
		}
		log = log.WithValues("pvc", pvc)

		// Create VAA spec and name
		vaaSpec := v1alpha1.VolumeAttachmentAvailabilitySpec{
			NodeName:             virtualMachine.Status.Node,
			PersistentVolumeName: pvc.Spec.VolumeName,
		}
		vaaName := vaaSpec.GenerateVAAName()
		log = log.WithValues("vaaSpec", vaaSpec, "vaaName", vaaName)

		// Create VAA resource
		vaa := v1alpha1.VolumeAttachmentAvailability{
			Spec: vaaSpec,
			ObjectMeta: metav1.ObjectMeta{
				Name: vaaName,
			},
		}
		_ = vaa.UpdateLabels()

		if attachedVirtualMachine.Mounted {
			err := v.client.Create(ctx, &vaa)
			if k8errors.IsAlreadyExists(err) || err == nil {
				if err != nil {
					log.Info("VolumeAttachmentAvailability is created. Scheduling reconcile")
				} else {
					log.Info("Already exists and mounted. Scheduling reconcile")
				}
				result = append(result, v.createReconcileRequest(vaaName))
			} else {
				log.Error(err, "Can't create VolumeAttachmentAvailability")
			}
		} else {
			log.Info("Not mounted. Scheduling reconcile")
			result = append(result, v.createReconcileRequest(vaaName))
		}
	}
	return result
}

// HandleVolumeAttachmentWatch handles watch events for VolumeAttachment resources
func (v *volumeAttachmentAvailabilityReconciler) HandleVolumeAttachmentWatch(
	ctx context.Context,
	object client.Object,
) (result []reconcile.Request) {
	log := v.log.V(1).WithValues("watch", "VolumeAttachment")

	// Check if object is nil and perform type conversion
	va, ok := convertAndCheckObject[*storagev1.VolumeAttachment](object, "VolumeAttachment", log)
	if !ok {
		return
	}

	if va.Spec.NodeName == "" {
		log.V(1).Info("VolumeAttachment has empty NodeName, skipping")
		return
	}
	nodeName := va.Spec.NodeName

	// Find the PV name from the VolumeAttachment
	var pvName string
	if va.Spec.Source.PersistentVolumeName != nil {
		pvName = *va.Spec.Source.PersistentVolumeName
	} else {
		log.V(1).Info("VolumeAttachment has no PersistentVolumeName, skipping")
		return
	}

	// Create VAA spec and name
	vaaSpec := v1alpha1.VolumeAttachmentAvailabilitySpec{
		NodeName:             nodeName,
		PersistentVolumeName: pvName,
	}
	vaaName := vaaSpec.GenerateVAAName()
	log = log.WithValues("vaaSpec", vaaSpec, "vaaName", vaaName)

	// Only create VAA if volume attachment is attached
	if va.Status.Attached {
		vaa := v1alpha1.VolumeAttachmentAvailability{
			Spec: vaaSpec,
			ObjectMeta: metav1.ObjectMeta{
				Name: vaaName,
			},
		}
		_ = vaa.UpdateLabels()
		err := v.client.Create(ctx, &vaa)
		switch {
		case err == nil:
			log.Info("VolumeAttachmentAvailability is created")
		case k8errors.IsAlreadyExists(err):
			log.Info("VolumeAttachmentAvailability exists")
		default:
			log.Error(err, "failed to create VolumeAttachmentAvailability")
			return
		}
	} else {
		log.V(1).Info("VolumeAttachment is not attached, skipping VAA creation")
	}

	// Always reconcile VAA (it may exist from previous attachment, or will be created when attached)
	log.Info("Enqueueing reconcile for related VolumeAttachmentAvailability")
	result = append(result, v.createReconcileRequest(vaaName))

	return
}

// HandlePersistentVolumeWatch handles watch events for PersistentVolume resources
func (v *volumeAttachmentAvailabilityReconciler) HandlePersistentVolumeWatch(
	ctx context.Context,
	object client.Object,
) (result []reconcile.Request) {
	log := v.log.V(1).WithValues("watch", "PersistentVolume")
	pv := object.(*corev1.PersistentVolume)

	// List VolumeAttachmentAvailability objects with label for this PV
	// Use truncated value to match label storage format
	truncatedPvName := v1alpha1.TruncateLabelValue(pv.Name)
	vaaList, err := v.listVAAsWithLabelSelector(
		ctx,
		client.MatchingLabels{v1alpha1.PvNameLabel: truncatedPvName},
		log,
	)
	if err != nil {
		return
	}

	return v.enqueueVAAsForReconciliation(vaaList, log, "pvName", pv.Name)
}

// HandleNodeWatch handles watch events for Node resources
func (v *volumeAttachmentAvailabilityReconciler) HandleNodeWatch(
	ctx context.Context,
	object client.Object,
) (result []reconcile.Request) {
	log := v.log.V(1).WithValues("watch", "Node")
	node := object.(*corev1.Node)

	// List VolumeAttachmentAvailability objects with label for this node
	// Use truncated value to match label storage format
	truncatedNodeName := v1alpha1.TruncateLabelValue(node.Name)
	vaaList, err := v.listVAAsWithLabelSelector(
		ctx,
		client.MatchingLabels{v1alpha1.NodeNameLabel: truncatedNodeName},
		log,
	)
	if err != nil {
		return
	}

	return v.enqueueVAAsForReconciliation(vaaList, log, "nodeName", node.Name)
}

// Helper functions for common patterns

// convertAndCheckObject performs nil checking and type conversion in one function
func convertAndCheckObject[T client.Object](object client.Object, expectedType string, log logr.Logger) (T, bool) {
	var zero T
	if object == nil {
		log.Error(nil, fmt.Sprintf("received nil object in %s watch handler", expectedType))
		return zero, false
	}

	converted, ok := object.(T)
	if !ok {
		log.Error(nil, fmt.Sprintf("object is not a %s", expectedType), "objectType", fmt.Sprintf("%T", object))
		return zero, false
	}

	return converted, true
}

// listVAAsWithLabelSelector lists VAAs using a label selector
func (v *volumeAttachmentAvailabilityReconciler) listVAAsWithLabelSelector(ctx context.Context, labelSelector client.MatchingLabels, log logr.Logger) (v1alpha1.VolumeAttachmentAvailabilityList, error) {
	log = log.WithValues("labelSelector", labelSelector)

	var vaaList v1alpha1.VolumeAttachmentAvailabilityList
	err := v.client.List(ctx, &vaaList, labelSelector)
	if err != nil {
		log.Error(err, "cannot list VolumeAttachmentAvailability with label selector")
		return vaaList, err
	}
	return vaaList, nil
}

// createReconcileRequest creates a reconcile request for a VAA (cluster-scoped)
func (v *volumeAttachmentAvailabilityReconciler) createReconcileRequest(name string) reconcile.Request {
	return reconcile.Request{
		NamespacedName: types.NamespacedName{
			Name: name,
		},
	}
}

// enqueueVAAsForReconciliation enqueues a list of VAAs for reconciliation
func (v *volumeAttachmentAvailabilityReconciler) enqueueVAAsForReconciliation(
	vaaList v1alpha1.VolumeAttachmentAvailabilityList,
	log logr.Logger,
	additionalFields ...any,
) []reconcile.Request {
	var result []reconcile.Request
	for _, vaa := range vaaList.Items {
		// Create log fields
		fields := []any{
			"vaaName", vaa.Name,
		}
		fields = append(fields, additionalFields...)

		log.Info("Enqueueing reconcile for related VolumeAttachmentAvailability", fields...)
		result = append(result, v.createReconcileRequest(vaa.Name))
	}
	return result
}

// HandleCSIDriverWatch handles watch events for CSIDriver resources. Whether a
// volume needs the attach step depends on its driver's CSIDriver, so when one
// is created, deleted or changes attachRequired, every VAA of a volume served
// by that driver is reconciled again. The VAAs and the PVs are listed once from
// the cache each, so the cost does not grow per VAA.
func (v *volumeAttachmentAvailabilityReconciler) HandleCSIDriverWatch(
	ctx context.Context,
	object client.Object,
) (result []reconcile.Request) {
	log := v.log.V(1).WithValues("watch", "CSIDriver")
	driver, ok := convertAndCheckObject[*storagev1.CSIDriver](object, "CSIDriver", log)
	if !ok {
		return
	}

	var vaaList v1alpha1.VolumeAttachmentAvailabilityList
	if err := v.client.List(ctx, &vaaList); err != nil {
		log.Error(err, "cannot list VolumeAttachmentAvailability")
		return
	}
	if len(vaaList.Items) == 0 {
		return
	}
	var pvList corev1.PersistentVolumeList
	if err := v.client.List(ctx, &pvList); err != nil {
		log.Error(err, "cannot list PersistentVolumes")
		return
	}
	driverPVs := make(map[string]struct{})
	for i := range pvList.Items {
		if persistentVolumeCSIDriver(&pvList.Items[i]) == driver.Name {
			driverPVs[pvList.Items[i].Name] = struct{}{}
		}
	}

	for _, vaa := range vaaList.Items {
		if _, served := driverPVs[vaa.Spec.PersistentVolumeName]; served {
			result = append(result, v.createReconcileRequest(vaa.Name))
		}
	}
	return result
}
