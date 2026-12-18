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

package cache_test

import (
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

var _ = Describe("ConvertDiskStatsToCache", func() {
	It("should convert DiskStats to DiskStatsCache", func() {
		now := fixedTime
		diskStats := cache.DiskStats{
			DeviceName:            "sda",
			Timestamp:             now,
			ReadIOs:               100,
			WriteIOs:              200,
			IOsInProgress:         5,
			TimeSpentIOMs:         10,
			WeightedTimeSpentIOMs: 20,
		}

		cacheResult, err := cache.ConvertDiskStatsToCache(diskStats)
		Expect(err).ToNot(HaveOccurred())
		Expect(cacheResult.DeviceName).To(Equal("sda"))
		Expect(cacheResult.ReadIOs.Value()).To(Equal(uint64(100)))
		Expect(cacheResult.WriteIOs.Value()).To(Equal(uint64(200)))
		Expect(cacheResult.IOsInProgress.Value()).To(Equal(uint64(5)))
		Expect(cacheResult.TimeSpentIOMs.Value()).To(Equal(uint64(10)))
		Expect(cacheResult.WeightedTimeSpentIOMs.Value()).To(Equal(uint64(20)))
	})
})

var _ = Describe("DiskStatsCache.UpdateFromDiskStats", func() {
	It("should update cache with new values", func() {
		cacheStats := cache.NewDiskStatsCache("sda")

		// Add initial value
		err := cacheStats.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(100, fixedTime))
		Expect(err).ToNot(HaveOccurred())

		// Update with new DiskStats
		now := fixedTime.Add(time.Second)
		newStats := cache.DiskStats{
			DeviceName: "sda",
			Timestamp:  now,
			ReadIOs:    200,
			WriteIOs:   300,
		}

		err = cacheStats.UpdateFromDiskStats(newStats)
		Expect(err).ToNot(HaveOccurred())

		Expect(cacheStats.ReadIOs.Value()).To(Equal(uint64(200)))
		Expect(cacheStats.WriteIOs.Value()).To(Equal(uint64(300)))
		Expect(cacheStats.ReadIOs.Len()).To(Equal(2)) // Should have history
	})

	It("should preserve stableSince when iosInProgress value does not change", func() {
		cacheStats := cache.NewDiskStatsCache("dm-11")

		// Set initial value
		initialTime := fixedTime
		initialStats := cache.DiskStats{
			DeviceName:            "dm-11",
			Timestamp:             initialTime,
			IOsInProgress:         0,
			TimeSpentIOMs:         111560,
			WeightedTimeSpentIOMs: 238016,
		}

		err := cacheStats.UpdateFromDiskStats(initialStats)
		Expect(err).ToNot(HaveOccurred())

		// Verify initial state
		Expect(cacheStats.IOsInProgress.Value()).To(Equal(uint64(0)))
		Expect(cacheStats.IOsInProgress.FirstObserveTime()).To(Equal(initialTime))
		Expect(cacheStats.IOsInProgress.LastObserveTime()).To(Equal(initialTime))

		// Update with same iosInProgress value (value is 0, unchanged)
		secondTime := initialTime.Add(10 * time.Second)
		secondStats := cache.DiskStats{
			DeviceName:            "dm-11",
			Timestamp:             secondTime,
			IOsInProgress:         0, // Same value
			TimeSpentIOMs:         111684,
			WeightedTimeSpentIOMs: 238176,
		}

		err = cacheStats.UpdateFromDiskStats(secondStats)
		Expect(err).ToNot(HaveOccurred())

		// Verify stableSince is preserved (should be initialTime, not secondTime)
		Expect(cacheStats.IOsInProgress.Value()).To(Equal(uint64(0)))
		Expect(cacheStats.IOsInProgress.FirstObserveTime()).To(Equal(initialTime)) // Should be preserved
		Expect(cacheStats.IOsInProgress.LastObserveTime()).To(Equal(secondTime))   // Should be updated

		// Update again with same value
		thirdTime := secondTime.Add(10 * time.Second)
		thirdStats := cache.DiskStats{
			DeviceName:            "dm-11",
			Timestamp:             thirdTime,
			IOsInProgress:         0, // Still same value
			TimeSpentIOMs:         111840,
			WeightedTimeSpentIOMs: 238324,
		}

		err = cacheStats.UpdateFromDiskStats(thirdStats)
		Expect(err).ToNot(HaveOccurred())

		// Verify stableSince is still preserved from first observation
		Expect(cacheStats.IOsInProgress.Value()).To(Equal(uint64(0)))
		Expect(cacheStats.IOsInProgress.FirstObserveTime()).To(Equal(initialTime)) // Should still be initialTime
		Expect(cacheStats.IOsInProgress.LastObserveTime()).To(Equal(thirdTime))    // Should be updated

		// Check JSON output to verify stableDuration is calculated correctly
		data, err := json.Marshal(cacheStats.IOsInProgress)
		Expect(err).ToNot(HaveOccurred())

		var result map[string]any
		err = json.Unmarshal(data, &result)
		Expect(err).ToNot(HaveOccurred())

		Expect(result["value"]).To(Equal(float64(0)))
		Expect(result["stableSince"]).ToNot(Equal(result["timestamp"])) // stableSince should differ from current timestamp
		Expect(result["stableDuration"]).To(Equal("20s"))               // Should be thirdTime - initialTime = 20s, not 0s
	})

	It("should reset stableSince when iosInProgress value changes", func() {
		cacheStats := cache.NewDiskStatsCache("dm-11")

		// Set initial value
		initialTime := fixedTime
		initialStats := cache.DiskStats{
			DeviceName:    "dm-11",
			Timestamp:     initialTime,
			IOsInProgress: 0,
		}

		err := cacheStats.UpdateFromDiskStats(initialStats)
		Expect(err).ToNot(HaveOccurred())

		// Update with different iosInProgress value
		secondTime := initialTime.Add(10 * time.Second)
		secondStats := cache.DiskStats{
			DeviceName:    "dm-11",
			Timestamp:     secondTime,
			IOsInProgress: 5, // Different value
		}

		err = cacheStats.UpdateFromDiskStats(secondStats)
		Expect(err).ToNot(HaveOccurred())

		// Verify stableSince is reset to new observation time when value changes
		Expect(cacheStats.IOsInProgress.Value()).To(Equal(uint64(5)))
		Expect(cacheStats.IOsInProgress.FirstObserveTime()).To(Equal(secondTime)) // Should be reset to new value time
		Expect(cacheStats.IOsInProgress.LastObserveTime()).To(Equal(secondTime))
	})
})

var _ = Describe("DiskStatsCache.MarshalJSON", func() {
	It("should marshal DiskStatsCache with change intervals", func() {
		cacheResult := cache.NewDiskStatsCache("sda")

		baseTime := fixedTime.Add(-1 * time.Minute)
		_ = cacheResult.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(100, baseTime))
		_ = cacheResult.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(200, baseTime.Add(10*time.Second)))
		_ = cacheResult.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(300, baseTime.Add(30*time.Second)))

		data, err := json.Marshal(cacheResult)
		Expect(err).ToNot(HaveOccurred())

		var result map[string]any
		err = json.Unmarshal(data, &result)
		Expect(err).ToNot(HaveOccurred())

		Expect(result).To(HaveKey("readIOs"))
		readIOs := result["readIOs"].(map[string]any)
		Expect(readIOs).To(HaveKey("value"))
		Expect(readIOs).To(HaveKey("change15s"))
		Expect(readIOs).To(HaveKey("change1m"))
		Expect(readIOs).To(HaveKey("change5m"))
		Expect(readIOs).To(HaveKey("timestamp"))
	})
})

var _ = Describe("DiskStatsChange.HasChange", func() {
	It("should return true when New is not nil", func() {
		cacheResult := cache.NewDiskStatsCache("sda")
		change := cache.DiskStatsChange{
			Key: "sda",
			New: cacheResult,
		}

		Expect(change.HasChange()).To(BeTrue())
	})

	It("should return false when New is nil", func() {
		change := cache.DiskStatsChange{
			Key: "sda",
			New: nil,
		}

		Expect(change.HasChange()).To(BeFalse())
	})
})
