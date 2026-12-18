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

package cache

import (
	"slices"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/udev"
)

type MountPoint struct {
	// MountID is the kernel's mount ID (field 1 of /proc/<pid>/mountinfo);
	// 0 when unknown. The kernel reuses IDs of unmounted mounts.
	MountID    int      `json:"mountID,omitempty"`
	Device     string   `json:"device"`
	MountPoint string   `json:"mountpoint"`
	FSType     string   `json:"fstype"`
	Options    []string `json:"options"`
}

// HasWritableOption checks if the mount options contain the "rw" (read-write) option.
// It returns true if the mount point is configured for read-write access, false otherwise.
func (mp MountPoint) HasWritableOption() bool {
	return slices.Contains(mp.Options, "rw")
}

// Equal compares this MountPoint with another MountPoint for equality.
// It checks if MountID, Device, MountPoint, FSType and Options are equal between the two mount points.
func (mp MountPoint) Equal(other MountPoint) bool {
	return mp.MountID == other.MountID &&
		mp.Device == other.Device &&
		mp.MountPoint == other.MountPoint &&
		mp.FSType == other.FSType &&
		slices.Equal(mp.Options, other.Options)
}

// SameMount reports whether other is the same mount as mp, possibly
// remounted with other options: same path, mount ID, source and filesystem
// type.
func (mp MountPoint) SameMount(other MountPoint) bool {
	return mp.MountPoint == other.MountPoint &&
		mp.MountID == other.MountID &&
		mp.Device == other.Device &&
		mp.FSType == other.FSType
}

// MultipathInfo contains multipath-specific information for a device
type MultipathInfo struct {
	Device         string `json:"device"`         // Device path (e.g., /dev/mapper/xxx)
	MultipathReady string `json:"multipathReady"` // MPATH_DEVICE_READY value

	// ActivePaths and TotalPaths come from reading each underlying path's
	// own sysfs state (see ReadMultipathPathCounts), independent of the
	// MPATH_DEVICE_READY udev property above. TotalPaths == 0 means the
	// path count could not be determined, not that there really are zero
	// paths -- a real multipath device always has at least one.
	ActivePaths int `json:"activePaths,omitempty"`
	TotalPaths  int `json:"totalPaths,omitempty"`
}

type DeviceID = udev.DeviceID
type UdevData = udev.UdevData

var (
	GetDeviceID          = udev.GetDeviceID
	NewUdevDataByUdevEnv = udev.NewUdevDataByUdevEnv
)

type MountPoints struct {
	MountPoints []MountPoint `json:"mountpoints"`
}
