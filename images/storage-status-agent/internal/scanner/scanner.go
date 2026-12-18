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

// cspell:words DEVLINKS MPATH devlink

//go:generate go tool mockgen -write_source_comment -copyright_file=../../copyright.txt -destination=../mocks/mock_scanner.go -source=scanner.go -package=mocks

package scanner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pilebones/go-udev/crawler"
	"github.com/pilebones/go-udev/netlink"
	"golang.org/x/sys/unix"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/clock"

	"github.com/deckhouse/sds-common-lib/fs"
	"github.com/deckhouse/sds-common-lib/fs/real"
	"github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cgroupstat"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/diskstats"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/drbd"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/fshealth"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/fsstats"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/monitoring"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/mountinfo"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/procstat"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/udev"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

const ProcessVirtualDiskMounts = false

// Type aliases for cache types to remove cache dependency from public interface
type (
	// Status represents the current status of the scanner cache
	Status = cache.Status
	// MountStatus represents the status of a mount point
	MountStatus = cache.MountStatus
	// MountSpace represents a mount point's free-space snapshot
	MountSpace = cache.MountSpace
	// MultipathInfo represents information about a multipath device
	MultipathInfo = cache.MultipathInfo
	// MountPoint represents a mount point
	MountPoint = cache.MountPoint
	// UdevData contains parsed udev data for a device
	UdevData = cache.UdevData
	// DeviceID represents a device identifier
	DeviceID = cache.DeviceID
)

// Function aliases for cache functions
var (
	// NewMountStatusError creates a new MountStatus indicating the mount has an issue
	NewMountStatusError = cache.NewMountStatusError
)

// Type aliases for DRBD types to remove drbdsetup dependency from public interface
type (
	// DRBDResource represents a DRBD resource
	DRBDResource = drbdutils.Resource
	// DRBDStatusResult represents the result of DRBD status query
	DRBDStatusResult = drbdutils.StatusResult
)

// StorageBackendResult represents the result of finding a storage backend by traversing device mapper slaves
type StorageBackendResult struct {
	// DRBDResource contains the DRBD resource if found in the slave chain (nil if not found)
	DRBDResource *DRBDResource
	// MultipathInfo contains the multipath info if found in the slave chain (nil if not found)
	MultipathInfo *MultipathInfo
	// NVMeControllerState contains the backing NVMe controller's sysfs
	// "state" (nil if the device isn't an NVMe namespace device)
	NVMeControllerState *string
	// ISCSISessionState contains the backing iSCSI session's sysfs
	// "state" (nil if the device isn't attached directly over iSCSI --
	// only checked when the device isn't a multipath map, since a
	// multipath-wrapped iSCSI path is detected as multipath first)
	ISCSISessionState *string
}

const (
	// Kubelet base path
	kubeletBasePath = "/var/lib/kubelet/"
	// CSI volume mount paths
	csiVolumeMountBasePath    = "/var/lib/kubelet/pods/"
	csiVolumeMountVolumesPath = "/volumes/kubernetes.io~csi/"
	// CSI volume device paths
	csiVolumeDeviceBasePath    = "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/"
	csiVolumeDevicePublishPath = "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/"
	// Virtual hotplug disk paths
	virtualHotplugDiskBasePath    = "/var/lib/kubelet/pods/"
	virtualHotplugDiskVolumesPath = "/volumes/kubernetes.io~empty-dir/hotplug-disks/"
)

var (
	// Regex pattern to match Kubernetes CSI volume mount paths
	// Format: /var/lib/kubelet/pods/{PodID}/volumes/kubernetes.io~csi/{PvName}/mount
	csiVolumeMountRegex = regexp.MustCompile(`^/var/lib/kubelet/pods/(?P<podID>[^/]+)/volumes/kubernetes\.io~csi/(?P<pvName>[^/]+)/mount$`)

	// TODO: Should we process `/var/lib/kubelet/pods/{PodID}/volume-subpaths/{PvName}/{Path}`

	// Regex pattern to match Kubernetes CSI volume device paths
	// Formats:
	// - /var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/{staging|publish}/{PvName}/{PodID}
	// - /var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/{PvName}/dev/{PodID}
	csiVolumeDeviceRegex = regexp.MustCompile(`^/var/lib/kubelet/plugins/kubernetes\.io/csi/volumeDevices/(?:(?:staging|publish)/(?P<pvName>[^/]+)/(?P<podID>[^/]+)|(?P<pvName2>[^/]+)/dev/(?P<podID2>[^/]+))$`)

	// Regex pattern to match Virtual hotplug disk paths
	// Format: /var/lib/kubelet/pods/{PodID}/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-{virtualDiskName}.img
	virtualHotplugDiskRegex = regexp.MustCompile(`^/var/lib/kubelet/pods/(?P<podID>[^/]+)/volumes/kubernetes\.io~empty-dir/hotplug-disks/vd-(?P<virtualDiskName>[^/]+)\.img$`)
)

// normalizeDevicePath ensures a device path has the /dev/ prefix
func normalizeDevicePath(path string) string {
	if strings.HasPrefix(path, "/dev/") {
		return path
	}
	return "/dev/" + path
}

type Scanner interface {
	// Cache access methods
	GetStatus() Status
	GetMountStatus(mountPoint string) (MountStatus, bool)
	GetMountSpace(mountPoint string) (MountSpace, bool)
	IsMountUnexpectedlyReadOnly(mountPoint string) (unexpected bool, known bool)

	GetPodMountPoints() []PodMount
	FindPodMountByMountPoint(mountPoint string) *PodMount
	FindMultipathInfoByPodMount(podMount PodMount) (MultipathInfo, bool)
	FindDRBDStatusByPodMount(podMount PodMount) (DRBDResource, bool)
	FindDiskStatsByPodMount(podMount PodMount) (*cache.DiskStatsCache, bool)
	FindAllPodMountsByPVName(pvName string) []PodMount
	FindAllPodMountsByVirtualDiskName(virtualDiskName string) []PodMount
	FindStorageBackendByPodMount(podMount PodMount) (StorageBackendResult, error)
	SetCallback(callback ScannerCallback)
}

// UdevEventCallback defines a function type for udev event callbacks
type UdevEventCallback func(device *netlink.UEvent)

// MountCacheCallback defines a function type for mount cache callbacks
type MountCacheCallback func(ctx context.Context) error

type MonitorListener interface {
	HandleUdevEvent(device *netlink.UEvent)
	ScanMounts(ctx context.Context) error
	OnDRBDStatus(status DRBDStatusResult)
	FillUdevDataCache(devices []crawler.Device)
}

type ScannerChange struct {
	PodMountInfo
	MountPointScannedHasChanged bool
}

// ScannerChangedCallback defines a function type for scanner change callbacks
type ScannerChangedCallback func(change ScannerChange)

// ScannerCallback defines an interface for handling scanner changes.
// This interface allows for proper mocking in tests while maintaining
// compatibility with function-based callbacks.
type ScannerCallback interface {
	OnScannerChanged(change ScannerChange)
}

// FunctionCallback is a simple implementation of ScannerCallback that wraps
// a function. This allows existing function-based callbacks to work with
// the new interface without code changes.
type FunctionCallback struct {
	fn ScannerChangedCallback
}

// NewFunctionCallback creates a new FunctionCallback that wraps the given function.
func NewFunctionCallback(fn ScannerChangedCallback) *FunctionCallback {
	return &FunctionCallback{fn: fn}
}

// OnScannerChanged implements the ScannerCallback interface by calling the wrapped function.
func (f *FunctionCallback) OnScannerChanged(change ScannerChange) {
	if f.fn != nil {
		f.fn(change)
	}
}

type ScannerImpl struct {
	mounts     mountinfo.Reader
	cache      *cache.Cache
	log        logger.Logger
	cfg        config.Config
	fileSystem fs.OS

	// Callback interface for scanner-specific callbacks
	// Set with SetCallback; read with currentCallback, also from the probe
	// goroutines.
	callback atomic.Pointer[callbackBox]

	// metricsMu guards the bookkeeping of per-object metric series this
	// scanner has published, so series of vanished objects can be deleted.
	metricsMu    sync.Mutex
	recordedDisk map[string]string   // device -> pv label
	recordedNFS  map[string]string   // mountPoint -> pv label
	recordedPods map[string]struct{} // pod UIDs

	// prober runs the mount status and space probes; see mountProber.
	prober *mountProber
	// testMountStatus and readMountSpace are the blocking checks behind the
	// probes, replaceable in tests.
	testMountStatus func(mp *cache.MountPoint, diskStats map[string]*cache.DiskStatsCache, filesystemStats map[string]*cache.FilesystemStats, log logger.Logger) (cache.MountStatus, error)
	readMountSpace  func(mountPoint string, log logger.Logger) (cache.MountSpace, error)
}

var _ MonitorListener = (*ScannerImpl)(nil)

func NewScannerImpl(mounts mountinfo.Reader, log logger.Logger, cfg config.Config, fileSystem fs.OS) *ScannerImpl {
	s := &ScannerImpl{
		mounts:     mounts,
		log:        log.WithName("scanner"),
		cfg:        cfg,
		fileSystem: fileSystem,
		cache:      cache.New(),

		recordedDisk: map[string]string{},
		recordedNFS:  map[string]string{},
		recordedPods: map[string]struct{}{},

		testMountStatus: fshealth.TestMountStatus,
		readMountSpace:  fshealth.ReadMountSpace,
	}
	s.prober = newMountProber(s, maxConcurrentMountProbes, maxQueuedMountProbes, cfg.CmdDeadlineDuration)

	// Set the scanner's OnCacheChanged method as the callback function
	s.cache.SetCallback(cache.NewFunctionCallback(s.OnCacheChanged))

	return s
}

func NewScanner(mounts mountinfo.Reader, log logger.Logger, cfg config.Config) (Scanner, MonitorListener) {
	s := NewScannerImpl(mounts, log, cfg, real.GetOS())
	return s, s
}

type callbackBox struct{ ScannerCallback }

func (s *ScannerImpl) SetCallback(callback ScannerCallback) {
	s.callback.Store(&callbackBox{callback})
}

// currentCallback returns the registered callback, nil if none.
func (s *ScannerImpl) currentCallback() ScannerCallback {
	if box := s.callback.Load(); box != nil {
		return box.ScannerCallback
	}
	return nil
}

// GetStatus returns the current cache status
func (s *ScannerImpl) GetStatus() Status {
	return s.cache.GetStatus()
}

// GetMountStatus returns the mount status for a given mount point
func (s *ScannerImpl) GetMountStatus(mountPoint string) (MountStatus, bool) {
	return s.cache.GetMountStatus(mountPoint)
}

// GetMountSpace returns the free-space snapshot for a given mount point
func (s *ScannerImpl) GetMountSpace(mountPoint string) (MountSpace, bool) {
	return s.cache.GetMountSpace(mountPoint)
}

// IsMountUnexpectedlyReadOnly reports whether a mount point is currently
// read-only despite having been writable the first time it was observed.
// known is false if the mount point has never been observed (or has since
// disappeared).
func (s *ScannerImpl) IsMountUnexpectedlyReadOnly(mountPoint string) (unexpected bool, known bool) {
	return s.cache.IsMountUnexpectedlyReadOnly(mountPoint)
}

// ReplaceAllMountPoints replaces all mount points in the cache (for testing)
func (s *ScannerImpl) ReplaceAllMountPoints(mountPoints []cache.MountPoint) {
	s.cache.ReplaceAllMountPoints(mountPoints)
}

func (s *ScannerImpl) ScanMounts(ctx context.Context) error {
	// the scan operations order is very important as it guarantees the consistent and reliable data from the node
	log := s.log
	realClock := clock.RealClock{}
	now := time.Now()
	err := s.scanMountPoints()
	log.Trace("scan runs for", "duration", realClock.Since(now).String())
	if err != nil {
		return err
	}

	// Parse and store disk stats
	diskStatsStart := time.Now()
	diskStats, err := diskstats.ParseDiskStats(log, s.fileSystem)
	if err != nil {
		log.Error(err, "failed to parse disk stats")
		// Don't return error here as it's not critical
	} else {
		s.cache.ReplaceAllDiskStats(diskStats)
		log.Trace("disk stats parsing completed", "duration", time.Since(diskStatsStart).String(), "deviceCount", len(diskStats))
	}

	// Parse and store filesystem stats (NFS, CephFS, etc.)
	filesystemStatsStart := time.Now()
	filesystemStats, err := fsstats.ParseMountstats(log, s.fileSystem)
	if err != nil {
		log.Error(err, "failed to parse filesystem stats")
		// Don't return error here as it's not critical
	} else {
		s.cache.ReplaceAllFilesystemStats(filesystemStats)
		log.Trace("filesystem stats parsing completed", "duration", time.Since(filesystemStatsStart).String(), "mountCount", len(filesystemStats))
	}

	// Perform filesystem health checks on all mounted filesystems
	fsHealthStart := time.Now()
	err = s.checkFilesystemHealth(ctx)
	if err != nil {
		log.Error(err, "filesystem health check failed")
		// Don't return error here as it's not critical for mount scanning
	} else {
		log.Trace("filesystem health check completed", "duration", time.Since(fsHealthStart).String())
	}

	// Count processes stuck in uninterruptible sleep (D state) -- a
	// stronger "storage is stuck" signal than a slow mount: such a
	// process can't even be killed until the I/O it's waiting on
	// returns. Node-wide only, not attributed to a specific volume.
	blockedStart := time.Now()
	blockedCount, err := procstat.CountBlockedProcesses(s.fileSystem, log)
	if err != nil {
		log.Error(err, "failed to count blocked processes")
		// Don't return error here as it's not critical for mount scanning
	} else {
		monitoring.GetMetrics(s.cfg.NodeName).BlockedProcesses().Set(float64(blockedCount))
		log.Trace("blocked process count completed", "duration", time.Since(blockedStart).String(), "blockedCount", blockedCount)
	}

	// Record each currently-mounted pod's cgroup I/O usage -- separate
	// from the disk_* metrics above, this tells apart "the pod's own
	// workload is doing a lot of I/O" from "the storage backend itself
	// is slow".
	podIOStart := time.Now()
	podCount := s.recordPodIOMetrics(log)
	s.sweepStaleDeviceMetrics()
	log.Trace("pod cgroup I/O stats completed", "duration", time.Since(podIOStart).String(), "podCount", podCount)

	log.Debug("successfully scanned entities and filled the cache")
	// We have it in change callbacks
	// cache.PrintTheCache(s.log)

	return nil
}

func (s *ScannerImpl) scanMountPoints() error {
	mountPoints, err := s.mounts.GetMountPoints()
	if err != nil {
		s.log.Error(err, "unable to read mount points")
		return err
	}
	s.ReplaceAllMountPoints(mountPoints)

	s.log.Debug("read mount points", "count", len(mountPoints))
	return nil
}

func (s *ScannerImpl) GetPodMountPoints() []PodMount {
	// Get a copy of all mount points to avoid holding locks during iteration
	mountPointsMap := s.cache.GetMountPoints()

	var podMounts []PodMount

	for _, v := range mountPointsMap {
		if podMount, err := ConvertMountPointToPodMount(&v); err == nil {
			// For CSI volume devices, only include 'publish' mount points
			if podMount.MountType == MountTypeVolumeDevice && !IsPublishMountPoint(podMount.MountPoint.MountPoint) {
				continue // Skip non-publish volume device mount points
			}
			// For CSI volume mounts, include all mount points
			// For CSI volume devices, only include publish mount points
			podMounts = append(podMounts, podMount)
		}
	}

	return podMounts
}

// FindPodMountByMountPoint finds a pod mount by its mount point path
func (s *ScannerImpl) FindPodMountByMountPoint(mountPoint string) *PodMount {
	// Get the mount point from cache
	mp := s.cache.GetMountPoint(mountPoint)
	if mp == nil {
		return nil
	}

	// Convert mount point to pod mount
	podMount, err := ConvertMountPointToPodMount(mp)
	if err != nil {
		return nil
	}

	return &podMount
}

// findPodMountsForDRBDResource finds pod mounts that use the specified DRBD resource
func (s *ScannerImpl) findPodMountsForDRBDResource(drbdResource *drbdutils.Resource) []PodMount {
	log := s.log.WithValues("function", "findPodMountsForDRBDResource")
	if drbdResource == nil {
		log.Trace("DRBD resource is nil, returning empty slice")
		return []PodMount{}
	}

	log = log.WithValues("drbdResource", drbdResource.Name, "devices", drbdResource.Devices)

	// Get matching mount points from cache (with mutex locked)
	matchingMountPoints := s.cache.FindMountPointsForDRBDResource(drbdResource)
	log.Debug("Found matching mount points for DRBD resource", "count", len(matchingMountPoints), "mountPoints", matchingMountPoints)

	if len(matchingMountPoints) == 0 {
		log.Debug("No matching mount points found for DRBD resource")
		return []PodMount{}
	}

	// Convert mount points to pod mounts
	podMounts := make([]PodMount, 0, len(matchingMountPoints))
	for _, mp := range matchingMountPoints {
		podMount, err := ConvertMountPointToPodMount(&mp)
		if err != nil {
			log.Trace("Failed to convert mount point to pod mount", "mountPoint", mp, "error", err)
			continue // Skip invalid mount points
		}
		log.Debug("Successfully converted mount point to pod mount", "podMount", podMount)
		podMounts = append(podMounts, podMount)
	}

	log.Debug("Found pod mounts for DRBD resource", "count", len(podMounts))
	return podMounts
}

// FindMultipathInfoByPodMount finds multipath info for a given pod mount
func (s *ScannerImpl) FindMultipathInfoByPodMount(podMount PodMount) (MultipathInfo, bool) {
	// Use cache method to find multipath info by mount point
	return s.cache.FindMultipathInfoByMountPoint(podMount.MountPoint.MountPoint)
}

// FindDiskStatsByPodMount finds disk stats for a given pod mount
func (s *ScannerImpl) FindDiskStatsByPodMount(podMount PodMount) (*cache.DiskStatsCache, bool) {
	log := s.log.WithValues("podMount", podMount)
	if podMount.MountPoint == nil {
		log.Trace("Nil mountPoint")
		return nil, false
	}

	if stats, err := s.cache.FindDiskStatsByDevice(podMount.Device); err == nil {
		log.Trace("Found by device", "stats", stats)
		return stats, true
	}

	log.Debug("Looking for udev events related to pod mount device")

	// Use helper function to find udev data by mount point
	for udevData := range s.iterUdevDataByMountPoint(podMount.MountPoint) {
		log := log.WithValues("udevData", udevData)
		if devName, devNameFound := udevData.Properties["DEVNAME"]; devNameFound {
			stats, err := s.cache.FindDiskStatsByDevice(devName)
			if err == nil {
				log.Trace("Found by udev", "stats", stats)
				return stats, true
			}
		}
	}

	log.Trace("Not found")
	return nil, false
}

// FindDRBDStatusByPodMount finds DRBD status for a given pod mount
func (s *ScannerImpl) FindDRBDStatusByPodMount(podMount PodMount) (DRBDResource, bool) {
	log := s.log.WithValues(
		"function", "FindDRBDStatusByPodMount",
		"podMount", podMount)

	if podMount.MountPoint == nil {
		log.Trace("nil mount point")
		return DRBDResource{}, false
	}

	// shortcut: most of the case we have DRBD device named the same as PV
	const drbdPrefix = "/dev/drbd"
	hasDRBDPrefix := strings.HasPrefix(podMount.Device, drbdPrefix)
	resource, found := s.GetDRBDResource(podMount.PvName)

	minor := func() int {
		if !hasDRBDPrefix {
			return -1
		}
		minor, isDRBDDevice := drbd.ParseDRBDMinorNumber(podMount.Device)
		if !isDRBDDevice {
			return -1
		}
		return minor
	}()

	log = log.WithValues(
		"hasDRBDPrefix", hasDRBDPrefix,
		"minor", minor,
	)

	if found {
		log = log.WithValues("resource", resource)
		log.Trace("resource found by name")
		if hasDRBDPrefix {
			if minor >= 0 {
				log.Trace("checking if device minor match")
				deviceIndex := slices.IndexFunc(resource.Devices, func(device drbdutils.Device) bool {
					return device.Minor == minor
				})
				if deviceIndex >= 0 {
					log.Trace("Device found", "deviceIndex", deviceIndex)
					return resource, found
				}
			}
		} else {
			log.Trace("No prefix. Return as is")
			return resource, found
		}
	}

	// looking for device by minor
	if minor < 0 {
		log.Trace("Minor is invalid. Not found")
		return DRBDResource{}, false
	}

	resource, found = s.FindDRBDResourceByMinor(minor)
	log.Trace("Search by minor", "resource", resource, "found", found)
	return resource, found
}

// FindStorageBackendByPodMount traverses device mapper slaves to find supported storage backends (DRBD, multipath).
// It recursively checks slaves to find DRBD devices or multipath devices that can be used to determine backend readiness.
// For example, if there's an LVM volume on top of a DRBD device, it will find and return the DRBD resource.
func (s *ScannerImpl) FindStorageBackendByPodMount(podMount PodMount) (StorageBackendResult, error) {
	log := s.log.WithValues(
		"function", "FindStorageBackendByPodMount",
		"podMount", podMount)

	log.Trace("Starting storage backend search for pod mount",
		"podUID", podMount.PodUID,
		"pvName", podMount.PvName,
		"mountType", podMount.MountType.String())

	result := StorageBackendResult{}

	if podMount.MountPoint == nil {
		log.Trace("nil mount point")
		return result, fmt.Errorf("mount point is nil")
	}

	// Set a maximum recursion depth to prevent infinite loops (e.g., 10 levels should be more than enough)
	const maxRecursionDepth = 10

	// Find udev data for the device to get DEVPATH
	// Use helper function to find udev data by mount point
	for udevData := range s.iterUdevDataByMountPoint(podMount.MountPoint) {
		devicePath, hasDevPath := udevData.Properties["DEVPATH"]
		if !hasDevPath {
			log.Trace("Can't see DEVPATH in udevData")
			continue
		}
		log.Trace("Found DEVPATH for device", "devicePath", devicePath)

		// Use findBackendInDeviceRecursively to check the device and recursively traverse its slaves
		log.Trace("Starting to find storage backend by traversing device and its slaves",
			"devicePath", devicePath,
			"maxRecursionDepth", maxRecursionDepth)

		result, err := s.findBackendInDeviceRecursively(devicePath, maxRecursionDepth, log)
		if err != nil {
			log.Trace("Error finding storage backend", "error", err)
			continue
		}

		if found, classified := classifyStorageBackendResult(result, log); found {
			return classified, nil
		}
	}

	// A CSI Block volumeMode PV is bind-mounted from devtmpfs by kubelet,
	// not a real filesystem -- its mount source is reported as the literal
	// string "udev" (devtmpfs's fixed source name), which can never match
	// any device's udev devlinks in the loop above, even when the real
	// backend device exists and is perfectly healthy. Resolve it directly
	// via the mounted special file's own device number (major:minor)
	// instead, since that's independent of what the mount claims its
	// source is.
	if sysfsPath, ok := s.resolveBlockSpecialDevicePath(podMount.MountPoint.MountPoint, log); ok {
		log.Trace("Falling back to device-number resolution for a block-special mount", "sysfsPath", sysfsPath)
		result, err := s.findBackendInDeviceRecursively(sysfsPath, maxRecursionDepth, log)
		if err != nil {
			log.Trace("Error finding storage backend via device-number fallback", "error", err)
		} else if found, classified := classifyStorageBackendResult(result, log); found {
			return classified, nil
		}
	}

	log.Trace("Udev data not found in cache")
	return StorageBackendResult{}, nil
}

// classifyStorageBackendResult reports whether result represents a known
// storage backend, logging which one was found.
func classifyStorageBackendResult(result StorageBackendResult, log logger.Logger) (bool, StorageBackendResult) {
	switch {
	case result.DRBDResource != nil:
		log.Info("Found DRBD resource",
			"drbdResource", result.DRBDResource.Name)
		return true, result
	case result.MultipathInfo != nil:
		log.Info("Found multipath info",
			"multipathDevice", result.MultipathInfo.Device)
		return true, result
	case result.NVMeControllerState != nil:
		log.Info("Found NVMe controller state",
			"nvmeControllerState", *result.NVMeControllerState)
		return true, result
	case result.ISCSISessionState != nil:
		log.Info("Found iSCSI session state",
			"iscsiSessionState", *result.ISCSISessionState)
		return true, result
	default:
		log.Trace("No storage backend found")
		return false, StorageBackendResult{}
	}
}

// resolveBlockSpecialDevicePath resolves a sysfs device path for a mount
// point whose own special file is itself a block device -- the case for a
// CSI Block volumeMode PV, which kubelet bind-mounts from devtmpfs rather
// than mounting a filesystem on it. Such a mount's source is reported as
// the literal string "udev" (devtmpfs's fixed source name), which is
// meaningless for udev devlink matching -- the file's own device number
// (major:minor), read via stat, is what actually identifies the device.
// /sys/dev/block/<major>:<minor> is a standard symlink the kernel always
// provides to the device's real sysfs directory.
func (s *ScannerImpl) resolveBlockSpecialDevicePath(mountPoint string, log logger.Logger) (string, bool) {
	info, err := s.fileSystem.Stat(mountPoint)
	if err != nil {
		log.Trace("Could not stat mount point for device-number resolution", "mountPoint", mountPoint, "error", err)
		return "", false
	}

	mode := info.Mode()
	if mode&fs.ModeDevice == 0 || mode&fs.ModeCharDevice != 0 {
		// Not a block special file (or it's a char device) -- nothing to resolve this way.
		return "", false
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		log.Trace("Mount point Sys() did not yield *syscall.Stat_t", "mountPoint", mountPoint)
		return "", false
	}

	major := unix.Major(stat.Rdev) // cspell:disable-line
	minor := unix.Minor(stat.Rdev) // cspell:disable-line
	return fmt.Sprintf("/sys/dev/block/%d:%d", major, minor), true
}

// checkKnownDeviceType checks if the device is a known storage backend type (DRBD or multipath).
// Returns true if the device is a known type and the result is populated, false otherwise.
func (s *ScannerImpl) checkKnownDeviceType(udevData *cache.UdevData, log logger.Logger) (StorageBackendResult, bool) {
	result := StorageBackendResult{}

	if udevData == nil {
		return result, false
	}

	devName, hasDevName := udevData.Properties["DEVNAME"]
	if !hasDevName {
		return result, false
	}

	// Check if it's a DRBD device
	log.Trace("Checking if device is a DRBD device", "devName", devName)
	if strings.HasPrefix(devName, "/dev/drbd") {
		log.Trace("Device is a DRBD device", "devName", devName)
		// Try to find DRBD resource by minor number
		minor, isDRBDDevice := drbd.ParseDRBDMinorNumber(devName)
		log.Trace("Parsed DRBD minor number",
			"devName", devName,
			"minor", minor,
			"isDRBDDevice", isDRBDDevice)
		if isDRBDDevice && minor >= 0 {
			log.Trace("Looking up DRBD resource by minor number", "minor", minor)
			drbdResource, found := s.FindDRBDResourceByMinor(minor)
			if found {
				log.Info("Found DRBD resource in device",
					"devName", devName,
					"minor", minor,
					"drbdResource", drbdResource.Name,
					"drbdDevices", drbdResource.Devices,
					"drbdConnections", drbdResource.Connections)
				result.DRBDResource = &drbdResource
				return result, true
			}
			log.Trace("DRBD resource not found for minor number", "minor", minor)
		} else {
			log.Trace("Could not parse DRBD minor number or minor is invalid",
				"devName", devName,
				"minor", minor,
				"isDRBDDevice", isDRBDDevice)
		}
	}

	// Check if it's a multipath device
	log.Trace("Checking if device is a multipath device", "devName", devName)
	multipathInfo, err := ParseUdevDataForMultipath(udevData)
	if err == nil {
		log.Trace("Device appears to be a multipath device",
			"devName", devName,
			"multipathDevice", multipathInfo.Device,
			"multipathReady", multipathInfo.MultipathReady)
		// Verify it exists in cache using device path
		if cachedMultipathInfo, found := s.cache.GetMultipathInfo(multipathInfo.Device); found {
			log.Info("Found multipath info in device",
				"devName", devName,
				"multipathDevice", cachedMultipathInfo.Device,
				"multipathReady", cachedMultipathInfo.MultipathReady)

			dmDeviceName := strings.TrimPrefix(devName, "/dev/")
			active, total, pathErr := ReadMultipathPathCounts(s.fileSystem, dmDeviceName)
			if pathErr != nil {
				log.Trace("Could not read multipath path counts", "dmDeviceName", dmDeviceName, "error", pathErr)
			} else {
				cachedMultipathInfo.ActivePaths = active
				cachedMultipathInfo.TotalPaths = total
				log.Info("Read multipath path counts", "dmDeviceName", dmDeviceName, "activePaths", active, "totalPaths", total)
			}

			result.MultipathInfo = &cachedMultipathInfo
			return result, true
		}
		log.Trace("Multipath device not found in cache",
			"devName", devName,
			"multipathDevice", multipathInfo.Device)
	} else {
		log.Trace("Device is not a multipath device",
			"devName", devName,
			"error", err)
	}

	// Check if it's an NVMe namespace device
	log.Trace("Checking if device is an NVMe namespace device", "devName", devName)
	nvmeState, nvmeErr := ReadNVMeControllerState(s.fileSystem, devName)
	if nvmeErr == nil {
		log.Info("Found NVMe controller state for device", "devName", devName, "state", nvmeState)
		result.NVMeControllerState = &nvmeState
		return result, true
	}
	log.Trace("Device is not an NVMe namespace device or its controller state could not be read",
		"devName", devName,
		"error", nvmeErr)

	// Check if it's attached directly over iSCSI (not multipath-wrapped --
	// that case was already handled above). Uses DEVPATH, not DEVNAME:
	// the session number only appears in the device's resolved sysfs path.
	devPath, hasDevPath := udevData.Properties["DEVPATH"]
	if !hasDevPath {
		return result, false
	}
	log.Trace("Checking if device is attached over iSCSI", "devPath", devPath)
	state, err := ReadISCSISessionState(s.fileSystem, devPath)
	if err != nil {
		log.Trace("Device is not attached over iSCSI or its session state could not be read",
			"devPath", devPath,
			"error", err)
		return result, false
	}
	log.Info("Found iSCSI session state for device", "devPath", devPath, "state", state)
	result.ISCSISessionState = &state
	return result, true
}

// findBackendInDeviceRecursively recursively checks a device for supported storage backends (DRBD, multipath).
// devicePath is the DEVPATH field from udev data (e.g., /devices/virtual/block/dm-8).
// It resolves the path as a symlink, looks for udev data by exact DEVPATH, checks if it's a known type,
// and if not, recursively traverses its slaves.
// maxDepth limits the maximum recursion depth and is decremented on each recursive call.
// Returns an error if maxDepth goes negative (recursion depth exceeded).
func (s *ScannerImpl) findBackendInDeviceRecursively(devicePath string, maxDepth int, log logger.Logger) (StorageBackendResult, error) {
	log = log.WithValues("devicePath", devicePath, "maxDepth", maxDepth)
	log.Trace("Checking device for storage backend", "devicePath", devicePath)
	result := StorageBackendResult{}

	// Check if we've exceeded the maximum recursion depth
	if maxDepth < 0 {
		log.Error(fmt.Errorf("maximum recursion depth exceeded"), "Recursion depth limit reached",
			"devicePath", devicePath,
			"maxDepth", maxDepth)
		return result, fmt.Errorf("maximum recursion depth exceeded for device path %s", devicePath)
	}

	// Lstat the device path to check if it's a symlink (without following it)
	stats, err := s.fileSystem.Lstat(devicePath)
	if err != nil {
		return result, fmt.Errorf("reading stats: %w", err)
	}
	log = log.WithValues("stats", stats)

	if stats.Mode()&fs.ModeSymlink != 0 {
		// Resolve the path as a symlink (DEVPATH might be a symlink in /sys)
		// For sysfs paths, we need to resolve them to get the actual device path
		resolvedPath, err := s.fileSystem.ReadLink(devicePath)
		if err != nil {
			log.Error(err, "Error reading symlink")
			return result, fmt.Errorf("reading link: %w", err)
		}
		log.Trace("Symlink read", "target", resolvedPath)

		if !filepath.IsAbs(resolvedPath) {
			// Symlink targets are relative to the directory containing the link.
			baseDir := filepath.Dir(devicePath)
			resolvedPath = filepath.Join(baseDir, resolvedPath)
			// Clean the path to resolve any ".." components
			resolvedPath = filepath.Clean(resolvedPath)
			log.Trace("Converted to absolute", "target", resolvedPath)
		}

		// Verify the resolved path exists
		if _, err := s.fileSystem.Stat(resolvedPath); err != nil {
			log.Error(err, "Resolved symlink target does not exist", "resolvedPath", resolvedPath)
			return result, fmt.Errorf("resolved symlink target does not exist: %w", err)
		}

		devicePath = resolvedPath
	}

	log = log.WithValues("devicePath", devicePath)

	// Find udev data by exact DEVPATH
	log.Trace("Looking for udev data by DEVPATH")
	udevData, found := s.cache.GetUdevDataByDEVPATH(devicePath)
	if found {
		log = log.WithValues("udevData", udevData)
		log.Trace("Found udev data for device")
	}

	// Check if it's a known device type (DRBD or multipath)
	if udevData != nil {
		knownResult, isKnown := s.checkKnownDeviceType(udevData, log)
		if isKnown {
			log.Trace("It's known device", "knownResult", knownResult)
			return knownResult, nil
		}
	} else {
		log.Trace("Could not find udev data for device path")
	}

	// If type is unknown or udev data not found, iterate slaves and call findBackendInDeviceRecursively for each slave
	// Construct the slaves path from the device path
	slavesPath := filepath.Join(devicePath, "slaves")
	log = log.WithValues("slavesPath", slavesPath)
	log.Trace("Checking for slaves")
	slaves, err := s.fileSystem.ReadDir(slavesPath)
	if err != nil {
		log.Error(err, "Failed to read device's slaves directory")
		return result, fmt.Errorf("reading slaves directory: %w", err)
	}

	log = log.WithValues("slaves", slaves)

	nextMaxDepth := maxDepth - 1
	log.Info("Found slaves for device, recursively checking")
	// Recursively check each slave
	// Since entries in slaves/ are symlinks to device directories, we can use the symlink path directly
	// For each slave, construct its DEVPATH and call findBackendInDeviceRecursively
	for _, slaveEntry := range slaves {
		// Skip hidden files starting with "."
		if slaveEntry.Name() == "." || slaveEntry.Name() == ".." {
			continue
		}
		log := log.WithValues("slave", slaveEntry)
		log.Trace("Recursively checking slave for storage backend")

		slaveResult, err := s.findBackendInDeviceRecursively(filepath.Join(slavesPath, slaveEntry.Name()), nextMaxDepth, log)
		if err != nil {
			log.Trace("Failed to check slave for backend",
				"error", err)
			continue
		}
		if slaveResult.DRBDResource != nil || slaveResult.MultipathInfo != nil || slaveResult.NVMeControllerState != nil || slaveResult.ISCSISessionState != nil {
			log.Info("Found known device type in slave chain",
				"slaveResult", slaveResult)
			return slaveResult, nil
		}
	}
	log.Trace("Finished recursively checking device's slaves")

	return result, nil
}

// findPodMountByDevice finds a pod mount by its device path
func (s *ScannerImpl) findPodMountByDevice(device string) (PodMount, bool) {
	// Get all pod mounts
	allPodMounts := s.GetPodMountPoints()

	// Find matching pod mount by device
	for _, podMount := range allPodMounts {
		if podMount.Device == device {
			return podMount, true
		}
	}

	return PodMount{}, false
}

// FindAllPodMountsByPVName finds all pod mounts matching the PV name
func (s *ScannerImpl) FindAllPodMountsByPVName(pvName string) []PodMount {
	// Get all pod mounts
	allPodMounts := s.GetPodMountPoints()

	var matchingMounts []PodMount
	for _, podMount := range allPodMounts {
		if podMount.PvName == pvName {
			matchingMounts = append(matchingMounts, podMount)
		}
	}

	return matchingMounts
}

// FindAllPodMountsByVirtualDiskName finds all pod mounts matching the virtual disk name
func (s *ScannerImpl) FindAllPodMountsByVirtualDiskName(virtualDiskName string) []PodMount {
	// Get all pod mounts
	allPodMounts := s.GetPodMountPoints()

	var matchingMounts []PodMount
	for _, podMount := range allPodMounts {
		if podMount.VirtualDiskName == virtualDiskName && podMount.MountType == MountTypeVirtualHotplugDisk {
			matchingMounts = append(matchingMounts, podMount)
		}
	}

	return matchingMounts
}

// IsPublishMountPoint checks if the mount point is a 'publish' mount point
func IsPublishMountPoint(mountPoint string) bool {
	return strings.HasPrefix(mountPoint, csiVolumeDevicePublishPath)
}

// IsVolumeDeviceMountPoint checks if the mount point is a CSI volume device
func IsVolumeDeviceMountPoint(mountPoint string) bool {
	return strings.HasPrefix(mountPoint, csiVolumeDeviceBasePath)
}

// IsVolumeMountPoint checks if the mount point is a CSI volume mount
func IsVolumeMountPoint(mountPoint string) bool {
	return strings.HasPrefix(mountPoint, csiVolumeMountBasePath) && strings.Contains(mountPoint, csiVolumeMountVolumesPath)
}

// IsVirtualHotplugDiskMountPoint checks if the mount point is a Virtual hotplug disk
func IsVirtualHotplugDiskMountPoint(mountPoint string) bool {
	return strings.HasPrefix(mountPoint, virtualHotplugDiskBasePath) && strings.Contains(mountPoint, virtualHotplugDiskVolumesPath)
}

// GetAllMultipathInfo returns a copy of all multipath info as a slice
func (s *ScannerImpl) GetAllMultipathInfo() map[string]MultipathInfo {
	return s.cache.GetAllMultipathInfo()
}

// GetDRBDResource returns a specific DRBD resource by name
func (s *ScannerImpl) GetDRBDResource(name string) (DRBDResource, bool) {
	// Get the specific DRBD resource from cache
	return s.cache.GetDRBDResource(name)
}

// FindDRBDResourceByMinor finds a DRBD resource that contains a device with the specified minor number
func (s *ScannerImpl) FindDRBDResourceByMinor(minor int) (DRBDResource, bool) {
	// Delegate to cache implementation
	return s.cache.FindDRBDResourceByMinor(minor)
}

// ConvertMountPointToPodMount converts a cache.MountPoint to PodMount if it contains valid pod information
// Returns the PodMount and an error indicating if the conversion was successful
// This is a static version that doesn't populate the Writable field from cache
// For CSI volume devices, prioritizes 'publish' mount points over 'staging' and 'dev'
func ConvertMountPointToPodMount(mp *cache.MountPoint) (PodMount, error) {
	if mp == nil {
		return PodMount{}, fmt.Errorf("mount point is nil")
	}

	// Try volume mount first
	if podID, pvName, err := ExtractPodInfoFromVolumeMount(mp.MountPoint); err == nil && pvName != "" {
		return PodMount{
			MountPoint: mp,
			PodMountInfo: PodMountInfo{
				PodUID:    types.UID(podID),
				PvName:    pvName,
				MountType: MountTypeVolumeMount,
			},
		}, nil
	}

	// Try volume device
	if podID, pvName, err := ExtractPodInfoFromVolumeDevice(mp.MountPoint); err == nil && pvName != "" {
		return PodMount{
			MountPoint: mp,
			PodMountInfo: PodMountInfo{
				PodUID:    types.UID(podID),
				PvName:    pvName,
				MountType: MountTypeVolumeDevice,
			},
		}, nil
	}

	if ProcessVirtualDiskMounts {
		// Try Virtual hotplug disk
		if podID, virtualDiskName, err := ExtractPodInfoFromVirtualHotplugDisk(mp.MountPoint); err == nil && virtualDiskName != "" {
			return PodMount{
				MountPoint: mp,
				PodMountInfo: PodMountInfo{
					PodUID:          types.UID(podID),
					PvName:          "", // Virtual hotplug disks don't have PV names
					MountType:       MountTypeVirtualHotplugDisk,
					VirtualDiskName: virtualDiskName,
				},
			}, nil
		}
	}

	// If neither matched and it's a kubelet path, return an error
	if strings.HasPrefix(mp.MountPoint, kubeletBasePath) {
		return PodMount{}, fmt.Errorf("mount point contains kubelet path but regex didn't match: %s", mp.MountPoint)
	}

	// For non-kubelet paths, return empty values (not an error)
	return PodMount{}, fmt.Errorf("empty pod ID or PV name extracted from mount point: %s", mp.MountPoint)
}

// requestMountStatus asks for the mount status of a pod mount to be
// re-checked. The check runs asynchronously (see mountProber), so callers --
// cache change callbacks among them -- never block on a mount's syscalls.
// The returned channel is closed once the check has finished or expired.
func (s *ScannerImpl) requestMountStatus(podMount *PodMount) <-chan struct{} {
	return s.requestProbe(probeMountStatus, podMount)
}

// requestMountSpace asks for the free bytes/inodes of a pod mount to be
// re-read, the same way as requestMountStatus. Unlike the mount status, this
// isn't re-requested on udev/multipath events -- capacity doesn't change in
// response to a device event, only over time, so it's read only from the
// periodic filesystem health check.
func (s *ScannerImpl) requestMountSpace(podMount *PodMount) <-chan struct{} {
	return s.requestProbe(probeMountSpace, podMount)
}

func (s *ScannerImpl) requestProbe(kind probeKind, podMount *PodMount) <-chan struct{} {
	if podMount == nil || podMount.MountPoint == nil {
		return closedProbeDone
	}
	mp := *podMount.MountPoint
	generation, ok := s.cache.MountGeneration(mp)
	if !ok {
		// The mount at the path has changed or gone since podMount was
		// read; the change itself requests a probe of the new mount.
		s.log.Trace("Mount changed before its probe was requested, skipping", "kind", kind.String(), "mountPoint", mp.MountPoint)
		return closedProbeDone
	}
	s.log.Trace("Requesting mount probe", "kind", kind.String(), "mountPoint", mp.MountPoint)
	return s.prober.submit(kind, probeTarget{mount: mp, generation: generation})
}

// Stop drops the mount probes that have not started; probes stuck in a
// syscall record nothing once they return. Called when the monitor stops.
func (s *ScannerImpl) Stop() {
	s.prober.stop()
}

func (s *ScannerImpl) probeCurrent(t probeTarget) bool {
	return s.cache.IsCurrentMountPoint(t.mount, t.generation)
}

func (s *ScannerImpl) probe(kind probeKind, t probeTarget) func() func() {
	mp := t.mount
	log := s.log.WithValues("function", "probe", "kind", kind.String(), "mountPoint", mp.MountPoint)

	switch kind {
	case probeMountStatus:
		// Deep copies, so the probe never reads what the next scan updates.
		diskStats := s.cache.GetAllDiskStats()
		filesystemStats := s.cache.GetAllFilesystemStats()
		log.Trace("Calling TestMountStatus")
		status, err := s.testMountStatus(&mp, diskStats, filesystemStats, s.log)
		log.Trace("TestMountStatus completed", "status", status.String(), "error", err)
		return func() func() {
			if err != nil {
				applied, notify := s.cache.RemoveMountStatusIfCurrent(mp, t.generation)
				if applied {
					log.Debug("Updated pod mount status", "status", "unknown")
				}
				return notify
			}
			applied, notify := s.cache.SetMountStatusIfCurrent(mp, t.generation, status)
			if !applied {
				log.Debug("Mount changed while its status was checked, result dropped")
				return notify
			}
			log.Debug("Updated pod mount status", "status", status.String())
			return notify
		}
	case probeMountSpace:
		space, err := s.readMountSpace(mp.MountPoint, s.log)
		return func() func() {
			if err != nil {
				log.Trace("Failed to read mount space", "error", err)
				_, notify := s.cache.RemoveMountSpaceIfCurrent(mp, t.generation)
				return notify
			}
			applied, notify := s.cache.SetMountSpaceIfCurrent(mp, t.generation, space)
			if !applied {
				log.Debug("Mount changed while its space was read, result dropped")
				return notify
			}
			log.Debug("Updated pod mount space",
				"freeBytes", space.FreeBytes, "totalBytes", space.TotalBytes,
				"freePercent", space.FreePercent())
			return notify
		}
	default:
		return nil
	}
}

func (s *ScannerImpl) probeUnknown(kind probeKind, t probeTarget, reason probeUnknownReason, timeout time.Duration) func() {
	mp := t.mount
	log := s.log.WithValues("function", "probeUnknown", "kind", kind.String(), "mountPoint", mp.MountPoint)

	switch reason {
	case probeQueueFull:
		log.Error(fmt.Errorf("more than %d mount points wait for a probe", maxQueuedMountProbes), "mount probe queue is full, marking as unknown")
	case probeNotStarted:
		log.Error(fmt.Errorf("mount probe did not start within %s", timeout),
			"mount probe is waiting behind a stuck probe of the same mount or for a free slot, marking as unknown")
	case probeTimedOut:
		if kind == probeMountSpace {
			log.Error(fmt.Errorf("mount space check exceeded %s", timeout), "mount space check timed out, marking as unknown")
			break
		}
		logMsg := "mount health check timed out, marking as unknown"
		if strings.HasPrefix(mp.FSType, "fuse") {
			// FUSE-backed mounts (csi-s3's geesefs/s3fs/rclone mounters, among
			// others) are the other class of backend where the kernel simply
			// blocks stat()/open() forever once the userspace FUSE server is
			// gone or wedged, same as a hard NFS mount -- worth calling out
			// explicitly since "unresponsive FUSE daemon" points an operator at
			// a different place to look than "unresponsive NFS server" would.
			logMsg = "FUSE-backed mount health check timed out (userspace FUSE server likely gone or wedged), marking as unknown"
		}
		log.Error(fmt.Errorf("mount health check exceeded %s", timeout), logMsg)
	}

	var notify func()
	switch kind {
	case probeMountStatus:
		_, notify = s.cache.RemoveMountStatusIfCurrent(mp, t.generation)
	case probeMountSpace:
		_, notify = s.cache.RemoveMountSpaceIfCurrent(mp, t.generation)
	}
	return notify
}

// updateWritabilityForDevice updates writability for pod mounts that use the specified device
func (s *ScannerImpl) updateWritabilityForDevice(udevData *cache.UdevData) error {
	if udevData == nil {
		return fmt.Errorf("udevData is nil")
	}

	log := s.log.WithValues(
		"function", "updateWritabilityForDevice",
	)

	log.Trace("Searching for pod mounts using device",
		"device", udevData.DeviceID, "symlinks", udevData.Devlinks)

	foundMatchingPodMounts := false
	// Update writability only for pod mounts that use this device
	for _, podMount := range s.GetPodMountPoints() {
		// Check if this pod mount uses the device
		if s.isMountPointUsingDevice(*podMount.MountPoint, udevData) {
			foundMatchingPodMounts = true
			log := log.WithValues(
				"podUID", podMount.PodUID,
				"pvName", podMount.PvName,
				"mountType", podMount.MountType.String(),
				"mountPoint", podMount.MountPoint.MountPoint,
			)
			log.Debug("Updating writability for pod mount using device")

			s.requestMountStatus(&podMount)
		}
	}

	if !foundMatchingPodMounts {
		s.log.Trace("No pod mounts found using device", "device", udevData.DeviceID, "symlinks", udevData.Devlinks)
	}

	return nil
}

// isMountPointUsingDevice checks if a mount point uses the device represented by udev data
func (s *ScannerImpl) isMountPointUsingDevice(mountPoint cache.MountPoint, udevData *cache.UdevData) bool {
	s.log.Trace("Checking if mount point uses device",
		"mountPointPath", mountPoint.MountPoint,
		"mountPointDevice", mountPoint.Device,
		"udevDeviceID", udevData.DeviceID,
		"udevSymlinks", udevData.Devlinks)

	// Check if the mount point's device matches any of the udev data symlinks
	for _, symlink := range udevData.Devlinks {
		// Handle case where symlink might already have /dev/ prefix
		fullSymlinkPath := normalizeDevicePath(symlink)

		s.log.Trace("Comparing symlink with mount point device",
			"symlink", symlink,
			"fullSymlinkPath", fullSymlinkPath,
			"mountPointDevice", mountPoint.Device,
			"match", fullSymlinkPath == mountPoint.Device)

		if fullSymlinkPath == mountPoint.Device {
			s.log.Trace("Found matching device", "symlink", symlink, "mountPointDevice", mountPoint.Device, "mountPointPath", mountPoint.MountPoint)
			return true
		}
	}

	s.log.Trace("No matching device found", "mountPointDevice", mountPoint.Device, "udevSymlinks", udevData.Devlinks)
	return false
}

// OnCacheChanged processes all cache changes
func (s *ScannerImpl) OnCacheChanged(change cache.CacheChange) {
	// Handle mount point changes
	if c := change.MountPointChange; c.HasChange() {
		s.onMountPointChanged(c)
	}

	// Handle udev data changes
	if c := change.UdevDataChange; c.HasChange() {
		s.onUdevDataChanged(c)
	}

	// Handle multipath info changes
	if c := change.MultipathInfoChange; c.HasChange() {
		s.onMultipathInfoChanged(c)
	}

	// Handle mount status changes
	if c := change.MountStatusChange; c.HasChange() {
		s.onMountStatusChanged(c)
	}

	// Handle mount space changes
	if c := change.MountSpaceChange; c.HasChange() {
		s.onMountSpaceChanged(c)
	}

	// Handle DRBD resource changes
	if c := change.DRBDResourceChange; c.HasChange() {
		s.onDRBDResourceChanged(c)
	}

	// Handle disk stats changes
	if c := change.DiskStatsChange; c.HasChange() {
		s.onDiskStatsChanged(c)
	}

	// Handle filesystem stats changes
	if c := change.FilesystemStatsChange; c.HasChange() {
		s.onFilesystemStatsChanged(c)
	}

	// Handle status changes
	if c := change.StatusChange; c.HasChange() {
		s.onStatusChanged(c)
	}
}

// onDiskStatsChanged handles disk stats changes
func (s *ScannerImpl) onDiskStatsChanged(c cache.DiskStatsChange) {
	deviceName := c.Key
	newStats := c.New

	log := s.log.WithValues(
		"device", deviceName,
		"callback", "onDiskStatsChanged",
		"stats", newStats,
	)

	log.Trace("disk stats changed")

	// Check for anomalies that might indicate I/O problems using historical data
	if newStats == nil {
		return
	}

	found := false
	pv := ""
	// Update health for affected mount points
	for _, mountPoint := range s.cache.FindMountPointsByDeviceName(deviceName) {
		log := log.WithValues("mountPoint", mountPoint)
		podMount, err := ConvertMountPointToPodMount(&mountPoint)
		if err != nil {
			log.Trace("Mount point is not a pod mount", "mountPoint", mountPoint, "error", err)
			continue
		}
		log = log.WithValues("podMount", podMount)
		found = true
		if pv == "" {
			pv = podMount.PvName
		}
		if s.currentCallback() != nil {
			log.Trace("Calling scanner change callback")
			s.currentCallback().OnScannerChanged(ScannerChange{PodMountInfo: podMount.PodMountInfo})
		}
	}

	if !found {
		log.Trace("No pod mounts found")
	}

	s.recordDiskMetrics(deviceName, pv, newStats)
}

// recordDiskMetrics republishes a device's cumulative /proc/diskstats
// counters as gauges (pv is "" when the device isn't backing a known pod
// mount). Nil *DiskStatsParamGrowing fields (some counters, e.g. discards,
// aren't present on every kernel) are skipped rather than recorded as zero.
func (s *ScannerImpl) recordDiskMetrics(device, pv string, stats *cache.DiskStatsCache) {
	m := monitoring.GetMetrics(s.cfg.NodeName)

	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	if oldPV, ok := s.recordedDisk[device]; ok && oldPV != pv {
		m.DeleteDiskSeries(device, oldPV)
	}
	s.recordedDisk[device] = pv

	if stats.ReadIOs != nil {
		m.DiskReadsCompletedTotal(device, pv).Set(float64(stats.ReadIOs.Value()))
	}
	if stats.WriteIOs != nil {
		m.DiskWritesCompletedTotal(device, pv).Set(float64(stats.WriteIOs.Value()))
	}
	if stats.SectorsRead != nil {
		m.DiskSectorsReadTotal(device, pv).Set(float64(stats.SectorsRead.Value()))
	}
	if stats.SectorsWritten != nil {
		m.DiskSectorsWrittenTotal(device, pv).Set(float64(stats.SectorsWritten.Value()))
	}
	if stats.TimeReadingMs != nil {
		m.DiskReadTimeSecondsTotal(device, pv).Set(float64(stats.TimeReadingMs.Value()) / 1000)
	}
	if stats.TimeWritingMs != nil {
		m.DiskWriteTimeSecondsTotal(device, pv).Set(float64(stats.TimeWritingMs.Value()) / 1000)
	}
	if stats.TimeSpentIOMs != nil {
		m.DiskIOTimeSecondsTotal(device, pv).Set(float64(stats.TimeSpentIOMs.Value()) / 1000)
	}
	m.DiskIOsInProgress(device, pv).Set(float64(stats.IOsInProgress.Value()))
}

// onFilesystemStatsChanged handles filesystem stats changes
func (s *ScannerImpl) onFilesystemStatsChanged(c cache.FilesystemStatsChange) {
	mountPoint := c.Key
	newStats := c.New

	log := s.log.WithValues(
		"mountPoint", mountPoint,
		"callback", "onFilesystemStatsChanged",
		"stats", newStats,
	)

	log.Trace("filesystem stats changed")

	// Check for anomalies that might indicate filesystem problems
	if newStats != nil {
		hasIssue := false
		var issueReason string

		// Check if filesystem has errors
		if newStats.HasErrors() {
			hasIssue = true
			issueReason = newStats.GetErrorReason()
			log.Info("Filesystem errors detected",
				"mountPoint", mountPoint,
				"fstype", newStats.FSType,
				"error", issueReason)
		}

		if hasIssue {
			// Find pod mount for this mount point
			podMount := s.FindPodMountByMountPoint(mountPoint)
			if podMount != nil {
				log.Debug("Found pod mount potentially affected by filesystem issues",
					"mountPoint", mountPoint,
					"podUID", podMount.PodUID,
					"pvName", podMount.PvName)

				// Trigger writability check for affected pod mount
				s.requestMountStatus(podMount)
			}
		}

		if newStats.NFS != nil && newStats.NFS.Xprt != nil {
			pv := ""
			if podMount := s.FindPodMountByMountPoint(mountPoint); podMount != nil {
				pv = podMount.PvName
			}
			s.recordNFSRPCMetrics(mountPoint, pv, newStats.NFS)
		}
	}
}

// recordNFSRPCMetrics republishes a mount's cumulative NFS RPC transport
// counters as gauges (pv is "" when the mount isn't backing a known pod
// mount). Only called when NFS.Xprt is present -- non-NFS filesystems
// (CephFS, local) don't have RPC transport stats to report.
func (s *ScannerImpl) recordNFSRPCMetrics(mountPoint, pv string, nfs *cache.NFSStats) {
	m := monitoring.GetMetrics(s.cfg.NodeName)

	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	if oldPV, ok := s.recordedNFS[mountPoint]; ok && oldPV != pv {
		m.DeleteNFSSeries(mountPoint, oldPV)
	}
	s.recordedNFS[mountPoint] = pv

	m.NFSRPCRetransmissionsTotal(mountPoint, pv).Set(float64(nfs.Xprt.Retransmissions))
	m.NFSRPCRTTSecondsTotal(mountPoint, pv).Set(float64(nfs.Xprt.RTT) / 1e6)

	if nfs.Errors != nil {
		m.NFSRPCClientTimeoutsTotal(mountPoint, pv).Set(float64(nfs.Errors.ClientTimeouts))
		m.NFSRPCServerTimeoutsTotal(mountPoint, pv).Set(float64(nfs.Errors.ServerTimeouts))
	}
}

// recordPodIOMetrics republishes each currently-mounted pod's cgroup v2
// io.stat as gauges. One cgroup per pod, not per volume, so this records
// once per unique pod UID even if a pod mounts multiple volumes. Returns
// how many distinct pods were recorded, for logging.
func (s *ScannerImpl) recordPodIOMetrics(log logger.Logger) int {
	visited := make(map[string]struct{})
	recorded := 0
	m := monitoring.GetMetrics(s.cfg.NodeName)

	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	published := make(map[string]struct{})

	for _, podMount := range s.GetPodMountPoints() {
		podUID := string(podMount.PodUID)
		if podUID == "" {
			continue
		}
		if _, seen := visited[podUID]; seen {
			continue
		}
		visited[podUID] = struct{}{}

		stats, err := cgroupstat.ReadPodIOStats(s.fileSystem, podUID)
		if err != nil {
			log.Trace("failed to read pod cgroup I/O stats, skipping", "podUID", podUID, "error", err)
			continue
		}

		m.PodIOReadBytesTotal(podUID).Set(float64(stats.ReadBytes))
		m.PodIOWriteBytesTotal(podUID).Set(float64(stats.WriteBytes))
		m.PodIOReadsTotal(podUID).Set(float64(stats.ReadIOs))
		m.PodIOWritesTotal(podUID).Set(float64(stats.WriteIOs))
		published[podUID] = struct{}{}
		recorded++
	}

	// Pods that were published before but not in this pass are gone (or
	// their cgroup is unreadable): drop their series instead of leaving the
	// last value exposed.
	for podUID := range s.recordedPods {
		if _, ok := published[podUID]; !ok {
			m.DeletePodIOSeries(podUID)
		}
	}
	s.recordedPods = published

	return recorded
}

// sweepStaleDeviceMetrics deletes disk_* and nfs_rpc_* series of devices and
// mount points that are no longer present in the cache.
func (s *ScannerImpl) sweepStaleDeviceMetrics() {
	m := monitoring.GetMetrics(s.cfg.NodeName)
	devices := s.cache.GetAllDiskStats()
	mounts := s.cache.GetAllFilesystemStats()

	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	for device, pv := range s.recordedDisk {
		if _, ok := devices[device]; !ok {
			m.DeleteDiskSeries(device, pv)
			delete(s.recordedDisk, device)
		}
	}
	for mountPoint, pv := range s.recordedNFS {
		if _, ok := mounts[mountPoint]; !ok {
			m.DeleteNFSSeries(mountPoint, pv)
			delete(s.recordedNFS, mountPoint)
		}
	}
}

// onStatusChanged processes status changes
func (s *ScannerImpl) onStatusChanged(c cache.StatusChange) {
	log := s.log.WithValues("callback", "onStatusChanged")
	log = log.WithValues("change", c)

	// Check if callback is registered
	if s.currentCallback() == nil {
		log.Trace("callback is nil, skipping status change callback")
		return
	}
	log.Trace("Processing status change")

	if c.New.MountPointsScanned != c.Old.MountPointsScanned {
		// Notify the external callback about the status change
		s.currentCallback().OnScannerChanged(ScannerChange{MountPointScannedHasChanged: true})
	}
}

// onMountPointChanged processes mount point changes (appeared, disappeared, or modified)
func (s *ScannerImpl) onMountPointChanged(c cache.MountPointChange) {
	oldMP := c.Old
	newMP := c.New

	log := s.log.WithValues("callback", "onMountPointChanged")
	if oldMP != nil {
		log = log.WithValues("old", oldMP)
	}
	if newMP != nil {
		log = log.WithValues("new", newMP)
	}

	log.Trace("Processing mount point change")

	var toPodMountPtr = func(mountPoint *cache.MountPoint) *PodMount {
		if mountPoint == nil {
			return nil
		}

		podMount, err := ConvertMountPointToPodMount(mountPoint)
		if err != nil {
			log.Trace("Mount point is not a pod mount", "mountPoint", mountPoint, "error", err)
			return nil
		}

		return &podMount
	}

	newPodMountPtr := toPodMountPtr(newMP)
	oldPodMountPtr := toPodMountPtr(oldMP)

	if oldMP != nil && newMP == nil {
		// Unmounted: nothing left to probe. Its status and space were
		// dropped from the cache along with it.
		s.prober.forget(oldMP.MountPoint)
	}

	// If a new pod mount appeared, update multipath info based on related udev events
	if oldPodMountPtr == nil && newPodMountPtr != nil {
		log.Info("Pod mount appeared, updating multipath info based on related udev events",
			"podID", newPodMountPtr.PodUID,
			"pvName", newPodMountPtr.PvName,
			"mountType", newPodMountPtr.MountType.String(),
			"mountPoint", newPodMountPtr.MountPoint.MountPoint)
		s.updateMultipathInfoByPodMount(newPodMountPtr)
	}

	// Update writability for new or modified mount points
	if newPodMountPtr != nil {
		log.Trace("Updating writability for new/modified mount point", "podMount", newPodMountPtr)
		s.requestMountStatus(newPodMountPtr)
	}

	// Check if callback is registered
	if s.currentCallback() == nil {
		log.Trace("callback is nil, skipping pod mount change callback")
		return
	}

	if oldPodMountPtr != nil {
		s.currentCallback().OnScannerChanged(ScannerChange{PodMountInfo: oldPodMountPtr.PodMountInfo})
	}
	if newPodMountPtr != nil {
		s.currentCallback().OnScannerChanged(ScannerChange{PodMountInfo: newPodMountPtr.PodMountInfo})
	}
}

// ExtractPodInfoFromVolumeMount extracts PodID and PvName from a CSI volume mount path
// Expected format: /var/lib/kubelet/pods/{PodID}/volumes/kubernetes.io~csi/{PvName}/mount
// Returns podID, pvName, and an error for debugging purposes
func ExtractPodInfoFromVolumeMount(mountPoint string) (podID, pvName string, err error) {
	// Check if it's a CSI volume mount path
	if !IsVolumeMountPoint(mountPoint) {
		return "", "", nil
	}

	// Use dedicated regex to extract podID and pvName
	matches := csiVolumeMountRegex.FindStringSubmatch(mountPoint)
	if len(matches) == 0 {
		return "", "", fmt.Errorf("mount point contains kubelet path but regex didn't match: %s", mountPoint)
	}

	// Get indices of named capture groups
	podIDIndex := csiVolumeMountRegex.SubexpIndex("podID")
	pvNameIndex := csiVolumeMountRegex.SubexpIndex("pvName")

	// Extract podID and pvName
	if podIDIndex >= 0 && podIDIndex < len(matches) {
		podID = matches[podIDIndex]
	}
	if pvNameIndex >= 0 && pvNameIndex < len(matches) {
		pvName = matches[pvNameIndex]
	}

	if pvName == "" {
		return "", "", fmt.Errorf("failed to extract PV name from volume mount: %s", mountPoint)
	}

	return podID, pvName, nil
}

// ExtractPodInfoFromVolumeDevice extracts PodID and PvName from a CSI volume device path
// Expected formats:
// - /var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/{staging|publish}/{PvName}/{PodID}
// - /var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/{PvName}/dev/{PodID}
// Returns podID, pvName, and an error for debugging purposes
func ExtractPodInfoFromVolumeDevice(mountPoint string) (podID, pvName string, err error) {
	// Check if it's a CSI volume device path
	if !IsVolumeDeviceMountPoint(mountPoint) {
		return "", "", nil
	}

	// Use dedicated regex to extract podID and pvName
	matches := csiVolumeDeviceRegex.FindStringSubmatch(mountPoint)
	if len(matches) == 0 {
		return "", "", fmt.Errorf("mount point contains kubelet path but regex didn't match: %s", mountPoint)
	}

	// Get indices of named capture groups
	podIDIndex := csiVolumeDeviceRegex.SubexpIndex("podID")
	podID2Index := csiVolumeDeviceRegex.SubexpIndex("podID2")
	pvNameIndex := csiVolumeDeviceRegex.SubexpIndex("pvName")
	pvName2Index := csiVolumeDeviceRegex.SubexpIndex("pvName2")

	// Extract podID (try both capture groups)
	switch {
	case podIDIndex >= 0 && podIDIndex < len(matches) && matches[podIDIndex] != "":
		podID = matches[podIDIndex]
	case podID2Index >= 0 && podID2Index < len(matches) && matches[podID2Index] != "":
		podID = matches[podID2Index]
	}

	// Extract pvName (try both capture groups)
	switch {
	case pvNameIndex >= 0 && pvNameIndex < len(matches) && matches[pvNameIndex] != "":
		pvName = matches[pvNameIndex]
	case pvName2Index >= 0 && pvName2Index < len(matches) && matches[pvName2Index] != "":
		pvName = matches[pvName2Index]
	}

	if pvName == "" {
		return "", "", fmt.Errorf("failed to extract PV name from volume device: %s", mountPoint)
	}

	return podID, pvName, nil
}

// ExtractPodInfoFromVirtualHotplugDisk extracts PodID and VirtualDiskName from a Virtual hotplug disk path
// Expected format: /var/lib/kubelet/pods/{PodID}/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-{virtualDiskName}.img
// Returns podID, virtualDiskName, and an error for debugging purposes
func ExtractPodInfoFromVirtualHotplugDisk(mountPoint string) (podID, virtualDiskName string, err error) {
	// Check if it's a virtual hotplug disk path
	if !IsVirtualHotplugDiskMountPoint(mountPoint) {
		return "", "", nil
	}

	// Use dedicated regex to extract podID and virtualDiskName
	matches := virtualHotplugDiskRegex.FindStringSubmatch(mountPoint)
	if len(matches) == 0 {
		return "", "", fmt.Errorf("mount point contains kubelet path but regex didn't match: %s", mountPoint)
	}

	// Get indices of named capture groups
	podIDIndex := virtualHotplugDiskRegex.SubexpIndex("podID")
	virtualDiskNameIndex := virtualHotplugDiskRegex.SubexpIndex("virtualDiskName")

	// Extract podID and virtualDiskName
	if podIDIndex >= 0 && podIDIndex < len(matches) {
		podID = matches[podIDIndex]
	}
	if virtualDiskNameIndex >= 0 && virtualDiskNameIndex < len(matches) {
		virtualDiskName = matches[virtualDiskNameIndex]
	}

	if virtualDiskName == "" {
		return "", "", fmt.Errorf("failed to extract virtual disk name from Virtual hotplug disk: %s", mountPoint)
	}

	return podID, virtualDiskName, nil
}

// HandleUdevEvent handles udev events by processing them and triggering udev data change callbacks
func (s *ScannerImpl) HandleUdevEvent(device *netlink.UEvent) {
	log := s.log
	deviceName := device.KObj
	action := device.Action.String()

	log.Debug("processing udev event",
		"device", deviceName,
		"action", action)

	// Process the udev event and store it in the cache
	if err := s.cache.ProcessUdevEvent(device); err != nil {
		s.log.Error(err, "failed to process udev event", "device", device.KObj)
		return
	}
}

// updateMultipathCacheForPodMounts updates multipath cache for devices that match pod mounts
func (s *ScannerImpl) updateMultipathCacheForPodMounts(device, multipathReadyStatus string, udevData *cache.UdevData) {
	if !s.shouldProcessDevice(device, multipathReadyStatus, udevData) {
		return
	}

	deviceLinks := s.normalizeDeviceLinks(udevData.Devlinks)
	matchingPodMounts := s.findMatchingPodMounts(device, deviceLinks)

	s.updateMultipathCacheForMatches(matchingPodMounts, udevData, multipathReadyStatus)

	updateCount := len(matchingPodMounts)
	if updateCount == 0 {
		s.log.Trace("device not found in pod mount cache, no multipath cache updates",
			"device", device,
			"multipathReadyStatus", multipathReadyStatus)
	} else {
		s.log.Info("multipath cache updates completed",
			"device", device,
			"updateCount", updateCount,
			"multipathReadyStatus", multipathReadyStatus)
	}
}

// shouldProcessDevice checks if the device should be processed based on udev data availability
func (s *ScannerImpl) shouldProcessDevice(device, multipathReadyStatus string, udevData *cache.UdevData) bool {
	if udevData == nil || len(udevData.Devlinks) == 0 {
		s.log.Trace("no symlinks available, ignoring event",
			"device", device,
			"multipathReadyStatus", multipathReadyStatus)
		return false
	}
	return true
}

// normalizeDeviceLinks ensures all device links have the /dev/ prefix
func (s *ScannerImpl) normalizeDeviceLinks(links []string) []string {
	normalizedLinks := make([]string, 0, len(links))

	for _, link := range links {
		normalizedLink := s.ensureDevPrefix(link)
		normalizedLinks = append(normalizedLinks, normalizedLink)
	}

	return normalizedLinks
}

// ensureDevPrefix adds /dev/ prefix to a link if it doesn't already have one
func (s *ScannerImpl) ensureDevPrefix(link string) string {
	if !strings.HasPrefix(link, "/") {
		normalizedLink := "/dev/" + link
		s.log.Trace("Added /dev/ prefix to symlink",
			"original", link,
			"normalized", normalizedLink)
		return normalizedLink
	}
	return link
}

// findMatchingPodMounts finds pod mounts that match any of the device links
// Optimized to O(n+m) using map lookup instead of O(n*m) nested loops
func (s *ScannerImpl) findMatchingPodMounts(device string, deviceLinks []string) []PodMount {
	var matchingPodMounts []PodMount

	s.log.Debug("checking device links for pod mount matches",
		"device", device,
		"deviceLinks", deviceLinks)

	// Create a map for O(1) device link lookups
	deviceLinkMap := s.createDeviceLinkMap(deviceLinks)

	// Single pass through pod mounts with O(1) lookup per mount
	for _, podMount := range s.GetPodMountPoints() {
		if _, exists := deviceLinkMap[podMount.Device]; exists {
			matchingPodMounts = append(matchingPodMounts, podMount)
			s.log.Info("found matching pod mount",
				"device", podMount.Device,
				"mountPoint", podMount.MountPoint,
				"podUID", podMount.PodUID,
				"pvName", podMount.PvName,
				"mountType", podMount.MountType.String())
		}
	}

	return matchingPodMounts
}

// createDeviceLinkMap creates a map for O(1) device link lookups
func (s *ScannerImpl) createDeviceLinkMap(deviceLinks []string) map[string]struct{} {
	deviceLinkMap := make(map[string]struct{}, len(deviceLinks))
	for _, link := range deviceLinks {
		deviceLinkMap[link] = struct{}{}
	}
	return deviceLinkMap
}

// updateMultipathCacheForMatches updates the multipath cache for all matching pod mounts
func (s *ScannerImpl) updateMultipathCacheForMatches(podMounts []PodMount, udevData *cache.UdevData, multipathReadyStatus string) {
	for _, podMount := range podMounts {
		s.updateMultipathCacheForPodMount(podMount, udevData, multipathReadyStatus)
	}
}

// updateMultipathCacheForPodMount updates the multipath cache for a single pod mount
func (s *ScannerImpl) updateMultipathCacheForPodMount(podMount PodMount, udevData *cache.UdevData, multipathReadyStatus string) {
	multipathInfo, err := ParseUdevDataForMultipath(udevData)

	if errors.Is(err, ErrNotMultipartDevice) {
		s.log.Trace("Not multipart device")
		return
	}

	if err != nil {
		s.log.Error(err, "failed to parse multipath info from udev data",
			"mountPoint", podMount.MountPoint.MountPoint,
			"udevData", udevData)
		return
	}

	// Update the multipath ready status
	multipathInfo.MultipathReady = multipathReadyStatus

	// Store the multipath info in cache, which will automatically trigger callbacks
	s.StoreMultipathInfo(multipathInfo)

	s.log.Info("multipath cache updated for pod mount",
		"device", multipathInfo.Device,
		"status", multipathInfo.MultipathReady,
		"podUID", podMount.PodUID,
		"pvName", podMount.PvName,
		"mountType", podMount.MountType.String())
}

// FillUdevDataCache initially fills the udev cache
func (s *ScannerImpl) FillUdevDataCache(devices []crawler.Device) {
	log := s.log
	udevDataMap := make(map[cache.DeviceID]cache.UdevData, len(devices))
	for i := range devices {
		device := &devices[i]
		log := log.WithValues("device", device)

		// these devices doesn't have MAJOR MINOR for sure. Skipping
		if subsystem := device.Env["SUBSYSTEM"]; subsystem == "nvmem" ||
			subsystem == "scsi" ||
			subsystem == "scsi_host" ||
			subsystem == "iscsi_transport" ||
			subsystem == "nvme-subsystem" ||
			subsystem == "nvme-fabrics" {
			log.Trace("Skipping udev by subsystem")
			continue
		}

		udevData, err := udev.NewUdevDataFromCrawlerDevice(s.fileSystem, device)
		if err != nil {
			log.Error(err, "failed to extract device ID from udev device. Skipping")
			continue
		}
		udevDataMap[udevData.DeviceID] = udevData
	}

	log.Trace("Filled udev device cache", "udevDataMap", udevDataMap)
	// Store all udev data at once
	s.cache.ReplaceUdevData(udevDataMap)
}

var ErrNotMultipartDevice = errors.New("MPATH_DEVICE_READY property not found")

// ParseUdevDataForMultipath parses udev data to extract multipath information
func ParseUdevDataForMultipath(udevData *cache.UdevData) (cache.MultipathInfo, error) {
	// Check properties for multipath ready status first - if not present, return error
	mpathReady, exists := udevData.Properties["MPATH_DEVICE_READY"]
	if !exists {
		return cache.MultipathInfo{}, ErrNotMultipartDevice
	}

	var devicePath string

	// Check symlinks for mapper devices
	for _, symlink := range udevData.Devlinks {
		if strings.Contains(symlink, "mapper/") {
			// Handle both netlink events (with /dev/ prefix) and /run/udev/data files (without /dev/ prefix)
			devicePath = normalizeDevicePath(symlink)
			break
		}
	}

	// Only return multipath info if we found a device path
	if devicePath == "" {
		return cache.MultipathInfo{}, fmt.Errorf("no mapper symlink found in udev data")
	}

	return cache.MultipathInfo{
		Device:         devicePath,
		MultipathReady: mpathReady,
	}, nil
}

// ReadMultipathPathCounts counts active vs total underlying paths for a
// multipath device (e.g. "dm-2") by listing /sys/block/<dmDeviceName>/slaves
// and reading each slave's own /sys/block/<slave>/device/state. "running"
// is the only state where the kernel considers the path usable for I/O --
// verified against drivers/scsi/scsi_sysfs.c's sdev_states table (every
// other value -- created, cancel, deleted, quiesce, offline,
// transport-offline, blocked, created-blocked -- means that path isn't
// currently taking I/O). This is independent of MPATH_DEVICE_READY, which
// only reports whether the multipath map as a whole is usable, not how
// many of its paths are.
func ReadMultipathPathCounts(fileSystem fs.OS, dmDeviceName string) (active, total int, err error) {
	slavesPath := filepath.Join("/sys/block", dmDeviceName, "slaves")
	entries, err := fileSystem.ReadDir(slavesPath)
	if err != nil {
		return 0, 0, fmt.Errorf("reading %q: %w", slavesPath, err)
	}

	for _, entry := range entries {
		total++

		statePath := filepath.Join(slavesPath, entry.Name(), "device", "state")
		file, err := fileSystem.Open(statePath)
		if err != nil {
			// Can't confirm this path is up; count it toward the total
			// (it's a real path this device has) but not toward active.
			continue
		}
		data, err := io.ReadAll(file)
		file.Close()
		if err != nil {
			continue
		}

		if strings.TrimSpace(string(data)) == "running" {
			active++
		}
	}

	return active, total, nil
}

var ErrNotISCSIDevice = errors.New("device is not attached over an iSCSI session")

var sessionPathComponentRegex = regexp.MustCompile(`/session(\d+)(/|$)`)

// ReadISCSISessionState reads the sysfs "state" attribute of the iSCSI
// session backing a block device, for devices attached directly over
// iSCSI (not wrapped in a multipath map -- see checkKnownDeviceType,
// which checks for multipath first). Reports one of the values kernel
// source (drivers/scsi/scsi_transport_iscsi.c's iscsi_session_state_names
// table) defines: LOGGED_IN, FAILED, FREE.
//
// The session number isn't available from a single sysfs lookup the way
// an NVMe controller number is from its namespace device name -- the
// only place it appears is inside the device's own resolved sysfs path
// (e.g. .../host10/session5/target10:0:0/10:0:0:1/block/sda), which the
// DEVPATH udev property or a symlink resolution of /sys/class/block/sda
// both expose. devicePath here is expected to already be that resolved
// sysfs path, not the /dev/sda device node.
func ReadISCSISessionState(fileSystem fs.OS, devicePath string) (string, error) {
	matches := sessionPathComponentRegex.FindStringSubmatch(devicePath)
	if matches == nil {
		return "", ErrNotISCSIDevice
	}
	session := matches[1]

	statePath := filepath.Join("/sys/class/iscsi_session", "session"+session, "state")
	file, err := fileSystem.Open(statePath)
	if err != nil {
		return "", fmt.Errorf("opening %q: %w", statePath, err)
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		return "", fmt.Errorf("reading %q: %w", statePath, err)
	}

	return strings.TrimSpace(string(data)), nil
}

var ErrNotNVMeNamespaceDevice = errors.New("device name does not match an NVMe namespace device")

var nvmeNamespaceDeviceRegex = regexp.MustCompile(`^/dev/(nvme\d+)n\d+$`)

// ReadNVMeControllerState reads the sysfs "state" attribute of the NVMe
// controller backing a namespace device (e.g. /dev/nvme0n1 belongs to
// controller nvme0, at /sys/class/nvme/nvme0/state). The kernel reports one
// of: new, live, resetting, connecting, deleting, "deleting (no IO)", dead --
// see drivers/nvme/host/sysfs.c's state_name table.
func ReadNVMeControllerState(fileSystem fs.OS, devName string) (string, error) {
	matches := nvmeNamespaceDeviceRegex.FindStringSubmatch(devName)
	if matches == nil {
		return "", ErrNotNVMeNamespaceDevice
	}
	controller := matches[1]

	statePath := filepath.Join("/sys/class/nvme", controller, "state")
	file, err := fileSystem.Open(statePath)
	if err != nil {
		return "", fmt.Errorf("opening %q: %w", statePath, err)
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		return "", fmt.Errorf("reading %q: %w", statePath, err)
	}

	return strings.TrimSpace(string(data)), nil
}

// ReadNVMeControllerTransport reads the sysfs "transport" attribute of the
// NVMe controller backing a namespace device (e.g. /dev/nvme0n1 belongs to
// controller nvme0, at /sys/class/nvme/nvme0/transport). The kernel reports
// "pcie" for a physically attached NVMe SSD and "tcp", "rdma" or "fc" for
// NVMe-oF (a network-attached namespace) -- see drivers/nvme/host/sysfs.c's
// nvme_show_transport.
func ReadNVMeControllerTransport(fileSystem fs.OS, devName string) (string, error) {
	matches := nvmeNamespaceDeviceRegex.FindStringSubmatch(devName)
	if matches == nil {
		return "", ErrNotNVMeNamespaceDevice
	}
	controller := matches[1]

	transportPath := filepath.Join("/sys/class/nvme", controller, "transport")
	file, err := fileSystem.Open(transportPath)
	if err != nil {
		return "", fmt.Errorf("opening %q: %w", transportPath, err)
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		return "", fmt.Errorf("reading %q: %w", transportPath, err)
	}

	return strings.TrimSpace(string(data)), nil
}

// IsISCSIAttached reports whether the block device node at devicePath (e.g.
// "/dev/sda") is attached directly over an iSCSI session, by resolving
// /sys/class/block/<name>'s symlink target -- the same resolved sysfs path
// ReadISCSISessionState needs -- so a caller with only a device node path in
// hand (as opposed to udev's own DEVPATH property) can still use it.
func IsISCSIAttached(fileSystem fs.OS, devicePath string) (bool, error) {
	linkPath := filepath.Join("/sys/class/block", filepath.Base(devicePath))
	target, err := fileSystem.ReadLink(linkPath)
	if err != nil {
		return false, fmt.Errorf("resolving %q: %w", linkPath, err)
	}

	if _, err := ReadISCSISessionState(fileSystem, target); err != nil {
		if errors.Is(err, ErrNotISCSIDevice) {
			return false, nil
		}
		return false, fmt.Errorf("reading iSCSI session state for %q: %w", devicePath, err)
	}
	return true, nil
}

// onUdevDataChanged handles changes to udev data via callbacks
func (s *ScannerImpl) onUdevDataChanged(c cache.UdevDataChange) {
	oldData := c.Old
	newData := c.New

	var deviceID cache.DeviceID
	if oldData != nil {
		deviceID = oldData.DeviceID
	} else if newData != nil {
		deviceID = newData.DeviceID
	}
	log := s.log.WithValues("deviceID", deviceID.String(), "callback", "onUdevDataChanged")
	if oldData != nil {
		log = log.WithValues("old", oldData)
	}
	if newData != nil {
		log = log.WithValues("new", newData)
	}
	log.Trace("udev data changed")

	// Process the udev data change
	s.processUdevDataChange(deviceID, oldData, newData)

	// Check for MPATH_DEVICE_READY changes in the new data
	if newData != nil {
		if mpathReady, exists := newData.Properties["MPATH_DEVICE_READY"]; exists {
			log.Debug("detected MPATH_DEVICE_READY change",
				"device", deviceID.String(),
				"mpathReady", mpathReady)

			// Update multipath cache for matching pod mounts
			s.updateMultipathCacheForPodMounts(deviceID.String(), mpathReady, newData)
		}
	}
}

// processUdevDataChange processes udev data changes (new, removed, or modified)
func (s *ScannerImpl) processUdevDataChange(deviceID cache.DeviceID, oldData, newData *cache.UdevData) {
	// Handle device removal - check old data symlinks
	if oldData != nil && newData == nil {
		log := s.log.WithValues("device", deviceID.String())

		// Check if this was a multipath device and remove it
		for _, symlink := range oldData.Devlinks {
			if strings.Contains(symlink, "mapper/") {
				devicePath := filepath.Join("/dev", symlink)
				log.Info("removing multipath device", "device", devicePath)
				s.cache.RemoveMultipathInfo(devicePath)
				break
			}
		}
	}

	// Handle new or modified device - check new data symlinks
	if newData == nil {
		return
	}

	log := s.log.WithValues("device", deviceID.String())

	// Check if this is a multipath device
	multipathInfo, err := ParseUdevDataForMultipath(newData)

	if errors.Is(err, ErrNotMultipartDevice) {
		s.log.Trace("Not multipart device")
		return
	}

	if err != nil {
		log.Error(err, "failed to parse multipath info from udev data",
			"device", deviceID.String())
		return
	}

	s.StoreMultipathInfo(multipathInfo)
	log.Info("multipath device stored",
		"device", multipathInfo.Device,
		"status", multipathInfo.MultipathReady)

	// Update writability for mount points that use this device and have been tested before
	if err := s.updateWritabilityForDevice(newData); err != nil {
		log.Trace("updateWritabilityForDevice failed", "error", err, "device", deviceID.String())
	}
}

// updateMultipathInfoByPodMount updates multipath info in cache based on udev events related to the specific pod mount
func (s *ScannerImpl) updateMultipathInfoByPodMount(podMount *PodMount) {
	log := s.log.WithValues("action", "updateMultipathInfoByPodMount",
		"podMount", podMount)

	log.Debug("Looking for udev events related to pod mount device")

	// Use helper function to find udev data by mount point

	// Process all related udev data entries
	for udevData := range s.iterUdevDataByMountPoint(podMount.MountPoint) {
		log := log.WithValues("udevData", udevData)

		// Check if this device has multipath information
		multipathInfo, err := ParseUdevDataForMultipath(&udevData)

		if errors.Is(err, ErrNotMultipartDevice) {
			log.Trace("Not multipart device")
			continue
		}

		if err != nil {
			log.Error(err, "failed to parse multipath info from udev data")
			continue
		}

		log = log.WithValues("multipathInfo", multipathInfo)
		log.Info("Found multipath device related to pod mount, updating cache")

		// Store the multipath info in cache, which will automatically trigger callbacks
		s.StoreMultipathInfo(multipathInfo)
	}
	log.Info("Completed multipath info update for pod mount")
}

// iterUdevDataByMountPoint returns an iterator sequence of all udev data entries for a device by its mount point.
// It searches through all udev data to find all entries that are related to the mount point.
// Returns an iterator sequence of UdevData entries that match the mount point.
func (s *ScannerImpl) iterUdevDataByMountPoint(mountPoint *MountPoint) iter.Seq[cache.UdevData] {
	return func(yield func(cache.UdevData) bool) {
		// Process udev data entries that are related to the pod mount device
		for _, udevData := range s.cache.GetAllUdevData() {
			// Check if this udev data is related to our pod mount device
			if s.isUdevDataRelatedMountPoint(udevData, mountPoint) {
				if !yield(udevData) {
					return
				}
			}
		}
	}
}

// isUdevDataRelatedMountPoint checks if udev data is related to the specified device by checking symlinks
func (s *ScannerImpl) isUdevDataRelatedMountPoint(udevData cache.UdevData, mountPoint *MountPoint) bool {
	log := s.log.WithValues("udevData", udevData, "mountPoint", mountPoint)
	// Check if any of the symlinks match the device path
	for _, symlink := range udevData.Devlinks {
		log := log.WithValues("symlink", symlink)
		// Handle case where symlink might already have /dev/ prefix (defensive programming)
		fullSymlinkPath := normalizeDevicePath(symlink)
		log = log.WithValues("fullSymlinkPath", fullSymlinkPath)
		if fullSymlinkPath == mountPoint.Device {
			log.Trace("Found symlink for device path")
			return true
		}
		if fullSymlinkPath == mountPoint.MountPoint {
			log.Trace("Found symlink for device mount point")
			return true
		}
	}

	return false
}

// onMultipathInfoChanged handles changes to multipath info via callbacks
func (s *ScannerImpl) onMultipathInfoChanged(c cache.MultipathInfoChange) {
	oldInfo := c.Old
	newInfo := c.New

	var deviceName string
	if oldInfo != nil {
		deviceName = oldInfo.Device
	} else if newInfo != nil {
		deviceName = newInfo.Device
	}
	log := s.log.WithValues("device", deviceName)
	if oldInfo != nil {
		log = log.WithValues("old", oldInfo)
	}
	if newInfo != nil {
		log = log.WithValues("new", newInfo)
	}

	log.Trace("multipath info changed")

	switch {
	case oldInfo == nil && newInfo != nil:
		// New multipath device appeared
		log.Info("multipath device appeared",
			"device", newInfo.Device,
			"status", newInfo.MultipathReady)
	case oldInfo != nil && newInfo == nil:
		// Multipath device disappeared
		log.Info("multipath device disappeared",
			"device", oldInfo.Device,
			"status", oldInfo.MultipathReady)
	case oldInfo != nil && newInfo != nil:
		// Multipath device was modified
		log.Info("multipath device modified",
			"device", newInfo.Device,
			"oldStatus", oldInfo.MultipathReady,
			"newStatus", newInfo.MultipathReady)
	}

	// Update writability for mount points that use this multipath device
	s.updateWritabilityForMultipathDevice(deviceName)

	// Call the external callback if registered
	if s.currentCallback() != nil {
		if c := c.New; c != nil {
			if podMount, found := s.findPodMountByDevice(c.Device); found {
				s.currentCallback().OnScannerChanged(ScannerChange{PodMountInfo: podMount.PodMountInfo})
			}
		}
		if c := c.Old; c != nil {
			if podMount, found := s.findPodMountByDevice(c.Device); found {
				s.currentCallback().OnScannerChanged(ScannerChange{PodMountInfo: podMount.PodMountInfo})
			}
		}
	} else {
		s.log.Trace("callback is nil, skipping multipath info change callback", "device", deviceName)
	}
}

// onMountStatusChanged handles mount status changes
func (s *ScannerImpl) onMountStatusChanged(c cache.MountStatusChange) {
	mountPoint := c.Key
	oldStatus := c.Old
	newStatus := c.New
	log := s.log.WithValues("mountPoint", mountPoint)
	if oldStatus != nil {
		log = log.WithValues("old", oldStatus)
	}
	if newStatus != nil {
		log = log.WithValues("new", newStatus)
	}

	log.Trace("mount status changed")

	switch {
	case oldStatus == nil && newStatus != nil:
		// Mount status appeared
		log.Info("mount status appeared", "status", newStatus.String())
	case oldStatus != nil && newStatus == nil:
		// Mount status disappeared
		log.Info("mount status disappeared", "status", oldStatus.String())
	case oldStatus != nil && newStatus != nil:
		// Mount status was modified
		log.Info("mount status modified", "oldStatus", oldStatus.String(), "newStatus", newStatus.String())
	}

	podMount := s.FindPodMountByMountPoint(mountPoint)
	if podMount == nil {
		log.Trace("mount point is no longer a known pod mount, skipping mount status change callback")
		return
	}

	// Call the external callback if registered
	if s.currentCallback() != nil {
		s.currentCallback().OnScannerChanged(ScannerChange{PodMountInfo: podMount.PodMountInfo})
	} else {
		s.log.Trace("callback is nil, skipping mount status change callback", "mountPoint", mountPoint)
	}
}

// onMountSpaceChanged notifies about every change of a mount's space:
// becoming known or unknown, or a new value. The cache reports a change only
// when the value differs, and the receiver coalesces repeated changes of a
// volume, so this is at most one reconcile per volume per pass -- which
// writes the VAA status only when its condition actually changes.
func (s *ScannerImpl) onMountSpaceChanged(c cache.MountSpaceChange) {
	podMount := s.FindPodMountByMountPoint(c.Key)
	callback := s.currentCallback()
	if podMount == nil || callback == nil {
		return
	}
	s.log.Trace("mount space changed", "mountPoint", c.Key, "known", c.New != nil)
	callback.OnScannerChanged(ScannerChange{PodMountInfo: podMount.PodMountInfo})
}

// updateWritabilityForMultipathDevice updates writability for mount points that use the specified multipath device
func (s *ScannerImpl) updateWritabilityForMultipathDevice(deviceName string) {
	if deviceName == "" {
		return
	}

	log := s.log.WithValues(
		"function", "updateWritabilityForMultipathDevice",
	)
	log.Trace("Updating writability for multipath device", "device", deviceName)

	foundMatchingPodMounts := false
	// Update writability for pod mounts that use this multipath device
	for _, podMount := range s.GetPodMountPoints() {
		if podMount.MountPoint == nil {
			continue
		}

		// Check if this pod mount uses the multipath device
		if s.isMountPointUsingMultipathDevice(*podMount.MountPoint, deviceName) {
			foundMatchingPodMounts = true
			log := log.WithValues(
				"podUID", podMount.PodUID,
				"pvName", podMount.PvName,
				"mountType", podMount.MountType.String(),
				"mountPoint", podMount.MountPoint.MountPoint,
				"device", deviceName,
			)
			log.Debug("Updating writability for pod mount using multipath device")

			s.requestMountStatus(&podMount)
		}
	}

	if !foundMatchingPodMounts {
		log.Trace("No pod mounts found using multipath device", "device", deviceName)
	}
}

// isMountPointUsingMultipathDevice checks if a mount point uses the specified multipath device
func (s *ScannerImpl) isMountPointUsingMultipathDevice(mountPoint cache.MountPoint, deviceName string) bool {
	// Check if the mount point's device matches the multipath device exactly
	if mountPoint.Device == deviceName {
		return true
	}

	// Check if the mount point's device is a multipath device path
	// This handles cases where the mount point uses /dev/mapper/mpathX but the multipath device is /dev/dm-X
	// We'll do a simple string comparison for now - more sophisticated symlink resolution
	// could be added later if needed
	if strings.HasPrefix(mountPoint.Device, "/dev/mapper/") && strings.HasPrefix(deviceName, "/dev/dm-") {
		// For now, we'll assume they're related if both are multipath devices
		// This is a simplified approach - in practice, you might want to resolve symlinks
		return true
	}

	return false
}

// healthPassGrace is how much longer than the probe timeout a health pass
// waits for its probes.
const healthPassGrace = time.Second

// checkFilesystemHealth performs periodic health checks on all mounted
// filesystems. The probes run through s.prober: a wedged network mount (dead
// NFS server, unreachable RBD backend, ...) neither stalls the checks of the
// other mounts nor gains another stuck syscall on every pass, and the wait
// here is bounded by the probe timeout however many mounts are wedged.
func (s *ScannerImpl) checkFilesystemHealth(ctx context.Context) error {
	log := s.log.WithName("fs-health")
	log.Trace("Starting periodic filesystem health check")

	// Get all current mount points
	podMounts := s.GetPodMountPoints()
	if len(podMounts) == 0 {
		log.Trace("No mount points found for health check")
		return nil
	}

	log.Debug("Checking filesystem health", "mountCount", len(podMounts))

	// The pass has its own deadline: requests normally finish or expire
	// within the probe timeout, but the wait must not depend on that.
	deadline := time.NewTimer(s.prober.timeout + healthPassGrace)
	defer deadline.Stop()

	waits := make([]<-chan struct{}, 0, 2*len(podMounts))
	for i := range podMounts {
		if err := ctx.Err(); err != nil {
			return err
		}
		waits = append(waits, s.requestMountStatus(&podMounts[i]), s.requestMountSpace(&podMounts[i]))
	}
	for _, done := range waits {
		select {
		case <-done:
		case <-deadline.C:
			log.Info("filesystem health pass deadline reached, not waiting for the remaining probes")
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	log.Trace("Completed periodic filesystem health check")
	return nil
}

// OnDRBDStatus implements MonitorListener.
func (s *ScannerImpl) OnDRBDStatus(status DRBDStatusResult) {
	log := s.log.WithValues("callback", "OnDRBDStatus")
	newStatus := make(map[string]DRBDResource, len(status))
	for _, r := range status {
		_, alreadyExists := newStatus[r.Name]
		if alreadyExists {
			log.Warning("drbd status resources with same name", "drbdStatus", status)
			continue
		}
		newStatus[r.Name] = r
	}
	log.Trace("Updating DRBD cache", "status", status)
	s.ReplaceDRBDStatus(newStatus)
}

// onDRBDResourceChanged handles DRBD resource changes.
func (s *ScannerImpl) onDRBDResourceChanged(c cache.DRBDResourceChange) {
	log := s.log.WithValues("callback", "onDRBDResourceChanged")
	if c.New != nil {
		log = log.WithValues("new", c.New)
	}
	if c.Old != nil {
		log = log.WithValues("old", c.Old)
	}
	log.Trace("DRBD resource changed")
	if s.currentCallback() != nil {
		// Check if this is a significant DRBD status change that should trigger reconciliation for all VAAs
		shouldTriggerGlobalReconciliation := false

		// Check for significant changes in the new resource
		if c.New != nil {
			// Check if resource became suspended or not suspended
			if c.Old != nil {
				if c.New.Suspended != c.Old.Suspended {
					log.Info("DRBD resource suspension status changed, triggering global reconciliation",
						"resource", c.New.Name,
						"oldSuspended", c.Old.Suspended,
						"newSuspended", c.New.Suspended)
					shouldTriggerGlobalReconciliation = true
				}
				// Check for quorum status changes
				if c.New.SuspendedQuorum != c.Old.SuspendedQuorum {
					log.Info("DRBD resource quorum status changed, triggering global reconciliation",
						"resource", c.New.Name,
						"oldSuspendedQuorum", c.Old.SuspendedQuorum,
						"newSuspendedQuorum", c.New.SuspendedQuorum)
					shouldTriggerGlobalReconciliation = true
				}
			} else {
				// New resource appeared
				log.Info("New DRBD resource appeared, triggering global reconciliation", "resource", c.New.Name)
				shouldTriggerGlobalReconciliation = true
			}
		}

		// Check for significant changes in the old resource
		if c.Old != nil && c.New == nil {
			// Resource was removed
			log.Info("DRBD resource was removed, triggering global reconciliation", "resource", c.Old.Name)
			shouldTriggerGlobalReconciliation = true
		}

		// If this is a significant change, trigger global reconciliation
		if shouldTriggerGlobalReconciliation {
			log.Info("Triggering global reconciliation due to significant DRBD resource change")
			s.currentCallback().OnScannerChanged(ScannerChange{MountPointScannedHasChanged: true})
		}

		// Also find PodMounts that use this DRBD resource for specific reconciliation
		for _, podMount := range s.findPodMountsForDRBDResource(c.New) {
			log.Trace("found pod mount for new", "podMount", podMount)
			s.currentCallback().OnScannerChanged(ScannerChange{PodMountInfo: podMount.PodMountInfo})
		}
		for _, podMount := range s.findPodMountsForDRBDResource(c.Old) {
			log.Trace("found pod mount for old", "podMount", podMount)
			s.currentCallback().OnScannerChanged(ScannerChange{PodMountInfo: podMount.PodMountInfo})
		}
	}
}

func (s *ScannerImpl) SetMountStatus(mountPoint string, status MountStatus) {
	s.cache.SetMountStatus(mountPoint, status)
}

func (s *ScannerImpl) StoreMultipathInfo(info MultipathInfo) {
	s.cache.StoreMultipathInfo(info)
}

func (s *ScannerImpl) ReplaceDRBDStatus(status map[string]DRBDResource) {
	s.cache.ReplaceDRBDStatus(status)
}

func (s *ScannerImpl) GetAllDRBDResources() map[string]DRBDResource {
	return s.cache.GetAllDRBDResources()
}
