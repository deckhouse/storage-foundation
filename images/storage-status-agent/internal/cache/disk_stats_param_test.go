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

var _ = Describe("DiskStatsParam", func() {
	now := fixedTime
	It("should have correct Value, FirstObserveTime, and LastObserveTime", func() {
		entry := cache.NewDiskStatsParamTimestamped(uint64(123), now)
		Expect(cache.NewDiskStatsParam(entry)).To(
			SatisfyAll(
				HaveField("Value()", Equal(entry.Value())),
				HaveField("FirstObserveTime()", Equal(entry.Timestamp())),
				HaveField("LastObserveTime()", Equal(entry.Timestamp())),
			))
	})

	When("merging", func() {
		baseTime := fixedTime
		var (
			oldValue cache.DiskStatsParamTimestamped
			oldParam cache.DiskStatsParam

			newValue cache.DiskStatsParamTimestamped
			newParam cache.DiskStatsParam

			merged cache.DiskStatsParam

			laterTime time.Time
		)

		JustBeforeEach(func() {
			oldParam = cache.NewDiskStatsParam(oldValue)
			newParam = cache.NewDiskStatsParam(newValue)
			merged = oldParam.MergeWith(newParam)

		})

		BeforeEach(func() {
			laterTime = baseTime.Add(5 * time.Second)
			oldValue = cache.NewDiskStatsParamTimestamped(uint64(100), baseTime)
		})

		When("merging params with same values", func() {
			BeforeEach(func() {
				newValue = cache.NewDiskStatsParamTimestamped(uint64(100), laterTime)
			})

			It("should preserve firstObserveTime and update lastObserveTime", func() {
				Expect(merged).To(SatisfyAll(
					HaveField("Value()", Equal(uint64(100))),
					HaveField("FirstObserveTime()", Equal(baseTime)),
					HaveField("LastObserveTime()", Equal(laterTime)),
				))
			})

			It("should show correct duration for maintained values", func() {
				Expect(merged.String()).To(Equal("100 (stable for 5s)"))
			})
		})

		When("merging params with different values", func() {
			BeforeEach(func() {
				newValue = cache.NewDiskStatsParamTimestamped(uint64(200), laterTime)
			})

			It("should use the new observation as-is", func() {
				Expect(merged).To(SatisfyAll(
					HaveField("Value()", Equal(uint64(200))),
					HaveField("FirstObserveTime()", Equal(laterTime)),
					HaveField("LastObserveTime()", Equal(laterTime)),
				))
			})

			It("should show correct duration for maintained values", func() {
				Expect(merged.String()).To(Equal("200 (stable for 0s)"))
			})
		})
	})

	When("marshaling DiskStatsParam to JSON", func() {
		It("should marshal with timestamp and stable duration", func() {
			param := cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(12345, now))

			data, err := json.Marshal(param)
			Expect(err).To(Succeed())

			var result map[string]any
			Expect(json.Unmarshal(data, &result)).To(Succeed())

			Expect(result).To(SatisfyAll(
				HaveKeyWithValue("value", Equal(float64(12345))),
				HaveKey("timestamp"),
				HaveKey("stableSince"),
				HaveKey("stableDuration"),
			))
		})
	})
})
