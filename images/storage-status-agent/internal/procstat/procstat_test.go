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

package procstat_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/procstat"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

var _ = Describe("CountBlockedProcesses", func() {
	log := logger.NewLoggerWrap(GinkgoLogr)

	It("counts only processes in D state", func() {
		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath("proc/1/stat", fake.RWContentFromString("1 (systemd) S 0 1 1 0 -1 4194560 0 0 0 0")).
			WithFileAtPath("proc/2/stat", fake.RWContentFromString("2 (kworker) R 0 0 0 0 -1 69friends 0 0 0 0")).
			WithFileAtPath("proc/100/stat", fake.RWContentFromString("100 (stuck-writer) D 1 100 100 0 -1 4194560 0 0 0 0")).
			WithFileAtPath("proc/101/stat", fake.RWContentFromString("101 (also-stuck) D 1 101 101 0 -1 4194560 0 0 0 0")).
			Build()
		Expect(err).NotTo(HaveOccurred())

		count, err := procstat.CountBlockedProcesses(fakeFS, log)

		Expect(err).NotTo(HaveOccurred())
		Expect(count).To(Equal(2))
	})

	It("ignores non-PID entries under /proc", func() {
		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath("proc/1/stat", fake.RWContentFromString("1 (systemd) D 0 1 1 0 -1 4194560 0 0 0 0")).
			WithFileAtPath("proc/self/stat", fake.RWContentFromString("garbage that would break parsing if read")).
			WithFileAtPath("proc/net/dev", fake.RWContentFromString("not a pid directory")).
			Build()
		Expect(err).NotTo(HaveOccurred())

		count, err := procstat.CountBlockedProcesses(fakeFS, log)

		Expect(err).NotTo(HaveOccurred())
		Expect(count).To(Equal(1))
	})

	It("parses the state correctly when comm contains spaces and parentheses", func() {
		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath("proc/5/stat", fake.RWContentFromString("5 (my (weird) proc name) D 1 5 5 0 -1 4194560 0 0 0 0")).
			Build()
		Expect(err).NotTo(HaveOccurred())

		count, err := procstat.CountBlockedProcesses(fakeFS, log)

		Expect(err).NotTo(HaveOccurred())
		Expect(count).To(Equal(1))
	})

	It("skips a PID directory with no readable stat file, without failing the whole scan", func() {
		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath("proc/1/stat", fake.RWContentFromString("1 (systemd) D 0 1 1 0 -1 4194560 0 0 0 0")).
			Build()
		Expect(err).NotTo(HaveOccurred())
		// Simulate a PID directory that's listed but has no stat file
		// inside (e.g. the process exited between ReadDir and Open) --
		// an empty directory with nothing readable at proc/999/stat.
		Expect(fakeFS.MkdirAll("proc/999", 0755)).To(Succeed())

		count, err := procstat.CountBlockedProcesses(fakeFS, log)

		Expect(err).NotTo(HaveOccurred())
		Expect(count).To(Equal(1))
	})

	It("returns 0 with no error when /proc has no PID directories", func() {
		fakeFS, err := fake.NewBuilder("/").Build()
		Expect(err).NotTo(HaveOccurred())
		Expect(fakeFS.MkdirAll("proc", 0755)).To(Succeed())

		count, err := procstat.CountBlockedProcesses(fakeFS, log)

		Expect(err).NotTo(HaveOccurred())
		Expect(count).To(Equal(0))
	})

	It("returns an error when /proc itself can't be read", func() {
		fakeFS, err := fake.NewBuilder("/").Build()
		Expect(err).NotTo(HaveOccurred())

		_, err = procstat.CountBlockedProcesses(fakeFS, log)

		Expect(err).To(HaveOccurred())
	})
})
