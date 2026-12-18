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
	"fmt"

	"github.com/go-logr/logr"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	lvmv1alpha1 "github.com/deckhouse/sds-node-configurator/api/v1alpha1" // cspell:ignore lvmv
	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/reconcileutil"
)

const (
	diskAvailabilityControllerName = "disk-availability"

	// blockDeviceDiskType is lsblk's TYPE=disk value (sds-node-configurator's
	// images/agent/internal/const.go names the OTHER lsblk types it treats
	// specially -- part/mpath/rom/loop/lvm -- but not this one, since it's
	// the plain/default case). Partitions, LVM members, multipath members,
	// and loop devices don't have their own SMART data, so only whole disks
	// get a DiskAvailability.
	blockDeviceDiskType = "disk"
)

// DiskAvailabilityReconciler creates and deletes DiskAvailability objects as
// sds-node-configurator's BlockDevice comes and goes. Unlike
// VolumeGroupAvailabilityReconciler, it never writes the health condition
// itself -- only the agent on the disk's own node can run smartctl against
// it, so this reconciler's job is lifecycle only.
type DiskAvailabilityReconciler interface {
	reconcile.Reconciler
	HandleBlockDeviceWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
}

type diskAvailabilityReconciler struct {
	client client.Client
	log    logr.Logger
}

var _ DiskAvailabilityReconciler = (*diskAvailabilityReconciler)(nil)

func NewDiskAvailabilityReconciler(c client.Client, log logr.Logger) DiskAvailabilityReconciler {
	return &diskAvailabilityReconciler{
		client: c,
		log:    log,
	}
}

// AddDiskAvailabilityReconcilerToManager adds the DiskAvailability reconciler
// to the manager. DiskAvailability is named identically to the BlockDevice
// it tracks, same as VolumeGroupAvailability is to LVMVolumeGroup.
func AddDiskAvailabilityReconcilerToManager(mgr manager.Manager) error {
	log := mgr.GetLogger().WithValues("controller", diskAvailabilityControllerName)
	reconciler := NewDiskAvailabilityReconciler(mgr.GetClient(), log).(*diskAvailabilityReconciler)

	return builder.
		ControllerManagedBy(mgr).
		Named(diskAvailabilityControllerName).
		For(&v1alpha1.DiskAvailability{}).
		Watches(
			&lvmv1alpha1.BlockDevice{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleBlockDeviceWatch),
		).
		Complete(reconciler)
}

// HandleBlockDeviceWatch enqueues a reconcile keyed by the BlockDevice's own
// name, since that's also the DiskAvailability's name.
func (r *diskAvailabilityReconciler) HandleBlockDeviceWatch(_ context.Context, object client.Object) (result []reconcile.Request) {
	if object == nil || object.GetName() == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: object.GetName()}}}
}

// Reconcile implements reconcile.Reconciler. A status write conflict (the
// agent and the controller update the same objects) is a quiet retry, not an
// error.
func (r *diskAvailabilityReconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	result, err := r.reconcileObject(ctx, request)
	return reconcileutil.QuietConflict(r.log, result, err)
}

func (r *diskAvailabilityReconciler) reconcileObject(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("requestName", request.Name)

	var bd lvmv1alpha1.BlockDevice
	err := r.client.Get(ctx, types.NamespacedName{Name: request.Name}, &bd)
	if k8errors.IsNotFound(err) {
		return r.deleteIfExists(ctx, request.NamespacedName, log, "BlockDevice not found")
	}
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("getting BlockDevice %q: %w", request.Name, err)
	}

	if bd.Status.Type != blockDeviceDiskType {
		// Not a whole disk (partition/LVM member/multipath member/loop
		// device) -- no SMART data to check. Delete any DiskAvailability
		// that might exist from before the device was reclassified.
		return r.deleteIfExists(ctx, request.NamespacedName, log, "BlockDevice is not a whole disk")
	}

	var dka v1alpha1.DiskAvailability
	getErr := r.client.Get(ctx, request.NamespacedName, &dka)
	if k8errors.IsNotFound(getErr) {
		dka = v1alpha1.DiskAvailability{
			ObjectMeta: metav1.ObjectMeta{
				Name:   request.Name,
				Labels: map[string]string{v1alpha1.NodeNameLabel: v1alpha1.TruncateLabelValue(bd.Status.NodeName)},
			},
			Spec: v1alpha1.DiskAvailabilitySpec{
				NodeName:        bd.Status.NodeName,
				BlockDeviceName: request.Name,
			},
		}
		if err := r.client.Create(ctx, &dka); err != nil {
			return reconcile.Result{}, fmt.Errorf("creating DiskAvailability %q: %w", request.Name, err)
		}
		log.Info("Created DiskAvailability", "nodeName", bd.Status.NodeName)
		return reconcile.Result{}, nil
	}
	if getErr != nil {
		return reconcile.Result{}, fmt.Errorf("getting DiskAvailability %q: %w", request.Name, getErr)
	}

	return reconcile.Result{}, nil
}

func (r *diskAvailabilityReconciler) deleteIfExists(ctx context.Context, name types.NamespacedName, log logr.Logger, reason string) (reconcile.Result, error) {
	var dka v1alpha1.DiskAvailability
	err := r.client.Get(ctx, name, &dka)
	if k8errors.IsNotFound(err) {
		return reconcile.Result{}, nil
	}
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("getting DiskAvailability %q: %w", name.Name, err)
	}
	if err := r.client.Delete(ctx, &dka); err != nil && !k8errors.IsNotFound(err) {
		return reconcile.Result{}, fmt.Errorf("deleting DiskAvailability %q: %w", name.Name, err)
	}
	log.Info("Deleted DiskAvailability", "reason", reason)
	return reconcile.Result{}, nil
}
