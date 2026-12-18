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

//go:generate go tool mockgen -write_source_comment -copyright_file=../../copyright.txt -destination=../mocks/mock_cache.go -source=cache.go -typed -package=mocks

package cache

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"sync"

	"github.com/pilebones/go-udev/netlink"

	"github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/drbd"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/udev"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

var ErrNotFound = errors.New("not found")
var ErrSequenceNumberNotFound = udev.ErrSequenceNumberNotFound

type MultipathInfoChange = Change[struct{}, *MultipathInfo]
type MountStatusChange = Change[string, *MountStatus]
type MountSpaceChange = Change[string, *MountSpace]
type UdevDataChange = Change[struct{}, *UdevData]
type DRBDResourceChange = Change[struct{}, *drbdutils.Resource]
type MountPointChange = Change[struct{}, *MountPoint]

// DiskStatsChange represents a change in disk stats (only new value)
type DiskStatsChange struct {
	Key string
	New *DiskStatsCache
}

// HasChange returns true if there is a change (New is not nil)
func (d DiskStatsChange) HasChange() bool {
	return d.New != nil
}

// FilesystemStatsChange represents a change in filesystem stats (only new value)
type FilesystemStatsChange struct {
	Key string
	New *FilesystemStats
}

// HasChange returns true if there is a change (New is not nil)
func (f FilesystemStatsChange) HasChange() bool {
	return f.New != nil
}

type StatusChange struct {
	Old Status
	New Status
}

// HasChange returns true if the status has changed
func (s StatusChange) HasChange() bool {
	return s.Old.MountPointsScanned != s.New.MountPointsScanned ||
		s.Old.UdevDataScanned != s.New.UdevDataScanned ||
		s.Old.DRBDStatusScanned != s.New.DRBDStatusScanned
}

type CacheChange struct {
	MountPointChange
	MultipathInfoChange
	MountStatusChange
	MountSpaceChange
	DRBDResourceChange
	UdevDataChange
	StatusChange
	DiskStatsChange
	FilesystemStatsChange
}

// CacheChangedCallback defines a function type for cache change callbacks
type CacheChangedCallback func(change CacheChange)

// CacheCallback defines an interface for handling cache changes.
// This interface allows for proper mocking in tests while maintaining
// compatibility with function-based callbacks.
type CacheCallback interface {
	OnCacheChanged(change CacheChange)
}

// FunctionCallback is a simple implementation of CacheCallback that wraps
// a function. This allows existing function-based callbacks to work with
// the new interface without code changes.
type FunctionCallback struct {
	fn CacheChangedCallback
}

// NewFunctionCallback creates a new FunctionCallback that wraps the given function.
func NewFunctionCallback(fn CacheChangedCallback) *FunctionCallback {
	return &FunctionCallback{fn: fn}
}

// OnCacheChanged implements the CacheCallback interface by calling the wrapped function.
func (f *FunctionCallback) OnCacheChanged(change CacheChange) {
	if f.fn != nil {
		f.fn(change)
	}
}

type Status struct {
	MountPointsScanned bool
	UdevDataScanned    bool
	DRBDStatusScanned  bool
}

type Cache struct {
	m           sync.RWMutex
	mountPoints map[string]MountPoint

	// Multipath information cache
	multipathInfo map[string]MultipathInfo

	// Udev data cache
	udevData map[DeviceID]UdevData

	// Mount status cache (separate from mount points)
	mountStatus map[string]MountStatus

	// Mount space cache (free bytes/inodes per mount point, from statfs)
	mountSpace map[string]MountSpace

	// firstObservedWritable records, per mount point, whether it was writable
	// (had the "rw" option) the first time it was ever seen. It's set once
	// and kept until the mount disappears -- never updated on subsequent
	// scans -- so it acts as a baseline: comparing it against the mount's
	// current options is how an unexpected rw->ro remount (backend failure,
	// filesystem error) is told apart from a volume that was always
	// intentionally read-only. See IsMountUnexpectedlyReadOnly.
	firstObservedWritable map[string]bool

	drbdStatus map[string]drbdutils.Resource

	// Disk stats cache
	diskStats map[string]*DiskStatsCache

	// Filesystem stats cache (for NFS, CephFS, etc.)
	filesystemStats map[string]*FilesystemStats

	// Callback interface
	callback CacheCallback

	status Status

	// mountGenerations holds, per mount point path, the generation of the
	// mount cached there. It changes whenever the mount at the path is new
	// -- including a path that reappears, even with a reused mount ID -- or
	// differs from the previous scan. Results measured on one generation are
	// never recorded for another (see SetMountStatusIfCurrent).
	mountGenerations map[string]uint64
	// generation is the last generation handed out.
	generation uint64
}

// New creates a new Cache instance with initialized maps for storing mount points, multipath info, udev data, and mount status.
// It returns a pointer to the new Cache that is ready for use.
func New() *Cache {
	return &Cache{
		mountPoints:           make(map[string]MountPoint),
		multipathInfo:         make(map[string]MultipathInfo),
		udevData:              make(map[DeviceID]UdevData),
		mountStatus:           make(map[string]MountStatus),
		mountSpace:            make(map[string]MountSpace),
		firstObservedWritable: make(map[string]bool),
		mountGenerations:      make(map[string]uint64),
		drbdStatus:            make(map[string]drbdutils.Resource),
		diskStats:             make(map[string]*DiskStatsCache),
		filesystemStats:       make(map[string]*FilesystemStats),
	}
}

// withCallbacks executes a function with proper locking and callback handling.
// The provided function should schedule CacheChange objects to be executed after unlocking.
// This pattern eliminates repetitive lock/unlock and callback handling code.
func (c *Cache) withCallbacks(fn func(schedule func(CacheChange))) {
	c.m.Lock()

	var changes []CacheChange
	defer func() {
		c.m.Unlock()
		// Run callbacks after unlock to prevent deadlock
		if c.callback != nil {
			for _, change := range changes {
				c.callback.OnCacheChanged(change)
			}
		}
	}()

	fn(func(change CacheChange) {
		changes = append(changes, change)
	})
}

// withDeferredCallbacks is withCallbacks that returns the callbacks instead
// of running them, so the caller can run them outside its own locks.
func (c *Cache) withDeferredCallbacks(fn func(schedule func(CacheChange))) (notify func()) {
	c.m.Lock()
	var changes []CacheChange
	fn(func(change CacheChange) {
		changes = append(changes, change)
	})
	callback := c.callback
	c.m.Unlock()

	return func() {
		if callback == nil {
			return
		}
		for _, change := range changes {
			callback.OnCacheChanged(change)
		}
	}
}

// SetCallback sets the callback interface for the cache.
// This callback will be invoked when mount points, udev data, multipath info, or mount status changes occur.
func (c *Cache) SetCallback(callback CacheCallback) {
	c.m.Lock()
	defer c.m.Unlock()

	c.callback = callback
}

// ReplaceAllMountPoints replaces all mount points in the cache with the provided list.
// It compares the new mount points with existing ones and triggers appropriate callbacks for changes.
func (c *Cache) ReplaceAllMountPoints(devices []MountPoint) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		// Update status to mark mount points as scanned
		statusChange := StatusChange{
			Old: c.status,
		}
		c.status.MountPointsScanned = true
		statusChange.New = c.status

		// Trigger status change callback if status changed
		if c.callback != nil && statusChange.HasChange() {
			schedule(CacheChange{
				StatusChange: statusChange,
			})
		}

		// Create a map from the new devices slice. A mount point keeps its
		// generation only while it stays equal to the previous scan; a new,
		// reappeared or changed one gets a new generation and starts with
		// unknown status and space, so nothing measured on the previous
		// mount at the path is reported for it.
		newMountPoints := make(map[string]MountPoint)
		for _, device := range devices {
			newMountPoints[device.MountPoint] = device
		}
		for path, newMP := range newMountPoints {
			if oldMP, exists := c.mountPoints[path]; exists && oldMP.Equal(newMP) {
				continue
			}
			c.generation++
			c.mountGenerations[path] = c.generation
			c.removeMountStatusLocked(schedule, path)
			c.removeMountSpaceLocked(schedule, path)
		}
		for path := range c.mountPoints {
			if _, exists := newMountPoints[path]; !exists {
				delete(c.mountGenerations, path)
				c.removeMountStatusLocked(schedule, path)
				c.removeMountSpaceLocked(schedule, path)
			}
		}

		// Collect callbacks to run after unlock
		if c.callback != nil {
			// Check for disappeared mountpoints
			for _, oldMP := range c.mountPoints {
				if _, exists := newMountPoints[oldMP.MountPoint]; !exists {
					// Capture oldMP in closure to avoid race condition
					oldMPCopy := oldMP
					schedule(CacheChange{
						MountPointChange: MountPointChange{Old: &oldMPCopy},
					})
				}
			}

			// Check for appeared and modified mountpoints
			for _, newMP := range newMountPoints {
				if oldMP, exists := c.mountPoints[newMP.MountPoint]; !exists {
					// New mountpoint appeared
					newMPCopy := newMP
					schedule(CacheChange{
						MountPointChange: MountPointChange{New: &newMPCopy},
					})
				} else if !oldMP.Equal(newMP) {
					// Check if mountpoint was modified
					oldMPCopy := oldMP
					newMPCopy := newMP
					schedule(CacheChange{
						MountPointChange: MountPointChange{Old: &oldMPCopy, New: &newMPCopy},
					})
				}
			}
		}

		// Maintain the writability baseline: record it once per mount point,
		// the first time it's ever seen, and drop it once the mount point
		// disappears. Done unconditionally (not inside the c.callback != nil
		// block above) so it stays correct even without a registered
		// callback, e.g. in tests.
		// The baseline belongs to one mount: a mount of another identity at
		// the same path (other mount ID, source or filesystem type) starts a
		// new one, while a remount of the same mount -- rw to ro after an
		// error -- keeps it, which is what makes that remount unexpected.
		for key, newMP := range newMountPoints {
			_, known := c.firstObservedWritable[key]
			oldMP, existed := c.mountPoints[key]
			if !known || !existed || !oldMP.SameMount(newMP) {
				c.firstObservedWritable[key] = newMP.HasWritableOption()
			}
		}
		for key := range c.firstObservedWritable {
			if _, exists := newMountPoints[key]; !exists {
				delete(c.firstObservedWritable, key)
			}
		}

		// Update the cache
		c.mountPoints = newMountPoints
	})
}

// IsMountUnexpectedlyReadOnly reports whether a mount point is currently
// read-only despite having been writable the first time it was observed --
// i.e. it was remounted read-only at some point (backend failure,
// filesystem error), rather than having been intentionally read-only from
// the start. known is false if the mount point has never been observed (or
// has since disappeared), in which case unexpected is meaningless.
func (c *Cache) IsMountUnexpectedlyReadOnly(mountPoint string) (unexpected bool, known bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	wasWritable, known := c.firstObservedWritable[mountPoint]
	if !known {
		return false, false
	}

	current, exists := c.mountPoints[mountPoint]
	if !exists {
		return false, false
	}

	return wasWritable && !current.HasWritableOption(), true
}

// multipathInfoEqual compares two MultipathInfo structs for equality
func multipathInfoEqual(info1, info2 MultipathInfo) bool {
	return info1.Device == info2.Device &&
		info1.MultipathReady == info2.MultipathReady
}

// drbdResourceEqual compares two DRBD Resource structs for equality
func drbdResourceEqual(resource1, resource2 drbdutils.Resource) bool {
	return reflect.DeepEqual(resource1, resource2)
}

// GetMountPoints returns a copy of all mount points as a map.
// The returned map is a clone to prevent race conditions and external modifications.
func (c *Cache) GetMountPoints() map[string]MountPoint {
	c.m.RLock()
	defer c.m.RUnlock()

	// Return a clone of the mount points map
	return maps.Clone(c.mountPoints)
}

// GetMountPoint returns a specific mount point by path, returns nil if not found.
// It performs a thread-safe lookup in the mount points cache.
func (c *Cache) GetMountPoint(path string) *MountPoint {
	c.m.RLock()
	defer c.m.RUnlock()

	if mp, exists := c.mountPoints[path]; exists {
		return &mp
	}
	return nil
}

// PrintTheCache prints the current cache contents to the logger for debugging purposes.
// It outputs mount points in JSON format and any error messages from device operations.
func (c *Cache) PrintTheCache(log logger.Logger) {
	c.m.RLock()
	defer c.m.RUnlock()

	log.Trace("*****************CACHE BEGIN*****************")
	log.Trace("[MountPoints BEGIN]")

	// Print mount points in JSON format without linebreaks
	jsonData, err := json.Marshal(c.mountPoints)
	if err != nil {
		log.Trace(fmt.Sprintf("Failed to marshal mount points to JSON: %v", err))
		// Fallback to individual logging
		for _, d := range c.mountPoints {
			log.Trace(fmt.Sprintf("     Device: %s, fsType: %s, mountPoint: %s, options: %v", d.Device, d.FSType, d.MountPoint, d.Options))
		}
	} else {
		log.Trace(string(jsonData))
	}

	log.Trace("[MountPoints ENDS]")
	log.Trace("*****************CACHE ENDS*****************")
}

// StoreMultipathInfo stores multipath information for a device.
// It triggers callbacks if the information has changed since the last update.
func (c *Cache) StoreMultipathInfo(info MultipathInfo) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		// Store old data for comparison
		oldInfo, exists := c.multipathInfo[info.Device]

		// Set new data
		c.multipathInfo[info.Device] = info

		// Prepare callback data while holding the lock
		if c.callback == nil {
			return
		}

		if exists && !multipathInfoEqual(oldInfo, info) {
			// Multipath info was modified
			schedule(CacheChange{
				MultipathInfoChange: MultipathInfoChange{Old: &oldInfo, New: &info},
			})
		} else {
			// New multipath info appeared
			schedule(CacheChange{
				MultipathInfoChange: MultipathInfoChange{New: &info},
			})
		}
	})
}

// GetMultipathInfo retrieves multipath information for a device.
// It returns the multipath info and a boolean indicating whether the device was found.
func (c *Cache) GetMultipathInfo(device string) (MultipathInfo, bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	info, exists := c.multipathInfo[device]
	return info, exists
}

// GetAllMultipathInfo returns all multipath information.
// It returns a copy of the multipath info map to prevent race conditions.
func (c *Cache) GetAllMultipathInfo() map[string]MultipathInfo {
	c.m.RLock()
	defer c.m.RUnlock()

	// Return a copy to avoid race conditions
	return maps.Clone(c.multipathInfo)
}

// GetAllDRBDResources returns all DRBD resources.
// It returns a copy of the DRBD resources map to prevent race conditions.
func (c *Cache) GetAllDRBDResources() map[string]drbdutils.Resource {
	c.m.RLock()
	defer c.m.RUnlock()

	// Return a copy to avoid race conditions
	return maps.Clone(c.drbdStatus)
}

// GetDRBDResource returns a specific DRBD resource by name.
// It returns the resource and a boolean indicating whether the resource was found.
func (c *Cache) GetDRBDResource(name string) (drbdutils.Resource, bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	resource, exists := c.drbdStatus[name]
	return resource, exists
}

// FindDRBDResourceByMinor finds a DRBD resource that contains a device with the specified minor number.
// It returns the resource and a boolean indicating whether a matching resource was found.
func (c *Cache) FindDRBDResourceByMinor(minor int) (drbdutils.Resource, bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	// Search through all resources to find one with a device matching the minor number
	for _, resource := range c.drbdStatus {
		for _, device := range resource.Devices {
			if device.Minor == minor {
				return resource, true
			}
		}
	}

	return drbdutils.Resource{}, false
}

// RemoveMultipathInfo removes multipath information for a device
func (c *Cache) RemoveMultipathInfo(device string) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		// Store old data for callback
		oldInfo, exists := c.multipathInfo[device]

		// Remove the data
		delete(c.multipathInfo, device)

		// Prepare callback data while holding the lock
		if c.callback != nil && exists {
			schedule(CacheChange{
				MultipathInfoChange: MultipathInfoChange{Old: &oldInfo},
			})
		}
	})
}

// ReplaceUdevData replaces the entire udev data cache with new data
func (c *Cache) ReplaceUdevData(udevDataMap map[DeviceID]UdevData) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		statusChange := StatusChange{
			Old: c.status,
		}
		c.status.UdevDataScanned = true
		statusChange.New = c.status

		// Store old data for comparison
		oldData := c.udevData

		// Trigger status change callback if status changed
		if c.callback != nil && statusChange.HasChange() {
			schedule(CacheChange{
				StatusChange: statusChange,
			})
		}

		// Set new data
		c.udevData = udevDataMap

		// Collect callbacks to run after unlock
		if c.callback == nil {
			return
		}
		// Check for new and modified devices
		for deviceName, newData := range udevDataMap {
			if oldData, exists := oldData[deviceName]; exists {
				// Device was modified
				oldDataCopy := oldData
				newDataCopy := newData
				schedule(CacheChange{
					UdevDataChange: UdevDataChange{Old: &oldDataCopy, New: &newDataCopy},
				})
			} else {
				// New device appeared
				newDataCopy := newData
				schedule(CacheChange{
					UdevDataChange: UdevDataChange{New: &newDataCopy},
				})
			}
		}

		// Check for removed devices
		for deviceName, oldData := range oldData {
			if _, exists := udevDataMap[deviceName]; !exists {
				// Device was removed
				oldDataCopy := oldData
				schedule(CacheChange{
					UdevDataChange: UdevDataChange{Old: &oldDataCopy},
				})
			}
		}
	})
}

// storeUdevData stores a single udev event in the cache
func (c *Cache) storeUdevData(deviceID DeviceID, udevData UdevData) (err error) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		// Store old data for comparison
		oldData, exists := c.udevData[deviceID]
		if exists {
			// First check if the data is actually different
			if udevData.Equals(&oldData) {
				// Data is identical, no need to update
				return
			}

			// Data is different, check sequence numbers for ordering
			oldSeqNum, oldErr := oldData.GetSequenceNumber()
			newSeqNum, newErr := udevData.GetSequenceNumber()

			// If either sequence number is not found, continue with update
			if !errors.Is(newErr, ErrSequenceNumberNotFound) && !errors.Is(oldErr, ErrSequenceNumberNotFound) {
				if newErr != nil {
					err = errors.Join(err, fmt.Errorf("getting seqnum: %w", newErr))
				}
				if oldErr != nil {
					err = errors.Join(err, fmt.Errorf("getting old seqnum: %w", oldErr))
				}
				if newSeqNum <= oldSeqNum {
					// We already have a more recent version, just return
					return
				}
			}
		}

		// Set new data
		if c.udevData == nil {
			c.udevData = make(map[DeviceID]UdevData)
		}
		c.udevData[deviceID] = udevData

		// Prepare callback data while holding the lock
		if c.callback == nil {
			return
		}

		if exists {
			// Device was modified
			schedule(CacheChange{
				UdevDataChange: UdevDataChange{Old: &oldData, New: &udevData},
			})
		} else {
			// New device appeared
			schedule(CacheChange{
				UdevDataChange: UdevDataChange{New: &udevData},
			})
		}
	})
	return err
}

// GetUdevData retrieves udev data for a device
func (c *Cache) GetUdevData(deviceID DeviceID) (UdevData, bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	data, exists := c.udevData[deviceID]
	return data, exists
}

// removeUdevData removes udev data for a device
func (c *Cache) removeUdevData(deviceID DeviceID) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		// Get old data for callback
		oldData, exists := c.udevData[deviceID]
		if !exists {
			return // Nothing to remove
		}

		// Remove the data
		delete(c.udevData, deviceID)

		// Prepare callback data while holding the lock
		if c.callback != nil {
			// Device was removed
			schedule(CacheChange{
				UdevDataChange: UdevDataChange{Old: &oldData},
			})
		}
	})
}

// GetAllUdevData retrieves all udev data
func (c *Cache) GetAllUdevData() map[DeviceID]UdevData {
	c.m.RLock()
	defer c.m.RUnlock()

	// Return a copy to avoid race conditions
	return maps.Clone(c.udevData)
}

// GetUdevDataByDEVNAME finds udev data for a device by its DEVNAME.
// It searches through all udev data to find a matching DEVNAME and returns the corresponding UdevData.
// Returns the UdevData and a boolean indicating whether it was found.
func (c *Cache) GetUdevDataByDEVNAME(devName string) (UdevData, bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	for _, udevData := range c.udevData {
		if devNameProp, hasDevName := udevData.Properties["DEVNAME"]; hasDevName && devNameProp == devName {
			return udevData, true
		}
	}

	return UdevData{}, false
}

// GetUdevDataByDEVPATH finds udev data for a device by its DEVPATH.
// It searches through all udev data to find a matching DEVPATH and returns the corresponding UdevData.
// DEVPATH from udev is typically like /sys/devices/virtual/block/dm-8
// Returns the UdevData and a boolean indicating whether it was found.
func (c *Cache) GetUdevDataByDEVPATH(devPath string) (*UdevData, bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	for _, udevData := range c.udevData {
		if devPathProp, hasDevPath := udevData.Properties["DEVPATH"]; hasDevPath && devPathProp == devPath {
			return &udevData, true
		}
	}

	return nil, false
}

// ProcessUdevEvent processes a udev event and stores it in the cache
func (c *Cache) ProcessUdevEvent(event *netlink.UEvent) error {
	// Handle different actions appropriately
	switch event.Action {
	case netlink.ADD, netlink.CHANGE, netlink.MOVE, netlink.ONLINE, netlink.OFFLINE, netlink.BIND, netlink.UNBIND:
		// For these actions, we store/update the udev data
		return c.processUdevDataEvent(event)
	case netlink.REMOVE:
		// For remove action, we remove the udev data
		return c.processUdevRemoveEvent(event)
	default:
		return fmt.Errorf("unknown udev action: %s", event.Action)
	}
}

// processUdevDataEvent processes udev events that should store/update data
func (c *Cache) processUdevDataEvent(event *netlink.UEvent) error {
	udevData, err := NewUdevDataByUdevEnv(event.Env)
	if err != nil {
		return fmt.Errorf("parsing udev event: %w", err)
	}

	// Store the individual udev event, which will trigger the udev data change callback
	return c.storeUdevData(udevData.DeviceID, udevData)
}

// processUdevRemoveEvent processes udev remove events
func (c *Cache) processUdevRemoveEvent(event *netlink.UEvent) error {
	// For remove events, we need to extract device ID from the event
	// The device ID might be available in the environment variables
	properties := maps.Clone(event.Env)

	// Extract device ID from properties
	deviceID, err := GetDeviceID(properties)
	if err != nil {
		return fmt.Errorf("failed to extract device ID from udev remove event: %w", err)
	}

	// Remove the udev data for this device
	c.removeUdevData(deviceID)
	return nil
}

// SetMountStatus sets the mount status for a mount point
func (c *Cache) SetMountStatus(mountPoint string, status MountStatus) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		c.setMountStatusLocked(schedule, mountPoint, status)
	})
}

func (c *Cache) setMountStatusLocked(schedule func(CacheChange), mountPoint string, status MountStatus) {
	oldStatus, existed := c.mountStatus[mountPoint]

	if existed && oldStatus.OK == status.OK && oldStatus.Reason == status.Reason {
		return // No change, no callback needed
	}

	c.mountStatus[mountPoint] = status

	// Prepare callback data while holding the lock
	if c.callback != nil {
		var oldPtr, newPtr *MountStatus
		if existed {
			oldPtr = &oldStatus
		}
		newPtr = &status
		schedule(CacheChange{
			MountStatusChange: MountStatusChange{Key: mountPoint, Old: oldPtr, New: newPtr},
		})
	}
}

// MountGeneration returns the generation of mp if mp is the mount currently
// cached at its path (equal in mount ID, device, filesystem type and
// options); ok is false otherwise.
func (c *Cache) MountGeneration(mp MountPoint) (generation uint64, ok bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	current, exists := c.mountPoints[mp.MountPoint]
	if !exists || !current.Equal(mp) {
		return 0, false
	}
	return c.mountGenerations[mp.MountPoint], true
}

// IsCurrentMountPoint reports whether mp of the given generation is still the
// mount cached at its path.
func (c *Cache) IsCurrentMountPoint(mp MountPoint, generation uint64) bool {
	c.m.RLock()
	defer c.m.RUnlock()

	return c.isCurrentMountPointLocked(mp, generation)
}

func (c *Cache) isCurrentMountPointLocked(mp MountPoint, generation uint64) bool {
	current, exists := c.mountPoints[mp.MountPoint]
	return exists && current.Equal(mp) && c.mountGenerations[mp.MountPoint] == generation
}

// SetMountStatusIfCurrent sets the mount status only if mp of the given
// generation is still the mount cached at its path, so a result measured on
// a mount that has since been unmounted or replaced -- even by an identical
// one -- is dropped. Reports whether the status was applied; the change
// callbacks are not run but returned as notify, for the caller to run.
func (c *Cache) SetMountStatusIfCurrent(mp MountPoint, generation uint64, status MountStatus) (applied bool, notify func()) {
	notify = c.withDeferredCallbacks(func(schedule func(CacheChange)) {
		if !c.isCurrentMountPointLocked(mp, generation) {
			return
		}
		applied = true
		c.setMountStatusLocked(schedule, mp.MountPoint, status)
	})
	return applied, notify
}

// RemoveMountStatusIfCurrent removes the mount status (making it unknown)
// under the same condition as SetMountStatusIfCurrent. Reports whether mp is
// current.
func (c *Cache) RemoveMountStatusIfCurrent(mp MountPoint, generation uint64) (applied bool, notify func()) {
	notify = c.withDeferredCallbacks(func(schedule func(CacheChange)) {
		if !c.isCurrentMountPointLocked(mp, generation) {
			return
		}
		applied = true
		c.removeMountStatusLocked(schedule, mp.MountPoint)
	})
	return applied, notify
}

// GetMountStatus gets the mount status for a mount point
func (c *Cache) GetMountStatus(mountPoint string) (MountStatus, bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	status, exists := c.mountStatus[mountPoint]
	return status, exists
}

// GetMountStatuses returns a copy of all mount statuses as a map
func (c *Cache) GetMountStatuses() map[string]MountStatus {
	c.m.RLock()
	defer c.m.RUnlock()

	// Return a clone of the mount status map
	return maps.Clone(c.mountStatus)
}

// RemoveMountStatus removes the mount status for a mount point
func (c *Cache) RemoveMountStatus(mountPoint string) error {
	var existed bool
	c.withCallbacks(func(schedule func(CacheChange)) {
		existed = c.removeMountStatusLocked(schedule, mountPoint)
	})

	if !existed {
		return fmt.Errorf("removing mount status for mount point %s: %w", mountPoint, ErrNotFound)
	}

	return nil
}

func (c *Cache) removeMountStatusLocked(schedule func(CacheChange), mountPoint string) bool {
	oldStatus, existed := c.mountStatus[mountPoint]
	if !existed {
		return false // No callback needed if not found
	}

	delete(c.mountStatus, mountPoint)

	// Prepare callback data while holding the lock
	if c.callback != nil {
		schedule(CacheChange{
			MountStatusChange: MountStatusChange{Key: mountPoint, Old: &oldStatus},
		})
	}
	return true
}

// SetMountSpace sets the free-space snapshot for a mount point
func (c *Cache) SetMountSpace(mountPoint string, space MountSpace) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		c.setMountSpaceLocked(schedule, mountPoint, space)
	})
}

func (c *Cache) setMountSpaceLocked(schedule func(CacheChange), mountPoint string, space MountSpace) {
	oldSpace, existed := c.mountSpace[mountPoint]

	if existed && oldSpace == space {
		return // No change, no callback needed
	}

	c.mountSpace[mountPoint] = space

	// Prepare callback data while holding the lock
	if c.callback != nil {
		var oldPtr, newPtr *MountSpace
		if existed {
			oldPtr = &oldSpace
		}
		newPtr = &space
		schedule(CacheChange{
			MountSpaceChange: MountSpaceChange{Key: mountPoint, Old: oldPtr, New: newPtr},
		})
	}
}

// SetMountSpaceIfCurrent is SetMountSpace guarded the same way as
// SetMountStatusIfCurrent.
func (c *Cache) SetMountSpaceIfCurrent(mp MountPoint, generation uint64, space MountSpace) (applied bool, notify func()) {
	notify = c.withDeferredCallbacks(func(schedule func(CacheChange)) {
		if !c.isCurrentMountPointLocked(mp, generation) {
			return
		}
		applied = true
		c.setMountSpaceLocked(schedule, mp.MountPoint, space)
	})
	return applied, notify
}

// RemoveMountSpaceIfCurrent is RemoveMountSpace guarded the same way as
// RemoveMountStatusIfCurrent.
func (c *Cache) RemoveMountSpaceIfCurrent(mp MountPoint, generation uint64) (applied bool, notify func()) {
	notify = c.withDeferredCallbacks(func(schedule func(CacheChange)) {
		if !c.isCurrentMountPointLocked(mp, generation) {
			return
		}
		applied = true
		c.removeMountSpaceLocked(schedule, mp.MountPoint)
	})
	return applied, notify
}

// GetMountSpace gets the free-space snapshot for a mount point
func (c *Cache) GetMountSpace(mountPoint string) (MountSpace, bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	space, exists := c.mountSpace[mountPoint]
	return space, exists
}

// RemoveMountSpace removes the free-space snapshot for a mount point
func (c *Cache) RemoveMountSpace(mountPoint string) error {
	var existed bool
	c.withCallbacks(func(schedule func(CacheChange)) {
		existed = c.removeMountSpaceLocked(schedule, mountPoint)
	})

	if !existed {
		return fmt.Errorf("removing mount space for mount point %s: %w", mountPoint, ErrNotFound)
	}

	return nil
}

func (c *Cache) removeMountSpaceLocked(schedule func(CacheChange), mountPoint string) bool {
	oldSpace, existed := c.mountSpace[mountPoint]
	if !existed {
		return false // No callback needed if not found
	}

	delete(c.mountSpace, mountPoint)

	// Prepare callback data while holding the lock
	if c.callback != nil {
		schedule(CacheChange{
			MountSpaceChange: MountSpaceChange{Key: mountPoint, Old: &oldSpace},
		})
	}
	return true
}

func (c *Cache) ReplaceDRBDStatus(status map[string]drbdutils.Resource) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		statusChange := StatusChange{
			Old: c.status,
		}
		c.status.DRBDStatusScanned = true
		statusChange.New = c.status

		// Trigger status change callback if status changed
		if c.callback != nil && statusChange.HasChange() {
			schedule(CacheChange{
				StatusChange: statusChange,
			})
		}

		// Store old data for comparison
		oldStatus := c.drbdStatus

		// Collect callbacks to run after unlock
		if c.callback != nil {
			// Check for new and modified resources
			for resourceName, newResource := range status {
				if oldResource, exists := oldStatus[resourceName]; exists {
					// Check if resource was actually modified
					if !drbdResourceEqual(oldResource, newResource) {
						// Resource was modified
						schedule(CacheChange{
							DRBDResourceChange: DRBDResourceChange{Key: struct{}{}, Old: &oldResource, New: &newResource},
						})
					}
				} else {
					// New resource appeared
					schedule(CacheChange{
						DRBDResourceChange: DRBDResourceChange{Key: struct{}{}, New: &newResource},
					})
				}
			}

			// Check for removed resources
			for resourceName, oldResource := range oldStatus {
				if _, exists := status[resourceName]; !exists {
					// Resource was removed
					schedule(CacheChange{
						DRBDResourceChange: DRBDResourceChange{Key: struct{}{}, Old: &oldResource},
					})
				}
			}
		}

		// Set new data at the end
		c.drbdStatus = status
	})
}

// FindMountPointsForDRBDResource finds mount points that use the specified DRBD resource
func (c *Cache) FindMountPointsForDRBDResource(drbdResource *drbdutils.Resource) []MountPoint {
	c.m.RLock()
	defer c.m.RUnlock()

	if drbdResource == nil {
		return nil
	}

	var matchingMountPoints []MountPoint

	drbdMinors := make(map[int]struct{})
	for _, device := range drbdResource.Devices {
		drbdMinors[device.Minor] = struct{}{}
	}

	// Debug: log all mount points to see what we're working with
	// This will help us understand why no matches are found
	for _, mp := range c.mountPoints {
		minor, isDRBDDevice := drbd.ParseDRBDMinorNumber(mp.Device)
		if isDRBDDevice {
			// This is a DRBD device, check if it matches our resource
			if _, exists := drbdMinors[minor]; exists {
				matchingMountPoints = append(matchingMountPoints, mp)
			}
		}
	}

	return matchingMountPoints
}

// extractDeviceName extracts the device name from a device path
// Example: "/dev/sda" -> "sda", "/dev/dm-0" -> "dm-0"
func extractDeviceName(devicePath string) string {
	if devicePath == "" {
		return ""
	}
	// Remove leading "/dev/" if present
	if after, ok := strings.CutPrefix(devicePath, "/dev/"); ok {
		return after
	}
	return devicePath
}

// Looking for disk stats by device like "/dev/sda"
func (c *Cache) FindDiskStatsByDevice(device string) (*DiskStatsCache, error) {
	// Extract device name from device path (e.g., "/dev/sda" -> "sda")
	deviceName := extractDeviceName(device)
	if deviceName == "" {
		return nil, fmt.Errorf("invalid device path: %s", device)
	}

	// Look for matching disk stats in cache
	return c.GetDiskStats(deviceName)
}

// Looking for Mount points by device name like "sda"
func (c *Cache) FindMountPointsByDeviceName(deviceName string) []MountPoint {
	c.m.RLock()
	defer c.m.RUnlock()

	devLinkSet := func() map[string]struct{} {
		var udevDataPtr *UdevData
		for _, udevData := range c.udevData {
			if extractDeviceName(udevData.Properties["DEVNAME"]) == deviceName {
				udevDataPtr = &udevData
			}
		}

		if udevDataPtr == nil {
			return make(map[string]struct{}, 0)
		}

		devLinkSet := make(map[string]struct{}, len(udevDataPtr.Devlinks))
		for _, devLink := range udevDataPtr.Devlinks {
			devLinkSet[devLink] = struct{}{}
		}
		return devLinkSet
	}()

	var matchingMountPoints []MountPoint

	for _, mp := range c.mountPoints {
		mpDeviceName := extractDeviceName(mp.Device)
		if mpDeviceName == deviceName {
			matchingMountPoints = append(matchingMountPoints, mp)
			continue
		}

		if _, found := devLinkSet[mp.Device]; found {
			matchingMountPoints = append(matchingMountPoints, mp)
		}
	}

	return matchingMountPoints
}

// FindMountPointsByDevice finds all mount points that use the specified device
func (c *Cache) FindMountPointsByDevice(device string) []MountPoint {
	c.m.RLock()
	defer c.m.RUnlock()

	var matchingMountPoints []MountPoint

	for _, mp := range c.mountPoints {
		if mp.Device == device {
			matchingMountPoints = append(matchingMountPoints, mp)
		}
	}

	return matchingMountPoints
}

// FindMultipathInfoByMountPoint finds multipath info for a given mount point by device
// It returns the multipath info and a boolean indicating whether the device was found
func (c *Cache) FindMultipathInfoByMountPoint(mountPoint string) (MultipathInfo, bool) {
	c.m.RLock()
	defer c.m.RUnlock()

	// Get the mount point to find its device
	mp, exists := c.mountPoints[mountPoint]
	if !exists {
		return MultipathInfo{}, false
	}

	// Find matching multipath info by device
	for _, mpInfo := range c.multipathInfo {
		if mpInfo.Device == mp.Device {
			return mpInfo, true
		}
	}

	return MultipathInfo{}, false
}

func (c *Cache) GetStatus() Status {
	c.m.RLock()
	defer c.m.RUnlock()

	return c.status
}

// ReplaceAllDiskStats replaces all disk stats in the cache with new data
func (c *Cache) ReplaceAllDiskStats(stats map[string]DiskStats) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		// Store old data for comparison
		oldStats := c.diskStats

		// Convert and update cache with new stats
		mergedStats := make(map[string]*DiskStatsCache)

		for deviceName, newStat := range stats {
			if oldCache, exists := oldStats[deviceName]; exists {
				// Update existing cache with new values
				if err := oldCache.UpdateFromDiskStats(newStat); err != nil {
					// Log error but continue processing
					continue
				}
				mergedStats[deviceName] = oldCache
			} else {
				// New device - create new cache entry
				newCache, err := ConvertDiskStatsToCache(newStat)
				if err != nil {
					// Log error but continue processing
					continue
				}
				mergedStats[deviceName] = newCache
			}
		}

		// Collect callbacks based on merged stats
		if c.callback != nil {
			// Send changes for all updated disk stats. Callbacks run after
			// the unlock, so each gets its own copy: the cached entries are
			// updated in place by the next scan.
			for deviceName, mergedStat := range mergedStats {
				schedule(CacheChange{
					DiskStatsChange: DiskStatsChange{Key: deviceName, New: mergedStat.Clone()},
				})
			}
		}

		c.diskStats = mergedStats
	})
}

// GetDiskStats returns disk stats for a specific device
func (c *Cache) GetDiskStats(deviceName string) (*DiskStatsCache, error) {
	c.m.RLock()
	defer c.m.RUnlock()

	stats, exists := c.diskStats[deviceName]
	if !exists {
		return nil, fmt.Errorf("disk stats not found for device: %s", deviceName)
	}
	// A deep copy: the cached entry is updated in place by the next scan.
	return stats.Clone(), nil
}

// GetAllDiskStats returns all disk stats
func (c *Cache) GetAllDiskStats() map[string]*DiskStatsCache {
	c.m.RLock()
	defer c.m.RUnlock()

	// Deep copies: the cached entries are updated in place by the next scan.
	result := make(map[string]*DiskStatsCache, len(c.diskStats))
	for k, v := range c.diskStats {
		result[k] = v.Clone()
	}
	return result
}

// ReplaceAllFilesystemStats replaces all filesystem stats in the cache with new data
func (c *Cache) ReplaceAllFilesystemStats(stats map[string]*FilesystemStats) {
	c.withCallbacks(func(schedule func(CacheChange)) {
		// Store old data for comparison
		oldStats := c.filesystemStats

		// Initialize merged stats map
		mergedStats := make(map[string]*FilesystemStats, len(stats))

		// Merge new stats with existing ones
		for mountPoint, newStat := range stats {
			if oldStat, exists := oldStats[mountPoint]; exists {
				// Check if stats actually changed
				if reflect.DeepEqual(oldStat, newStat) {
					// No change, keep old entry
					mergedStats[mountPoint] = oldStat
				} else {
					// Stats changed, use new entry
					mergedStats[mountPoint] = newStat
				}
			} else {
				// New mount point
				mergedStats[mountPoint] = newStat
			}
		}

		// Collect callbacks for changed stats
		for mountPoint, mergedStat := range mergedStats {
			if oldStat, exists := oldStats[mountPoint]; !exists || !reflect.DeepEqual(oldStat, mergedStat) {
				schedule(CacheChange{
					FilesystemStatsChange: FilesystemStatsChange{Key: mountPoint, New: mergedStat},
				})
			}
		}

		// Also check for removed mount points
		for mountPoint := range oldStats {
			if _, exists := stats[mountPoint]; !exists {
				// Mount point was removed
				schedule(CacheChange{
					FilesystemStatsChange: FilesystemStatsChange{Key: mountPoint, New: nil},
				})
			}
		}

		c.filesystemStats = mergedStats
	})
}

// GetFilesystemStats returns filesystem stats for a specific mount point
func (c *Cache) GetFilesystemStats(mountPoint string) (*FilesystemStats, error) {
	c.m.RLock()
	defer c.m.RUnlock()

	stats, exists := c.filesystemStats[mountPoint]
	if !exists {
		return nil, fmt.Errorf("filesystem stats not found for mount point: %s", mountPoint)
	}
	return stats, nil
}

// GetAllFilesystemStats returns all filesystem stats
func (c *Cache) GetAllFilesystemStats() map[string]*FilesystemStats {
	c.m.RLock()
	defer c.m.RUnlock()

	// Return a copy to avoid race conditions
	result := make(map[string]*FilesystemStats, len(c.filesystemStats))
	for k, v := range c.filesystemStats {
		// Create a shallow copy
		if v != nil {
			vCopy := *v
			result[k] = &vCopy
		} else {
			result[k] = nil
		}
	}
	return result
}
