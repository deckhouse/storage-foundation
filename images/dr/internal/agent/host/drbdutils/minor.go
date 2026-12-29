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
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

const (
	minDeviceMinor = 50000     // above LINSTOR range
	maxDeviceMinor = 1<<20 - 1 // 2^20 = 1048575

	// drbdMajor is the block-device major number of DRBD devices.
	drbdMajor = 147
)

var (
	errNewMinorNoFreeMinor = errors.New("no free device minor available")
)

// ExecuteNewAutoMinor creates a new DRBD device/volume with auto-allocated minor.
// Returns the allocated minor number on success.
func (t *Tool) ExecuteNewAutoMinor(ctx context.Context, resource string, volume uint) (uint, error) {
	t.minorMu.Lock()
	defer t.minorMu.Unlock()

	usedMinors, err := t.readUsedMinors()
	if err != nil {
		return 0, fmt.Errorf("reading used minors from sysfs: %w", err)
	}
	minor := firstFreeMinor(usedMinors)
	if minor > maxDeviceMinor {
		return 0, errNewMinorNoFreeMinor
	}
	if err := t.executeNewMinor(ctx, resource, minor, volume); err != nil {
		return 0, err
	}
	return minor, nil
}

// executeNewMinor creates a new DRBD device/volume within a resource.
func (t *Tool) executeNewMinor(ctx context.Context, resource string, minor uint, volume uint) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, newMinorArgs(resource, minor, volume), nil)
	return err
}

func newMinorArgs(resource string, minor uint, volume uint) []string {
	return []string{
		"new-minor", resource,
		strconv.FormatUint(uint64(minor), 10),
		strconv.FormatUint(uint64(volume), 10),
	}
}

// readUsedMinors returns the minors DRBD holds.
func (t *Tool) readUsedMinors() ([]uint, error) {
	minors, err := readMinorsFromDir(t.SysBlockPath, "drbd", false)
	if err != nil {
		return nil, err
	}

	bdiMinors, err := readMinorsFromDir(t.SysBDIPath, strconv.Itoa(drbdMajor)+":", true)
	if err != nil {
		return nil, err
	}

	minors = append(minors, bdiMinors...)
	slices.Sort(minors)
	return slices.Compact(minors), nil
}

// readMinorsFromDir returns the minor numbers of the entries of dir named
// prefix followed by a decimal number.
// When optional is true, a missing directory yields no minors rather than an
// error.
func readMinorsFromDir(dir string, prefix string, optional bool) ([]uint, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}

	var minors []uint
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(suffix, 10, 64)
		if err != nil {
			continue
		}
		minors = append(minors, uint(n))
	}

	return minors, nil
}

// firstFreeMinor returns the minor to start allocating from.
func firstFreeMinor(usedMinors []uint) uint {
	i, _ := slices.BinarySearch(usedMinors, minDeviceMinor)
	usedMinors = usedMinors[i:]
	if len(usedMinors) == 0 {
		return minDeviceMinor
	}

	next := usedMinors[len(usedMinors)-1] + 1
	if next <= maxDeviceMinor {
		return next
	}

	// If wrapped past the maximum, scan from minDeviceMinor to find the first gap.
	next = minDeviceMinor
	for _, m := range usedMinors {
		if m > next {
			break
		} else if m == next {
			next++
		}
	}
	return next
}
