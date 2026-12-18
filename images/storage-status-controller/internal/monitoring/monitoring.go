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

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

const namespace = "storage_status"

var (
	// Volume Group space metrics mirror the same LVMVolumeGroup.Status
	// fields VolumeGroupSpaceAvailableCondition is derived from -- this
	// controller never runs vgs/lvs itself, it only reads what
	// sds-node-configurator's own agent already collected.
	volumeGroupFreeBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "volume_group_free_bytes",
		Help:      "Free capacity of an LVM Volume Group, from sds-node-configurator's LVMVolumeGroup.Status.VGFree.",
	}, []string{"node", "lvmVolumeGroup"})

	volumeGroupTotalBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "volume_group_total_bytes",
		Help:      "Total capacity of an LVM Volume Group, from sds-node-configurator's LVMVolumeGroup.Status.VGSize.",
	}, []string{"node", "lvmVolumeGroup"})
)

func init() {
	metrics.Registry.MustRegister(volumeGroupFreeBytes)
	metrics.Registry.MustRegister(volumeGroupTotalBytes)
}

// volumeGroupNodes remembers the node label under which the capacity series of
// each LVMVolumeGroup were published, so a series is deleted when the group is
// removed or its node label changes. Guarded by volumeGroupNodesMu.
var (
	volumeGroupNodesMu sync.Mutex
	volumeGroupNodes   = map[string]string{}
)

type Metrics struct {
	node string
}

// GetMetrics creates a new Metrics instance for the specified node.
func GetMetrics(nodeName string) Metrics {
	return Metrics{node: nodeName}
}

// VolumeGroupFreeBytes returns a Prometheus gauge for a Volume Group's free capacity.
func (m Metrics) VolumeGroupFreeBytes(lvmVolumeGroup string) prometheus.Gauge {
	return volumeGroupFreeBytes.WithLabelValues(m.node, lvmVolumeGroup)
}

// VolumeGroupTotalBytes returns a Prometheus gauge for a Volume Group's total capacity.
func (m Metrics) VolumeGroupTotalBytes(lvmVolumeGroup string) prometheus.Gauge {
	return volumeGroupTotalBytes.WithLabelValues(m.node, lvmVolumeGroup)
}

// PublishVolumeGroupSeries records the node label now used for the Volume Group
// and deletes the series published under a previous node label.
func PublishVolumeGroupSeries(node, lvmVolumeGroup string) {
	volumeGroupNodesMu.Lock()
	defer volumeGroupNodesMu.Unlock()
	if old, ok := volumeGroupNodes[lvmVolumeGroup]; ok && old != node {
		deleteVolumeGroupSeries(old, lvmVolumeGroup)
	}
	volumeGroupNodes[lvmVolumeGroup] = node
}

// DropVolumeGroupSeries deletes the capacity series last published for the
// Volume Group, so a removed LVMVolumeGroup does not keep reporting its last
// reading.
func DropVolumeGroupSeries(lvmVolumeGroup string) {
	volumeGroupNodesMu.Lock()
	defer volumeGroupNodesMu.Unlock()
	if old, ok := volumeGroupNodes[lvmVolumeGroup]; ok {
		deleteVolumeGroupSeries(old, lvmVolumeGroup)
		delete(volumeGroupNodes, lvmVolumeGroup)
	}
}

func deleteVolumeGroupSeries(node, lvmVolumeGroup string) {
	volumeGroupFreeBytes.DeleteLabelValues(node, lvmVolumeGroup)
	volumeGroupTotalBytes.DeleteLabelValues(node, lvmVolumeGroup)
}
