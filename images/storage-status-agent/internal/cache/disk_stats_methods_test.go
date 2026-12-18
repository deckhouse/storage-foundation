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

// Tests for disk stats methods and error handling
package cache_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

// Fixed reference time for reproducible tests
var fixedTimeMethods = time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC)

var _ = Describe("DiskStatsCache methods with 0% coverage", func() {
	When("IOs are stuck with high IOsInProgress and high TimeSpentIOMs", func() {
		var cacheStats *cache.DiskStatsCache

		BeforeEach(func() {
			cacheStats = cache.NewDiskStatsCache("sda")
			cacheStats.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(150, fixedTimeMethods))
			Expect(cacheStats.TimeSpentIOMs.AddValue(cache.NewDiskStatsParamTimestamped(15000, fixedTimeMethods))).To(Succeed())
		})

		It("HasErrors should return true", func() {
			Expect(cacheStats.HasErrors()).To(BeTrue())
		})

		It("IOsInProgressStuck should return true", func() {
			Expect(cacheStats.IOsInProgressStuck()).To(BeTrue())
		})

		It("GetErrorReason should return error reason", func() {
			reason := cacheStats.GetErrorReason()
			Expect(reason).To(ContainSubstring("possible I/O queue freeze"))
			Expect(reason).To(ContainSubstring("in_progress=150"))
			Expect(reason).To(ContainSubstring("time=15000ms"))
		})
	})

	When("IOs are not stuck with normal values", func() {
		var cacheStats *cache.DiskStatsCache

		BeforeEach(func() {
			cacheStats = cache.NewDiskStatsCache("sda")
			cacheStats.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(50, fixedTimeMethods))
			Expect(cacheStats.TimeSpentIOMs.AddValue(cache.NewDiskStatsParamTimestamped(5000, fixedTimeMethods))).To(Succeed())
		})

		It("HasErrors should return false", func() {
			Expect(cacheStats.HasErrors()).To(BeFalse())
		})

		It("IOsInProgressStuck should return false", func() {
			Expect(cacheStats.IOsInProgressStuck()).To(BeFalse())
		})

		It("GetErrorReason should return empty string", func() {
			reason := cacheStats.GetErrorReason()
			Expect(reason).To(Equal(""))
		})

		It("ErrorDuration should return 0", func() {
			duration := cacheStats.ErrorDuration(fixedTimeMethods)
			Expect(duration).To(Equal(time.Duration(0)))
		})
	})

	When("IOsInProgress is below threshold", func() {
		var cacheStats *cache.DiskStatsCache

		BeforeEach(func() {
			cacheStats = cache.NewDiskStatsCache("sda")
			cacheStats.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(50, fixedTimeMethods))
			Expect(cacheStats.TimeSpentIOMs.AddValue(cache.NewDiskStatsParamTimestamped(15000, fixedTimeMethods))).To(Succeed())
		})

		It("IOsInProgressStuck should return false", func() {
			Expect(cacheStats.IOsInProgressStuck()).To(BeFalse())
		})
	})

	When("TimeSpentIOMs is below threshold", func() {
		var cacheStats *cache.DiskStatsCache

		BeforeEach(func() {
			cacheStats = cache.NewDiskStatsCache("sda")
			cacheStats.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(150, fixedTimeMethods))
			Expect(cacheStats.TimeSpentIOMs.AddValue(cache.NewDiskStatsParamTimestamped(5000, fixedTimeMethods))).To(Succeed())
		})

		It("IOsInProgressStuck should return false", func() {
			Expect(cacheStats.IOsInProgressStuck()).To(BeFalse())
		})
	})

	When("comparing identical cache stats", func() {
		var cacheStats1, cacheStats2 *cache.DiskStatsCache

		BeforeEach(func() {
			cacheStats1 = cache.NewDiskStatsCache("sda")
			cacheStats2 = cache.NewDiskStatsCache("sda")

			// Set same values
			Expect(cacheStats1.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(1000, fixedTimeMethods))).To(Succeed())
			Expect(cacheStats2.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(1000, fixedTimeMethods))).To(Succeed())

			Expect(cacheStats1.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(2000, fixedTimeMethods))).To(Succeed())
			Expect(cacheStats2.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(2000, fixedTimeMethods))).To(Succeed())
		})

		It("Equal should return true", func() {
			Expect(cacheStats1.Equal(*cacheStats2)).To(BeTrue())
		})
	})

	When("comparing cache stats with different device names", func() {
		var cacheStats1, cacheStats2 *cache.DiskStatsCache

		BeforeEach(func() {
			cacheStats1 = cache.NewDiskStatsCache("sda")
			cacheStats2 = cache.NewDiskStatsCache("sdb")
		})

		It("Equal should return false", func() {
			Expect(cacheStats1.Equal(*cacheStats2)).To(BeFalse())
		})
	})

	When("comparing cache stats with different ReadIOs values", func() {
		var cacheStats1, cacheStats2 *cache.DiskStatsCache

		BeforeEach(func() {
			cacheStats1 = cache.NewDiskStatsCache("sda")
			cacheStats2 = cache.NewDiskStatsCache("sda")

			Expect(cacheStats1.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(1000, fixedTimeMethods))).To(Succeed())
			Expect(cacheStats2.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(2000, fixedTimeMethods))).To(Succeed())
		})

		It("Equal should return false", func() {
			Expect(cacheStats1.Equal(*cacheStats2)).To(BeFalse())
		})
	})

	When("comparing cache stats with different WriteIOs values", func() {
		var cacheStats1, cacheStats2 *cache.DiskStatsCache

		BeforeEach(func() {
			cacheStats1 = cache.NewDiskStatsCache("sda")
			cacheStats2 = cache.NewDiskStatsCache("sda")

			Expect(cacheStats1.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(1000, fixedTimeMethods))).To(Succeed())
			Expect(cacheStats2.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(2000, fixedTimeMethods))).To(Succeed())
		})

		It("Equal should return false", func() {
			Expect(cacheStats1.Equal(*cacheStats2)).To(BeFalse())
		})
	})

	When("comparing cache stats with different IOsInProgress values", func() {
		var cacheStats1, cacheStats2 *cache.DiskStatsCache

		BeforeEach(func() {
			cacheStats1 = cache.NewDiskStatsCache("sda")
			cacheStats2 = cache.NewDiskStatsCache("sda")

			cacheStats1.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(5, fixedTimeMethods))
			cacheStats2.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(10, fixedTimeMethods))
		})

		It("Equal should return false", func() {
			Expect(cacheStats1.Equal(*cacheStats2)).To(BeFalse())
		})
	})

	When("calculating error duration with errors existing", func() {
		var cacheStats *cache.DiskStatsCache
		var baseTime time.Time

		BeforeEach(func() {
			baseTime = fixedTimeMethods.Add(-10 * time.Minute)
			cacheStats = cache.NewDiskStatsCache("sda")
			cacheStats.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(150, baseTime))
			Expect(cacheStats.TimeSpentIOMs.AddValue(cache.NewDiskStatsParamTimestamped(15000, baseTime))).To(Succeed())

			// Add some values to get a timestamp
			Expect(cacheStats.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(1000, baseTime))).To(Succeed())
		})

		It("ErrorDuration should return error duration", func() {
			Expect(cacheStats.ErrorDuration(fixedTimeMethods)).To(SatisfyAll(
				BeNumerically(">", 9*time.Minute),
				BeNumerically("<", 11*time.Minute),
			))
		})
	})
})
