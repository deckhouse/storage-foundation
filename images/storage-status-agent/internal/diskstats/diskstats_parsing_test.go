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

package diskstats_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"
	"github.com/onsi/gomega/types"

	"github.com/deckhouse/sds-common-lib/fs"
	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/diskstats"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

var _ = Describe("ParseDiskStats", func() {
	var (
		mockLogger logger.Logger
	)

	const (
		diskStatsPath     = "proc/diskstats"
		fullDiskStatsPath = "/proc/diskstats"
	)

	BeforeEach(func() {
		mockLogger = logger.NewLoggerWrap(GinkgoLogr)
	})

	When("parsing /proc/diskstats", func() {
		var (
			fakeFS fs.OS
		)

		DescribeTable("should parse disk stats correctly",
			func(description string, content string, matcher types.GomegaMatcher, optionalMessage ...any) {
				By(description)

				builder := fake.NewBuilder("/")
				if content != "" {
					builder.WithFileAtPath(diskStatsPath, fake.RWContentFromString(content))
				}
				var err error
				fakeFS, err = builder.Build()
				Expect(err).NotTo(HaveOccurred())

				Expect(diskstats.ParseDiskStats(mockLogger, fakeFS)).To(matcher, optionalMessage...)

			},
			Entry("with basic disk stats content", "with basic disk stats content",
				`       0       0 nvme0 123 456 7890 1234 567 890 12345 2345 67 89 3456 123456
       8       0 sda 100 200 3000 4000 500 600 7000 8000 10 20 9000 50000`,
				MatchAllKeys(Keys{
					"nvme0": MatchFields(IgnoreExtras, Fields{
						"DeviceName":            Equal("nvme0"),
						"ReadIOs":               Equal(uint64(123)),
						"ReadsMerged":           Equal(uint64(456)),
						"SectorsRead":           Equal(uint64(7890)),
						"TimeReadingMs":         Equal(uint64(1234)),
						"WriteIOs":              Equal(uint64(567)),
						"WritesMerged":          Equal(uint64(890)),
						"SectorsWritten":        Equal(uint64(12345)),
						"TimeWritingMs":         Equal(uint64(2345)),
						"IOsInProgress":         Equal(uint64(67)),
						"TimeSpentIOMs":         Equal(uint64(89)),
						"WeightedTimeSpentIOMs": Equal(uint64(3456)),
					}),
					"sda": MatchFields(IgnoreExtras, Fields{
						"DeviceName":    Equal("sda"),
						"ReadIOs":       Equal(uint64(100)),
						"WriteIOs":      Equal(uint64(500)),
						"IOsInProgress": Equal(uint64(10)),
					}),
				}),
			),
			Entry("with extended fields (kernel 4.18+)", "with extended fields (kernel 4.18+)",
				`       8       0 sda 100 200 3000 4000 500 600 7000 8000 10 20 9000 10000 11000 12000 13000 14000 15000 16000`,
				MatchAllKeys(Keys{
					"sda": MatchFields(IgnoreExtras, Fields{
						"DiscardsCompleted":      Equal(uint64(10000)),
						"DiscardsMerged":         Equal(uint64(11000)),
						"SectorsDiscarded":       Equal(uint64(12000)),
						"TimeDiscardingMs":       Equal(uint64(13000)),
						"FlushRequestsCompleted": Equal(uint64(14000)),
						"TimeFlushingMs":         Equal(uint64(15000)),
					}),
				}),
			),
			Entry("with missing extended fields", "with missing extended fields",
				`       8       0 sda 100 200 3000 4000 500 600 7000 8000 10 20 9000`,
				MatchAllKeys(Keys{
					"sda": MatchFields(IgnoreExtras, Fields{
						"DiscardsCompleted":      Equal(uint64(0)),
						"DiscardsMerged":         Equal(uint64(0)),
						"SectorsDiscarded":       Equal(uint64(0)),
						"TimeDiscardingMs":       Equal(uint64(0)),
						"FlushRequestsCompleted": Equal(uint64(0)),
						"TimeFlushingMs":         Equal(uint64(0)),
					}),
				}),
				"Extended fields should be zero when not present",
			),
			Entry("with lines containing insufficient fields", "with lines containing insufficient fields",
				`       0       0 nvme0 123 456 7890 1234 567 890 12345 2345 67 89 3456
       8       0 sda 100 200`,
				SatisfyAll(
					HaveLen(1),
					HaveKey("nvme0"),
					Not(HaveKey("sda")),
				),
				"Should only have nvme0, sda line should be skipped",
			),
			Entry("with empty lines in content", "with empty lines in content",
				`
       0       0 nvme0 123 456 7890 1234 567 890 12345 2345 67 89 3456 123456

       8       0 sda 100 200 3000 4000 500 600 7000 8000 10 20 9000 50000
`,
				SatisfyAll(
					HaveLen(2),
					HaveKey("nvme0"),
					HaveKey("sda"),
				),
			),
			Entry("with multiple devices", "with multiple devices",
				`       0       0 loop0 123 456 7890 1234 567 890 12345 2345 67 89 3456 123456
       7       0 loop1 234 567 8901 2345 678 901 23456 3456 78 90 4567 234567
       8       0 sda 345 678 9012 3456 789 012 34567 4567 89 01 5678 345678
       8      16 sdb 456 789 0123 4567 890 123 45678 5678 90 12 6789 456789`,
				SatisfyAll(
					HaveLen(4),
					HaveKey("loop0"),
					HaveKey("loop1"),
					HaveKey("sda"),
					HaveKey("sdb"),
				),
			),
			Entry("with single device for timestamp check", "with single device for timestamp check",
				`       8       0 sda 100 200 3000 4000 500 600 7000 8000 10 20 9000 50000`,
				MatchAllKeys(Keys{
					"sda": MatchFields(IgnoreExtras, Fields{
						"Timestamp":  BeTemporally("~", time.Now(), 1*time.Second),
						"DeviceName": Equal("sda"),
					}),
				}),
				"All stats should have the same timestamp",
			),
		)
	})
})
