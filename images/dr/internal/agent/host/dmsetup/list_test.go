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

package dmsetup

import (
	"context"
	"testing"
)

func TestParseDevices(t *testing.T) {
	devs := parseDevices("r-data:L--w\nr-meta:L-sw\nr-data-snap:-I-w\n")
	if len(devs) != 3 {
		t.Fatalf("devices = %v", devs)
	}
	if d := devs["r-data"]; !d.liveTable || d.suspended {
		t.Errorf("r-data = %+v", d)
	}
	if d := devs["r-meta"]; !d.liveTable || !d.suspended {
		t.Errorf("r-meta = %+v", d)
	}
	if d := devs["r-data-snap"]; d.liveTable || d.suspended {
		t.Errorf("r-data-snap = %+v", d)
	}
	if devs := parseDevices("No devices found\n"); len(devs) != 0 {
		t.Errorf("no devices = %v", devs)
	}
}

func TestReadTables(t *testing.T) {
	tool := &Tool{Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
		switch args[0] {
		case "table":
			return []byte("r-data: 0 2048 snapshot-origin 253:3\nr-data-snap: 0 2048 snapshot 253:3 253:5 P 8\nr-meta: 0 64 linear 253:1 0\n"), nil
		case "status":
			return []byte("r-data: 0 2048 snapshot-origin \nr-data-snap: 0 2048 snapshot 16/100 16\nr-meta: 0 64 linear \n"), nil
		}
		t.Fatalf("unexpected dmsetup %v", args)
		return nil, nil
	}}
	tables, err := tool.ReadTables(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if target, err := tables.Target("r-data"); err != nil || target != TargetSnapshotOrigin {
		t.Errorf("r-data target = %q %v", target, err)
	}
	if target, err := tables.Target("gone"); err != nil || target != "" {
		t.Errorf("gone target = %q %v", target, err)
	}
	if n, ok := tables.Sectors("r-data"); !ok || n != 2048 {
		t.Errorf("r-data sectors = %d %v", n, ok)
	}
	if _, ok := tables.Sectors("gone"); ok {
		t.Error("a device that is gone has sectors")
	}
	u, err := tables.SnapshotStatus("r-data-snap")
	if err != nil || u == nil || u.AllocatedSectors != 16 || u.TotalSectors != 100 || u.Invalid {
		t.Errorf("r-data-snap status = %+v %v", u, err)
	}
	if u, err := tables.SnapshotStatus("gone"); err != nil || u != nil {
		t.Errorf("gone status = %+v %v", u, err)
	}
}
