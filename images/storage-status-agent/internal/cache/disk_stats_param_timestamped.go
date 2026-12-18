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

type DiskStatsParamTimestamped struct {
	value     uint64
	timestamp time.Time
}

// NewDiskStatsParamTimestamped creates a new DiskStatsParamTimestamped with the given value and timestamp
func NewDiskStatsParamTimestamped(value uint64, timestamp time.Time) DiskStatsParamTimestamped {
	return DiskStatsParamTimestamped{
		value:     value,
		timestamp: timestamp,
	}
}

// Value returns the stored value
func (d DiskStatsParamTimestamped) Value() uint64 {
	return d.value
}

// Timestamp returns the stored timestamp
func (d DiskStatsParamTimestamped) Timestamp() time.Time {
	return d.timestamp
}
