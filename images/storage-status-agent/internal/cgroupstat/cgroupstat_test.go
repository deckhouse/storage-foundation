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

package cgroupstat_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cgroupstat"
)

var _ = Describe("FindPodCgroupPath and ReadPodIOStats", func() {
	It("finds a Guaranteed pod under the systemd driver (no QoS-level slice)", func() {
		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath(
				"sys/fs/cgroup/kubepods.slice/kubepods-pod1234_abcd_5678_90ef.slice/io.stat",
				fake.RWContentFromString("8:16 rbytes=1000 wbytes=2000 rios=10 wios=20 dbytes=0 dios=0\n"),
			).
			Build()
		Expect(err).NotTo(HaveOccurred())

		path, found := cgroupstat.FindPodCgroupPath(fakeFS, "1234-abcd-5678-90ef")
		Expect(found).To(BeTrue())
		Expect(path).To(Equal("/sys/fs/cgroup/kubepods.slice/kubepods-pod1234_abcd_5678_90ef.slice"))

		stats, err := cgroupstat.ReadPodIOStats(fakeFS, "1234-abcd-5678-90ef")
		Expect(err).NotTo(HaveOccurred())
		Expect(stats.ReadBytes).To(Equal(uint64(1000)))
		Expect(stats.WriteBytes).To(Equal(uint64(2000)))
		Expect(stats.ReadIOs).To(Equal(uint64(10)))
		Expect(stats.WriteIOs).To(Equal(uint64(20)))
	})

	It("finds a Burstable pod under the systemd driver", func() {
		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath(
				"sys/fs/cgroup/kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod0a1b_2c3d_4e5f_6789.slice/io.stat",
				fake.RWContentFromString("8:16 rbytes=500 wbytes=600 rios=5 wios=6 dbytes=0 dios=0\n"),
			).
			Build()
		Expect(err).NotTo(HaveOccurred())

		_, found := cgroupstat.FindPodCgroupPath(fakeFS, "0a1b-2c3d-4e5f-6789")
		Expect(found).To(BeTrue())
	})

	It("finds a BestEffort pod under the cgroupfs driver", func() {
		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath(
				"sys/fs/cgroup/kubepods/besteffort/pod0a1b-2c3d-4e5f-6789/io.stat",
				fake.RWContentFromString("8:16 rbytes=1 wbytes=2 rios=1 wios=1 dbytes=0 dios=0\n"),
			).
			Build()
		Expect(err).NotTo(HaveOccurred())

		path, found := cgroupstat.FindPodCgroupPath(fakeFS, "0a1b-2c3d-4e5f-6789")
		Expect(found).To(BeTrue())
		Expect(path).To(Equal("/sys/fs/cgroup/kubepods/besteffort/pod0a1b-2c3d-4e5f-6789"))
	})

	It("sums stats across multiple devices reported for the same cgroup", func() {
		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath(
				"sys/fs/cgroup/kubepods/pod0a1b-2c3d-4e5f-6789/io.stat",
				fake.RWContentFromString(
					"8:16 rbytes=1000 wbytes=2000 rios=10 wios=20 dbytes=0 dios=0\n"+
						"259:0 rbytes=500 wbytes=500 rios=5 wios=5 dbytes=0 dios=0\n",
				),
			).
			Build()
		Expect(err).NotTo(HaveOccurred())

		stats, err := cgroupstat.ReadPodIOStats(fakeFS, "0a1b-2c3d-4e5f-6789")
		Expect(err).NotTo(HaveOccurred())
		Expect(stats.ReadBytes).To(Equal(uint64(1500)))
		Expect(stats.WriteBytes).To(Equal(uint64(2500)))
		Expect(stats.ReadIOs).To(Equal(uint64(15)))
		Expect(stats.WriteIOs).To(Equal(uint64(25)))
	})

	It("returns ErrPodCgroupNotFound when none of the candidate paths exist (e.g. cgroup v1)", func() {
		fakeFS, err := fake.NewBuilder("/").Build()
		Expect(err).NotTo(HaveOccurred())

		_, found := cgroupstat.FindPodCgroupPath(fakeFS, "no-such-pod")
		Expect(found).To(BeFalse())

		_, err = cgroupstat.ReadPodIOStats(fakeFS, "no-such-pod")
		Expect(err).To(MatchError(cgroupstat.ErrPodCgroupNotFound))
	})
})
