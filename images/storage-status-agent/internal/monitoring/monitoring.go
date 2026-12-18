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

package monitoring

import (
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/utils/clock"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

const (
	namespace = "storage_status"
)

var (
	reconcilesCountTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "reconciles_count_total",
		Help:      "Total number of times the resources were reconciled.",
	}, []string{"node", "controller"})

	reconcileDuration = prometheus.NewSummaryVec(prometheus.SummaryOpts{
		Namespace:  namespace,
		Name:       "reconcile_duration_seconds",
		Help:       "How long in seconds reconciling of resource takes.",
		Objectives: map[float64]float64{0.5: 0.05, 0.9: 0.01, 0.99: 0.001},
	}, []string{"node", "controller"})

	utilsCommandsDuration = prometheus.NewSummaryVec(prometheus.SummaryOpts{
		Namespace:  namespace,
		Name:       "custom_utils_commands_duration_seconds",
		Help:       "How long in seconds utils commands execution takes.",
		Objectives: map[float64]float64{0.5: 0.05, 0.9: 0.01, 0.99: 0.001},
	}, []string{"node", "controller", "command"})

	utilsCommandsExecutionCount = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "utils_commands_execution_count_total",
		Help:      "Total number of times the util-command was executed.",
	}, []string{"node", "controller", "method"})

	utilsCommandsErrorsCount = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "utils_commands_errors_count_total",
		Help:      "How many errors occurs during utils-command executions.",
	}, []string{"node", "controller", "method"})

	apiMethodsDuration = prometheus.NewSummaryVec(prometheus.SummaryOpts{
		Namespace:  namespace,
		Name:       "api_commands_duration_seconds",
		Help:       "How long in seconds kube-api methods execution takes.",
		Objectives: map[float64]float64{0.5: 0.05, 0.9: 0.01, 0.99: 0.001},
	}, []string{"node", "controller", "method"})

	apiMethodsExecutionCount = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "api_methods_execution_count_total",
		Help:      "Total number of times the method was executed.",
	}, []string{"node", "controller", "method"})

	apiMethodsErrorsCount = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "api_methods_errors_count_total",
		Help:      "How many errors occur during api-method executions.",
	}, []string{"node", "controller", "method"})

	noOperationalResourcesCount = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "no_operational_resources_count_total",
		Help:      "How many LVMVolumeGroup resources are in No operational state.",
	}, []string{"resource"})

	// Disk I/O metrics mirror the cumulative counters the kernel already
	// tracks in /proc/diskstats, labeled by the PV using the device (when
	// known) alongside the device itself -- the thing node_exporter's own
	// disk metrics can't give you. Exposed as gauges set to the current
	// cumulative reading rather than counters incremented by a delta: the
	// agent already re-reads the absolute value on every scan, and PromQL's
	// rate()/increase() work the same way over a monotonically increasing
	// gauge as they do over a counter.
	diskReadsCompletedTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "disk_reads_completed_total",
		Help:      "Total number of reads completed successfully, from /proc/diskstats.",
	}, []string{"node", "device", "pv"})

	diskWritesCompletedTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "disk_writes_completed_total",
		Help:      "Total number of writes completed successfully, from /proc/diskstats.",
	}, []string{"node", "device", "pv"})

	diskSectorsReadTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "disk_sectors_read_total",
		Help:      "Total number of sectors read successfully, from /proc/diskstats.",
	}, []string{"node", "device", "pv"})

	diskSectorsWrittenTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "disk_sectors_written_total",
		Help:      "Total number of sectors written successfully, from /proc/diskstats.",
	}, []string{"node", "device", "pv"})

	diskReadTimeSecondsTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "disk_read_time_seconds_total",
		Help:      "Total time spent reading, from /proc/diskstats.",
	}, []string{"node", "device", "pv"})

	diskWriteTimeSecondsTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "disk_write_time_seconds_total",
		Help:      "Total time spent writing, from /proc/diskstats.",
	}, []string{"node", "device", "pv"})

	// blockedProcesses is node-wide, not per-PV/device: attributing a
	// specific blocked process to the volume it's stuck on would mean
	// walking every process's open file descriptors, real additional
	// cost left for a later iteration.
	blockedProcesses = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "blocked_processes",
		Help:      "Number of processes currently in uninterruptible sleep (D state), from /proc.",
	}, []string{"node"})

	diskIOTimeSecondsTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "disk_io_time_seconds_total",
		Help:      "Total time the device has spent doing I/Os, from /proc/diskstats.",
	}, []string{"node", "device", "pv"})

	diskIOsInProgress = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "disk_ios_in_progress",
		Help:      "Number of I/Os currently in progress, from /proc/diskstats.",
	}, []string{"node", "device", "pv"})

	// NFS RPC transport metrics come from the same /proc/self/mountstats
	// parse that already backs MountReady -- previously only a boolean
	// HasErrors() derived from these was used, the raw counters were
	// discarded.
	nfsRPCRetransmissionsTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "nfs_rpc_retransmissions_total",
		Help:      "Total number of RPC retransmissions, from /proc/self/mountstats.",
	}, []string{"node", "mountPoint", "pv"})

	nfsRPCClientTimeoutsTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "nfs_rpc_client_timeouts_total",
		Help:      "Total number of client-side RPC timeouts, from /proc/self/mountstats.",
	}, []string{"node", "mountPoint", "pv"})

	nfsRPCServerTimeoutsTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "nfs_rpc_server_timeouts_total",
		Help:      "Total number of server-side RPC timeouts, from /proc/self/mountstats.",
	}, []string{"node", "mountPoint", "pv"})

	nfsRPCRTTSecondsTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "nfs_rpc_rtt_seconds_total",
		Help:      "Cumulative RPC round-trip time, from /proc/self/mountstats.",
	}, []string{"node", "mountPoint", "pv"})

	// Pod I/O metrics come from the pod's own cgroup v2 io.stat, summed
	// across every device it reports. This is the pod's total block I/O,
	// not attributed to a specific PV -- a pod with multiple volumes has
	// one cgroup, not one per volume -- useful for telling "this pod's
	// own workload is doing a lot of I/O" apart from "the storage backend
	// itself is slow" (the disk_* metrics above).
	podIOReadBytesTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "pod_io_read_bytes_total",
		Help:      "Cumulative bytes read by the pod's cgroup, from its io.stat.",
	}, []string{"node", "pod"})

	podIOWriteBytesTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "pod_io_write_bytes_total",
		Help:      "Cumulative bytes written by the pod's cgroup, from its io.stat.",
	}, []string{"node", "pod"})

	podIOReadsTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "pod_io_reads_total",
		Help:      "Cumulative read I/Os by the pod's cgroup, from its io.stat.",
	}, []string{"node", "pod"})

	podIOWritesTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "pod_io_writes_total",
		Help:      "Cumulative write I/Os by the pod's cgroup, from its io.stat.",
	}, []string{"node", "pod"})

	// Volume space metrics mirror the same statfs(2) read that already backs
	// VolumeSpaceAvailableCondition -- both bytes and inodes are exposed
	// since a filesystem can run out of either independently, and neither
	// implies the other.
	volumeFreeBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "volume_free_bytes",
		Help:      "Free capacity of a volume's mount point, from statfs(2).",
	}, []string{"node", "pv", "pvc"})

	volumeTotalBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "volume_total_bytes",
		Help:      "Total capacity of a volume's mount point, from statfs(2).",
	}, []string{"node", "pv", "pvc"})

	volumeFreeInodes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "volume_free_inodes",
		Help:      "Free inodes of a volume's mount point, from statfs(2). 0 when the filesystem doesn't report inode counts.",
	}, []string{"node", "pv", "pvc"})

	volumeTotalInodes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "volume_total_inodes",
		Help:      "Total inodes of a volume's mount point, from statfs(2). 0 when the filesystem doesn't report inode counts.",
	}, []string{"node", "pv", "pvc"})
)

func init() {
	metrics.Registry.MustRegister(reconcilesCountTotal)
	metrics.Registry.MustRegister(reconcileDuration)
	metrics.Registry.MustRegister(utilsCommandsDuration)
	metrics.Registry.MustRegister(apiMethodsDuration)
	metrics.Registry.MustRegister(apiMethodsExecutionCount)
	metrics.Registry.MustRegister(apiMethodsErrorsCount)
	metrics.Registry.MustRegister(noOperationalResourcesCount)
	metrics.Registry.MustRegister(diskReadsCompletedTotal)
	metrics.Registry.MustRegister(diskWritesCompletedTotal)
	metrics.Registry.MustRegister(diskSectorsReadTotal)
	metrics.Registry.MustRegister(diskSectorsWrittenTotal)
	metrics.Registry.MustRegister(diskReadTimeSecondsTotal)
	metrics.Registry.MustRegister(diskWriteTimeSecondsTotal)
	metrics.Registry.MustRegister(diskIOTimeSecondsTotal)
	metrics.Registry.MustRegister(diskIOsInProgress)
	metrics.Registry.MustRegister(nfsRPCRetransmissionsTotal)
	metrics.Registry.MustRegister(nfsRPCClientTimeoutsTotal)
	metrics.Registry.MustRegister(nfsRPCServerTimeoutsTotal)
	metrics.Registry.MustRegister(nfsRPCRTTSecondsTotal)
	metrics.Registry.MustRegister(blockedProcesses)
	metrics.Registry.MustRegister(podIOReadBytesTotal)
	metrics.Registry.MustRegister(podIOWriteBytesTotal)
	metrics.Registry.MustRegister(podIOReadsTotal)
	metrics.Registry.MustRegister(podIOWritesTotal)
	metrics.Registry.MustRegister(volumeFreeBytes)
	metrics.Registry.MustRegister(volumeTotalBytes)
	metrics.Registry.MustRegister(volumeFreeInodes)
	metrics.Registry.MustRegister(volumeTotalInodes)
}

type Metrics struct {
	node string
	c    clock.Clock
}

// GetMetrics creates a new Metrics instance for the specified node.
// It initializes the metrics with the node name and a real clock for timing measurements.
func GetMetrics(nodeName string) Metrics {
	return Metrics{
		node: nodeName,
		c:    clock.RealClock{},
	}
}

// GetEstimatedTimeInSeconds calculates the time elapsed since the given time in seconds.
// It uses the metrics clock to determine the current time and calculate the duration.
func (m Metrics) GetEstimatedTimeInSeconds(since time.Time) float64 {
	return m.c.Since(since).Seconds()
}

// ReconcilesCountTotal returns a Prometheus counter for tracking the total number of reconciles.
// The counter is labeled with the node name and controller name.
func (m Metrics) ReconcilesCountTotal(controllerName string) prometheus.Counter {
	return reconcilesCountTotal.WithLabelValues(m.node, controllerName)
}

// ReconcileDuration returns a Prometheus observer for tracking reconcile duration.
// The observer is labeled with the node name and controller name.
func (m Metrics) ReconcileDuration(controllerName string) prometheus.Observer {
	return reconcileDuration.WithLabelValues(m.node, controllerName)
}

// UtilsCommandsDuration returns a Prometheus observer for tracking utils command execution duration.
// The observer is labeled with the node name, controller name, and command name.
func (m Metrics) UtilsCommandsDuration(controllerName, command string) prometheus.Observer {
	return utilsCommandsDuration.WithLabelValues(m.node, controllerName, strings.ToLower(command))
}

func (m Metrics) UtilsCommandsExecutionCount(controllerName, command string) prometheus.Counter {
	return utilsCommandsExecutionCount.WithLabelValues(m.node, controllerName, strings.ToLower(command))
}

func (m Metrics) UtilsCommandsErrorsCount(controllerName, command string) prometheus.Counter {
	return utilsCommandsErrorsCount.WithLabelValues(m.node, controllerName, strings.ToLower(command))
}

func (m Metrics) APIMethodsDuration(controllerName, method string) prometheus.Observer {
	return apiMethodsDuration.WithLabelValues(m.node, controllerName, strings.ToLower(method))
}

func (m Metrics) APIMethodsExecutionCount(controllerName, method string) prometheus.Counter {
	return apiMethodsExecutionCount.WithLabelValues(m.node, controllerName, strings.ToLower(method))
}

func (m Metrics) APIMethodsErrors(controllerName, method string) prometheus.Counter {
	return apiMethodsErrorsCount.WithLabelValues(m.node, controllerName, strings.ToLower(method))
}

func (m Metrics) NoOperationalResourcesCount(resourceName string) prometheus.Gauge {
	return noOperationalResourcesCount.WithLabelValues(strings.ToLower(resourceName))
}

// DiskReadsCompletedTotal returns a Prometheus gauge for a device's/PV's cumulative completed reads.
// pv may be empty when the device isn't currently backing a known pod mount.
func (m Metrics) DiskReadsCompletedTotal(device, pv string) prometheus.Gauge {
	return diskReadsCompletedTotal.WithLabelValues(m.node, device, pv)
}

// DiskWritesCompletedTotal returns a Prometheus gauge for a device's/PV's cumulative completed writes.
func (m Metrics) DiskWritesCompletedTotal(device, pv string) prometheus.Gauge {
	return diskWritesCompletedTotal.WithLabelValues(m.node, device, pv)
}

// DiskSectorsReadTotal returns a Prometheus gauge for a device's/PV's cumulative sectors read.
func (m Metrics) DiskSectorsReadTotal(device, pv string) prometheus.Gauge {
	return diskSectorsReadTotal.WithLabelValues(m.node, device, pv)
}

// DiskSectorsWrittenTotal returns a Prometheus gauge for a device's/PV's cumulative sectors written.
func (m Metrics) DiskSectorsWrittenTotal(device, pv string) prometheus.Gauge {
	return diskSectorsWrittenTotal.WithLabelValues(m.node, device, pv)
}

// DiskReadTimeSecondsTotal returns a Prometheus gauge for a device's/PV's cumulative time spent reading.
func (m Metrics) DiskReadTimeSecondsTotal(device, pv string) prometheus.Gauge {
	return diskReadTimeSecondsTotal.WithLabelValues(m.node, device, pv)
}

// DiskWriteTimeSecondsTotal returns a Prometheus gauge for a device's/PV's cumulative time spent writing.
func (m Metrics) DiskWriteTimeSecondsTotal(device, pv string) prometheus.Gauge {
	return diskWriteTimeSecondsTotal.WithLabelValues(m.node, device, pv)
}

// DiskIOTimeSecondsTotal returns a Prometheus gauge for a device's/PV's cumulative time spent doing I/O.
func (m Metrics) DiskIOTimeSecondsTotal(device, pv string) prometheus.Gauge {
	return diskIOTimeSecondsTotal.WithLabelValues(m.node, device, pv)
}

// DiskIOsInProgress returns a Prometheus gauge for a device's/PV's instantaneous in-flight I/O count.
func (m Metrics) DiskIOsInProgress(device, pv string) prometheus.Gauge {
	return diskIOsInProgress.WithLabelValues(m.node, device, pv)
}

// NFSRPCRetransmissionsTotal returns a Prometheus gauge for a mount's cumulative RPC retransmissions.
// pv may be empty when the mount point isn't currently a known pod mount.
func (m Metrics) NFSRPCRetransmissionsTotal(mountPoint, pv string) prometheus.Gauge {
	return nfsRPCRetransmissionsTotal.WithLabelValues(m.node, mountPoint, pv)
}

// NFSRPCClientTimeoutsTotal returns a Prometheus gauge for a mount's cumulative client-side RPC timeouts.
func (m Metrics) NFSRPCClientTimeoutsTotal(mountPoint, pv string) prometheus.Gauge {
	return nfsRPCClientTimeoutsTotal.WithLabelValues(m.node, mountPoint, pv)
}

// NFSRPCServerTimeoutsTotal returns a Prometheus gauge for a mount's cumulative server-side RPC timeouts.
func (m Metrics) NFSRPCServerTimeoutsTotal(mountPoint, pv string) prometheus.Gauge {
	return nfsRPCServerTimeoutsTotal.WithLabelValues(m.node, mountPoint, pv)
}

// NFSRPCRTTSecondsTotal returns a Prometheus gauge for a mount's cumulative RPC round-trip time.
func (m Metrics) NFSRPCRTTSecondsTotal(mountPoint, pv string) prometheus.Gauge {
	return nfsRPCRTTSecondsTotal.WithLabelValues(m.node, mountPoint, pv)
}

// BlockedProcesses returns a Prometheus gauge for the node-wide count of
// processes currently in uninterruptible sleep (D state).
func (m Metrics) BlockedProcesses() prometheus.Gauge {
	return blockedProcesses.WithLabelValues(m.node)
}

// PodIOReadBytesTotal returns a Prometheus gauge for a pod's cumulative bytes read, from its cgroup.
func (m Metrics) PodIOReadBytesTotal(podUID string) prometheus.Gauge {
	return podIOReadBytesTotal.WithLabelValues(m.node, podUID)
}

// PodIOWriteBytesTotal returns a Prometheus gauge for a pod's cumulative bytes written, from its cgroup.
func (m Metrics) PodIOWriteBytesTotal(podUID string) prometheus.Gauge {
	return podIOWriteBytesTotal.WithLabelValues(m.node, podUID)
}

// PodIOReadsTotal returns a Prometheus gauge for a pod's cumulative read I/Os, from its cgroup.
func (m Metrics) PodIOReadsTotal(podUID string) prometheus.Gauge {
	return podIOReadsTotal.WithLabelValues(m.node, podUID)
}

// PodIOWritesTotal returns a Prometheus gauge for a pod's cumulative write I/Os, from its cgroup.
func (m Metrics) PodIOWritesTotal(podUID string) prometheus.Gauge {
	return podIOWritesTotal.WithLabelValues(m.node, podUID)
}

// VolumeFreeBytes returns a Prometheus gauge for a volume's free capacity, from statfs(2).
// pvc may be empty when the VAA has no PVCRef yet.
func (m Metrics) VolumeFreeBytes(pv, pvc string) prometheus.Gauge {
	return volumeFreeBytes.WithLabelValues(m.node, pv, pvc)
}

// VolumeTotalBytes returns a Prometheus gauge for a volume's total capacity, from statfs(2).
func (m Metrics) VolumeTotalBytes(pv, pvc string) prometheus.Gauge {
	return volumeTotalBytes.WithLabelValues(m.node, pv, pvc)
}

// VolumeFreeInodes returns a Prometheus gauge for a volume's free inodes, from statfs(2).
func (m Metrics) VolumeFreeInodes(pv, pvc string) prometheus.Gauge {
	return volumeFreeInodes.WithLabelValues(m.node, pv, pvc)
}

// VolumeTotalInodes returns a Prometheus gauge for a volume's total inodes, from statfs(2).
func (m Metrics) VolumeTotalInodes(pv, pvc string) prometheus.Gauge {
	return volumeTotalInodes.WithLabelValues(m.node, pv, pvc)
}

// DeleteDiskSeries removes every disk_* series of a device/PV pair. Call it
// when the device disappears or starts reporting under a different PV label,
// otherwise the last value stays exposed forever.
func (m Metrics) DeleteDiskSeries(device, pv string) {
	for _, v := range []*prometheus.GaugeVec{
		diskReadsCompletedTotal, diskWritesCompletedTotal, diskSectorsReadTotal, diskSectorsWrittenTotal,
		diskReadTimeSecondsTotal, diskWriteTimeSecondsTotal, diskIOTimeSecondsTotal, diskIOsInProgress,
	} {
		v.DeleteLabelValues(m.node, device, pv)
	}
}

// DeleteNFSSeries removes every nfs_rpc_* series of a mount point/PV pair.
func (m Metrics) DeleteNFSSeries(mountPoint, pv string) {
	for _, v := range []*prometheus.GaugeVec{
		nfsRPCRetransmissionsTotal, nfsRPCClientTimeoutsTotal, nfsRPCServerTimeoutsTotal, nfsRPCRTTSecondsTotal,
	} {
		v.DeleteLabelValues(m.node, mountPoint, pv)
	}
}

// DeletePodIOSeries removes every pod_io_* series of a pod.
func (m Metrics) DeletePodIOSeries(podUID string) {
	for _, v := range []*prometheus.GaugeVec{
		podIOReadBytesTotal, podIOWriteBytesTotal, podIOReadsTotal, podIOWritesTotal,
	} {
		v.DeleteLabelValues(m.node, podUID)
	}
}

// DeleteVolumeSeries removes every volume_* series of a PV/PVC pair.
func (m Metrics) DeleteVolumeSeries(pv, pvc string) {
	for _, v := range []*prometheus.GaugeVec{
		volumeFreeBytes, volumeTotalBytes, volumeFreeInodes, volumeTotalInodes,
	} {
		v.DeleteLabelValues(m.node, pv, pvc)
	}
}
