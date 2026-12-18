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

var _ = Describe("DiskStatsParamTimestamped", func() {
	now := fixedTime
	When("creating a new DiskStatsParamTimestamped", func() {
		It("should create with correct value and timestamp", func() {
			value := uint64(12345)
			param := cache.NewDiskStatsParamTimestamped(value, now)

			Expect(param.Value()).To(Equal(value))
			Expect(param.Timestamp()).To(Equal(now))
		})

		It("should handle zero value", func() {
			param := cache.NewDiskStatsParamTimestamped(uint64(0), now)

			Expect(param.Value()).To(Equal(uint64(0)))
			Expect(param.Timestamp()).To(Equal(now))
		})

		It("should handle maximum uint64 value", func() {
			maxValue := ^uint64(0)
			param := cache.NewDiskStatsParamTimestamped(maxValue, now)

			Expect(param.Value()).To(Equal(maxValue))
			Expect(param.Timestamp()).To(Equal(now))
		})
	})

	When("getting value from DiskStatsParamTimestamped", func() {
		It("should return the stored value", func() {
			value := uint64(54321)
			param := cache.NewDiskStatsParamTimestamped(value, now)

			Expect(param.Value()).To(Equal(value))
		})
	})

	When("getting timestamp from DiskStatsParamTimestamped", func() {
		It("should return the stored timestamp", func() {
			later := now.Add(5 * time.Minute)
			param := cache.NewDiskStatsParamTimestamped(uint64(100), later)

			Expect(param.Timestamp()).To(Equal(later))
		})

		It("should return zero time when created with zero time", func() {
			zeroTime := time.Time{}
			param := cache.NewDiskStatsParamTimestamped(uint64(100), zeroTime)

			Expect(param.Timestamp()).To(BeZero())
		})
	})
})
