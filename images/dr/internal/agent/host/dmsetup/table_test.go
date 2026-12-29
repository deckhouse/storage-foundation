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

import "testing"

func TestParseSnapshotStatus(t *testing.T) {
	for _, tc := range []struct {
		in       string
		want     SnapshotUsage
		complete bool
		wantErr  bool
	}{
		{in: "0 2097152 snapshot 65808/2129920 272", want: SnapshotUsage{AllocatedSectors: 65808, TotalSectors: 2129920, MetadataSectors: 272}},
		{in: "0 2097152 snapshot-merge 16/2129920 16", want: SnapshotUsage{AllocatedSectors: 16, TotalSectors: 2129920, MetadataSectors: 16}, complete: true},
		{in: "0 2097152 snapshot Invalid", want: SnapshotUsage{Invalid: true}},
		{in: "0 2097152 snapshot-merge Merge failed", want: SnapshotUsage{Invalid: true}},
		{in: "0 2097152 linear", wantErr: true},
		{in: "0 2097152 snapshot 1x/2", wantErr: true},
	} {
		got, err := parseSnapshotStatus(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseSnapshotStatus(%q) error = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if err != nil {
			continue
		}
		if got != tc.want {
			t.Errorf("parseSnapshotStatus(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
		if !got.Invalid && got.MergeComplete() != tc.complete {
			t.Errorf("parseSnapshotStatus(%q).MergeComplete() = %v, want %v", tc.in, got.MergeComplete(), tc.complete)
		}
	}
}

func TestTables(t *testing.T) {
	if got, want := SnapshotTable(2097152, "/dev/a", "/dev/c"), Table("0 2097152 snapshot /dev/a /dev/c P 8"); got != want {
		t.Errorf("SnapshotTable() = %q, want %q", got, want)
	}
	if got, want := SnapshotMergeTable(2097152, "/dev/a", "/dev/c"), Table("0 2097152 snapshot-merge /dev/a /dev/c P 8"); got != want {
		t.Errorf("SnapshotMergeTable() = %q, want %q", got, want)
	}
	if got, want := SnapshotOriginTable(2097152, "/dev/a"), Table("0 2097152 snapshot-origin /dev/a"); got != want {
		t.Errorf("SnapshotOriginTable() = %q, want %q", got, want)
	}
	if got, want := LinearTable(65536, "/dev/s", 2048), Table("0 65536 linear /dev/s 2048"); got != want {
		t.Errorf("LinearTable() = %q, want %q", got, want)
	}
}

func TestParseTableTarget(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    Target
		wantErr bool
	}{
		{in: "0 65536 linear 253:3 2048", want: targetLinear},
		{in: "0 2097152 snapshot-origin 253:4", want: TargetSnapshotOrigin},
		{in: "0 2097152 snapshot 253:4 253:5 P 8", want: targetSnapshot},
		{in: "0 2097152 snapshot-merge 253:4 253:5 P 8", want: TargetSnapshotMerge},
		{in: "0 2097152", wantErr: true},
		{in: "0 1024 linear 253:3 0\n1024 1024 linear 253:4 0", wantErr: true},
	} {
		got, err := parseTableTarget(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("parseTableTarget(%q) = %q, %v; want %q, wantErr %v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestParseInfo(t *testing.T) {
	for out, want := range map[string]deviceInfo{
		"Name:              r-data\nState:             ACTIVE\nRead Ahead:        256\nTables present:    LIVE\nOpen count:        1\n": {liveTable: true},
		"Name:              r-data\nState:             SUSPENDED\nTables present:    LIVE & INACTIVE\n":                                 {suspended: true, liveTable: true},
		"Name:              r-data\nState:             SUSPENDED (READ-ONLY)\nTables present:    INACTIVE\n":                            {suspended: true},
		"Name:              r-data\nState:             ACTIVE\nTables present:    None\n":                                               {},
	} {
		if got := *parseInfo(out); got != want {
			t.Errorf("parseInfo(%q) = %+v, want %+v", out, got, want)
		}
	}
}
