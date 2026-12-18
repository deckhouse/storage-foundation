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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

var _ = Describe("CalculateChange", func() {
	It("should calculate normal difference", func() {
		change := cache.CalculateChange(100, 200)
		Expect(change).To(Equal(uint64(100)))
	})

	It("should handle wraparound", func() {
		start := ^uint64(0) - 50 // Near max uint64
		end := uint64(100)

		change := cache.CalculateChange(start, end)
		// Should wrap around: (max - start) + end + 1
		expected := (^uint64(0) - start) + end + 1
		Expect(change).To(Equal(expected))
	})

	It("should handle zero to value", func() {
		change := cache.CalculateChange(0, 100)
		Expect(change).To(Equal(uint64(100)))
	})

	It("should return 0 when end equals start", func() {
		change := cache.CalculateChange(100, 100)
		Expect(change).To(Equal(uint64(0)))
	})
})

var _ = Describe("DiskStatsParamGrowing", func() {
	var growing *cache.DiskStatsParamGrowing
	var now time.Time

	BeforeEach(func() {
		growing = cache.NewDiskStatsParamGrowing()
		now = fixedTime
	})

	It("should create an empty growing param", func() {
		Expect(growing).To(SatisfyAll(
			Not(BeNil()),
			HaveField("Len()", Equal(0)),
			HaveField("Value()", Equal(uint64(0))),
			HaveField("Timestamp()", BeZero()),
			HaveField("GetAllValues()", BeEmpty()),
			HaveField("OldestTime()", BeZero()),
		))
	})

	It("GetChangeForInterval should return zero values", func() {
		Expect(growing.GetChangeForInterval(time.Minute, fixedTime)).To(SatisfyAll(
			HaveField("StartValue", Equal(uint64(0))),
			HaveField("EndValue", Equal(uint64(0))),
		))
	})

	When("values are successfully added", func() {
		var values []cache.DiskStatsParamTimestamped
		JustBeforeEach(func() {
			for _, value := range values {
				Expect(growing.AddValue(value)).To(Succeed())
			}
		})

		When("one value", func() {
			BeforeEach(func() {
				values = []cache.DiskStatsParamTimestamped{cache.NewDiskStatsParamTimestamped(uint64(100), now)}
			})

			It("it has proper Len and Value", func() {
				Expect(growing).To(SatisfyAll(
					HaveField("Len()", Equal(1)),
					HaveField("Value()", Equal(uint64(100))),
				))
			})

			It("should append new values", func() {
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(200), now.Add(time.Second)))).To(Succeed())
				Expect(growing).To(SatisfyAll(
					HaveField("Len()", Equal(2)),
					HaveField("Value()", Equal(uint64(200))),
				))
			})

			It("should return an error for out-of-order timestamps", func() {
				// Try to add with earlier timestamp
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(200), now.Add(-time.Second)))).Error().To(MatchError(ContainSubstring("before last timestamp")))
				Expect(growing).To(HaveField("Len()", Equal(1))) // Should not have added
			})

			It("GetChangeForInterval should return zero change", func() {
				Expect(growing.GetChangeForInterval(time.Minute, fixedTime)).To(SatisfyAll(
					HaveField("StartValue", Equal(uint64(100))), // Only value
					HaveField("EndValue", Equal(uint64(100))),   // Only value
					HaveField("Change()", Equal(uint64(0))),     // 100 - 100 = 0
				), "When only one value exists, both start and end should be that value, change is 0")
			})

			When("same value is added again one second later", func() {
				JustBeforeEach(func() {
					Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(100), now.Add(time.Second)))).To(Succeed())
				})

				It("should update timestamp when value doesn't change", func() {
					Expect(growing).To(SatisfyAll(
						HaveField("Len()", Equal(1)), // Should still be 1 entry
						HaveField("Value()", Equal(uint64(100))),
						HaveField("Timestamp()", Equal(now.Add(time.Second))), // Updated timestamp
					))
				})

				It("should add new entry when value changes", func() {
					// Value changes
					Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(200), now.Add(2*time.Second)))).To(Succeed())
					Expect(growing).To(SatisfyAll(
						HaveField("Len()", Equal(2)),
						HaveField("Value()", Equal(uint64(200))),
					))
				})
			})

			When("growing param has three values", func() {
				JustBeforeEach(func() {
					Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(200), now.Add(time.Second)))).To(Succeed())
					Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(300), now.Add(2*time.Second)))).To(Succeed())

					Expect(growing).To(SatisfyAll(
						HaveField("Value()", Equal(uint64(300))),
						HaveField("Timestamp()", Equal(now.Add(2*time.Second))),
						HaveField("Len()", Equal(3)),
					))
				})

				It("GetAllValues should return all timestamped values", func() {
					Expect(growing.GetAllValues()).To(SatisfyAll(
						HaveLen(3),
						ContainElement(SatisfyAll(
							Not(BeNil()),
							HaveField("Value()", Equal(uint64(100))),
						)),
						ContainElement(SatisfyAll(
							Not(BeNil()),
							HaveField("Value()", Equal(uint64(200))),
						)),
						ContainElement(SatisfyAll(
							Not(BeNil()),
							HaveField("Value()", Equal(uint64(300))),
						)),
					))
				})

				It("GetAllValues should return a copy that doesn't affect internal state", func() {
					values := growing.GetAllValues()
					values[0] = cache.NewDiskStatsParamTimestamped(uint64(999), now)

					// Internal state should not be affected
					Expect(growing).To(HaveField("Value()", Equal(uint64(300))))
				})

				It("OldestTime should return the oldest timestamp", func() {
					Expect(growing.OldestTime()).To(Equal(now))
				})

			})
		})
		When("calculating change for interval with multiple values", func() {
			var baseTime time.Time

			BeforeEach(func() {
				baseTime = fixedTime.Add(-90 * time.Second) // 90 seconds ago
				values = []cache.DiskStatsParamTimestamped{
					cache.NewDiskStatsParamTimestamped(uint64(100), baseTime),
					cache.NewDiskStatsParamTimestamped(uint64(200), baseTime.Add(30*time.Second)),
					cache.NewDiskStatsParamTimestamped(uint64(300), baseTime.Add(60*time.Second)),
				}
			})

			It("GetChangeForInterval should return values for the specified interval", func() {
				// With new logic: always uses second-to-last value (previous scan)
				result := growing.GetChangeForInterval(60*time.Second, fixedTime)
				Expect(result).To(SatisfyAll(
					HaveField("EndValue", Equal(uint64(300))),   // Latest value
					HaveField("StartValue", Equal(uint64(200))), // Second-to-last value
					HaveField("Change()", Equal(uint64(100))),   // 300 - 200 = 100
				))
			})

			It("GetChangeForIntervalAsUint64 should calculate uint64 change over interval", func() {
				change := cache.GetChangeForIntervalAsUint64(growing, 60*time.Second, fixedTime)
				Expect(change).To(Equal(uint64(100)))
			})
		})
		When("calculating change with no change in values", func() {
			var baseTime time.Time

			BeforeEach(func() {
				baseTime = fixedTime
				values = []cache.DiskStatsParamTimestamped{
					cache.NewDiskStatsParamTimestamped(uint64(1000), baseTime),
					cache.NewDiskStatsParamTimestamped(uint64(1000), baseTime.Add(time.Second)),
				}
			})

			It("GetChangeForIntervalAsUint64 should return 0", func() {
				change := cache.GetChangeForIntervalAsUint64(growing, 60*time.Second, fixedTime)
				Expect(change).To(Equal(uint64(0)))
			})
		})
		When("values are within 5 minute window", func() {
			var baseTime time.Time

			BeforeEach(func() {
				baseTime = fixedTime
				values = []cache.DiskStatsParamTimestamped{
					// Add value 4 minutes ago (should be kept)
					cache.NewDiskStatsParamTimestamped(uint64(100), baseTime.Add(-4*time.Minute)),
					// Add recent value
					cache.NewDiskStatsParamTimestamped(uint64(200), baseTime),
				}
			})

			It("should keep values within 5 minute window", func() {
				Expect(growing.Len()).To(Equal(2))
			})
		})
		When("values are older than 5 minutes", func() {
			BeforeEach(func() {
				values = []cache.DiskStatsParamTimestamped{
					// Add value 6 minutes ago
					cache.NewDiskStatsParamTimestamped(uint64(100), fixedTime.Add(-6*time.Minute)),
					// This should trigger cleanup - keep the old value as baseline
					cache.NewDiskStatsParamTimestamped(uint64(200), fixedTime),
				}
			})

			It("should remove values older than 5 minutes on next AddValue but keep at least one historical value", func() {
				// Old value is kept as baseline even though it's old
				Expect(growing).To(SatisfyAll(
					HaveField("Len()", Equal(2)),
					HaveField("Value()", Equal(uint64(200))),
				))
			})
		})
		When("all values are older than cutoff", func() {
			BeforeEach(func() {
				values = []cache.DiskStatsParamTimestamped{
					// Add value 6 minutes ago
					cache.NewDiskStatsParamTimestamped(uint64(100), fixedTime.Add(-6*time.Minute)),

					// Add another value 5.5 minutes ago (still older than cutoff)
					cache.NewDiskStatsParamTimestamped(uint64(200), fixedTime.Add(-330*time.Second)),

					// Adding a new value will trigger cleanup, but since all existing values are old,
					// keep at least the oldest one for baseline
					cache.NewDiskStatsParamTimestamped(uint64(300), fixedTime),
				}
			})

			It("should keep the oldest value when all values are older than cutoff", func() {
				// We should have the new value and the oldest value kept for baseline
				Expect(growing).To(SatisfyAll(
					HaveField("Len()", Equal(2)),
					HaveField("Value()", Equal(uint64(300))),
				))

				// Verify the oldest value (100) is still there
				allValues := growing.GetAllValues()
				Expect(allValues[0]).To(HaveField("Value()", Equal(uint64(100))))
			})
		})
	})

})

var _ = Describe("Bug reproduction: GetChangeForInterval incorrect Change calculation", func() {
	var growing *cache.DiskStatsParamGrowing
	var now time.Time

	BeforeEach(func() {
		growing = cache.NewDiskStatsParamGrowing()
		now = fixedTime
	})

	When("same value appears multiple times in interval", func() {
		When("values 1000, 2000, 2000 are added", func() {
			JustBeforeEach(func() {
				// Add values with specific timestamps to control the test
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(1000), now.Add(-20*time.Second)))).To(Succeed())
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(2000), now.Add(-10*time.Second)))).To(Succeed())
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(2000), now.Add(-5*time.Second)))).To(Succeed())
			})

			It("should reproduce the bug where Change field shows absolute value instead of difference", func() {
				// Test 10-second interval: cutoff at now-10s, first value >= cutoff is at -10s (2000)
				result := growing.GetChangeForInterval(10*time.Second, fixedTime)

				// With uniform approach: finds value at cutoff or first after, which is -10s (2000)
				Expect(result).To(SatisfyAll(
					HaveField("EndValue", Equal(uint64(2000))),   // Latest value
					HaveField("StartValue", Equal(uint64(2000))), // Value at now-10s (first >= cutoff)
					HaveField("Change()", Equal(uint64(0))),      // 2000 - 2000 = 0
				))
			})

			It("should reproduce the bug with different values", func() {
				// Test 10-second interval: cutoff at now-10s, first value >= cutoff is at -10s (2000)
				result := growing.GetChangeForInterval(10*time.Second, fixedTime)

				// With uniform approach: finds value at cutoff or first after, which is -10s (2000)
				Expect(result.EndValue).To(Equal(uint64(2000)))
				Expect(result.StartValue).To(Equal(uint64(2000))) // Value at now-10s (first >= cutoff)
				Expect(result.Change()).To(Equal(uint64(0)))      // 2000 - 2000 = 0
			})
		})

		When("values 626, 674, 674 are added", func() {
			JustBeforeEach(func() {
				// Simulate the exact scenario from logs: same value appears multiple times
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(626), now.Add(-20*time.Second)))).To(Succeed())
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(674), now.Add(-10*time.Second)))).To(Succeed())
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(674), now.Add(-5*time.Second)))).To(Succeed())
			})

			It("should reproduce the bug with GetChangeForIntervalAsUint64", func() {
				// This is what gets called in MarshalJSON for change15s
				// With uniform approach: cutoff at now-15s, first value >= cutoff is at -10s (674)
				change15s := cache.GetChangeForIntervalAsUint64(growing, 15*time.Second, fixedTime)

				// For 15s interval with scans every 10s: cutoff=-15s, finds value at -10s (previous scan)
				// If we want to capture from -20s, we'd need data points or different interval logic
				// But with uniform approach: finds first >= -15s, which is -10s (674), change = 0
				// However, if no value >= cutoff exists, it uses oldest (626), change = 48
				// Since -10s >= -15s, we get value at -10s
				Expect(change15s).To(Equal(uint64(0))) // 674 - 674 = 0 (both values are 674)
			})
		})

		When("value 674 is added three times", func() {
			JustBeforeEach(func() {
				// Add same value multiple times (this is the bug scenario from logs)
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(674), now.Add(-20*time.Second)))).To(Succeed())
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(674), now.Add(-10*time.Second)))).To(Succeed())
				Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(674), now.Add(-5*time.Second)))).To(Succeed())
			})

			It("should show 0 change when same value appears multiple times", func() {
				// This should return 0 since the value hasn't changed
				change15s := cache.GetChangeForIntervalAsUint64(growing, 15*time.Second, fixedTime)

				// After fix: should be 0 (674 - 674 = 0)
				Expect(change15s).To(Equal(uint64(0))) // Now correctly shows 0
			})
		})
	})

	When("scans are 10 seconds apart", func() {
		JustBeforeEach(func() {
			// Simulate exact scenario from logs: scans every 10 seconds, value increases by 1 each scan
			// At 07:20:01: value = 258833
			// At 07:20:11: value = 258835 (increased by 2)
			// At 07:20:21: value = 258836 (increased by 1)
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(258833), now.Add(-20*time.Second)))).To(Succeed())
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(258835), now.Add(-10*time.Second)))).To(Succeed())
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(258836), now))).To(Succeed())
		})

		It("should reproduce bug: 15s interval should only capture one change when scans are 10s apart", func() {
			// When using 15s interval at 07:20:21, looking back to 07:20:06, should find value at 07:20:11 (10s ago)
			// So change should be 258836 - 258835 = 1, not 2
			// Using 15-second interval should find the value at 10 seconds ago (not 20 seconds ago)
			// With the current logic of using second-to-last value, this should work correctly
			change15s := cache.GetChangeForIntervalAsUint64(growing, 15*time.Second, now)

			// Should be 1 (current 258836 - previous 258835 = 1), NOT 3
			Expect(change15s).To(Equal(uint64(1))) // 258836 - 258835 = 1
		})
	})

	When("scans occur every 10 seconds over 1 minute", func() {
		JustBeforeEach(func() {
			// Simulate scenario from logs: scans every 10 seconds over 1 minute
			// Value increases by 1 each scan
			// At 00s: value = 259052
			// At 10s: value = 259053 (+1)
			// At 20s: value = 259054 (+1)
			// At 30s: value = 259055 (+1)
			// At 40s: value = 259056 (+1)
			// At 50s: value = 259057 (+1)
			// At 60s (now): value = 259058 (+1)
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(259052), now.Add(-60*time.Second)))).To(Succeed())
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(259053), now.Add(-50*time.Second)))).To(Succeed())
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(259054), now.Add(-40*time.Second)))).To(Succeed())
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(259055), now.Add(-30*time.Second)))).To(Succeed())
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(259056), now.Add(-20*time.Second)))).To(Succeed())
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(259057), now.Add(-10*time.Second)))).To(Succeed())
			Expect(growing.AddValue(cache.NewDiskStatsParamTimestamped(uint64(259058), now))).To(Succeed())
		})

		It("should reproduce bug: change1m and change5m show wrong values", func() {
			// change1m should be 259058 - 259052 = 6, not 1 (previous scan only)
			// change15s should show only previous scan (1 change)
			change15s := cache.GetChangeForIntervalAsUint64(growing, 15*time.Second, now)
			Expect(change15s).To(Equal(uint64(1))) // 259058 - 259057 = 1

			// change1m should show change over full minute (6 changes)
			// This is the bug: currently shows 1 instead of 6
			change1m := cache.GetChangeForIntervalAsUint64(growing, 1*time.Minute, now)
			Expect(change1m).To(Equal(uint64(6))) // 259058 - 259052 = 6, NOT 1

			// change5m should also work correctly
			// For this test, we only have 1 minute of data, so it should be same as 1m
			change5m := cache.GetChangeForIntervalAsUint64(growing, 5*time.Minute, now)
			Expect(change5m).To(Equal(uint64(6))) // 259058 - 259052 = 6 (limited by available data)
		})
	})
})
