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

package cache

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"
)

// DiskStats represents I/O statistics for a disk device from /proc/diskstats
// See https://www.kernel.org/doc/Documentation/ABI/testing/procfs-diskstats
// Fields are as reported in the kernel source

const historyWindow = 5 * time.Minute

type DiskStatsParamGrowing struct {
	values []DiskStatsParamTimestamped
}

// NewDiskStatsParamGrowing creates a new DiskStatsParamGrowing
func NewDiskStatsParamGrowing() *DiskStatsParamGrowing {
	return &DiskStatsParamGrowing{
		values: make([]DiskStatsParamTimestamped, 0),
	}
}

// AddValue adds a new value to the end of the history
// Requires that the new value's timestamp >= the last value's timestamp (chronological order)
// If the value hasn't changed, it updates the timestamp of the last entry (keeps first and last observation)
func (p *DiskStatsParamGrowing) AddValue(value DiskStatsParamTimestamped) error {
	// Use the value's timestamp for cleanup, not time.Now()
	// This ensures cleanup is relative to when the value was actually recorded
	timestamp := value.Timestamp()

	// Remove values older than 5 minutes
	p.cleanupOldValues(timestamp)

	// Verify that the new timestamp is not before the last one
	if len(p.values) > 0 {
		lastTimestamp := p.values[len(p.values)-1].Timestamp()
		if value.Timestamp().Before(lastTimestamp) {
			// Out-of-order timestamps - caller must add in chronological order
			return fmt.Errorf("timestamp %v is before last timestamp %v", value.Timestamp(), lastTimestamp)
		}

		// If value hasn't changed, just update the timestamp of the last entry
		if p.values[len(p.values)-1].Value() == value.Value() {
			// Same value - update the timestamp to keep the latest observation time
			p.values[len(p.values)-1] = value
			return nil
		}
	}

	// New value - append to the end
	p.values = append(p.values, value)
	return nil
}

// Clone returns a copy with its own history. Nil-safe.
func (p *DiskStatsParamGrowing) Clone() *DiskStatsParamGrowing {
	if p == nil {
		return nil
	}
	return &DiskStatsParamGrowing{values: slices.Clone(p.values)}
}

// Value returns the most recent value
func (p *DiskStatsParamGrowing) Value() uint64 {
	if len(p.values) == 0 {
		return 0
	}
	return p.values[len(p.values)-1].Value()
}

// Timestamp returns the most recent timestamp
func (p *DiskStatsParamGrowing) Timestamp() time.Time {
	if len(p.values) == 0 {
		return time.Time{}
	}
	return p.values[len(p.values)-1].Timestamp()
}

// Len returns the number of values in the history
func (p *DiskStatsParamGrowing) Len() int {
	return len(p.values)
}

// GetAllValues returns a copy of all timestamped values
func (p *DiskStatsParamGrowing) GetAllValues() []DiskStatsParamTimestamped {
	result := make([]DiskStatsParamTimestamped, len(p.values))
	copy(result, p.values)
	return result
}

// OldestTime returns the timestamp of the oldest value in history
func (p *DiskStatsParamGrowing) OldestTime() time.Time {
	if len(p.values) == 0 {
		return time.Time{}
	}
	return p.values[0].Timestamp()
}

// GetChangeForInterval calculates the change in value over the specified time interval
// Returns a helper struct with the start and end values with timestamps
// Finds both lower and upper bounds for the requested interval using binary search
func (p *DiskStatsParamGrowing) GetChangeForInterval(interval time.Duration, now time.Time) CounterChange {
	if len(p.values) == 0 {
		return CounterChange{StartValue: 0, EndValue: 0}
	}

	if len(p.values) < 2 {
		// Need at least 2 values to calculate change, return same value for both
		endValue := p.values[len(p.values)-1].Value()
		endTime := p.values[len(p.values)-1].Timestamp()
		return CounterChange{
			StartValue: endValue,
			EndValue:   endValue,
			StartTime:  endTime,
			EndTime:    endTime,
		}
	}

	// Calculate the interval bounds
	// Lower bound: (now - interval) - find first value >= this time
	// Upper bound: now - always the most recent value (last element)
	lowerBoundTime := now.Add(-interval)

	// Find lower bound: first value with timestamp >= lowerBoundTime
	// Use binary search since values are ordered by timestamp
	lowerIdx := sort.Search(len(p.values), func(i int) bool {
		return !p.values[i].Timestamp().Before(lowerBoundTime)
	})

	// Find upper bound: last value with timestamp <= upperBoundTime
	// Since values are ordered and the last value is always the most recent,
	// the upper bound is always the last element (index len-1)
	upperIdx := len(p.values) - 1

	var startValue uint64
	var startTime time.Time
	var endValue uint64
	var endTime time.Time

	if lowerIdx < len(p.values) {
		// Found a value at or after lowerBoundTime - use it as start
		startValue = p.values[lowerIdx].Value()
		startTime = p.values[lowerIdx].Timestamp()
	} else {
		// All values are older than lowerBoundTime, use the oldest available value
		startValue = p.values[0].Value()
		startTime = p.values[0].Timestamp()
	}

	// Upper bound is always the most recent value
	endValue = p.values[upperIdx].Value()
	endTime = p.values[upperIdx].Timestamp()

	return CounterChange{
		StartValue: startValue,
		EndValue:   endValue,
		StartTime:  startTime,
		EndTime:    endTime,
	}
}

// cleanupOldValues removes values older than 5 minutes from the beginning of the slice
// Always keeps at least one historical value even if it's older than cutoff
func (p *DiskStatsParamGrowing) cleanupOldValues(now time.Time) {
	if len(p.values) == 0 {
		return
	}

	cutoffTime := now.Add(-historyWindow)

	// Find the first value that is not older than cutoff
	firstRecentIndex := -1
	for i := 0; i < len(p.values); i++ {
		if !p.values[i].Timestamp().Before(cutoffTime) {
			firstRecentIndex = i
			break
		}
	}

	// If we found recent values, keep them and everything after
	switch {
	case firstRecentIndex >= 0:
		// Keep everything from firstRecentIndex onwards
		p.values = p.values[firstRecentIndex:]
	case len(p.values) > 1:
		// All values are too old, keep at least the first (oldest) value
		// This ensures we always have at least one historical data point
		p.values = p.values[:1]
	}
}

// CalculateChange calculates the delta for uint64 counters
// Handles wraparound for counters that overflow
func CalculateChange(start, end uint64) uint64 {
	if end >= start {
		return end - start
	}
	// Handle wraparound: if counter wrapped around, calculate assuming max was reached
	return (^uint64(0) - start) + end + 1
}

// GetChangeForIntervalAsUint64 is a convenience wrapper to get interval change and calculate uint64 delta
func GetChangeForIntervalAsUint64(p *DiskStatsParamGrowing, interval time.Duration, now time.Time) uint64 {
	result := p.GetChangeForInterval(interval, now)
	return result.Change()
}

// NewDiskStatsParam creates a new DiskStatsParam with the given value and timestamps
func NewDiskStatsParam(value DiskStatsParamTimestamped) DiskStatsParam {
	return DiskStatsParam{
		timestamped:      value,
		firstObserveTime: value.Timestamp(),
	}
}

// Value returns the current value of the parameter
func (p DiskStatsParam) Value() uint64 {
	return p.timestamped.Value()
}

// FirstObserveTime returns when this value was first observed
func (p DiskStatsParam) FirstObserveTime() time.Time {
	return p.firstObserveTime
}

// LastObserveTime returns when this value was last observed
func (p DiskStatsParam) LastObserveTime() time.Time {
	return p.timestamped.Timestamp()
}

// MarshalJSON implements json.Marshaler for DiskStatsParamGrowing
// Shows the most recent value and changes over different time intervals
func (p *DiskStatsParamGrowing) MarshalJSON() ([]byte, error) {
	type DiskStatsParamGrowingJSON struct {
		Value     uint64    `json:"value"`     // Most recent value
		Change15s uint64    `json:"change15s"` // Change over last 15 seconds (15s ensures we capture previous scan with 10s interval)
		Change1m  uint64    `json:"change1m"`  // Change over last 1 minute
		Change5m  uint64    `json:"change5m"`  // Change over last 5 minutes
		Timestamp time.Time `json:"timestamp"` // Timestamp of most recent value
	}

	now := time.Now()
	jsonData := DiskStatsParamGrowingJSON{
		Value:     p.Value(),
		Change15s: GetChangeForIntervalAsUint64(p, 15*time.Second, now),
		Change1m:  GetChangeForIntervalAsUint64(p, 1*time.Minute, now),
		Change5m:  GetChangeForIntervalAsUint64(p, 5*time.Minute, now),
		Timestamp: p.Timestamp(),
	}

	return json.Marshal(jsonData)
}
