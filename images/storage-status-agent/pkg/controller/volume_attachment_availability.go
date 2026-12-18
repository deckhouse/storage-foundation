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
	"strings"
	"sync"
	"time"

	virtapi "github.com/deckhouse/virtualization/api/core/v1alpha2" // cspell:ignore virtapi
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils"
	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/monitoring"
	scannerpkg "github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner" // cspell:ignore scannerpkg
	"github.com/deckhouse/storage-foundation/images/storage-status-common/conditions"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/reconcileutil"
)

const ProcessVirtualDiskMounts = scannerpkg.ProcessVirtualDiskMounts

const volumeAttachmentAvailabilityControllerName = "volumeattachmentavailability" // to match with name given by manager

// Condition messages
const (
	MsgVolumeMountsNotScanned             = "Volume mounts have not been scanned"
	MsgVolumeNotMounted                   = "Volume is not mounted on the node"
	MsgVolumeMounted                      = "Volume is mounted on the node"
	MsgNoBackendScanned                   = "No storage backends have been scanned"
	MsgDRBDBackendNotScanned              = "DRBD backend has not been scanned"
	MsgMultipartBackendNotScanned         = "Multipath backend has not been scanned"
	MsgBackendNotSupported                = "Storage backend is not supported"
	MsgBackendNotSupportedAndNoIODetected = MsgBackendNotSupported + " and no IO detected"
	MsgIOsInProgressButNoActivity         = "IOs are in progress but no IO activity detected"
)

type PersistentVolumeAvailabilityReconciler interface {
	reconcile.Reconciler
	HandleScannerChange(ctx context.Context, change scannerpkg.ScannerChange) (requests []reconcile.Request)
}

type persistentVolumeAvailabilityReconciler struct {
	client  client.Client
	log     logr.Logger
	scanner scannerpkg.Scanner
	config  *config.Config

	// volumeSeries remembers which volume_* series this reconciler published
	// per VAA name, so they can be deleted when the VAA goes away, loses its
	// mounts, or its PVC label changes. Guarded by volumeSeriesMu.
	volumeSeriesMu sync.Mutex
	volumeSeries   map[string]volumeSeriesKey
}

type volumeSeriesKey struct{ pv, pvc string }

// publishVolumeSeries records the (pv, pvc) labels now used for a VAA and
// deletes the series of the previous labels if they differ.
func (r *persistentVolumeAvailabilityReconciler) publishVolumeSeries(vaaName string, key volumeSeriesKey) {
	r.volumeSeriesMu.Lock()
	defer r.volumeSeriesMu.Unlock()
	if r.volumeSeries == nil {
		r.volumeSeries = map[string]volumeSeriesKey{}
	}
	if old, ok := r.volumeSeries[vaaName]; ok && old != key {
		monitoring.GetMetrics(r.config.NodeName).DeleteVolumeSeries(old.pv, old.pvc)
	}
	r.volumeSeries[vaaName] = key
}

// dropVolumeSeries deletes the volume_* series previously published for a VAA.
func (r *persistentVolumeAvailabilityReconciler) dropVolumeSeries(vaaName string) {
	r.volumeSeriesMu.Lock()
	defer r.volumeSeriesMu.Unlock()
	if old, ok := r.volumeSeries[vaaName]; ok {
		monitoring.GetMetrics(r.config.NodeName).DeleteVolumeSeries(old.pv, old.pvc)
		delete(r.volumeSeries, vaaName)
	}
}

func NewVolumeAttachmentAvailabilityReconciler(
	client client.Client,
	log logr.Logger,
	scanner scannerpkg.Scanner,
	cfg *config.Config,
) PersistentVolumeAvailabilityReconciler {
	reconciler := &persistentVolumeAvailabilityReconciler{
		client:  client,
		log:     log,
		scanner: scanner,
		config:  cfg,

		volumeSeries: map[string]volumeSeriesKey{},
	}

	return reconciler
}

func AddVolumeAttachmentAvailabilityReconcilerToManager(mgr manager.Manager, scanner scannerpkg.Scanner, cfg *config.Config) error {
	k8client := mgr.GetClient()
	log := mgr.GetLogger().WithValues("controller", volumeAttachmentAvailabilityControllerName)
	reconciler := NewVolumeAttachmentAvailabilityReconciler(k8client, log, scanner, cfg)

	channel := make(chan event.TypedGenericEvent[scannerpkg.ScannerChange])
	// Set up callback to handle PodMount, MultipathInfo, Writable, and Status
	// changes. The queue never blocks the scanner on a slow controller.
	changes := newScannerChangeQueue(func() []scannerpkg.ScannerChange {
		podMounts := scanner.GetPodMountPoints()
		seen := make(map[scannerpkg.PodMountInfo]struct{}, len(podMounts))
		current := make([]scannerpkg.ScannerChange, 0, len(podMounts))
		for _, podMount := range podMounts {
			if _, dup := seen[podMount.PodMountInfo]; dup {
				continue
			}
			seen[podMount.PodMountInfo] = struct{}{}
			current = append(current, scannerpkg.ScannerChange{PodMountInfo: podMount.PodMountInfo})
		}
		return current
	})
	scanner.SetCallback(changes)
	if err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		return changes.Run(ctx, channel)
	})); err != nil {
		return err
	}

	return builder.
		ControllerManagedBy(mgr).
		For(&v1alpha1.VolumeAttachmentAvailability{}).
		WatchesRawSource(
			source.TypedChannel(channel, handler.TypedEnqueueRequestsFromMapFunc(reconciler.HandleScannerChange))).
		Complete(reconciler)
}

// HandleScannerChange handles scanner change events
func (r *persistentVolumeAvailabilityReconciler) HandleScannerChange(ctx context.Context, change scannerpkg.ScannerChange) (requests []reconcile.Request) {
	log := r.log.WithValues(
		"change", change,
		"watch", "scanner",
		"nodeName", r.config.NodeName,
	)

	// Handle status changes - trigger reconciliation for all VAAs on this node
	if change.MountPointScannedHasChanged {
		log.V(1).Info("Status change detected, triggering reconciliation for all VAAs on node")

		// List all VAAs for this node and create reconcile requests for each
		var vaaList v1alpha1.VolumeAttachmentAvailabilityList
		err := r.client.List(ctx, &vaaList, client.MatchingLabels{v1alpha1.NodeNameLabel: r.config.NodeName})
		if err != nil {
			log.Error(err, "Failed to list VAAs for node during status change")
		} else {
			log.V(1).Info("Found VAAs to reconcile due to status change", "count", len(vaaList.Items))
			for _, vaa := range vaaList.Items {
				requests = append(requests, reconcile.Request{
					NamespacedName: types.NamespacedName{Name: vaa.Name},
				})
			}
		}
	} else {
		// Handle PodMountInfo changes - reconcile specific VAA
		var pvName string

		// For Virtual hotplug disks, resolve to actual PV name
		if ProcessVirtualDiskMounts && change.PvName == "" && change.VirtualDiskName != "" {
			resolvedPVName, err := r.resolveVirtualHotplugDiskToPVName(ctx, change.PodUID, change.VirtualDiskName, log)
			if err != nil {
				log.Error(err, "Failed to resolve Virtual hotplug disk to PV name")
				// Continue with empty PV name - this will be handled gracefully
			} else {
				pvName = resolvedPVName
			}
		} else {
			pvName = change.PvName
		}

		// Only create reconcile request if we have a valid identifier
		if pvName != "" {
			vaaSpec := v1alpha1.VolumeAttachmentAvailabilitySpec{
				NodeName:             r.config.NodeName,
				PersistentVolumeName: pvName,
			}
			vaaName := vaaSpec.GenerateVAAName()

			// Try to create the VolumeAttachmentAvailability resource if it doesn't exist
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: vaaName,
				},
				Spec: vaaSpec,
			}
			_ = vaa.UpdateLabels()

			err := r.client.Create(ctx, vaa)
			if err != nil && !k8errors.IsAlreadyExists(err) {
				log.Error(err, "Failed to create VolumeAttachmentAvailability resource", "name", vaaName)
				return
			}

			// Schedule reconciliation regardless of whether we created it or it already existed
			// Status updates should be handled in the Reconcile method, not in watch handlers
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Name: vaaName,
				},
			})
		}
	}

	log.V(1).Info("Scheduled", "requests", requests)

	return requests
}

// Reconcile implements reconcile.Reconciler. A status write conflict (the
// agent and the controller update the same objects) is a quiet retry, not an
// error.
func (r *persistentVolumeAvailabilityReconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	result, err := r.reconcileObject(ctx, request)
	return reconcileutil.QuietConflict(r.log, result, err)
}

// reconcileObject does the work of Reconcile.
//
//nolint:unparam // keeps the reconcile.Reconciler result so Reconcile can pass it through QuietConflict
func (r *persistentVolumeAvailabilityReconciler) reconcileObject(
	ctx context.Context,
	request reconcile.Request,
) (result reconcile.Result, err error) {
	log := r.log.WithValues("requestName", request.Name)
	log.Info("Reconciling VolumeAttachmentAvailability")

	if request.Namespace != "" {
		log.Info("Namespace is not empty. Skipping", "requestNamespace", request.Namespace)
		return reconcile.Result{}, nil
	}

	// Get the VolumeAttachmentAvailability to understand what we're reconciling
	var vaa v1alpha1.VolumeAttachmentAvailability
	err = r.client.Get(ctx, types.NamespacedName{Name: request.Name}, &vaa)
	if k8errors.IsNotFound(err) {
		log.Info("VolumeAttachmentAvailability not found, skipping reconciliation")
		r.dropVolumeSeries(request.Name)
		return reconcile.Result{}, nil
	} else if err != nil {
		log.Error(err, "cannot get VolumeAttachmentAvailability")
		return
	}

	// Check if VAA belongs to this node
	if vaa.Spec.NodeName != r.config.NodeName {
		log.Info("VAA belongs to different node, skipping reconciliation",
			"vaaNodeName", vaa.Spec.NodeName,
			"currentNodeName", r.config.NodeName)
		return reconcile.Result{}, nil
	}

	cacheStatus := r.scanner.GetStatus()

	// Log PV details for debugging
	log.V(1).Info("PV details for VAA status update",
		"pvName", vaa.Spec.PersistentVolumeName,
		"nodeName", vaa.Spec.NodeName,
	)

	// Check if the volume is actually mounted on this node
	var allPodMounts []scannerpkg.PodMount

	// Get all pod mounts for this PV - this gives us all pods using the volume
	allPodMounts = r.scanner.FindAllPodMountsByPVName(vaa.Spec.PersistentVolumeName)

	// Also check for VirtualDisk mounts and append them
	if ProcessVirtualDiskMounts {
		virtualDiskName, err := r.resolvePVToVirtualDiskName(ctx, vaa.Spec.PersistentVolumeName, log)
		if err != nil {
			log.Error(err, "Failed to resolve PV to VirtualDisk name")
		} else if virtualDiskName != "" {
			vdPodMounts := r.scanner.FindAllPodMountsByVirtualDiskName(virtualDiskName)
			allPodMounts = append(allPodMounts, vdPodMounts...)
		}
	}

	// Check if mounted after collecting all pod mounts
	isMounted := len(allPodMounts) > 0
	log.V(1).Info("Volume mount status check",
		"pvName", vaa.Spec.PersistentVolumeName,
		"isMounted", isMounted)

	// Track if any status changes were made
	statusChanged := false
	mountedCondition := metav1.Condition{
		Type: v1alpha1.MountedCondition,
	}

	if isMounted && cacheStatus.MountPointsScanned {
		mountedCondition.Status = metav1.ConditionTrue
		mountedCondition.Reason = v1alpha1.ReadyReason
		mountedCondition.Message = MsgVolumeMounted
	} else {
		if cacheStatus.MountPointsScanned {
			mountedCondition.Status = metav1.ConditionFalse
			mountedCondition.Reason = v1alpha1.PendingReason
			mountedCondition.Message = MsgVolumeNotMounted
		} else {
			mountedCondition.Status = metav1.ConditionUnknown
			mountedCondition.Reason = v1alpha1.PendingReason
			mountedCondition.Message = MsgVolumeMountsNotScanned
		}
	}

	if conditions.SetConditionIfChanged(&vaa.Status, mountedCondition) {
		statusChanged = true
	}

	// Check mount status and backend readiness for all pod mounts
	// Functions will handle the case when there are no mounts
	if r.updateVAAMountReadyCondition(&vaa, allPodMounts, log) {
		statusChanged = true
	}

	if r.updateVAAMountWritableCondition(&vaa, allPodMounts, log) {
		statusChanged = true
	}

	if r.updateVAAVolumeSpaceCondition(&vaa, allPodMounts, log) {
		statusChanged = true
	}

	// Initialize StorageBackendReady condition
	if r.updateVAAStorageBackendReadyCondition(&vaa, allPodMounts, cacheStatus, log) {
		statusChanged = true
	}

	// Update pods status field - pass all pod mounts we already found
	if r.updateVAAPods(ctx, &vaa.Status, vaa.Spec.PersistentVolumeName, allPodMounts, log) {
		statusChanged = true
	}

	// Update status only if it was modified
	if statusChanged {
		err = r.client.Status().Update(ctx, &vaa)
		if err != nil {
			if quiet, done := vaaWriteOutcome(log, err); quiet {
				err = done
				return
			}
			log.Error(err, "cannot update VolumeAttachmentAvailability status")
			return
		}
	}

	// For existing VAA resources, we just need to ensure labels are up to date
	// The actual PodMount changes are handled by callbacks
	if vaa.UpdateLabels() {
		// Update metadata (labels)

		err = r.client.Update(ctx, &vaa)
		if err != nil {
			if quiet, done := vaaWriteOutcome(log, err); quiet {
				err = done
				return
			}
			log.Error(err, "cannot update VolumeAttachmentAvailability metadata")
			return
		}
	}

	log.Info("Successfully reconciled VolumeAttachmentAvailability",
		"name", vaa.Name,
		"namespace", vaa.Namespace,
		"nodeName", vaa.Spec.NodeName,
		"pvName", vaa.Spec.PersistentVolumeName,
		"pvcReference", vaa.Status.PVCRef,
		"mounted", isMounted,
		"pvName", vaa.Spec.PersistentVolumeName)

	return reconcile.Result{}, nil
}

// createVAAStorageBackendReadyConditionForMultipart creates the StorageBackendReady condition for a VAA based on multipath readiness
func (r *persistentVolumeAvailabilityReconciler) createVAAStorageBackendReadyConditionForMultipart(multipathInfo scannerpkg.MultipathInfo) metav1.Condition {
	var conditionStatus metav1.ConditionStatus
	var reason, message string

	// Determine the condition status based on multipath readiness
	switch multipathInfo.MultipathReady {
	case "1":
		conditionStatus = metav1.ConditionTrue
		reason = v1alpha1.ReadyReason
		message = "Multipath device is ready"
	case "0":
		conditionStatus = metav1.ConditionFalse
		reason = v1alpha1.PendingReason
		message = "Multipath device is not ready"
	default:
		conditionStatus = metav1.ConditionUnknown
		reason = v1alpha1.PendingReason
		message = "Multipath device readiness unknown"
	}

	// The map as a whole being ready doesn't mean every path is: losing
	// redundancy is itself worth surfacing, not just a message on an
	// otherwise-green condition, so this downgrades Ready to False --
	// TotalPaths == 0 means the path count couldn't be determined, not
	// that there are truly zero paths, so it's left alone in that case.
	if conditionStatus == metav1.ConditionTrue && multipathInfo.TotalPaths > 0 && multipathInfo.ActivePaths < multipathInfo.TotalPaths {
		conditionStatus = metav1.ConditionFalse
		reason = v1alpha1.DegradedReason
		message = fmt.Sprintf("Multipath device has %d of %d paths active", multipathInfo.ActivePaths, multipathInfo.TotalPaths)
	}

	return metav1.Condition{
		Type:    v1alpha1.StorageBackendReadyCondition,
		Status:  conditionStatus,
		Reason:  reason,
		Message: message,
	}
}

// createVAAStorageBackendReadyConditionForNVMe creates the StorageBackendReady
// condition for a VAA based on the backing NVMe controller's sysfs state
// (drivers/nvme/host/sysfs.c's state_name table: new, live, resetting,
// connecting, deleting, "deleting (no IO)", dead).
func (r *persistentVolumeAvailabilityReconciler) createVAAStorageBackendReadyConditionForNVMe(nvmeControllerState string) metav1.Condition {
	var conditionStatus metav1.ConditionStatus
	var reason, message string

	switch nvmeControllerState {
	case "live":
		conditionStatus = metav1.ConditionTrue
		reason = v1alpha1.ReadyReason
		message = "NVMe controller is live"
	case "new", "connecting", "resetting":
		conditionStatus = metav1.ConditionUnknown
		reason = v1alpha1.PendingReason
		message = fmt.Sprintf("NVMe controller state is %q", nvmeControllerState)
	case "deleting", "deleting (no IO)", "dead":
		conditionStatus = metav1.ConditionFalse
		reason = v1alpha1.FailureReason
		message = fmt.Sprintf("NVMe controller state is %q", nvmeControllerState)
	default:
		conditionStatus = metav1.ConditionUnknown
		reason = v1alpha1.PendingReason
		message = fmt.Sprintf("NVMe controller state %q is not recognized", nvmeControllerState)
	}

	return metav1.Condition{
		Type:    v1alpha1.StorageBackendReadyCondition,
		Status:  conditionStatus,
		Reason:  reason,
		Message: message,
	}
}

// createVAAStorageBackendReadyConditionForISCSI creates the StorageBackendReady
// condition for a VAA based on the backing iSCSI session's sysfs state
// (drivers/scsi/scsi_transport_iscsi.c's iscsi_session_state_names table:
// LOGGED_IN, FAILED, FREE).
func (r *persistentVolumeAvailabilityReconciler) createVAAStorageBackendReadyConditionForISCSI(iscsiSessionState string) metav1.Condition {
	var conditionStatus metav1.ConditionStatus
	var reason, message string

	switch iscsiSessionState {
	case "LOGGED_IN":
		conditionStatus = metav1.ConditionTrue
		reason = v1alpha1.ReadyReason
		message = "iSCSI session is logged in"
	case "FAILED":
		conditionStatus = metav1.ConditionFalse
		reason = v1alpha1.FailureReason
		message = "iSCSI session has failed"
	case "FREE":
		conditionStatus = metav1.ConditionUnknown
		reason = v1alpha1.PendingReason
		message = "iSCSI session is not yet bound"
	default:
		conditionStatus = metav1.ConditionUnknown
		reason = v1alpha1.PendingReason
		message = fmt.Sprintf("iSCSI session state %q is not recognized", iscsiSessionState)
	}

	return metav1.Condition{
		Type:    v1alpha1.StorageBackendReadyCondition,
		Status:  conditionStatus,
		Reason:  reason,
		Message: message,
	}
}

// createVAAStorageBackendReadyConditionForDRBDResource creates the StorageBackendReady condition for a VAA based on DRBD resource status
func (r *persistentVolumeAvailabilityReconciler) createVAAStorageBackendReadyConditionForDRBDResource(drbdResource drbdutils.Resource) metav1.Condition {
	log := r.log.WithValues("drbdResource", drbdResource)
	var conditionStatus metav1.ConditionStatus
	var reason, message string

	log.V(2).Info("Evaluating DRBD resource for StorageBackendReady condition")

	// Check device disk states first
	var diskStates []string
	var connectionStates []string

	// Collect device disk states
	for _, device := range drbdResource.Devices {
		if device.DiskState != "" {
			diskStates = append(diskStates, device.DiskState)
		}
	}

	// Collect connection states
	for _, conn := range drbdResource.Connections {
		if conn.ConnectionState != "" {
			connectionStates = append(connectionStates, conn.ConnectionState)
		}
	}

	log = log.WithValues("diskStates", diskStates, "connectionStates", connectionStates)

	// Create separate strings for disk and connection states
	var diskStatesStr string
	var connectionStatesStr string

	if len(diskStates) > 0 {
		diskStatesStr = fmt.Sprintf(" [disk states: %s]", strings.Join(diskStates, ", "))
	}
	if len(connectionStates) > 0 {
		connectionStatesStr = fmt.Sprintf(" [connection states: %s]", strings.Join(connectionStates, ", "))
	}

	// Check if resource is suspended
	if drbdResource.Suspended {
		conditionStatus = metav1.ConditionFalse
		reason = v1alpha1.PendingReason
		var suspensionReasons []string
		if drbdResource.SuspendedUser {
			suspensionReasons = append(suspensionReasons, "user")
		}
		if drbdResource.SuspendedNoData {
			suspensionReasons = append(suspensionReasons, "no-data")
		}
		if drbdResource.SuspendedFencing {
			suspensionReasons = append(suspensionReasons, "fencing")
		}
		if drbdResource.SuspendedQuorum {
			suspensionReasons = append(suspensionReasons, "quorum")
		}
		message = fmt.Sprintf("DRBD resource '%s' is suspended", drbdResource.Name)
		if len(suspensionReasons) > 0 {
			message += fmt.Sprintf(" (%s)", strings.Join(suspensionReasons, ", "))
		}
		message += diskStatesStr + connectionStatesStr

		log.V(2).Info("DRBD resource is suspended, setting StorageBackendReady to False",
			"suspensionReasons", suspensionReasons,
			"finalMessage", message)
	} else {
		// Check if disk states indicate readiness
		allDisksUp := true
		for _, diskState := range diskStates {
			if diskState != "UpToDate" && diskState != "Consistent" && diskState != "Diskless" {
				allDisksUp = false
				break
			}
		}

		log = log.WithValues("allDisksUp", allDisksUp)

		// Check if connection states indicate readiness
		hasGoodConnection := false
		for _, connState := range connectionStates {
			if connState == "Connected" || connState == "SyncSource" || connState == "SyncTarget" {
				hasGoodConnection = true
				break
			}
		}

		log = log.WithValues("hasGoodConnection", hasGoodConnection)

		if allDisksUp && (hasGoodConnection || len(connectionStates) == 0) {
			// All devices are up and connections are good (or no connections)
			conditionStatus = metav1.ConditionTrue
			reason = v1alpha1.ReadyReason
			message = fmt.Sprintf("DRBD resource '%s' is ready%s%s", drbdResource.Name, diskStatesStr, connectionStatesStr)

			log.V(2).Info("DRBD resource is ready, setting StorageBackendReady to True",
				"allDisksUp", allDisksUp,
				"hasGoodConnection", hasGoodConnection,
				"finalMessage", message)
		} else {
			// Some devices or connections are not ready
			conditionStatus = metav1.ConditionFalse
			reason = v1alpha1.PendingReason
			message = fmt.Sprintf("DRBD resource '%s' is not ready%s%s", drbdResource.Name, diskStatesStr, connectionStatesStr)

			log.V(2).Info("DRBD resource is not ready, setting StorageBackendReady to False",
				"allDisksUp", allDisksUp,
				"hasGoodConnection", hasGoodConnection,
				"finalMessage", message)
		}
	}

	condition := metav1.Condition{
		Type:    v1alpha1.StorageBackendReadyCondition,
		Status:  conditionStatus,
		Reason:  reason,
		Message: message,
	}

	log.V(2).Info("DRBD condition generated", "condition", condition)

	return condition
}

// checkIOActivityForPodMounts checks for IO activity in the last minute for pod mounts
// Returns true if IO was detected, whether stats were found, and whether IOs are in progress
func (r *persistentVolumeAvailabilityReconciler) checkIOActivityForPodMounts(
	podMounts []scannerpkg.PodMount,
	log logr.Logger,
) (hasIO bool, statsFound bool, hasIOsInProgress bool) {
	now := time.Now()
	requestedInterval := 1 * time.Minute

	// Try to find disk stats for any of the pod mounts
	for _, podMount := range podMounts {
		log := log.WithValues("podMount", podMount)
		// Look for disk stats for this pod mount
		stats, found := r.scanner.FindDiskStatsByPodMount(podMount)
		if !found {
			log.V(1).Info("Disk stats not found")
			continue
		}

		statsFound = true

		log = log.WithValues("stats", stats)

		// Check for IOs in progress (instantaneous value)
		iosInProgress := stats.IOsInProgress.Value()
		if iosInProgress > 0 {
			hasIOsInProgress = true
			log = log.WithValues("iosInProgress", iosInProgress)
		}

		// Check for IO activity in the last minute
		readIOChange := stats.ReadIOs.GetChangeForInterval(requestedInterval, now)
		readsMergedChange := stats.ReadsMerged.GetChangeForInterval(requestedInterval, now)

		writeIOChange := stats.WriteIOs.GetChangeForInterval(requestedInterval, now)
		writesMergedChange := stats.WritesMerged.GetChangeForInterval(requestedInterval, now)

		discardsChange := stats.DiscardsCompleted.GetChangeForInterval(requestedInterval, now)
		discardsMergedChanges := stats.DiscardsMerged.GetChangeForInterval(requestedInterval, now)

		totalIOChange := readIOChange.Change() + readsMergedChange.Change() +
			writeIOChange.Change() + writesMergedChange.Change() +
			discardsChange.Change() + discardsMergedChanges.Change()

		log = log.WithValues(
			"readIOChange", readIOChange,
			"readsMergedChange", readsMergedChange,
			"writeIOChange", writeIOChange,
			"writesMergedChange", writesMergedChange,
			"discardsChange", discardsChange,
			"discardsMergedChanges", discardsMergedChanges,
			"totalIOChange", totalIOChange)

		if totalIOChange > 0 {
			log.V(1).Info("I/O Change found")
			hasIO = true
			return
		}
		log.V(1).Info("I/O Change not found")
	}

	return
}

// updateVAAStorageBackendReadyCondition initializes the StorageBackendReady condition for a new VAA
// Returns true if the condition was changed, false otherwise
// It checks all pod mounts to find backend information (DRBD or multipath)
// If no mounts are present, sets the condition to Unknown with MsgVolumeNotMounted message
func (r *persistentVolumeAvailabilityReconciler) updateVAAStorageBackendReadyCondition(
	vaa *v1alpha1.VolumeAttachmentAvailability,
	podMounts []scannerpkg.PodMount,
	cacheStatus scannerpkg.Status,
	log logr.Logger,
) bool {
	var condition metav1.Condition

	// If no mounts, set condition to Unknown
	if len(podMounts) == 0 {
		condition = metav1.Condition{
			Type:    v1alpha1.StorageBackendReadyCondition,
			Status:  metav1.ConditionUnknown,
			Reason:  v1alpha1.PendingReason,
			Message: MsgVolumeNotMounted,
		}
		changed := conditions.SetConditionIfChanged(&vaa.Status, condition)
		if changed {
			log.Info("Initialized VAA StorageBackendReady condition - no mounts",
				"vaaName", vaa.Name,
				"pvName", vaa.Spec.PersistentVolumeName)
		}
		return changed
	}

	// Try to find backend info from any of the pod mounts
	// Backend info (DRBD/multipath/NVMe) should be the same for all mounts of the same volume
	// First try to find backend by traversing device mapper slaves (for cases like LVM on top of DRBD)
	// DRBD takes priority over multipath and NVMe, so we continue checking if we find those but keep them as fallback
	var multipathBackendResult *scannerpkg.StorageBackendResult
	var nvmeBackendResult *scannerpkg.StorageBackendResult
	var iscsiBackendResult *scannerpkg.StorageBackendResult
	for _, podMount := range podMounts {
		log.V(1).Info("Trying to find storage backend by traversing slaves", "podMount", podMount)
		backendResult, err := r.scanner.FindStorageBackendByPodMount(podMount)
		if err != nil {
			log.V(1).Info("Error finding storage backend by traversing slaves", "podMount", podMount, "error", err)
			continue
		}
		if backendResult.DRBDResource != nil {
			log = log.WithValues("drbdResourceFound", true, "drbdResource", backendResult.DRBDResource)
			log.Info("Found DRBD resource by traversing slaves", "drbdResource", backendResult.DRBDResource.Name)
			condition = r.createVAAStorageBackendReadyConditionForDRBDResource(*backendResult.DRBDResource)
			break
		}
		if backendResult.MultipathInfo != nil {
			log = log.WithValues("multipathInfoFound", true, "multipathInfo", backendResult.MultipathInfo)
			log.V(1).Info("Found multipath info by traversing slaves, continuing search for DRBD", "multipathDevice", backendResult.MultipathInfo.Device)
			// Keep multipath as fallback but continue checking other pod mounts for DRBD
			if multipathBackendResult == nil {
				multipathBackendResult = &backendResult
			}
			continue
		}
		if backendResult.NVMeControllerState != nil {
			log = log.WithValues("nvmeControllerStateFound", true, "nvmeControllerState", *backendResult.NVMeControllerState)
			log.V(1).Info("Found NVMe controller state by traversing slaves, continuing search for DRBD/multipath", "nvmeControllerState", *backendResult.NVMeControllerState)
			// Keep NVMe as fallback but continue checking other pod mounts for DRBD/multipath
			if nvmeBackendResult == nil {
				nvmeBackendResult = &backendResult
			}
			continue
		}
		if backendResult.ISCSISessionState != nil {
			log = log.WithValues("iscsiSessionStateFound", true, "iscsiSessionState", *backendResult.ISCSISessionState)
			log.V(1).Info("Found iSCSI session state by traversing slaves, continuing search for DRBD/multipath/NVMe", "iscsiSessionState", *backendResult.ISCSISessionState)
			// Keep iSCSI as fallback but continue checking other pod mounts for DRBD/multipath/NVMe
			if iscsiBackendResult == nil {
				iscsiBackendResult = &backendResult
			}
		}
	}

	// If we found multipath but no DRBD, use multipath
	if condition.Type == "" && multipathBackendResult != nil {
		log = log.WithValues("multipathInfoFound", true, "multipathInfo", multipathBackendResult.MultipathInfo)
		log.Info("Found multipath info by traversing slaves (no DRBD found)", "multipathDevice", multipathBackendResult.MultipathInfo.Device)
		condition = r.createVAAStorageBackendReadyConditionForMultipart(*multipathBackendResult.MultipathInfo)
	}

	// If we found an NVMe controller but no DRBD/multipath, use it
	if condition.Type == "" && nvmeBackendResult != nil {
		log = log.WithValues("nvmeControllerStateFound", true, "nvmeControllerState", *nvmeBackendResult.NVMeControllerState)
		log.Info("Found NVMe controller state by traversing slaves (no DRBD/multipath found)", "nvmeControllerState", *nvmeBackendResult.NVMeControllerState)
		condition = r.createVAAStorageBackendReadyConditionForNVMe(*nvmeBackendResult.NVMeControllerState)
	}

	// If we found an iSCSI session but no DRBD/multipath/NVMe, use it
	if condition.Type == "" && iscsiBackendResult != nil {
		log = log.WithValues("iscsiSessionStateFound", true, "iscsiSessionState", *iscsiBackendResult.ISCSISessionState)
		log.Info("Found iSCSI session state by traversing slaves (no DRBD/multipath/NVMe found)", "iscsiSessionState", *iscsiBackendResult.ISCSISessionState)
		condition = r.createVAAStorageBackendReadyConditionForISCSI(*iscsiBackendResult.ISCSISessionState)
	}

	// If no backend info found after checking all pod mounts, check for IO activity
	if condition.Type == "" {
		condition = metav1.Condition{
			Type:   v1alpha1.StorageBackendReadyCondition,
			Status: metav1.ConditionUnknown,
			Reason: v1alpha1.PendingReason,
		}

		// Check for IO activity in the last minute
		const requestedInterval = 1 * time.Minute
		hasIO, statsFound, hasIOsInProgress := r.checkIOActivityForPodMounts(podMounts, log)

		log = log.WithValues("hasIO", hasIO, "hasIOsInProgress", hasIOsInProgress)
		switch {
		case hasIO:
			// IO detected - set status to True
			condition.Status = metav1.ConditionTrue
			condition.Reason = v1alpha1.ReadyReason
			// Use stable message without actual interval to avoid unnecessary updates
			condition.Message = fmt.Sprintf("IO activity detected in the last %s", requestedInterval)
		case hasIOsInProgress:
			// IOs in progress but no IO activity detected - set status to False
			condition.Status = metav1.ConditionFalse
			condition.Reason = v1alpha1.PendingReason
			condition.Message = MsgIOsInProgressButNoActivity
		// No IO detected and no IOs in progress - keep Unknown status
		// Use stable message without actual interval to avoid unnecessary updates
		case !cacheStatus.DRBDStatusScanned && !cacheStatus.UdevDataScanned:
			condition.Message = MsgNoBackendScanned
		case !cacheStatus.DRBDStatusScanned:
			condition.Message = MsgDRBDBackendNotScanned
		case !cacheStatus.UdevDataScanned:
			condition.Message = MsgMultipartBackendNotScanned
		case statsFound:
			condition.Message = MsgBackendNotSupportedAndNoIODetected
		default:
			condition.Message = MsgBackendNotSupported
		}
	}

	changed := conditions.SetConditionIfChanged(&vaa.Status, condition)

	log.Info("Initialized VAA StorageBackendReady condition",
		"vaaName", vaa.Name,
		"pvName", vaa.Spec.PersistentVolumeName,
		"conditionStatus", condition.Status,
		"reason", condition.Reason,
		"changed", changed)

	return changed
}

// updateVAAMountReadyCondition updates the MountReady condition for a VAA based on mount status match
// Returns true if the condition was changed, false otherwise
// It checks all pod mounts and sets the condition based on the worst status found
// If no mounts are present, sets the condition to Unknown with MsgVolumeNotMounted message
func (r *persistentVolumeAvailabilityReconciler) updateVAAMountReadyCondition(vaa *v1alpha1.VolumeAttachmentAvailability, podMounts []scannerpkg.PodMount, log logr.Logger) bool {
	// If no mounts, set condition to Unknown
	if len(podMounts) == 0 {
		condition := metav1.Condition{
			Type:    v1alpha1.MountReadyCondition,
			Status:  metav1.ConditionUnknown,
			Reason:  v1alpha1.PendingReason,
			Message: MsgVolumeNotMounted,
		}
		changed := conditions.SetConditionIfChanged(&vaa.Status, condition)
		if changed {
			log.Info("Updated VAA MountReady condition - no mounts",
				"vaaName", vaa.Name,
				"pvName", vaa.Spec.PersistentVolumeName)
		}
		return changed
	}

	// Check mount status for all pod mounts
	// Use the worst status: False > Unknown > True
	var realReason, message string
	var allOK = true
	var anyUnknown = false

	for _, podMount := range podMounts {
		// Get actual mount status from mount status cache
		mountStatus, hasStatusFlag := r.scanner.GetMountStatus(podMount.MountPoint.MountPoint)

		log.V(1).Info("Mount status check result",
			"podUID", podMount.PodUID,
			"pvName", podMount.PvName,
			"hasStatusFlag", hasStatusFlag,
			"isOK", mountStatus.IsOK(),
			"statusReason", mountStatus.GetReason())

		if !hasStatusFlag {
			anyUnknown = true
		} else if !mountStatus.IsOK() {
			// Found a mount with issues - mark as not OK
			allOK = false
			realReason = mountStatus.GetReason()
		}
	}

	// Determine final condition based on all mounts checked
	var conditionStatus metav1.ConditionStatus
	var reason string
	switch {
	case !allOK:
		conditionStatus = metav1.ConditionFalse
		reason = v1alpha1.FailureReason
		message = fmt.Sprintf("Mount status indicates an issue: %s", realReason)
	case anyUnknown:
		conditionStatus = metav1.ConditionUnknown
		reason = v1alpha1.PendingReason
		message = "Mount status not yet tested for some mounts"
	default:
		conditionStatus = metav1.ConditionTrue
		reason = v1alpha1.ReadyReason
		message = "All mount statuses are OK"
	}

	// Set or update the MountReady condition
	condition := metav1.Condition{
		Type:    v1alpha1.MountReadyCondition,
		Status:  conditionStatus,
		Reason:  reason,
		Message: message,
	}
	changed := conditions.SetConditionIfChanged(&vaa.Status, condition)

	log.Info("Updated VAA MountReady condition",
		"vaaName", vaa.Name,
		"pvName", vaa.Spec.PersistentVolumeName,
		"conditionStatus", conditionStatus,
		"reason", reason,
		"mountCount", len(podMounts),
		"changed", changed)

	return changed
}

// updateVAAMountWritableCondition updates the MountWritable condition for a VAA.
// Unlike MountReady (which flags filesystem *error* states), this flags a mount
// that was writable when first observed but is now read-only -- an unexpected
// remount, as opposed to a volume that was intentionally read-only from the start.
// Returns true if the condition was changed, false otherwise.
func (r *persistentVolumeAvailabilityReconciler) updateVAAMountWritableCondition(vaa *v1alpha1.VolumeAttachmentAvailability, podMounts []scannerpkg.PodMount, log logr.Logger) bool {
	if len(podMounts) == 0 {
		condition := metav1.Condition{
			Type:    v1alpha1.MountWritableCondition,
			Status:  metav1.ConditionUnknown,
			Reason:  v1alpha1.PendingReason,
			Message: MsgVolumeNotMounted,
		}
		changed := conditions.SetConditionIfChanged(&vaa.Status, condition)
		if changed {
			log.Info("Updated VAA MountWritable condition - no mounts",
				"vaaName", vaa.Name,
				"pvName", vaa.Spec.PersistentVolumeName)
		}
		return changed
	}

	var anyUnexpectedlyReadOnly = false
	var anyUnknown = false

	for _, podMount := range podMounts {
		unexpected, known := r.scanner.IsMountUnexpectedlyReadOnly(podMount.MountPoint.MountPoint)

		log.V(1).Info("Mount writability baseline check result",
			"podUID", podMount.PodUID,
			"pvName", podMount.PvName,
			"known", known,
			"unexpectedlyReadOnly", unexpected)

		if !known {
			anyUnknown = true
		} else if unexpected {
			anyUnexpectedlyReadOnly = true
		}
	}

	var conditionStatus metav1.ConditionStatus
	var reason, message string
	switch {
	case anyUnexpectedlyReadOnly:
		conditionStatus = metav1.ConditionFalse
		reason = v1alpha1.FailureReason
		message = "Volume was writable but is now unexpectedly mounted read-only"
	case anyUnknown:
		conditionStatus = metav1.ConditionUnknown
		reason = v1alpha1.PendingReason
		message = "Mount writability baseline not yet established for some mounts"
	default:
		conditionStatus = metav1.ConditionTrue
		reason = v1alpha1.ReadyReason
		message = "Volume mode matches how it was first observed"
	}

	condition := metav1.Condition{
		Type:    v1alpha1.MountWritableCondition,
		Status:  conditionStatus,
		Reason:  reason,
		Message: message,
	}
	changed := conditions.SetConditionIfChanged(&vaa.Status, condition)

	log.Info("Updated VAA MountWritable condition",
		"vaaName", vaa.Name,
		"pvName", vaa.Spec.PersistentVolumeName,
		"conditionStatus", conditionStatus,
		"reason", reason,
		"mountCount", len(podMounts),
		"changed", changed)

	return changed
}

// updateVAAVolumeSpaceCondition reports free capacity against the
// module-wide warning/critical thresholds. Unlike MountWritable/MountReady,
// this is never a hard failure by itself at the warning tier -- a volume
// that's 85% full is still fully usable, just worth flagging before it
// becomes the critical tier (a real risk of ENOSPC-driven write failures).
func (r *persistentVolumeAvailabilityReconciler) updateVAAVolumeSpaceCondition(vaa *v1alpha1.VolumeAttachmentAvailability, podMounts []scannerpkg.PodMount, log logr.Logger) bool {
	if len(podMounts) == 0 {
		r.dropVolumeSeries(vaa.Name)
		condition := metav1.Condition{
			Type:    v1alpha1.VolumeSpaceAvailableCondition,
			Status:  metav1.ConditionUnknown,
			Reason:  v1alpha1.PendingReason,
			Message: MsgVolumeNotMounted,
		}
		return conditions.SetConditionIfChanged(&vaa.Status, condition)
	}

	var worstUsedPercent float64
	var anyKnown bool

	var pvcName string
	if vaa.Status.PVCRef != nil {
		pvcName = vaa.Status.PVCRef.Name
	}
	m := monitoring.GetMetrics(r.config.NodeName)

	// Drop series published under a previous pvc label before setting new ones.
	r.publishVolumeSeries(vaa.Name, volumeSeriesKey{pv: vaa.Spec.PersistentVolumeName, pvc: pvcName})

	for _, podMount := range podMounts {
		space, known := r.scanner.GetMountSpace(podMount.MountPoint.MountPoint)
		if !known {
			continue
		}
		anyKnown = true

		m.VolumeFreeBytes(vaa.Spec.PersistentVolumeName, pvcName).Set(float64(space.FreeBytes))
		m.VolumeTotalBytes(vaa.Spec.PersistentVolumeName, pvcName).Set(float64(space.TotalBytes))
		m.VolumeFreeInodes(vaa.Spec.PersistentVolumeName, pvcName).Set(float64(space.FreeInodes))
		m.VolumeTotalInodes(vaa.Spec.PersistentVolumeName, pvcName).Set(float64(space.TotalInodes))

		usedPercent := 100 - space.FreePercent()
		if inodeUsedPercent := 100 - space.FreeInodePercent(); inodeUsedPercent > usedPercent {
			usedPercent = inodeUsedPercent
		}
		if usedPercent > worstUsedPercent {
			worstUsedPercent = usedPercent
		}
	}

	if !anyKnown {
		r.dropVolumeSeries(vaa.Name)
	}

	var conditionStatus metav1.ConditionStatus
	var reason, message string
	switch {
	case !anyKnown:
		conditionStatus = metav1.ConditionUnknown
		reason = v1alpha1.PendingReason
		message = "Free space not yet determined"
	case worstUsedPercent >= float64(r.config.SpaceCriticalPercent):
		conditionStatus = metav1.ConditionFalse
		reason = v1alpha1.FailureReason
		message = fmt.Sprintf("Volume is %.1f%% full, at or above the critical threshold (%d%%)", worstUsedPercent, r.config.SpaceCriticalPercent)
	case worstUsedPercent >= float64(r.config.SpaceWarningPercent):
		conditionStatus = metav1.ConditionTrue
		reason = v1alpha1.NearFullReason
		message = fmt.Sprintf("Volume is %.1f%% full, at or above the warning threshold (%d%%)", worstUsedPercent, r.config.SpaceWarningPercent)
	default:
		conditionStatus = metav1.ConditionTrue
		reason = v1alpha1.ReadyReason
		message = fmt.Sprintf("Volume is %.1f%% full", worstUsedPercent)
	}

	condition := metav1.Condition{
		Type:    v1alpha1.VolumeSpaceAvailableCondition,
		Status:  conditionStatus,
		Reason:  reason,
		Message: message,
	}
	changed := conditions.SetConditionIfChanged(&vaa.Status, condition)

	log.Info("Updated VAA VolumeSpaceAvailable condition",
		"vaaName", vaa.Name,
		"pvName", vaa.Spec.PersistentVolumeName,
		"conditionStatus", conditionStatus,
		"reason", reason,
		"worstUsedPercent", worstUsedPercent,
		"changed", changed)

	return changed
}

// resolvePVToVirtualDiskName resolves a PV to its corresponding VirtualDisk name
// by following the chain: PV -> claimRef -> ownerReferences -> VirtualDisk.Name
func (r *persistentVolumeAvailabilityReconciler) resolvePVToVirtualDiskName(
	ctx context.Context,
	pvName string,
	log logr.Logger,
) (string, error) {
	log = log.WithValues("pvName", pvName)

	// Get the PV
	var pv corev1.PersistentVolume
	err := r.client.Get(ctx, types.NamespacedName{Name: pvName}, &pv)
	if err != nil {
		if k8errors.IsNotFound(err) {
			log.V(1).Info("PV not found")
			return "", nil
		}
		log.Error(err, "Failed to get PV")
		return "", fmt.Errorf("getting PV: %w", err)
	}

	// Check if PV has a claimRef
	if pv.Spec.ClaimRef == nil {
		log.V(1).Info("PV has no claimRef")
		return "", nil
	}

	log = log.WithValues("claimRef", pv.Spec.ClaimRef.Name, "claimNamespace", pv.Spec.ClaimRef.Namespace)

	// Get the PVC
	var pvc corev1.PersistentVolumeClaim
	err = r.client.Get(ctx, types.NamespacedName{
		Name:      pv.Spec.ClaimRef.Name,
		Namespace: pv.Spec.ClaimRef.Namespace,
	}, &pvc)
	if err != nil {
		if k8errors.IsNotFound(err) {
			log.V(1).Info("PVC not found")
			return "", nil
		}
		log.Error(err, "Failed to get PVC")
		return "", fmt.Errorf("getting PVC: %w", err)
	}

	// Check if PVC has ownerReferences
	if len(pvc.OwnerReferences) == 0 {
		log.V(1).Info("PVC has no ownerReferences")
		return "", nil
	}

	// Look for VirtualDisk in ownerReferences
	for _, ownerRef := range pvc.OwnerReferences {
		if ownerRef.Kind == "VirtualDisk" && ownerRef.APIVersion == "virtualization.deckhouse.io/v1alpha2" {
			log.V(1).Info("Found VirtualDisk in ownerReferences", "virtualDiskName", ownerRef.Name)
			return ownerRef.Name, nil
		}
	}

	log.V(1).Info("No VirtualDisk found in ownerReferences")
	return "", nil
}

// resolveVirtualHotplugDiskToPVName resolves a Virtual hotplug disk to its corresponding PV name
// by looking up the VirtualDisk resource and following the chain: VirtualDisk -> PVC -> PV
func (r *persistentVolumeAvailabilityReconciler) resolveVirtualHotplugDiskToPVName(
	ctx context.Context,
	podUID types.UID,
	virtualDiskName string,
	log logr.Logger,
) (string, error) {
	log = log.WithValues("podUID", podUID, "virtualDiskName", virtualDiskName)

	// First, get the pod to find its namespace by listing pods and finding the one with matching UID
	var podList corev1.PodList
	err := r.client.List(ctx, &podList)
	if err != nil {
		log.Error(err, "Failed to list pods")
		return "", fmt.Errorf("listing pods: %w", err)
	}

	var pod *corev1.Pod
	for i := range podList.Items {
		if podList.Items[i].UID == podUID {
			pod = &podList.Items[i]
			break
		}
	}

	if pod == nil {
		log.V(1).Info("Pod not found with matching UID, cannot resolve virtual disk to PV")
		return "", nil
	}

	log = log.WithValues("podNamespace", pod.Namespace)

	// Get the VirtualDisk resource
	var virtualDisk virtapi.VirtualDisk
	err = r.client.Get(ctx, types.NamespacedName{
		Name:      virtualDiskName,
		Namespace: pod.Namespace,
	}, &virtualDisk)
	if err != nil {
		if k8errors.IsNotFound(err) {
			log.V(1).Info("VirtualDisk not found")
			return "", nil
		}
		log.Error(err, "Failed to get VirtualDisk")
		return "", fmt.Errorf("getting VirtualDisk: %w", err)
	}

	log = log.WithValues("virtualDisk", virtualDisk.Name)

	// Check if the VirtualDisk has a PVC reference
	if virtualDisk.Status.Target.PersistentVolumeClaim == "" {
		log.V(1).Info("VirtualDisk has no PVC reference")
		return "", nil
	}

	// Get the PVC
	var pvc corev1.PersistentVolumeClaim
	err = r.client.Get(ctx, types.NamespacedName{
		Name:      virtualDisk.Status.Target.PersistentVolumeClaim,
		Namespace: pod.Namespace,
	}, &pvc)
	if err != nil {
		if k8errors.IsNotFound(err) {
			log.V(1).Info("PVC not found")
			return "", nil
		}
		log.Error(err, "Failed to get PVC")
		return "", fmt.Errorf("getting PVC: %w", err)
	}

	log = log.WithValues("pvc", pvc.Name)

	// Get the PV name from the PVC
	if pvc.Spec.VolumeName == "" {
		log.V(1).Info("PVC has no volume name")
		return "", nil
	}

	log.V(1).Info("Successfully resolved Virtual hotplug disk to PV", "pvName", pvc.Spec.VolumeName)
	return pvc.Spec.VolumeName, nil
}

// updateVAAPods updates the Pods status field with references to all pods currently using this volume
// Returns true if the status field changed, false otherwise.
// It uses the podMounts already found by FindAllPodMountsByPVName to avoid unnecessary GetPodMountPoints() calls.
func (r *persistentVolumeAvailabilityReconciler) updateVAAPods(
	ctx context.Context,
	vaaStatus *v1alpha1.VolumeAttachmentAvailabilityStatus,
	pvName string,
	existingPodMounts []scannerpkg.PodMount,
	log logr.Logger,
) bool {
	matchingPodMounts := []scannerpkg.PodMount{}
	podUIDsSeen := make(map[types.UID]bool)

	// Start with the pod mounts we already found
	for _, podMount := range existingPodMounts {
		if podMount.PodUID != "" && !podUIDsSeen[podMount.PodUID] {
			matchingPodMounts = append(matchingPodMounts, podMount)
			podUIDsSeen[podMount.PodUID] = true
		}
	}

	// Only need to call GetPodMountPoints() for VirtualDisk resolution
	if ProcessVirtualDiskMounts {
		allPodMounts := r.scanner.GetPodMountPoints()
		for _, podMount := range allPodMounts {
			// Skip if we've already seen this pod UID
			if podUIDsSeen[podMount.PodUID] {
				continue
			}

			// For VirtualDisk mounts, resolve to PV
			if podMount.MountType == scannerpkg.MountTypeVirtualHotplugDisk && podMount.VirtualDiskName != "" {
				resolvedPV, err := r.resolveVirtualHotplugDiskToPVName(ctx, podMount.PodUID, podMount.VirtualDiskName, log)
				if err != nil {
					log.V(1).Info("Failed to resolve VirtualDisk to PV", "error", err, "virtualDiskName", podMount.VirtualDiskName)
					continue
				}
				if resolvedPV == pvName {
					matchingPodMounts = append(matchingPodMounts, podMount)
					podUIDsSeen[podMount.PodUID] = true
				}
			}
		}

		// Also try to resolve PV to VirtualDisk name and find pod mounts by VirtualDisk name
		if len(matchingPodMounts) == 0 {
			virtualDiskName, err := r.resolvePVToVirtualDiskName(ctx, pvName, log)
			if err != nil {
				log.V(1).Info("Failed to resolve PV to VirtualDisk name", "error", err, "pvName", pvName)
			} else if virtualDiskName != "" {
				// Use the new function to get all matching pod mounts
				vdPodMounts := r.scanner.FindAllPodMountsByVirtualDiskName(virtualDiskName)
				for _, podMount := range vdPodMounts {
					if podUIDsSeen[podMount.PodUID] {
						continue
					}
					matchingPodMounts = append(matchingPodMounts, podMount)
					podUIDsSeen[podMount.PodUID] = true
				}
			}
		}
	}

	// Convert pod mounts to unique pod references
	podUIDs := make(map[types.UID]struct{})
	for _, podMount := range matchingPodMounts {
		if podMount.PodUID != "" {
			podUIDs[podMount.PodUID] = struct{}{}
		}
	}

	// If no pods are using this volume, ensure the status is empty and return
	if len(podUIDs) == 0 {
		currentRefs := vaaStatus.PodRefs
		if len(currentRefs) == 0 {
			log.V(1).Info("No pods using this volume, status is already up to date")
			return false
		}
		// Status has pods but shouldn't - update to empty
		vaaStatus.PodRefs = []corev1.ObjectReference{}
		log.Info("Updated Pods status to empty - no pods using this volume",
			"previousCount", len(currentRefs))
		return true
	}

	// Get pods from Kubernetes API to get name and namespace
	var podList corev1.PodList
	err := r.client.List(ctx, &podList)
	if err != nil {
		log.Error(err, "Failed to list pods")
		return false
	}

	// Build map of pod UID to pod for quick lookup - only include pods we're interested in
	podMap := make(map[types.UID]*corev1.Pod)
	for i := range podList.Items {
		pod := &podList.Items[i]
		// Only add pods whose UID is in the set of UIDs we care about
		if _, ok := podUIDs[pod.UID]; ok {
			podMap[pod.UID] = pod
		}
	}

	// Convert to ObjectReferences
	newRefs := make([]corev1.ObjectReference, 0, len(podUIDs))
	for podUID := range podUIDs {
		pod, found := podMap[podUID]
		if !found {
			log.V(1).Info("Pod not found for UID", "podUID", podUID)
			continue
		}
		ref := corev1.ObjectReference{
			APIVersion: "v1",
			Kind:       "Pod",
			Name:       pod.Name,
			Namespace:  pod.Namespace,
			UID:        pod.UID,
		}
		newRefs = append(newRefs, ref)
	}

	// Compare with current status
	currentRefs := vaaStatus.PodRefs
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
			log.V(1).Info("Pods status is already up to date",
				"podCount", len(newRefs))
			return false
		}
	}

	// Update the status field
	vaaStatus.PodRefs = newRefs
	log.Info("Updated Pods status",
		"previousCount", len(currentRefs),
		"newCount", len(newRefs))
	return true
}

// vaaWriteOutcome tells the expected outcomes of writing a VolumeAttachmentAvailability
// apart from real failures. The controller writes the same object and deletes it once
// the volume is detached, so a conflict or a vanished object is routine: a conflict is
// returned for the caller to requeue quietly, and a vanished object needs no retry.
func vaaWriteOutcome(log logr.Logger, err error) (bool, error) {
	switch {
	case k8errors.IsNotFound(err):
		log.V(1).Info("VolumeAttachmentAvailability is gone, nothing to update")
		return true, nil
	case k8errors.IsConflict(err):
		return true, err
	}
	return false, err
}
