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
	"time"
)

// CounterChange represents the change in a counter value over a time interval
type CounterChange struct {
	StartValue uint64    // Value at the start of the interval
	EndValue   uint64    // Value at the end of the interval
	StartTime  time.Time // Timestamp of the start value
	EndTime    time.Time // Timestamp of the end value
}

// Change returns the delta between StartValue and EndValue
// Handles wraparound for counters that overflow
func (c CounterChange) Change() uint64 {
	return CalculateChange(c.StartValue, c.EndValue)
}

// ActualInterval returns the actual time span between StartTime and EndTime
func (c CounterChange) ActualInterval() time.Duration {
	return c.EndTime.Sub(c.StartTime)
}

// DiskStats represents I/O statistics for a disk device from /proc/diskstats
// See https://www.kernel.org/doc/Documentation/ABI/testing/procfs-diskstats
// Fields are as reported in the kernel source

type DiskStats struct {
	// Device name (field 2)
	DeviceName string `json:"deviceName"`

	// Timestamp when these stats were collected
	Timestamp time.Time `json:"timestamp"`

	// Read I/Os completed (field 3)
	ReadIOs uint64 `json:"readIOs"`

	// Reads merged (field 4)
	ReadsMerged uint64 `json:"readsMerged"`

	// Sectors read (field 5)
	SectorsRead uint64 `json:"sectorsRead"`

	// Time spent reading (milliseconds) (field 6)
	TimeReadingMs uint64 `json:"timeReadingMs"`

	// Write I/Os completed (field 7)
	WriteIOs uint64 `json:"writeIOs"`

	// Writes merged (field 8)
	WritesMerged uint64 `json:"writesMerged"`

	// Sectors written (field 9)
	SectorsWritten uint64 `json:"sectorsWritten"`

	// Time spent writing (milliseconds) (field 10)
	TimeWritingMs uint64 `json:"timeWritingMs"`

	// I/Os currently in progress (field 11)
	IOsInProgress uint64 `json:"iosInProgress"`

	// Time spent doing I/Os (milliseconds) (field 12)
	TimeSpentIOMs uint64 `json:"timeSpentIOMs"`

	// Weighted time spent doing I/Os (milliseconds) (field 13)
	WeightedTimeSpentIOMs uint64 `json:"weightedTimeSpentIOMs"`

	// Discards completed successfully (field 10)
	DiscardsCompleted uint64 `json:"discardsCompleted"`

	// Discards merged (field 11)
	DiscardsMerged uint64 `json:"discardsMerged"`

	// Sectors discarded (field 12)
	SectorsDiscarded uint64 `json:"sectorsDiscarded"`

	// Time spent discarding (milliseconds) (field 13)
	TimeDiscardingMs uint64 `json:"timeDiscardingMs"`

	// Flush requests completed successfully (field 14)
	FlushRequestsCompleted uint64 `json:"flushRequestsCompleted"`

	// Time spent flushing (milliseconds) (field 15)
	TimeFlushingMs uint64 `json:"timeFlushingMs"`
}

// Equal checks if two DiskStats are equal
func (ds DiskStats) Equal(other DiskStats) bool {
	return ds.DeviceName == other.DeviceName &&
		ds.ReadIOs == other.ReadIOs &&
		ds.ReadsMerged == other.ReadsMerged &&
		ds.SectorsRead == other.SectorsRead &&
		ds.TimeReadingMs == other.TimeReadingMs &&
		ds.WriteIOs == other.WriteIOs &&
		ds.WritesMerged == other.WritesMerged &&
		ds.SectorsWritten == other.SectorsWritten &&
		ds.TimeWritingMs == other.TimeWritingMs &&
		ds.IOsInProgress == other.IOsInProgress &&
		ds.TimeSpentIOMs == other.TimeSpentIOMs &&
		ds.WeightedTimeSpentIOMs == other.WeightedTimeSpentIOMs &&
		ds.DiscardsCompleted == other.DiscardsCompleted &&
		ds.DiscardsMerged == other.DiscardsMerged &&
		ds.SectorsDiscarded == other.SectorsDiscarded &&
		ds.TimeDiscardingMs == other.TimeDiscardingMs &&
		ds.FlushRequestsCompleted == other.FlushRequestsCompleted &&
		ds.TimeFlushingMs == other.TimeFlushingMs
}
