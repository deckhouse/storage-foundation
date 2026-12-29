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

// Package resyncsnap keeps a disaster recovery replica restorable during a
// resync via device mapper snapshots.
//
// Layout on the node:
//
//	<name>-data      data layer DRBD attaches to
//	<name>-meta      DRBD metadata layer
//	<name>-meta-area DRBD meta area of the service device
//	<name>-cowd      copy-on-write area for the data
//	<name>-cowm      copy-on-write area for the metadata
//	<name>-data-snap, <name>-meta-snap   the snapshots while armed
//
// While armed:
//
//	[<name>-data] --origin--> [data device] <--origin-- [<name>-data-snap] --cow--> [<name>-cowd]
//
//	[<name>-meta] --origin--> [<name>-meta-area] <--origin-- [<name>-meta-snap] --cow--> [<name>-cowm]
package resyncsnap

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/cowstore"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/dmsetup"
	"github.com/deckhouse/storage-foundation/images/dr/internal/sizing"
)

const (
	StateIdle    State = "Idle"
	StateArmed   State = "Armed"
	StateMerging State = "Merging"
	// StateInvalid means a snapshot failed or lost
	StateInvalid State = "Invalid"

	// Suffixes of the dm devices of a layout.
	suffixData     = "data"
	suffixMeta     = "meta"
	suffixMetaArea = "meta-area"
	suffixCowData  = "cowd"
	suffixCowMeta  = "cowm"
	suffixSnap     = "-snap"
)

// State of the resync protection.
type State string

type area struct {
	name            string
	device          string
	offset, sectors uint64
}

type layer struct {
	name, snap  string
	origin, cow string
	sectors     uint64
}

//go:generate go tool mockgen -typed -package resyncsnap -self_package github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap -copyright_file ../../../../../hack/boilerplate.txt -write_source_comment -destination=cowheaders_mock_test.go -source=$GOFILE

type cowHeaders interface {
	Valid(dev string) (bool, error)
	Wipe(dev string) error
}

// Layout places the metadata on the metadata device and the two copy-on-write areas on the snapshot device.
//
//	metadata device: [ meta-area ]
//	snapshot device: [ cowd | cowm ]
type Layout struct {
	Name           string // base name of the dm devices
	DataDevice     string
	MetaDevice     string
	SnapshotDevice string
	DataSectors    uint64
	MetaSectors    uint64
}

// Manager drives the dm devices of one layout.
type Manager struct {
	Layout Layout

	dm *dmsetup.Tool
	// headers of the copy-on-write areas
	headers cowHeaders
}

// SnapshotSectors is the minimal size of the snapshot device for this layout.
func (l Layout) SnapshotSectors() uint64 {
	return sizing.CowSectors(l.DataSectors) +
		sizing.CowSectors(l.MetaSectors)
}

// DataLayer is the data device DRBD attaches to.
func (l Layout) DataLayer() string { return l.devPath(suffixData) }

// MetaLayer is the metadata device DRBD attaches to.
func (l Layout) MetaLayer() string { return l.devPath(suffixMeta) }

func (l Layout) areas() [3]area {
	cowd := sizing.CowSectors(l.DataSectors)
	return [3]area{
		{l.dev(suffixMetaArea), l.MetaDevice, 0, l.MetaSectors},
		{l.dev(suffixCowData), l.SnapshotDevice, 0, cowd},
		{l.dev(suffixCowMeta), l.SnapshotDevice, cowd, sizing.CowSectors(l.MetaSectors)},
	}
}

func (l Layout) dev(suffix string) string { return l.Name + "-" + suffix }

func (l Layout) layers() [2]layer {
	return [2]layer{
		{l.dev(suffixData), l.dev(suffixData + suffixSnap), l.DataDevice, l.devPath(suffixCowData), l.DataSectors},
		{l.dev(suffixMeta), l.dev(suffixMeta + suffixSnap), l.devPath(suffixMetaArea), l.devPath(suffixCowMeta), l.MetaSectors},
	}
}

func (l Layout) devPath(suffix string) string { return dmsetup.DevPath(l.dev(suffix)) }

func NewManager(dm *dmsetup.Tool, l Layout) Manager {
	return Manager{Layout: l, dm: dm, headers: cowstore.Disk{}}
}

// Ensure creates the areas and layers if missing.
func (m Manager) Ensure(ctx context.Context) error {
	l := m.Layout
	if l.MetaSectors == 0 || l.DataSectors == 0 {
		return errors.New("layout without sizes")
	}
	devs, err := m.dm.List(ctx)
	if err != nil {
		return err
	}
	if err := m.resumeSuspended(ctx, devs); err != nil {
		return err
	}
	for _, a := range l.areas() {
		if err := devs.Ensure(ctx, a.name, dmsetup.LinearTable(a.sectors, a.device, a.offset)); err != nil {
			return err
		}
	}
	armed, err := m.persistentSnapshotsPresent()
	if err != nil {
		return err
	}
	for _, ly := range l.layers() {
		table := dmsetup.LinearTable(ly.sectors, ly.origin, 0)
		if armed {
			if err := devs.EnsureSnapshot(ctx, ly.snap, dmsetup.SnapshotTable(ly.sectors, ly.origin, ly.cow)); err != nil {
				return err
			}
			table = dmsetup.SnapshotOriginTable(ly.sectors, ly.origin)
		}
		if err := devs.Ensure(ctx, ly.name, table); err != nil {
			return err
		}
	}
	return nil
}

// Arm starts the snapshots.
func (m Manager) Arm(ctx context.Context) error {
	st, err := m.State(ctx)
	if err != nil {
		return err
	}
	if st == StateArmed {
		return nil
	}
	if st != StateIdle {
		return fmt.Errorf("cannot arm the resync snapshot in state %s", st)
	}
	l := m.Layout
	for _, ly := range l.layers() {
		if err := m.dm.RemoveIfExists(ctx, ly.snap); err != nil {
			return err
		}
		if err := m.headers.Wipe(ly.cow); err != nil {
			return err
		}
	}
	for _, ly := range l.layers() {
		err := m.dm.WhileSuspended(ctx, ly.name, func() error {
			if err := m.dm.CreateTable(ctx, ly.snap, dmsetup.SnapshotTable(ly.sectors, ly.origin, ly.cow)); err != nil {
				return err
			}
			return m.dm.Reload(ctx, ly.name, dmsetup.SnapshotOriginTable(ly.sectors, ly.origin))
		})
		if err != nil {
			for _, ly := range l.layers() {
				err = errors.Join(err, m.headers.Wipe(ly.cow))
			}
			return err
		}
	}
	return nil
}

func (m Manager) State(ctx context.Context) (State, error) {
	t, err := m.dm.ReadTables(ctx)
	if err != nil {
		return "", err
	}
	return m.StateIn(t)
}

func (m Manager) StateIn(t dmsetup.Tables) (State, error) {
	l := m.Layout
	var armed, merging int
	for _, ly := range l.layers() {
		target, err := t.Target(ly.name)
		if err != nil {
			return "", err
		}
		switch target {
		case dmsetup.TargetSnapshotMerge:
			merging++
		case dmsetup.TargetSnapshotOrigin:
			armed++
			u, err := t.SnapshotStatus(ly.snap)
			if err != nil {
				return "", err
			}
			if u == nil || u.Invalid {
				return StateInvalid, nil
			}
		}
	}
	switch {
	case merging > 0:
		return StateMerging, nil
	case armed == len(l.layers()):
		return StateArmed, nil
	case armed > 0:
		return StateInvalid, nil
	}
	return StateIdle, nil
}

// OutgrownIn tells whether the devices under the layers grew past the layers.
func (m Manager) OutgrownIn(t dmsetup.Tables) bool {
	for _, ly := range m.Layout.layers() {
		if n, ok := t.Sectors(ly.name); ok && n < ly.sectors {
			return true
		}
	}
	return false
}

// Release drops the snapshots once the replica is consistent again.
func (m Manager) Release(ctx context.Context) error {
	l := m.Layout
	for _, ly := range l.layers() {
		if err := m.headers.Wipe(ly.cow); err != nil {
			return err
		}
		if err := m.dm.SwapTable(ctx, ly.name, dmsetup.LinearTable(ly.sectors, ly.origin, 0)); err != nil {
			return err
		}
		if err := m.dm.RemoveIfExists(ctx, ly.snap); err != nil {
			return err
		}
	}
	return nil
}

// Rollback merges the snapshots back.
func (m Manager) Rollback(ctx context.Context, poll time.Duration) error {
	st, err := m.State(ctx)
	if err != nil {
		return err
	}
	if st != StateArmed && st != StateMerging {
		return fmt.Errorf("nothing to roll back in state %s", st)
	}
	l := m.Layout
	for _, ly := range l.layers() {
		target, err := m.dm.TableTarget(ctx, ly.name)
		if err != nil {
			return err
		}
		if target == dmsetup.TargetSnapshotMerge {
			if err := m.dm.RemoveIfExists(ctx, ly.snap); err != nil {
				return err
			}
			continue
		}
		if err := m.handOverToMerge(ctx, ly); err != nil {
			return err
		}
	}
	for _, ly := range l.layers() {
		for {
			u, err := m.dm.SnapshotStatus(ctx, ly.name)
			if err != nil {
				return err
			}
			if u == nil {
				return fmt.Errorf("%s is gone while merging", ly.name)
			}
			if u.Invalid {
				return fmt.Errorf("merging %s failed", ly.name)
			}
			if u.MergeComplete() {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(poll):
			}
		}
	}
	for _, ly := range l.layers() {
		if err := m.dm.SwapTable(ctx, ly.name, dmsetup.LinearTable(ly.sectors, ly.origin, 0)); err != nil {
			return err
		}
		if err := m.headers.Wipe(ly.cow); err != nil {
			return err
		}
	}
	return nil
}

func (m Manager) Remove(ctx context.Context) error {
	devs, err := m.dm.List(ctx)
	if err != nil {
		return err
	}
	return m.RemoveIn(ctx, devs)
}

func (m Manager) RemoveIn(ctx context.Context, devs dmsetup.Devices) error {
	if err := m.resumeSuspended(ctx, devs); err != nil {
		return err
	}
	l := m.Layout
	var names []string
	for _, ly := range l.layers() {
		names = append(names, ly.snap, ly.name)
	}
	for _, a := range l.areas() {
		names = append(names, a.name)
	}
	for _, name := range names {
		if err := devs.RemoveIfExists(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

func (m Manager) persistentSnapshotsPresent() (bool, error) {
	for _, ly := range m.Layout.layers() {
		ok, err := m.headers.Valid(ly.cow)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// handOverToMerge turns the origin of a layer into a merge.
func (m Manager) handOverToMerge(ctx context.Context, ly layer) error {
	// The kernel hands the exceptions over only from a suspended snapshot
	if err := m.dm.Suspend(ctx, ly.snap); err != nil {
		return err
	}
	err := m.dm.WhileSuspended(ctx, ly.name, func() error {
		return m.dm.Reload(ctx, ly.name, dmsetup.SnapshotMergeTable(ly.sectors, ly.origin, ly.cow))
	})
	if err != nil {
		bg := context.WithoutCancel(ctx)
		target, terr := m.dm.TableTarget(bg, ly.name)
		switch {
		case terr != nil:
		case target == dmsetup.TargetSnapshotMerge:
			err = errors.Join(err, m.dm.RemoveIfExists(bg, ly.snap))
		default:
			err = errors.Join(err, m.dm.Resume(bg, ly.snap))
		}
		return err
	}
	return m.dm.RemoveIfExists(ctx, ly.snap)
}

func (m Manager) resumeSuspended(ctx context.Context, devs dmsetup.Devices) error {
	for _, ly := range m.Layout.layers() {
		if err := devs.ResumeIfSuspended(ctx, ly.name); err != nil {
			return err
		}
	}
	return nil
}
