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
	"time"
)

type DiskStatsParam struct {
	timestamped      DiskStatsParamTimestamped
	firstObserveTime time.Time
}

// MarshalJSON implements json.Marshaler for DiskStatsParam
func (p DiskStatsParam) MarshalJSON() ([]byte, error) {
	type DiskStatsParamJSON struct {
		Value          uint64    `json:"value"`
		Timestamp      time.Time `json:"timestamp"`
		StableSince    time.Time `json:"stableSince"`
		StableDuration string    `json:"stableDuration"`
	}

	duration := p.timestamped.Timestamp().Sub(p.firstObserveTime)
	jsonData := DiskStatsParamJSON{
		Value:          p.timestamped.Value(),
		Timestamp:      p.timestamped.Timestamp(),
		StableSince:    p.firstObserveTime,
		StableDuration: duration.Round(time.Millisecond).String(),
	}

	return json.Marshal(jsonData)
}

// String returns a string representation showing the value and observation duration
func (p DiskStatsParam) String() string {
	duration := p.timestamped.Timestamp().Sub(p.firstObserveTime)
	return fmt.Sprintf("%v (stable for %v)", p.timestamped.Value(), duration.Round(time.Second))
}

// MergeWith merges another DiskStatsParam into this one
// If the value is the same, it preserves the older firstObserveTime and updates lastObserveTime
// If the value is different, it's a new observation so both times are updated to the new observation time
func (p DiskStatsParam) MergeWith(other DiskStatsParam) DiskStatsParam {
	if p.timestamped.Value() == other.timestamped.Value() {
		// Same value, keep the older firstObserveTime and update lastObserveTime
		firstObserveTime := p.firstObserveTime
		if other.firstObserveTime.Before(firstObserveTime) {
			firstObserveTime = other.firstObserveTime
		}
		return DiskStatsParam{
			timestamped:      other.timestamped,
			firstObserveTime: firstObserveTime,
		}
	}
	// Different value, this is a new observation - use the new stats as-is
	return other
}
