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
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

var _ = Describe("disk stats snapshots", func() {
	sample := func(i int, ts time.Time) map[string]cache.DiskStats {
		return map[string]cache.DiskStats{"sda": {
			DeviceName: "sda", Timestamp: ts,
			ReadIOs: uint64(i), WriteIOs: uint64(2 * i), TimeSpentIOMs: uint64(i), IOsInProgress: uint64(i % 3),
		}}
	}

	It("returns copies that share nothing with the cache", func() {
		c := cache.New()
		start := time.Now()
		c.ReplaceAllDiskStats(sample(1, start))
		c.ReplaceAllDiskStats(sample(2, start.Add(time.Second)))

		snapshot := c.GetAllDiskStats()["sda"]
		single, err := c.GetDiskStats("sda")
		Expect(err).NotTo(HaveOccurred())
		Expect(snapshot.ReadIOs.GetAllValues()).To(HaveLen(2))

		c.ReplaceAllDiskStats(sample(3, start.Add(2*time.Second)))

		Expect(snapshot.ReadIOs.Value()).To(Equal(uint64(2)))
		Expect(snapshot.ReadIOs.GetAllValues()).To(HaveLen(2))
		Expect(single.WriteIOs.Value()).To(Equal(uint64(4)))

		Expect(snapshot.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(100, start.Add(3*time.Second)))).To(Succeed())
		current, err := c.GetDiskStats("sda")
		Expect(err).NotTo(HaveOccurred())
		Expect(current.ReadIOs.Value()).To(Equal(uint64(3)))
	})

	It("can be read while the cache is updated", func() {
		c := cache.New()
		start := time.Now()
		c.ReplaceAllDiskStats(sample(0, start))

		var wg sync.WaitGroup
		stop := make(chan struct{})
		for range 4 {
			wg.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					for _, stats := range c.GetAllDiskStats() {
						_ = stats.HasErrors()
						_ = stats.GetErrorReason()
						for _, v := range stats.ReadIOs.GetAllValues() {
							_ = v.Value()
						}
						_ = stats.ReadIOs.GetChangeForInterval(time.Minute, start.Add(time.Hour))
					}
					if stats, err := c.FindDiskStatsByDevice("/dev/sda"); err == nil {
						_ = stats.WriteIOs.Value()
					}
				}
			})
		}
		for i := 1; i <= 500; i++ {
			c.ReplaceAllDiskStats(sample(i, start.Add(time.Duration(i)*time.Millisecond)))
		}
		close(stop)
		wg.Wait()

		stats, err := c.GetDiskStats("sda")
		Expect(err).NotTo(HaveOccurred())
		Expect(stats.ReadIOs.Value()).To(Equal(uint64(500)))
	})
})
