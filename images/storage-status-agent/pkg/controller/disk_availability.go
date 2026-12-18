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
	"reflect"

	"github.com/go-logr/logr"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/sds-common-lib/fs"
	lvmv1alpha1 "github.com/deckhouse/sds-node-configurator/api/v1alpha1" // cspell:ignore lvmv
	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/smart"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/conditions"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/reconcileutil"
)

const diskAvailabilityControllerName = "disk-availability"

// DiskAvailabilityReconciler runs smartctl against the disk a
// DiskAvailability points to, on this node only. It never creates or
// deletes the object -- that's the controller's job, driven by watching
// BlockDevice -- this only writes DiskSMARTHealthyCondition.
type DiskAvailabilityReconciler interface {
	reconcile.Reconciler
}

type diskAvailabilityReconciler struct {
	client        client.Client
	log           logr.Logger
	healthChecker smart.HealthChecker
	fileSystem    fs.OS
	config        *config.Config
}

var _ DiskAvailabilityReconciler = (*diskAvailabilityReconciler)(nil)

func NewDiskAvailabilityReconciler(c client.Client, log logr.Logger, healthChecker smart.HealthChecker, fileSystem fs.OS, cfg *config.Config) DiskAvailabilityReconciler {
	return &diskAvailabilityReconciler{
		client:        c,
		log:           log,
		healthChecker: healthChecker,
		fileSystem:    fileSystem,
		config:        cfg,
	}
}

func AddDiskAvailabilityReconcilerToManager(mgr manager.Manager, healthChecker smart.HealthChecker, fileSystem fs.OS, cfg *config.Config) error {
	log := mgr.GetLogger().WithValues("controller", diskAvailabilityControllerName)
	reconciler := NewDiskAvailabilityReconciler(mgr.GetClient(), log, healthChecker, fileSystem, cfg)

	return builder.
		ControllerManagedBy(mgr).
		Named(diskAvailabilityControllerName).
		For(&v1alpha1.DiskAvailability{}).
		Complete(reconciler)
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

	var dka v1alpha1.DiskAvailability
	if err := r.client.Get(ctx, request.NamespacedName, &dka); err != nil {
		if k8errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, fmt.Errorf("getting DiskAvailability %q: %w", request.Name, err)
	}

	if dka.Spec.NodeName != r.config.NodeName {
		log.V(1).Info("DiskAvailability belongs to a different node, skipping",
			"diskNodeName", dka.Spec.NodeName, "currentNodeName", r.config.NodeName)
		return reconcile.Result{}, nil
	}

	var bd lvmv1alpha1.BlockDevice
	if err := r.client.Get(ctx, types.NamespacedName{Name: dka.Spec.BlockDeviceName}, &bd); err != nil {
		if k8errors.IsNotFound(err) {
			// The controller will delete this DiskAvailability on its own
			// next BlockDevice reconcile; nothing useful to check right now.
			return reconcile.Result{}, nil
		}
		if meta.IsNoMatchError(err) {
			// The BlockDevice kind is not served (sds-node-configurator is
			// not enabled), so there is no disk to check. The client
			// resolves the kind again on the next reconcile, so nothing has
			// to restart once it is installed.
			log.V(1).Info("BlockDevice kind is not served, skipping")
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, fmt.Errorf("getting BlockDevice %q: %w", dka.Spec.BlockDeviceName, err)
	}

	changed := dka.Status.DevicePath != bd.Status.Path
	dka.Status.DevicePath = bd.Status.Path

	healthCondition, nvme := r.checkHealth(ctx, bd.Status.Path, log)
	if healthCondition == nil {
		// Not a candidate for SMART checking at all (iSCSI-attached, or an
		// NVMe-oF namespace) -- clear any stale verdict from before that was
		// determined, rather than leaving it to linger forever.
		if conditions.RemoveIfPresent(&dka.Status, v1alpha1.DiskSMARTHealthyCondition) {
			changed = true
		}
		if conditions.RemoveIfPresent(&dka.Status, v1alpha1.NVMeMediaHealthyCondition) {
			changed = true
		}
	} else {
		if conditions.SetConditionIfChanged(&dka.Status, *healthCondition) {
			changed = true
		}
		if nvme != nil {
			if mediaCondition := buildNVMeMediaHealthyCondition(nvme, r.config.NVMeEnduranceWarningPercent); conditions.SetConditionIfChanged(&dka.Status, mediaCondition) {
				changed = true
			}
		}
	}
	if !reflect.DeepEqual(dka.Status.NVMe, nvme) {
		dka.Status.NVMe = nvme
		changed = true
	}

	if changed {
		if err := r.client.Status().Update(ctx, &dka); err != nil {
			if k8errors.IsNotFound(err) {
				return reconcile.Result{}, nil
			}
			return reconcile.Result{}, fmt.Errorf("updating DiskAvailability %q status: %w", request.Name, err)
		}
		if healthCondition != nil {
			log.Info("Updated DiskAvailability status", "devicePath", dka.Status.DevicePath, "healthStatus", healthCondition.Status, "healthReason", healthCondition.Reason)
		} else {
			log.Info("Updated DiskAvailability status", "devicePath", dka.Status.DevicePath, "healthStatus", "not applicable")
		}
	}

	return reconcile.Result{RequeueAfter: r.config.SmartCheckInterval}, nil
}

// checkHealth runs smartctl and returns the DiskSMARTHealthyCondition plus
// the drive's NVMe health log (nil for a SATA/SAS disk, or any disk
// smartctl didn't report one for -- including a failed check, since there's
// no log to report in that case either).
//
// Returns a nil condition (and nil NVMe info) without ever running smartctl
// when the disk isn't a meaningful SMART candidate at all: an iSCSI-attached
// LUN reports its own drive's SMART data over a transport that never
// forwards it, so smartctl either times out or reports on the wrong device
// entirely; an NVMe-oF namespace (transport tcp/rdma/fc) has the same
// problem for the same reason. A physically attached NVMe drive (transport
// pcie) is checked normally -- that's the case smartctl's NVMe support
// exists for.
func (r *diskAvailabilityReconciler) checkHealth(ctx context.Context, devicePath string, log logr.Logger) (*metav1.Condition, *v1alpha1.NVMeHealthInfo) {
	if iscsi, err := scanner.IsISCSIAttached(r.fileSystem, devicePath); err != nil {
		log.V(1).Info("could not determine whether device is iSCSI-attached, checking SMART health anyway", "devicePath", devicePath, "error", err)
	} else if iscsi {
		log.V(1).Info("device is attached over iSCSI, smartctl cannot see through a network transport to the real drive -- skipping SMART check", "devicePath", devicePath)
		return nil, nil
	}

	if transport, err := scanner.ReadNVMeControllerTransport(r.fileSystem, devicePath); err == nil && transport != "pcie" {
		log.V(1).Info("NVMe drive is attached over NVMe-oF, smartctl cannot see through a network transport to the real drive -- skipping SMART check", "devicePath", devicePath, "transport", transport)
		return nil, nil
	}

	result, err := r.healthChecker.CheckHealth(ctx, devicePath)
	if err != nil {
		log.Error(err, "could not check SMART health", "devicePath", devicePath)
		return &metav1.Condition{
			Type:    v1alpha1.DiskSMARTHealthyCondition,
			Status:  metav1.ConditionUnknown,
			Reason:  v1alpha1.UnreachableReason,
			Message: fmt.Sprintf("Could not check SMART health: %s", err),
		}, nil
	}

	if result.Passed {
		return &metav1.Condition{
			Type:    v1alpha1.DiskSMARTHealthyCondition,
			Status:  metav1.ConditionTrue,
			Reason:  v1alpha1.ReadyReason,
			Message: "Disk reports its SMART health as passing",
		}, result.NVMe
	}
	return &metav1.Condition{
		Type:    v1alpha1.DiskSMARTHealthyCondition,
		Status:  metav1.ConditionFalse,
		Reason:  v1alpha1.FailureReason,
		Message: "Disk reports its SMART overall-health self-assessment as failing",
	}, result.NVMe
}

// buildNVMeMediaHealthyCondition derives NVMeMediaHealthyCondition from the
// drive's rated write endurance consumed (percentage_used). >=100 is the
// NVMe spec's own boundary for "rated endurance exceeded", not a configured
// threshold; enduranceWarningPercent (default 90) is the only tunable knob,
// mirroring VolumeSpaceAvailableCondition's warning/critical split.
func buildNVMeMediaHealthyCondition(nvme *v1alpha1.NVMeHealthInfo, enduranceWarningPercent int) metav1.Condition {
	switch {
	case nvme.PercentageUsed >= 100:
		return metav1.Condition{
			Type:    v1alpha1.NVMeMediaHealthyCondition,
			Status:  metav1.ConditionFalse,
			Reason:  v1alpha1.FailureReason,
			Message: fmt.Sprintf("NVMe drive has used %d%% of its rated write endurance", nvme.PercentageUsed),
		}
	case int(nvme.PercentageUsed) >= enduranceWarningPercent:
		return metav1.Condition{
			Type:    v1alpha1.NVMeMediaHealthyCondition,
			Status:  metav1.ConditionTrue,
			Reason:  v1alpha1.NearFullReason,
			Message: fmt.Sprintf("NVMe drive has used %d%% of its rated write endurance, at or above the warning threshold (%d%%)", nvme.PercentageUsed, enduranceWarningPercent),
		}
	default:
		return metav1.Condition{
			Type:    v1alpha1.NVMeMediaHealthyCondition,
			Status:  metav1.ConditionTrue,
			Reason:  v1alpha1.ReadyReason,
			Message: fmt.Sprintf("NVMe drive has used %d%% of its rated write endurance", nvme.PercentageUsed),
		}
	}
}
