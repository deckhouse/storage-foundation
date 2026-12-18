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
	"github.com/deckhouse/storage-foundation/images/storage-status-common/conditions"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/reconcileutil"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/internal/monitoring"
)

const volumeGroupAvailabilityControllerName = "volume-group-availability"

// VolumeGroupAvailabilityReconciler drives a space-pressure verdict for LVM
// Volume Groups. Unlike VolumeAttachmentAvailability, storage-status has no
// LVM tooling of its own here -- sds-node-configurator's own agent already
// keeps LVMVolumeGroup.Status.VGSize/VGFree fresh from real vgs/lvs output
// within seconds, so this reconciler only reads that, it never shells out.
type VolumeGroupAvailabilityReconciler interface {
	reconcile.Reconciler
	HandleLVMVolumeGroupWatch(ctx context.Context, object client.Object) (result []reconcile.Request)
}

type volumeGroupAvailabilityReconciler struct {
	client               client.Client
	log                  logr.Logger
	spaceWarningPercent  int
	spaceCriticalPercent int
}

var _ VolumeGroupAvailabilityReconciler = (*volumeGroupAvailabilityReconciler)(nil)

func NewVolumeGroupAvailabilityReconciler(c client.Client, log logr.Logger, spaceWarningPercent, spaceCriticalPercent int) VolumeGroupAvailabilityReconciler {
	return &volumeGroupAvailabilityReconciler{
		client:               c,
		log:                  log,
		spaceWarningPercent:  spaceWarningPercent,
		spaceCriticalPercent: spaceCriticalPercent,
	}
}

// AddVolumeGroupAvailabilityReconcilerToManager adds the VolumeGroupAvailability
// reconciler to the manager. It watches LVMVolumeGroup directly (full object,
// not metadata-only, since VGSize/VGFree live in its status) and reconciles
// under the same name: VolumeGroupAvailability is named identically to the
// LVMVolumeGroup it tracks, so no separate index or label lookup is needed to
// go from one to the other.
func AddVolumeGroupAvailabilityReconcilerToManager(mgr manager.Manager, spaceWarningPercent, spaceCriticalPercent int) error {
	log := mgr.GetLogger().WithValues("controller", volumeGroupAvailabilityControllerName)
	reconciler := NewVolumeGroupAvailabilityReconciler(mgr.GetClient(), log, spaceWarningPercent, spaceCriticalPercent).(*volumeGroupAvailabilityReconciler)

	return builder.
		ControllerManagedBy(mgr).
		Named(volumeGroupAvailabilityControllerName).
		For(&v1alpha1.VolumeGroupAvailability{}).
		Watches(
			&lvmv1alpha1.LVMVolumeGroup{},
			handler.EnqueueRequestsFromMapFunc(reconciler.HandleLVMVolumeGroupWatch),
		).
		Complete(reconciler)
}

// HandleLVMVolumeGroupWatch enqueues a reconcile keyed by the LVMVolumeGroup's
// own name, since that's also the VolumeGroupAvailability's name.
func (r *volumeGroupAvailabilityReconciler) HandleLVMVolumeGroupWatch(_ context.Context, object client.Object) (result []reconcile.Request) {
	if object == nil || object.GetName() == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: object.GetName()}}}
}

// Reconcile implements reconcile.Reconciler. A status write conflict (the
// agent and the controller update the same objects) is a quiet retry, not an
// error.
func (r *volumeGroupAvailabilityReconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	result, err := r.reconcileObject(ctx, request)
	return reconcileutil.QuietConflict(r.log, result, err)
}

//nolint:unparam // keeps the reconcile.Reconciler result so Reconcile can pass it through QuietConflict
func (r *volumeGroupAvailabilityReconciler) reconcileObject(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("requestName", request.Name)

	var lvg lvmv1alpha1.LVMVolumeGroup
	err := r.client.Get(ctx, types.NamespacedName{Name: request.Name}, &lvg)
	if k8errors.IsNotFound(err) {
		monitoring.DropVolumeGroupSeries(request.Name)
		// The LVMVolumeGroup is gone (VG removed, or node decommissioned) --
		// nothing left to report on, so delete the tracking object too rather
		// than leaving a stale space-pressure verdict around.
		var vga v1alpha1.VolumeGroupAvailability
		getErr := r.client.Get(ctx, request.NamespacedName, &vga)
		if k8errors.IsNotFound(getErr) {
			return reconcile.Result{}, nil
		}
		if getErr != nil {
			return reconcile.Result{}, fmt.Errorf("getting VolumeGroupAvailability %q: %w", request.Name, getErr)
		}
		if err := r.client.Delete(ctx, &vga); err != nil && !k8errors.IsNotFound(err) {
			return reconcile.Result{}, fmt.Errorf("deleting VolumeGroupAvailability %q: %w", request.Name, err)
		}
		log.Info("Deleted VolumeGroupAvailability for a removed LVMVolumeGroup")
		return reconcile.Result{}, nil
	}
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("getting LVMVolumeGroup %q: %w", request.Name, err)
	}

	var vga v1alpha1.VolumeGroupAvailability
	getErr := r.client.Get(ctx, request.NamespacedName, &vga)
	needCreate := false
	if k8errors.IsNotFound(getErr) {
		needCreate = true
		vga = v1alpha1.VolumeGroupAvailability{
			ObjectMeta: metav1.ObjectMeta{Name: request.Name},
			Spec:       v1alpha1.VolumeGroupAvailabilitySpec{LVMVolumeGroupName: request.Name},
		}
	} else if getErr != nil {
		return reconcile.Result{}, fmt.Errorf("getting VolumeGroupAvailability %q: %w", request.Name, getErr)
	}

	if needCreate {
		if err := r.client.Create(ctx, &vga); err != nil {
			return reconcile.Result{}, fmt.Errorf("creating VolumeGroupAvailability %q: %w", request.Name, err)
		}
	}

	monitoring.PublishVolumeGroupSeries(lvg.Spec.Local.NodeName, request.Name)
	m := monitoring.GetMetrics(lvg.Spec.Local.NodeName)
	m.VolumeGroupFreeBytes(request.Name).Set(float64(lvg.Status.VGFree.Value()))
	m.VolumeGroupTotalBytes(request.Name).Set(float64(lvg.Status.VGSize.Value()))

	condition := r.buildSpaceCondition(&lvg)
	if conditions.SetConditionIfChanged(&vga.Status, condition) {
		if err := r.client.Status().Update(ctx, &vga); err != nil {
			return reconcile.Result{}, fmt.Errorf("updating VolumeGroupAvailability %q status: %w", request.Name, err)
		}
		log.Info("Updated VolumeGroupAvailability VolumeGroupSpaceAvailable condition",
			"status", condition.Status, "reason", condition.Reason)
	}

	return reconcile.Result{}, nil
}

// buildSpaceCondition mirrors the agent's VolumeSpaceAvailable logic
// (updateVAAVolumeSpaceCondition): True/Ready normally, still True but
// NearFull past the warning threshold, False/Failure past the critical one.
// VGSize == 0 means sds-node-configurator hasn't populated it yet, not that
// the VG is genuinely empty (a VG always has some capacity).
//
// lvg.Status.Phase != Ready (e.g. the VG's backing BlockDevices went missing)
// means sds-node-configurator has stopped scanning this VG -- VGSize/VGFree
// are whatever was last observed, not the VG's current state. Reporting a
// confident Critical/NearFull verdict from that stale reading would silently
// misrepresent "we don't know" as "it's almost full"; this must be checked
// before the VGSize==0 guard below, since a VG that broke after being scanned
// at least once still has a nonzero (but stale) VGSize.
func (r *volumeGroupAvailabilityReconciler) buildSpaceCondition(lvg *lvmv1alpha1.LVMVolumeGroup) metav1.Condition {
	if lvg.Status.Phase != lvmv1alpha1.PhaseReady {
		return metav1.Condition{
			Type:    v1alpha1.VolumeGroupSpaceAvailableCondition,
			Status:  metav1.ConditionUnknown,
			Reason:  v1alpha1.PendingReason,
			Message: fmt.Sprintf("LVMVolumeGroup is not Ready (phase: %s) -- its last reported free space cannot be trusted", lvg.Status.Phase),
		}
	}

	vgSize := lvg.Status.VGSize.Value()
	vgFree := lvg.Status.VGFree.Value()

	if vgSize <= 0 {
		return metav1.Condition{
			Type:    v1alpha1.VolumeGroupSpaceAvailableCondition,
			Status:  metav1.ConditionUnknown,
			Reason:  v1alpha1.PendingReason,
			Message: "Volume Group capacity not yet reported by sds-node-configurator",
		}
	}

	usedPercent := 100 * float64(vgSize-vgFree) / float64(vgSize)

	switch {
	case usedPercent >= float64(r.spaceCriticalPercent):
		return metav1.Condition{
			Type:    v1alpha1.VolumeGroupSpaceAvailableCondition,
			Status:  metav1.ConditionFalse,
			Reason:  v1alpha1.FailureReason,
			Message: fmt.Sprintf("Volume Group is %.1f%% full, at or above the critical threshold (%d%%)", usedPercent, r.spaceCriticalPercent),
		}
	case usedPercent >= float64(r.spaceWarningPercent):
		return metav1.Condition{
			Type:    v1alpha1.VolumeGroupSpaceAvailableCondition,
			Status:  metav1.ConditionTrue,
			Reason:  v1alpha1.NearFullReason,
			Message: fmt.Sprintf("Volume Group is %.1f%% full, at or above the warning threshold (%d%%)", usedPercent, r.spaceWarningPercent),
		}
	default:
		return metav1.Condition{
			Type:    v1alpha1.VolumeGroupSpaceAvailableCondition,
			Status:  metav1.ConditionTrue,
			Reason:  v1alpha1.ReadyReason,
			Message: fmt.Sprintf("Volume Group is %.1f%% full", usedPercent),
		}
	}
}
