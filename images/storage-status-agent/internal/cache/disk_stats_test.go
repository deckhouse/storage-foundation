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

var _ = Describe("DiskStats", func() {
	When("comparing identical disk stats", func() {
		It("should return true for identical stats", func() {
			now := fixedTime
			stats1 := cache.DiskStats{
				DeviceName:             "sda",
				Timestamp:              now,
				ReadIOs:                100,
				ReadsMerged:            50,
				SectorsRead:            200,
				TimeReadingMs:          300,
				WriteIOs:               400,
				WritesMerged:           500,
				SectorsWritten:         600,
				TimeWritingMs:          700,
				IOsInProgress:          800,
				TimeSpentIOMs:          900,
				WeightedTimeSpentIOMs:  1000,
				DiscardsCompleted:      100,
				DiscardsMerged:         200,
				SectorsDiscarded:       300,
				TimeDiscardingMs:       400,
				FlushRequestsCompleted: 500,
				TimeFlushingMs:         600,
			}

			stats2 := stats1

			Expect(stats1.Equal(stats2)).To(BeTrue())
		})
	})

	When("comparing disk stats with different device names", func() {
		It("should return false", func() {
			stats1 := cache.DiskStats{DeviceName: "sda"}
			stats2 := cache.DiskStats{DeviceName: "sdb"}

			Expect(stats1.Equal(stats2)).To(BeFalse())
		})
	})

	When("comparing disk stats with different ReadIOs values", func() {
		It("should return false", func() {
			baseTime := fixedTime
			stats1 := cache.DiskStats{
				DeviceName: "sda",
				Timestamp:  baseTime,
				ReadIOs:    100,
			}
			stats2 := cache.DiskStats{
				DeviceName: "sda",
				Timestamp:  baseTime,
				ReadIOs:    200,
			}

			Expect(stats1.Equal(stats2)).To(BeFalse())
		})
	})

	When("comparing disk stats with same values but different timestamps", func() {
		It("should return true", func() {
			baseTime := fixedTime
			stats1 := cache.DiskStats{
				DeviceName: "sda",
				Timestamp:  baseTime,
				ReadIOs:    100,
			}
			stats2 := cache.DiskStats{
				DeviceName: "sda",
				Timestamp:  baseTime.Add(time.Hour),
				ReadIOs:    100,
			}

			Expect(stats1.Equal(stats2)).To(BeTrue())
		})
	})

	When("marshaling disk stats to JSON", func() {
		It("should marshal DiskStats to JSON with all fields", func() {
			baseTime := fixedTime
			stats := cache.DiskStats{
				DeviceName:    "sda1",
				Timestamp:     baseTime,
				ReadIOs:       100,
				WriteIOs:      200,
				IOsInProgress: 5,
			}

			data, err := json.Marshal(stats)
			Expect(err).ToNot(HaveOccurred())

			var result map[string]any
			err = json.Unmarshal(data, &result)
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(HaveKey("deviceName"))
			Expect(result["deviceName"]).To(Equal("sda1"))
			Expect(result).To(HaveKey("readIOs"))
			Expect(result).To(HaveKey("writeIOs"))
			Expect(result).To(HaveKey("iosInProgress"))

			// Verify simple uint64 fields
			Expect(result["readIOs"]).To(Equal(float64(100)))
			Expect(result["writeIOs"]).To(Equal(float64(200)))
			Expect(result["iosInProgress"]).To(Equal(float64(5)))
		})
	})
})

var _ = Describe("CounterChange", func() {
	When("calculating actual interval with different start and end times", func() {
		It("should return the time span between StartTime and EndTime", func() {
			startTime := fixedTime
			endTime := fixedTime.Add(30 * time.Second)
			change := cache.CounterChange{
				StartValue: 100,
				EndValue:   200,
				StartTime:  startTime,
				EndTime:    endTime,
			}

			interval := change.ActualInterval()
			Expect(interval).To(Equal(30 * time.Second))
		})
	})

	When("start and end times are equal", func() {
		It("should return zero duration", func() {
			now := fixedTime
			change := cache.CounterChange{
				StartValue: 100,
				EndValue:   200,
				StartTime:  now,
				EndTime:    now,
			}

			interval := change.ActualInterval()
			Expect(interval).To(Equal(time.Duration(0)))
		})
	})

	When("end time is before start time", func() {
		It("should handle negative intervals correctly", func() {
			startTime := fixedTime.Add(30 * time.Second)
			endTime := fixedTime
			change := cache.CounterChange{
				StartValue: 100,
				EndValue:   200,
				StartTime:  startTime,
				EndTime:    endTime,
			}

			interval := change.ActualInterval()
			Expect(interval).To(Equal(-30 * time.Second))
		})
	})
})
