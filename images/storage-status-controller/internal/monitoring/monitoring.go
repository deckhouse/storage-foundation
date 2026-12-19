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

package monitoring

import (
	"sync"

	"github.com/deckhouse/deckhouse/pkg/metrics-storage/options"

	commonmonitoring "github.com/deckhouse/sds-common-lib/monitoring"
)

const (
	volumeGroupFreeBytes  = "storage_status_volume_group_free_bytes"
	volumeGroupTotalBytes = "storage_status_volume_group_total_bytes"
)

var (
	storage = commonmonitoring.NewStorage()
	groups  = storage.Grouped()

	// Track the node label so that only a node change expires a group's previous series.
	volumeGroupNodesMu sync.Mutex
	volumeGroupNodes   = map[string]string{}
)

func init() {
	labels := []string{"node", "lvmVolumeGroup"}
	_, err := storage.RegisterGauge(volumeGroupFreeBytes, labels,
		options.WithHelp("Free capacity of an LVM Volume Group, from sds-node-configurator's LVMVolumeGroup.Status.VGFree."))
	if err != nil {
		panic(err)
	}
	_, err = storage.RegisterGauge(volumeGroupTotalBytes, labels,
		options.WithHelp("Total capacity of an LVM Volume Group, from sds-node-configurator's LVMVolumeGroup.Status.VGSize."))
	if err != nil {
		panic(err)
	}
	if err := commonmonitoring.AttachToControllerRuntime(storage); err != nil {
		panic(err)
	}
}

// PublishVolumeGroupSeries exports the capacity reported by the LVMVolumeGroup status.
func PublishVolumeGroupSeries(node, lvmVolumeGroup string, freeBytes, totalBytes float64) {
	volumeGroupNodesMu.Lock()
	defer volumeGroupNodesMu.Unlock()
	if old, ok := volumeGroupNodes[lvmVolumeGroup]; ok && old != node {
		groups.ExpireGroupMetrics(lvmVolumeGroup)
	}
	labels := map[string]string{"node": node, "lvmVolumeGroup": lvmVolumeGroup}
	groups.GaugeSet(lvmVolumeGroup, volumeGroupFreeBytes, freeBytes, labels)
	groups.GaugeSet(lvmVolumeGroup, volumeGroupTotalBytes, totalBytes, labels)
	volumeGroupNodes[lvmVolumeGroup] = node
}

// DropVolumeGroupSeries deletes the capacity series last published for the
// Volume Group, so a removed LVMVolumeGroup does not keep reporting its last
// reading.
func DropVolumeGroupSeries(lvmVolumeGroup string) {
	volumeGroupNodesMu.Lock()
	defer volumeGroupNodesMu.Unlock()
	groups.ExpireGroupMetrics(lvmVolumeGroup)
	delete(volumeGroupNodes, lvmVolumeGroup)
}
