/*
Copyright 2026 Flant JSC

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

package sizing

import "testing"

func TestTheStoreHoldsAFullResync(t *testing.T) {
	for _, origin := range []uint64{8, 65536, 2097152, 2 << 30} {
		got := CowSectors(origin)
		chunks := origin / 8
		if got < origin+(chunks*16)/512 {
			t.Errorf("CowSectors(%d) = %d, too small for a full resync", origin, got)
		}
	}
}
