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

package dataexport

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	virtv1alpha2 "github.com/deckhouse/virtualization/api/core/v1alpha2"
	"github.com/deckhouse/virtualization/api/core/v1alpha2/vdcondition"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	virtualDiskReadyPollInterval = 1 * time.Second
	virtualDiskReadyPollTimeout  = 3 * time.Second
)

// virtualDiskNotReadyError says why a VirtualDisk cannot be exported yet. Its text goes to the Ready
// condition of the DataExport as is, so it is written for the user and names what the user can do.
type virtualDiskNotReadyError struct {
	message string
}

func (e *virtualDiskNotReadyError) Error() string {
	return e.message
}

func (e *virtualDiskNotReadyError) Unwrap() error {
	return ErrTargetNotReady
}

// waitVirtualDiskReadyForExport returns nil once virtualization has handed the disk over to the export:
// InUse=True with reason UsedForDataExport. Nothing weaker may open this gate — the takeover of the
// PersistentVolume that follows would pull the volume from under a running virtual machine.
//
// A disk held by a virtual machine or by an image creation is reported at once: that takes far longer
// than the poll lasts, and waiting would only hold a reconcile worker.
func (r *DataexportReconciler) waitVirtualDiskReadyForExport(ctx context.Context, namespace, name string) error {
	key := types.NamespacedName{Namespace: namespace, Name: name}
	logger := log.FromContext(ctx).WithValues("virtualDisk", key)

	var (
		virtualDisk *virtv1alpha2.VirtualDisk
		getErr      error
	)

	err := wait.PollUntilContextTimeout(ctx, virtualDiskReadyPollInterval, virtualDiskReadyPollTimeout, true, func(ctx context.Context) (bool, error) {
		latest := &virtv1alpha2.VirtualDisk{}
		if err := r.Client.Get(ctx, key, latest); err != nil {
			// Kept apart from the result of the poll: an API timeout looks the same as the end of the poll there.
			getErr = fmt.Errorf("failed to get VirtualDisk %s while checking readiness: %w", key, err)
			return false, getErr
		}
		virtualDisk = latest

		return isVirtualDiskReadyForExport(latest) || isVirtualDiskHeld(latest), nil
	})

	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("wait for VirtualDisk %s: %w", key, ctx.Err())
	case getErr != nil:
		return getErr
	case err != nil && (virtualDisk == nil || !wait.Interrupted(err)):
		return err
	case !isVirtualDiskReadyForExport(virtualDisk):
		return newVirtualDiskNotReadyError(virtualDisk)
	}

	logger.Info("User VirtualDisk is ready for export")
	return nil
}

func isVirtualDiskReadyForExport(vd *virtv1alpha2.VirtualDisk) bool {
	ready := currentVirtualDiskCondition(vd, vdcondition.ReadyType)
	inUse := currentVirtualDiskCondition(vd, vdcondition.InUseType)

	return ready != nil && isVDReady(ready) &&
		inUse != nil && inUse.Status == metav1.ConditionTrue && inUse.Reason == vdcondition.UsedForDataExport.String()
}

// isVirtualDiskHeld reports whether something other than the export uses the disk.
func isVirtualDiskHeld(vd *virtv1alpha2.VirtualDisk) bool {
	inUse := currentVirtualDiskCondition(vd, vdcondition.InUseType)

	return inUse != nil && inUse.Status == metav1.ConditionTrue &&
		(inUse.Reason == vdcondition.AttachedToVirtualMachine.String() || inUse.Reason == vdcondition.UsedForImageCreation.String())
}

func isVDReady(ready *metav1.Condition) bool {
	// Exporting is the state the disk enters once the export has taken its volume.
	return ready.Status == metav1.ConditionTrue ||
		ready.Status == metav1.ConditionFalse && ready.Reason == vdcondition.Exporting.String()
}

// currentVirtualDiskCondition returns the condition only if it describes the current generation of the disk.
func currentVirtualDiskCondition(vd *virtv1alpha2.VirtualDisk, conditionType vdcondition.Type) *metav1.Condition {
	condition := meta.FindStatusCondition(vd.Status.Conditions, conditionType.String())
	if condition == nil || condition.ObservedGeneration != vd.Generation {
		return nil
	}

	return condition
}

// newVirtualDiskNotReadyError explains the state of a disk that cannot be exported yet. A disk that is not
// ready comes first: one that waits for its first consumer is attached to a virtual machine as well, and
// the advice to stop that machine would keep the disk from ever becoming ready.
func newVirtualDiskNotReadyError(vd *virtv1alpha2.VirtualDisk) error {
	disk := fmt.Sprintf("VirtualDisk %s/%s", vd.Namespace, vd.Name)

	if ready := currentVirtualDiskCondition(vd, vdcondition.ReadyType); ready != nil && !isVDReady(ready) {
		message := fmt.Sprintf("%s is not ready (%s)", disk, ready.Reason)
		if ready.Message != "" {
			message += ": " + ready.Message
		}

		return &virtualDiskNotReadyError{message: message}
	}

	if isVirtualDiskHeld(vd) {
		inUse := currentVirtualDiskCondition(vd, vdcondition.InUseType)
		if inUse.Reason == vdcondition.UsedForImageCreation.String() {
			return &virtualDiskNotReadyError{message: disk + " is being used to create an image. " +
				"The export starts automatically when the image creation finishes"}
		}

		machine := "a running virtual machine"
		if names := attachedVirtualMachineNames(vd); len(names) > 0 {
			machine = "a running virtual machine (" + strings.Join(names, ", ") + ")"
		}

		return &virtualDiskNotReadyError{message: disk + " is attached to " + machine + ". " +
			"Stop the virtual machine, and the export starts automatically, or export a VirtualDiskSnapshot of the disk instead"}
	}

	if vd.Status.Target.PersistentVolumeClaim == "" {
		return &virtualDiskNotReadyError{message: disk + " has no PersistentVolumeClaim in its status yet"}
	}

	return &virtualDiskNotReadyError{message: disk + " is not released for export by the virtualization module yet"}
}

// attachedVirtualMachineNames returns the virtual machines that hold the disk. The status also lists
// machines that only refer to it, for example stopped ones; a virtualization release that does not mark
// the holders leaves nothing to tell them apart by, and then all of them are returned.
func attachedVirtualMachineNames(vd *virtv1alpha2.VirtualDisk) []string {
	var all, mounted []string
	for _, vm := range vd.Status.AttachedToVirtualMachines {
		all = append(all, vm.Name)
		if vm.Mounted {
			mounted = append(mounted, vm.Name)
		}
	}
	if len(mounted) > 0 {
		all = mounted
	}
	sort.Strings(all)

	return all
}
