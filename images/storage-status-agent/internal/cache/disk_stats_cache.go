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
	"errors"
	"fmt"
	"strings"
	"time"
)

// DiskStatsCache represents I/O statistics for a disk device in the cache
// Uses DiskStatsParamGrowing for incrementing counters and DiskStatsParam for instantaneous values
type DiskStatsCache struct {
	// Device name (field 2)
	DeviceName string `json:"deviceName"`

	// ReadIOs tracks the total number of read I/Os completed successfully
	ReadIOs *DiskStatsParamGrowing `json:"readIOs"`

	// ReadsMerged tracks the number of adjacent read requests merged into one I/O
	ReadsMerged *DiskStatsParamGrowing `json:"readsMerged"`

	// SectorsRead tracks the total number of sectors read from the device
	SectorsRead *DiskStatsParamGrowing `json:"sectorsRead"`

	// TimeReadingMs tracks the total time spent reading in milliseconds
	TimeReadingMs *DiskStatsParamGrowing `json:"timeReadingMs"`

	// WriteIOs tracks the total number of write I/Os completed successfully
	WriteIOs *DiskStatsParamGrowing `json:"writeIOs"`

	// WritesMerged tracks the number of adjacent write requests merged into one I/O
	WritesMerged *DiskStatsParamGrowing `json:"writesMerged"`

	// SectorsWritten tracks the total number of sectors written to the device
	SectorsWritten *DiskStatsParamGrowing `json:"sectorsWritten"`

	// TimeWritingMs tracks the total time spent writing in milliseconds
	TimeWritingMs *DiskStatsParamGrowing `json:"timeWritingMs"`

	// DiscardsCompleted tracks the total number of discard requests completed successfully
	DiscardsCompleted *DiskStatsParamGrowing `json:"discardsCompleted"`

	// DiscardsMerged tracks the number of adjacent discard requests merged into one I/O
	DiscardsMerged *DiskStatsParamGrowing `json:"discardsMerged"`

	// SectorsDiscarded tracks the total number of sectors discarded
	SectorsDiscarded *DiskStatsParamGrowing `json:"sectorsDiscarded"`

	// TimeDiscardingMs tracks the total time spent discarding in milliseconds
	TimeDiscardingMs *DiskStatsParamGrowing `json:"timeDiscardingMs"`

	// FlushRequestsCompleted tracks the total number of flush requests completed successfully
	FlushRequestsCompleted *DiskStatsParamGrowing `json:"flushRequestsCompleted"`

	// TimeFlushingMs tracks the total time spent flushing in milliseconds
	TimeFlushingMs *DiskStatsParamGrowing `json:"timeFlushingMs"`

	// IOsInProgress tracks the number of I/Os currently in progress (instantaneous value)
	IOsInProgress DiskStatsParam `json:"iosInProgress"`

	// TimeSpentIOMs tracks the total time spent doing I/Os in milliseconds (cumulative counter)
	TimeSpentIOMs *DiskStatsParamGrowing `json:"timeSpentIOMs"`

	// WeightedTimeSpentIOMs tracks the weighted time spent doing I/Os in milliseconds (cumulative counter)
	// This value is incremented at I/O start, I/O completion, and I/O merge, and is weighted by the number of I/Os in progress
	WeightedTimeSpentIOMs *DiskStatsParamGrowing `json:"weightedTimeSpentIOMs"`
}

// NewDiskStatsCache creates a new DiskStatsCache with all fields initialized
func NewDiskStatsCache(deviceName string) *DiskStatsCache {
	timestamp := time.Now()
	return &DiskStatsCache{
		DeviceName: deviceName,
		// Cumulative counters initialized as growing params
		ReadIOs:                NewDiskStatsParamGrowing(),
		ReadsMerged:            NewDiskStatsParamGrowing(),
		SectorsRead:            NewDiskStatsParamGrowing(),
		TimeReadingMs:          NewDiskStatsParamGrowing(),
		WriteIOs:               NewDiskStatsParamGrowing(),
		WritesMerged:           NewDiskStatsParamGrowing(),
		SectorsWritten:         NewDiskStatsParamGrowing(),
		TimeWritingMs:          NewDiskStatsParamGrowing(),
		DiscardsCompleted:      NewDiskStatsParamGrowing(),
		DiscardsMerged:         NewDiskStatsParamGrowing(),
		SectorsDiscarded:       NewDiskStatsParamGrowing(),
		TimeDiscardingMs:       NewDiskStatsParamGrowing(),
		FlushRequestsCompleted: NewDiskStatsParamGrowing(),
		TimeFlushingMs:         NewDiskStatsParamGrowing(),
		TimeSpentIOMs:          NewDiskStatsParamGrowing(),
		WeightedTimeSpentIOMs:  NewDiskStatsParamGrowing(),
		// Instantaneous values are empty by default
		IOsInProgress: NewDiskStatsParam(NewDiskStatsParamTimestamped(uint64(0), timestamp)),
	}
}

// ConvertDiskStatsToCache converts a DiskStats (from parser) to DiskStatsCache (for cache)
func ConvertDiskStatsToCache(ds DiskStats) (*DiskStatsCache, error) {
	cache := NewDiskStatsCache(ds.DeviceName)

	// Convert incrementing counters from uint64 to DiskStatsParamGrowing
	// Convert instantaneous values from uint64 to DiskStatsParam
	cache.IOsInProgress = NewDiskStatsParam(NewDiskStatsParamTimestamped(ds.IOsInProgress, ds.Timestamp))

	return cache, errors.Join(
		cache.ReadIOs.AddValue(NewDiskStatsParamTimestamped(ds.ReadIOs, ds.Timestamp)),
		cache.ReadsMerged.AddValue(NewDiskStatsParamTimestamped(ds.ReadsMerged, ds.Timestamp)),
		cache.SectorsRead.AddValue(NewDiskStatsParamTimestamped(ds.SectorsRead, ds.Timestamp)),
		cache.TimeReadingMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeReadingMs, ds.Timestamp)),
		cache.WriteIOs.AddValue(NewDiskStatsParamTimestamped(ds.WriteIOs, ds.Timestamp)),
		cache.WritesMerged.AddValue(NewDiskStatsParamTimestamped(ds.WritesMerged, ds.Timestamp)),
		cache.SectorsWritten.AddValue(NewDiskStatsParamTimestamped(ds.SectorsWritten, ds.Timestamp)),
		cache.TimeWritingMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeWritingMs, ds.Timestamp)),
		cache.TimeSpentIOMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeSpentIOMs, ds.Timestamp)),
		cache.WeightedTimeSpentIOMs.AddValue(NewDiskStatsParamTimestamped(ds.WeightedTimeSpentIOMs, ds.Timestamp)),
		cache.DiscardsCompleted.AddValue(NewDiskStatsParamTimestamped(ds.DiscardsCompleted, ds.Timestamp)),
		cache.DiscardsMerged.AddValue(NewDiskStatsParamTimestamped(ds.DiscardsMerged, ds.Timestamp)),
		cache.SectorsDiscarded.AddValue(NewDiskStatsParamTimestamped(ds.SectorsDiscarded, ds.Timestamp)),
		cache.TimeDiscardingMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeDiscardingMs, ds.Timestamp)),
		cache.FlushRequestsCompleted.AddValue(NewDiskStatsParamTimestamped(ds.FlushRequestsCompleted, ds.Timestamp)),
		cache.TimeFlushingMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeFlushingMs, ds.Timestamp)),
	)
}

// UpdateFromDiskStats updates the cache with new values from DiskStats
func (c *DiskStatsCache) UpdateFromDiskStats(ds DiskStats) error {
	// Update incrementing counters with DiskStatsParamGrowing
	// Update instantaneous values with DiskStatsParam using MergeWith to preserve stableSince when value is unchanged
	c.IOsInProgress = c.IOsInProgress.MergeWith(NewDiskStatsParam(NewDiskStatsParamTimestamped(ds.IOsInProgress, ds.Timestamp)))

	return errors.Join(
		c.ReadIOs.AddValue(NewDiskStatsParamTimestamped(ds.ReadIOs, ds.Timestamp)),
		c.ReadsMerged.AddValue(NewDiskStatsParamTimestamped(ds.ReadsMerged, ds.Timestamp)),
		c.SectorsRead.AddValue(NewDiskStatsParamTimestamped(ds.SectorsRead, ds.Timestamp)),
		c.TimeReadingMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeReadingMs, ds.Timestamp)),
		c.WriteIOs.AddValue(NewDiskStatsParamTimestamped(ds.WriteIOs, ds.Timestamp)),
		c.WritesMerged.AddValue(NewDiskStatsParamTimestamped(ds.WritesMerged, ds.Timestamp)),
		c.SectorsWritten.AddValue(NewDiskStatsParamTimestamped(ds.SectorsWritten, ds.Timestamp)),
		c.TimeWritingMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeWritingMs, ds.Timestamp)),
		c.TimeSpentIOMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeSpentIOMs, ds.Timestamp)),
		c.WeightedTimeSpentIOMs.AddValue(NewDiskStatsParamTimestamped(ds.WeightedTimeSpentIOMs, ds.Timestamp)),
		c.DiscardsCompleted.AddValue(NewDiskStatsParamTimestamped(ds.DiscardsCompleted, ds.Timestamp)),
		c.DiscardsMerged.AddValue(NewDiskStatsParamTimestamped(ds.DiscardsMerged, ds.Timestamp)),
		c.SectorsDiscarded.AddValue(NewDiskStatsParamTimestamped(ds.SectorsDiscarded, ds.Timestamp)),
		c.TimeDiscardingMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeDiscardingMs, ds.Timestamp)),
		c.FlushRequestsCompleted.AddValue(NewDiskStatsParamTimestamped(ds.FlushRequestsCompleted, ds.Timestamp)),
		c.TimeFlushingMs.AddValue(NewDiskStatsParamTimestamped(ds.TimeFlushingMs, ds.Timestamp)),
	)
}

// Clone returns a deep copy, including the counter histories, that shares
// nothing with c. Nil-safe.
func (c *DiskStatsCache) Clone() *DiskStatsCache {
	if c == nil {
		return nil
	}
	clone := *c
	for _, field := range []**DiskStatsParamGrowing{
		&clone.ReadIOs, &clone.ReadsMerged, &clone.SectorsRead, &clone.TimeReadingMs,
		&clone.WriteIOs, &clone.WritesMerged, &clone.SectorsWritten, &clone.TimeWritingMs,
		&clone.DiscardsCompleted, &clone.DiscardsMerged, &clone.SectorsDiscarded, &clone.TimeDiscardingMs,
		&clone.FlushRequestsCompleted, &clone.TimeFlushingMs,
		&clone.TimeSpentIOMs, &clone.WeightedTimeSpentIOMs,
	} {
		*field = (*field).Clone()
	}
	return &clone
}

// HasErrors returns true if the disk has potential issues in the cache
func (c DiskStatsCache) HasErrors() bool {
	return c.IOsInProgressStuck()
}

// IOsInProgressStuck returns true if IOs are stuck in the cache
func (c DiskStatsCache) IOsInProgressStuck() bool {
	return c.IOsInProgress.Value() > 100 && c.TimeSpentIOMs.Value() > 10000
}

// GetErrorReason returns a description of I/O issues if any in the cache
func (c DiskStatsCache) GetErrorReason() string {
	issues := []string{}

	if c.IOsInProgressStuck() {
		issues = append(issues, fmt.Sprintf("possible I/O queue freeze (in_progress=%d, time=%dms)", c.IOsInProgress.Value(), c.TimeSpentIOMs.Value()))
	}

	if len(issues) == 0 {
		return ""
	}
	return strings.Join(issues, ", ")
}

// Equal checks if two DiskStatsCache are equal
func (c DiskStatsCache) Equal(other DiskStatsCache) bool {
	return c.DeviceName == other.DeviceName &&
		c.ReadIOs.Value() == other.ReadIOs.Value() &&
		c.ReadsMerged.Value() == other.ReadsMerged.Value() &&
		c.SectorsRead.Value() == other.SectorsRead.Value() &&
		c.TimeReadingMs.Value() == other.TimeReadingMs.Value() &&
		c.WriteIOs.Value() == other.WriteIOs.Value() &&
		c.WritesMerged.Value() == other.WritesMerged.Value() &&
		c.SectorsWritten.Value() == other.SectorsWritten.Value() &&
		c.TimeWritingMs.Value() == other.TimeWritingMs.Value() &&
		c.IOsInProgress.Value() == other.IOsInProgress.Value() &&
		c.TimeSpentIOMs.Value() == other.TimeSpentIOMs.Value() &&
		c.WeightedTimeSpentIOMs.Value() == other.WeightedTimeSpentIOMs.Value() &&
		c.DiscardsCompleted.Value() == other.DiscardsCompleted.Value() &&
		c.DiscardsMerged.Value() == other.DiscardsMerged.Value() &&
		c.SectorsDiscarded.Value() == other.SectorsDiscarded.Value() &&
		c.TimeDiscardingMs.Value() == other.TimeDiscardingMs.Value() &&
		c.FlushRequestsCompleted.Value() == other.FlushRequestsCompleted.Value() &&
		c.TimeFlushingMs.Value() == other.TimeFlushingMs.Value()
}

// ErrorDuration calculates how long errors have been present (if any) in the cache
func (c DiskStatsCache) ErrorDuration(now time.Time) time.Duration {
	if !c.HasErrors() {
		return 0
	}
	// Use the timestamp from any stat since they're all collected at the same time
	return now.Sub(c.ReadIOs.Timestamp())
}
