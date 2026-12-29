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
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/execx"
	"github.com/deckhouse/storage-foundation/images/dr/internal/sizing"
)

const (
	// SnapshotChunkSectors is the chunk size of resync snapshots.
	SnapshotChunkSectors = sizing.ChunkSectors

	targetLinear         Target = "linear"
	targetSnapshot       Target = "snapshot"
	TargetSnapshotOrigin Target = "snapshot-origin"
	TargetSnapshotMerge  Target = "snapshot-merge"
)

type Table string

type Target string

type SnapshotUsage struct {
	Invalid                        bool
	AllocatedSectors, TotalSectors uint64
	MetadataSectors                uint64
}

// MergeComplete reports whether a snapshot-merge has nothing left to merge.
func (u SnapshotUsage) MergeComplete() bool { return u.AllocatedSectors == u.MetadataSectors }

// TableTarget returns the target of a single-target device, or "" if the device does not exist.
func (t *Tool) TableTarget(ctx context.Context, name string) (Target, error) {
	table, err := t.readTable(ctx, name)
	if err != nil || table == "" {
		return "", err
	}
	return parseTableTarget(table)
}

// SnapshotStatus returns the status of a snapshot or snapshot-merge device, or nil if the device does not exist.
func (t *Tool) SnapshotStatus(ctx context.Context, name string) (*SnapshotUsage, error) {
	status, err := t.query(ctx, "status", name)
	if err != nil || status == "" {
		return nil, err
	}
	u, err := parseSnapshotStatus(status)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// SwapTable replaces the table of a live device.
func (t *Tool) SwapTable(ctx context.Context, name string, table Table) error {
	return t.WhileSuspended(ctx, name, func() error { return t.Reload(ctx, name, table) })
}

// WhileSuspended runs fn with the device suspended. Once suspended, the device is resumed whatever fn returns and
// even if ctx is done.
func (t *Tool) WhileSuspended(ctx context.Context, name string, fn func() error) (err error) {
	if err := t.Suspend(ctx, name); err != nil {
		return errors.Join(err, t.ResumeIfSuspended(context.WithoutCancel(ctx), name))
	}
	defer func() { err = errors.Join(err, t.Resume(context.WithoutCancel(ctx), name)) }()
	return fn()
}

func (t *Tool) Suspend(ctx context.Context, name string) error {
	return t.run(ctx, ExecTimeout, "suspend", "--nolockfs", name)
}

func (t *Tool) Resume(ctx context.Context, name string) error {
	return t.run(ctx, ExecTimeout, append([]string{"resume", name}, noUdev()...)...)
}

// Reload loads the inactive table of a device; the next resume makes it live.
func (t *Tool) Reload(ctx context.Context, name string, table Table) error {
	return t.run(ctx, ExecTimeout, "reload", name, "--table", string(table))
}

func LinearTable(sectors uint64, dev string, offset uint64) Table {
	return Table(fmt.Sprintf("0 %d %s %s %d", sectors, targetLinear, dev, offset))
}

func SnapshotOriginTable(sectors uint64, origin string) Table {
	return Table(fmt.Sprintf("0 %d %s %s", sectors, TargetSnapshotOrigin, origin))
}

func SnapshotTable(sectors uint64, origin, cow string) Table {
	return Table(fmt.Sprintf("0 %d %s %s %s P %d", sectors, targetSnapshot, origin, cow, SnapshotChunkSectors))
}

func SnapshotMergeTable(sectors uint64, origin, cow string) Table {
	return Table(fmt.Sprintf("0 %d %s %s %s P %d", sectors, TargetSnapshotMerge, origin, cow, SnapshotChunkSectors))
}

func (t *Tool) readTable(ctx context.Context, name string) (string, error) {
	return t.query(ctx, "table", name)
}

func (t *Tool) query(ctx context.Context, cmd, name string) (string, error) {
	out, err := t.output(ctx, ExecTimeout, cmd, name)
	if err != nil {
		if isNoDevice(string(out)) {
			return "", nil
		}
		return "", execx.WithOutput(fmt.Errorf("dmsetup %s %q: %w", cmd, name, err), out)
	}
	return strings.TrimSpace(string(out)), nil
}

func isNoDevice(out string) bool {
	return strings.Contains(out, "No such device or address") || strings.Contains(out, "Device does not exist")
}

// parseTableTarget parses "<start> <length> <target> <args...>".
func parseTableTarget(table string) (Target, error) {
	if strings.Contains(table, "\n") {
		return "", fmt.Errorf("not a single-target table: %q", table)
	}
	f := strings.Fields(table)
	if len(f) < 3 {
		return "", fmt.Errorf("short table: %q", table)
	}
	return Target(f[2]), nil
}

// parseSnapshotStatus parses "0 2097152 snapshot 65808/2129920 272" (or snapshot-merge).
func parseSnapshotStatus(status string) (SnapshotUsage, error) {
	f := strings.Fields(status)
	if len(f) < 4 || (Target(f[2]) != targetSnapshot && Target(f[2]) != TargetSnapshotMerge) {
		return SnapshotUsage{}, fmt.Errorf("not a snapshot status: %q", status)
	}
	if f[3] == "Invalid" || f[3] == "Merge" && len(f) > 4 && f[4] == "failed" {
		return SnapshotUsage{Invalid: true}, nil
	}
	if len(f) < 5 {
		return SnapshotUsage{}, fmt.Errorf("short snapshot status: %q", status)
	}
	alloc, total, ok := strings.Cut(f[3], "/")
	if !ok {
		return SnapshotUsage{}, fmt.Errorf("bad snapshot usage in %q", status)
	}
	var u SnapshotUsage
	var err error
	if u.AllocatedSectors, err = strconv.ParseUint(alloc, 10, 64); err != nil {
		return SnapshotUsage{}, fmt.Errorf("bad allocated sectors in %q: %w", status, err)
	}
	if u.TotalSectors, err = strconv.ParseUint(total, 10, 64); err != nil {
		return SnapshotUsage{}, fmt.Errorf("bad total sectors in %q: %w", status, err)
	}
	if u.MetadataSectors, err = strconv.ParseUint(f[4], 10, 64); err != nil {
		return SnapshotUsage{}, fmt.Errorf("bad metadata sectors in %q: %w", status, err)
	}
	return u, nil
}
