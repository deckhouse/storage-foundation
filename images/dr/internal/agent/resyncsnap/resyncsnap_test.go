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

package resyncsnap

import "testing"

func TestLayoutAreasDoNotOverlap(t *testing.T) {
	l := Layout{Name: "r", DataDevice: "/dev/d", MetaDevice: "/dev/m", SnapshotDevice: "/dev/s", DataSectors: 2097152, MetaSectors: 65536}
	end := map[string]uint64{}
	for _, a := range l.areas() {
		if a.offset != end[a.device] {
			t.Errorf("area %s starts at %d, want %d", a.name, a.offset, end[a.device])
		}
		end[a.device] = a.offset + a.sectors
	}
	if end["/dev/m"] != l.MetaSectors {
		t.Errorf("the metadata area ends at %d, want %d", end["/dev/m"], l.MetaSectors)
	}
	if end["/dev/s"] != l.SnapshotSectors() {
		t.Errorf("areas end at %d, SnapshotSectors() = %d", end["/dev/s"], l.SnapshotSectors())
	}
	if l.DataLayer() != "/dev/mapper/r-data" || l.MetaLayer() != "/dev/mapper/r-meta" {
		t.Errorf("layers = %s, %s", l.DataLayer(), l.MetaLayer())
	}
}
