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

package drbdutils

import (
	"os"
	"slices"
	"testing"
)

func sysfsTool(sysBlock, sysBDI string) *Tool {
	return &Tool{SysBlockPath: sysBlock, SysBDIPath: sysBDI}
}

func TestReadUsedMinors(t *testing.T) {
	sysBlock, sysBDI := t.TempDir(), t.TempDir()
	tool := sysfsTool(sysBlock, sysBDI)

	for _, name := range []string{
		"drbd0", "drbd7", "drbd12",
		"sda", "dm-0", "drbd", "drbdfoo",
	} {
		if err := os.Mkdir(sysBlock+"/"+name, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{
		"147:7",
		"147:20",
		"252:0", "7:1", "1470:5", "147:x",
	} {
		if err := os.Mkdir(sysBDI+"/"+name, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	got, err := tool.readUsedMinors()
	if err != nil {
		t.Fatalf("readUsedMinors() unexpected error: %v", err)
	}

	want := []uint{0, 7, 12, 20}
	if !slices.Equal(got, want) {
		t.Errorf("readUsedMinors() = %v, want %v", got, want)
	}
}

func TestReadUsedMinorsToleratesMissingBDIDir(t *testing.T) {
	sysBlock := t.TempDir()
	tool := sysfsTool(sysBlock, sysBlock+"/does-not-exist")

	if err := os.Mkdir(sysBlock+"/drbd3", 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := tool.readUsedMinors()
	if err != nil {
		t.Fatalf("readUsedMinors() unexpected error: %v", err)
	}
	if want := []uint{3}; !slices.Equal(got, want) {
		t.Errorf("readUsedMinors() = %v, want %v", got, want)
	}
}

func TestReadUsedMinorsFailsOnMissingSysBlock(t *testing.T) {
	tool := sysfsTool(t.TempDir()+"/does-not-exist", t.TempDir())

	if _, err := tool.readUsedMinors(); err == nil {
		t.Fatal("readUsedMinors() error = nil, want error")
	}
}

func TestFirstFreeMinor(t *testing.T) {
	var allMinors []uint
	for m := uint(minDeviceMinor); m <= maxDeviceMinor; m++ {
		allMinors = append(allMinors, m)
	}

	tests := []struct {
		name       string
		usedMinors []uint
		want       uint
	}{
		{
			name:       "nothing used",
			usedMinors: nil,
			want:       minDeviceMinor,
		},
		{
			name:       "minors below the range are not ours to count",
			usedMinors: []uint{0, 1000, 49999},
			want:       minDeviceMinor,
		},
		{
			name:       "one past the highest used",
			usedMinors: []uint{1000, minDeviceMinor, minDeviceMinor + 1, minDeviceMinor + 7},
			want:       minDeviceMinor + 8,
		},
		{
			name:       "gaps below the highest are skipped",
			usedMinors: []uint{minDeviceMinor, minDeviceMinor + 5},
			want:       minDeviceMinor + 6,
		},
		{
			name:       "wraps to the lowest free minor",
			usedMinors: []uint{minDeviceMinor, minDeviceMinor + 2, maxDeviceMinor},
			want:       minDeviceMinor + 1,
		},
		{
			name:       "wraps when only the top is used",
			usedMinors: []uint{maxDeviceMinor},
			want:       minDeviceMinor,
		},
		{
			name:       "everything used",
			usedMinors: allMinors,
			want:       maxDeviceMinor + 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := firstFreeMinor(tt.usedMinors); got != tt.want {
				t.Errorf("firstFreeMinor() = %d, want %d", got, tt.want)
			}
		})
	}
}
