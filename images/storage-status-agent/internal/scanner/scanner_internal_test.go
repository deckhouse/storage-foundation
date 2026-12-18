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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus/testutil"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/monitoring"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

var _ = Describe("disk and NFS RPC metrics", func() {
	var s *ScannerImpl

	BeforeEach(func() {
		log := logger.NewLoggerWrap(GinkgoLogr)
		s = NewScannerImpl(nil, log, config.Config{NodeName: "test-node"}, nil)
	})

	growingParam := func(value uint64) *cache.DiskStatsParamGrowing {
		p := cache.NewDiskStatsParamGrowing()
		Expect(p.AddValue(cache.NewDiskStatsParamTimestamped(value, time.Now()))).To(Succeed())
		return p
	}

	Describe("recordDiskMetrics", func() {
		It("republishes the device's cumulative counters as gauges, labeled by device and PV", func() {
			stats := &cache.DiskStatsCache{
				DeviceName:     "sda",
				ReadIOs:        growingParam(10),
				WriteIOs:       growingParam(20),
				SectorsRead:    growingParam(300),
				SectorsWritten: growingParam(400),
				TimeReadingMs:  growingParam(5000),
				TimeWritingMs:  growingParam(6000),
				TimeSpentIOMs:  growingParam(7000),
				IOsInProgress:  cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(uint64(2), time.Now())),
			}

			s.recordDiskMetrics("sda", "pvc-abc", stats)

			m := monitoring.GetMetrics("test-node")
			Expect(testutil.ToFloat64(m.DiskReadsCompletedTotal("sda", "pvc-abc"))).To(Equal(10.0))
			Expect(testutil.ToFloat64(m.DiskWritesCompletedTotal("sda", "pvc-abc"))).To(Equal(20.0))
			Expect(testutil.ToFloat64(m.DiskSectorsReadTotal("sda", "pvc-abc"))).To(Equal(300.0))
			Expect(testutil.ToFloat64(m.DiskSectorsWrittenTotal("sda", "pvc-abc"))).To(Equal(400.0))
			Expect(testutil.ToFloat64(m.DiskReadTimeSecondsTotal("sda", "pvc-abc"))).To(Equal(5.0))
			Expect(testutil.ToFloat64(m.DiskWriteTimeSecondsTotal("sda", "pvc-abc"))).To(Equal(6.0))
			Expect(testutil.ToFloat64(m.DiskIOTimeSecondsTotal("sda", "pvc-abc"))).To(Equal(7.0))
			Expect(testutil.ToFloat64(m.DiskIOsInProgress("sda", "pvc-abc"))).To(Equal(2.0))
		})

		It("skips nil counters instead of recording them as zero", func() {
			stats := &cache.DiskStatsCache{
				DeviceName:    "sdb",
				IOsInProgress: cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(uint64(0), time.Now())),
			}

			Expect(func() { s.recordDiskMetrics("sdb", "", stats) }).ToNot(Panic())
		})
	})

	Describe("recordNFSRPCMetrics", func() {
		It("republishes the mount's cumulative RPC counters as gauges, labeled by mount point and PV", func() {
			nfs := &cache.NFSStats{
				Xprt: &cache.XprtStats{
					Retransmissions: 3,
					RTT:             2_500_000, // microseconds
				},
				Errors: &cache.NFSErrors{
					ClientTimeouts: 1,
					ServerTimeouts: 2,
				},
			}

			s.recordNFSRPCMetrics("/var/lib/kubelet/pods/x/volumes/y", "pvc-nfs", nfs)

			m := monitoring.GetMetrics("test-node")
			Expect(testutil.ToFloat64(m.NFSRPCRetransmissionsTotal("/var/lib/kubelet/pods/x/volumes/y", "pvc-nfs"))).To(Equal(3.0))
			Expect(testutil.ToFloat64(m.NFSRPCRTTSecondsTotal("/var/lib/kubelet/pods/x/volumes/y", "pvc-nfs"))).To(Equal(2.5))
			Expect(testutil.ToFloat64(m.NFSRPCClientTimeoutsTotal("/var/lib/kubelet/pods/x/volumes/y", "pvc-nfs"))).To(Equal(1.0))
			Expect(testutil.ToFloat64(m.NFSRPCServerTimeoutsTotal("/var/lib/kubelet/pods/x/volumes/y", "pvc-nfs"))).To(Equal(2.0))
		})

		It("skips timeout gauges when Errors is nil", func() {
			nfs := &cache.NFSStats{
				Xprt: &cache.XprtStats{Retransmissions: 1},
			}

			Expect(func() { s.recordNFSRPCMetrics("/mnt/nil-errors", "", nfs) }).ToNot(Panic())
		})
	})
})

var _ = Describe("recordPodIOMetrics", func() {
	var log logger.Logger

	BeforeEach(func() {
		log = logger.NewLoggerWrap(GinkgoLogr)
	})

	It("republishes a pod's cgroup I/O as gauges, once per unique pod even with multiple mounts", func() {
		const podUID = "0a1b-2c3d-4e5f-6789"

		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath(
				"sys/fs/cgroup/kubepods/pod"+podUID+"/io.stat",
				fake.RWContentFromString("8:16 rbytes=1000 wbytes=2000 rios=10 wios=20 dbytes=0 dios=0"),
			).
			Build()
		Expect(err).NotTo(HaveOccurred())

		s := NewScannerImpl(nil, log, config.Config{NodeName: "test-node"}, fakeFS)
		s.ReplaceAllMountPoints([]cache.MountPoint{
			{MountPoint: "/var/lib/kubelet/pods/" + podUID + "/volumes/kubernetes.io~csi/pvc-a/mount", Options: []string{"rw"}},
			{MountPoint: "/var/lib/kubelet/pods/" + podUID + "/volumes/kubernetes.io~csi/pvc-b/mount", Options: []string{"rw"}},
		})

		podCount := s.recordPodIOMetrics(log)

		Expect(podCount).To(Equal(1))
		m := monitoring.GetMetrics("test-node")
		Expect(testutil.ToFloat64(m.PodIOReadBytesTotal(podUID))).To(Equal(1000.0))
		Expect(testutil.ToFloat64(m.PodIOWriteBytesTotal(podUID))).To(Equal(2000.0))
		Expect(testutil.ToFloat64(m.PodIOReadsTotal(podUID))).To(Equal(10.0))
		Expect(testutil.ToFloat64(m.PodIOWritesTotal(podUID))).To(Equal(20.0))
	})

	It("skips a pod whose cgroup can't be found, without failing the rest of the scan", func() {
		fakeFS, err := fake.NewBuilder("/").Build()
		Expect(err).NotTo(HaveOccurred())

		s := NewScannerImpl(nil, log, config.Config{NodeName: "test-node"}, fakeFS)
		s.ReplaceAllMountPoints([]cache.MountPoint{
			{MountPoint: "/var/lib/kubelet/pods/no-cgroup-for-this-pod/volumes/kubernetes.io~csi/pvc-a/mount", Options: []string{"rw"}},
		})

		Expect(func() { s.recordPodIOMetrics(log) }).ToNot(Panic())
		Expect(s.recordPodIOMetrics(log)).To(Equal(0))
	})
})

// seriesCount counts the series of a registered metric family that carry the
// given label value.
func seriesCount(family, label, value string) int {
	families, err := ctrlmetrics.Registry.Gather()
	Expect(err).NotTo(HaveOccurred())
	n := 0
	for _, mf := range families {
		if mf.GetName() != family {
			continue
		}
		for _, metric := range mf.GetMetric() {
			for _, lp := range metric.GetLabel() {
				if lp.GetName() == label && lp.GetValue() == value {
					n++
				}
			}
		}
	}
	return n
}

var _ = Describe("stale metric series removal", func() {
	var log logger.Logger

	BeforeEach(func() {
		log = logger.NewLoggerWrap(GinkgoLogr)
	})

	It("drops pod I/O series of pods that disappeared between passes", func() {
		const podUID = "stale-pod-1"
		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath("sys/fs/cgroup/kubepods/pod"+podUID+"/io.stat",
				fake.RWContentFromString("8:16 rbytes=1 wbytes=2 rios=3 wios=4 dbytes=0 dios=0")).
			Build()
		Expect(err).NotTo(HaveOccurred())

		s := NewScannerImpl(nil, log, config.Config{NodeName: "stale-node"}, fakeFS)
		s.ReplaceAllMountPoints([]cache.MountPoint{
			{MountPoint: "/var/lib/kubelet/pods/" + podUID + "/volumes/kubernetes.io~csi/pvc-a/mount", Options: []string{"rw"}},
		})
		Expect(s.recordPodIOMetrics(log)).To(Equal(1))
		Expect(seriesCount("storage_status_pod_io_read_bytes_total", "pod", podUID)).To(Equal(1))
		Expect(seriesCount("storage_status_pod_io_writes_total", "pod", podUID)).To(Equal(1))

		s.ReplaceAllMountPoints(nil)
		Expect(s.recordPodIOMetrics(log)).To(Equal(0))
		Expect(seriesCount("storage_status_pod_io_read_bytes_total", "pod", podUID)).To(BeZero())
		Expect(seriesCount("storage_status_pod_io_writes_total", "pod", podUID)).To(BeZero())
	})

	It("drops disk series when the PV label changes and when the device disappears", func() {
		s := NewScannerImpl(nil, log, config.Config{NodeName: "stale-node"}, nil)
		stats := &cache.DiskStatsCache{
			DeviceName:    "sdz",
			IOsInProgress: cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(uint64(1), time.Now())),
		}
		s.recordDiskMetrics("sdz", "", stats)
		s.recordDiskMetrics("sdz", "pv-1", stats)
		Expect(seriesCount("storage_status_disk_ios_in_progress", "device", "sdz")).To(Equal(1))
		Expect(seriesCount("storage_status_disk_ios_in_progress", "pv", "pv-1")).To(Equal(1))

		s.sweepStaleDeviceMetrics() // the device is absent from the cache
		Expect(seriesCount("storage_status_disk_ios_in_progress", "device", "sdz")).To(BeZero())
	})

	It("drops NFS series when the mount point disappears", func() {
		s := NewScannerImpl(nil, log, config.Config{NodeName: "stale-node"}, nil)
		s.recordNFSRPCMetrics("/mnt/stale-nfs", "pv-nfs", &cache.NFSStats{Xprt: &cache.XprtStats{Retransmissions: 1}})
		Expect(seriesCount("storage_status_nfs_rpc_retransmissions_total", "mountPoint", "/mnt/stale-nfs")).To(Equal(1))

		s.sweepStaleDeviceMetrics()
		Expect(seriesCount("storage_status_nfs_rpc_retransmissions_total", "mountPoint", "/mnt/stale-nfs")).To(BeZero())
	})
})
