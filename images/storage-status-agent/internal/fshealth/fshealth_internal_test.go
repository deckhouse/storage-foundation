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

package fshealth

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/sys/unix"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

var _ = Describe("parseJournalCommitStats", func() {
	It("parses transaction count and average commit time from a real jbd2 info file", func() {
		data := []byte(`25949 transactions (25949 requested), each up to 4096 blocks
average:
  0ms waiting for transaction
  0ms request delay
  2739ms running transaction
  0ms transaction was being locked
  0ms flushing data (in ordered mode)
  9ms logging transaction
  10256us average transaction commit time
  225 handles per transaction
  24 blocks per transaction
  27 logged blocks per transaction
`)

		transactionCount, commitTime, ok := parseJournalCommitStats(data)

		Expect(ok).To(BeTrue())
		Expect(transactionCount).To(Equal("25949"))
		Expect(commitTime).To(Equal("10256us"))
	})

	It("parses a millisecond commit time", func() {
		data := []byte(`603995 transactions (601777 requested), each up to 2048 blocks
average:
  0ms waiting for transaction
  0ms request delay
  29ms running transaction
  0ms transaction was being locked
  0ms flushing data (in ordered mode)
  2ms logging transaction
  2914us average transaction commit time
  4 handles per transaction
  3 blocks per transaction
  5 logged blocks per transaction
`)

		transactionCount, commitTime, ok := parseJournalCommitStats(data)

		Expect(ok).To(BeTrue())
		Expect(transactionCount).To(Equal("603995"))
		Expect(commitTime).To(Equal("2914us"))
	})

	It("returns ok=false for unrelated content", func() {
		transactionCount, commitTime, ok := parseJournalCommitStats([]byte("not a jbd2 info file\n"))

		Expect(ok).To(BeFalse())
		Expect(transactionCount).To(BeEmpty())
		Expect(commitTime).To(BeEmpty())
	})

	It("returns ok=false for empty content", func() {
		_, _, ok := parseJournalCommitStats([]byte(""))

		Expect(ok).To(BeFalse())
	})
})

var _ = Describe("ReadMountSpace", func() {
	It("converts statfs counters to bytes and inodes", func() {
		Expect(mountSpaceFromStatfs(&unix.Statfs_t{Bsize: 4096, Blocks: 100, Bavail: 40, Files: 10, Ffree: 5})).To(Equal(cache.MountSpace{
			TotalBytes: 100 * 4096, FreeBytes: 40 * 4096, TotalInodes: 10, FreeInodes: 5}))
	})

	It("reads a real directory and reports a missing one as an error", func() {
		log := logger.NewLoggerWrap(GinkgoLogr)
		space, err := ReadMountSpace(GinkgoT().TempDir(), log)
		Expect(err).NotTo(HaveOccurred())
		Expect(space.TotalBytes).To(BeNumerically(">", 0))

		_, err = ReadMountSpace("/nonexistent/storage-status-agent/mount", log)
		Expect(err).To(HaveOccurred())
	})
})
