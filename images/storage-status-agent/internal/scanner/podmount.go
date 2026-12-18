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

package scanner

import (
	"k8s.io/apimachinery/pkg/types"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

// MountType represents the type of CSI mount point
type MountType int

const (
	MountTypeUnknown MountType = iota
	MountTypeVolumeMount
	MountTypeVolumeDevice
	MountTypeVirtualHotplugDisk
)

// String returns a string representation of the MountType
func (mt MountType) String() string {
	switch mt {
	case MountTypeVolumeMount:
		return "volume-mount"
	case MountTypeVolumeDevice:
		return "volume-device"
	case MountTypeVirtualHotplugDisk:
		return "virtual-hotplug-disk"
	default:
		return "unknown"
	}
}

// PodMount represents a mount point associated with a Kubernetes pod
type PodMountInfo struct {
	PodUID          types.UID
	PvName          string
	MountType       MountType
	VirtualDiskName string // For Virtual hotplug disks: vd-{virtualDiskName}.img
}

type PodMount struct {
	PodMountInfo
	*cache.MountPoint
}
