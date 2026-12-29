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

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/mock/gomock"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/dmsetup"
)

type fakeDM struct {
	t         *testing.T
	active    map[string]string
	inactive  map[string]string
	suspended map[string]bool
	stores    map[string]bool
	cancelled map[string]bool
	calls     []string
	left      map[string]time.Duration
	fail      string
	before    func(call string)
	headers   *MockcowHeaders
	dm        *dmsetup.Tool
}

func newFakeDM(t *testing.T) *fakeDM {
	t.Helper()
	f := &fakeDM{t: t, active: map[string]string{}, inactive: map[string]string{}, suspended: map[string]bool{}, cancelled: map[string]bool{}, stores: map[string]bool{}, left: map[string]time.Duration{}}
	ctrl := gomock.NewController(t)
	f.headers = NewMockcowHeaders(ctrl)
	f.headers.EXPECT().Valid(gomock.Any()).DoAndReturn(func(dev string) (bool, error) { return f.stores[dev], nil }).AnyTimes()
	f.headers.EXPECT().Wipe(gomock.Any()).DoAndReturn(func(dev string) error { f.stores[dev] = false; return nil }).AnyTimes()
	f.dm = &dmsetup.Tool{Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name != "dmsetup" {
			t.Fatalf("unexpected command %s %v", name, args)
		}
		return f.exec(ctx, args)
	}}
	return f
}

func (f *fakeDM) reboot() {
	f.active, f.inactive, f.suspended, f.cancelled = map[string]string{}, map[string]string{}, map[string]bool{}, map[string]bool{}
}

func (f *fakeDM) target(name string) string {
	fields := strings.Fields(f.active[name])
	if len(fields) < 3 {
		return ""
	}
	return fields[2]
}

func (f *fakeDM) run(args []string) ([]byte, error) {
	var plain []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--table":
			i++
		case strings.HasPrefix(args[i], "--"):
		default:
			plain = append(plain, args[i])
		}
	}
	table := ""
	if i := slices.Index(args, "--table"); i >= 0 {
		table = args[i+1]
	}
	if len(plain) == 1 {
		f.calls = append(f.calls, plain[0])
		return f.list(plain[0]), nil
	}
	op, name := plain[0], plain[1]
	call := op + " " + name
	if table != "" {
		call += " " + strings.Fields(table)[2]
	}
	f.calls = append(f.calls, call)
	if f.before != nil {
		f.before(call)
	}
	if f.fail != "" && strings.HasPrefix(call, f.fail) {
		f.fail = ""
		return []byte("injected failure"), errors.New("exit status 1")
	}
	_, exists := f.active[name]
	if !exists && op != "create" {
		return []byte("Device does not exist."), errors.New("exit status 1")
	}
	switch op {
	case "create":
		if exists {
			return []byte("Device or resource busy"), errors.New("exit status 1")
		}
		f.active[name] = table
		if fields := strings.Fields(table); fields[2] == "snapshot" || fields[2] == "snapshot-merge" {
			f.loadStore(fields[4])
		}
	case "remove":
		if origin, ok := strings.CutSuffix(name, "-snap"); ok && strings.Contains(f.inactive[origin], "snapshot-merge") {
			f.cancelled[origin] = true
		}
		delete(f.active, name)
		delete(f.inactive, name)
		delete(f.suspended, name)
	case "table":
		return []byte(f.active[name]), nil
	case "status":
		return []byte(f.status(name)), nil
	case "info":
		state := "ACTIVE"
		if f.suspended[name] {
			state = "SUSPENDED"
		}
		var tables []string
		if f.active[name] != "" {
			tables = append(tables, "LIVE")
		}
		if _, ok := f.inactive[name]; ok {
			tables = append(tables, "INACTIVE")
		}
		present := strings.Join(tables, " & ")
		if present == "" {
			present = "None"
		}
		return []byte("Name: " + name + "\nState: " + state + "\nTables present: " + present + "\nOpen count: 1\n"), nil
	case "suspend":
		f.suspended[name] = true
	case "reload":
		f.inactive[name] = table
	case "resume":
		if f.handingOverTo(name) {
			return []byte("Unable to resume snapshot source until handover completes."), errors.New("exit status 1")
		}
		if t, ok := f.inactive[name]; ok {
			if fields := strings.Fields(t); fields[2] == "snapshot-merge" {
				if snap, ok := f.active[name+"-snap"]; ok && !f.suspended[name+"-snap"] {
					return []byte("Unable to perform snapshot handover until source is suspended."), errors.New("exit status 1")
				} else if !ok || !strings.Contains(snap, fields[4]) {
					f.loadStore(fields[4])
				}
			}
			f.active[name] = t
			delete(f.inactive, name)
		}
		f.suspended[name] = false
	default:
		f.t.Fatalf("unexpected dmsetup %v", args)
	}
	return nil, nil
}

func (f *fakeDM) status(name string) string {
	switch t := f.target(name); t {
	case "snapshot", "snapshot-merge":
		if f.cancelled[name] {
			return "0 8 " + t + " Invalid"
		}
		return fmt.Sprintf("0 8 %s 16/100 16", t)
	}
	return "0 8 " + f.target(name)
}

func (f *fakeDM) list(op string) []byte {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(f.active)) {
		switch op {
		case "info":
			attr := []byte("---w")
			if f.active[name] != "" {
				attr[0] = 'L'
			}
			if _, ok := f.inactive[name]; ok {
				attr[1] = 'I'
			}
			if f.suspended[name] {
				attr[2] = 's'
			}
			lines = append(lines, name+":"+string(attr))
		case "table":
			lines = append(lines, name+": "+f.active[name])
		case "status":
			lines = append(lines, name+": "+f.status(name))
		default:
			f.t.Fatalf("unexpected dmsetup %s", op)
		}
	}
	if len(lines) == 0 {
		return []byte("No devices found\n")
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func (f *fakeDM) handingOverTo(name string) bool {
	origin, ok := strings.CutSuffix(name, "-snap")
	if !ok {
		return false
	}
	return strings.Contains(f.inactive[origin]+f.active[origin], "snapshot-merge")
}

func (f *fakeDM) loadStore(cow string) { f.stores[cow] = true }

func (f *fakeDM) exec(ctx context.Context, args []string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out, err := f.run(args)
	if dl, ok := ctx.Deadline(); ok {
		f.left[f.calls[len(f.calls)-1]] = time.Until(dl)
	}
	return out, err
}

func ensured(t *testing.T, f *fakeDM) Manager {
	t.Helper()
	m := Manager{Layout: Layout{Name: "r", DataDevice: "/dev/d", MetaDevice: "/dev/m", SnapshotDevice: "/dev/s", DataSectors: 2048, MetaSectors: 64}, headers: f.headers, dm: f.dm}
	if err := m.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	return m
}

func state(t *testing.T, m Manager) State {
	t.Helper()
	st, err := m.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestTheSnapshotLoadsUnderTheSuspendedOrigin(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"suspend r-data", "create r-data-snap snapshot", "reload r-data snapshot-origin", "resume r-data"}
	var got []string
	for _, c := range f.calls {
		if strings.Contains(c, "r-data") && !strings.HasPrefix(c, "table") && !strings.HasPrefix(c, "info") && !strings.HasPrefix(c, "status") && !strings.HasPrefix(c, "remove") {
			got = append(got, c)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("calls on the data layer = %q, want %q", got, want)
	}
	if st := state(t, m); st != StateArmed {
		t.Errorf("state = %s, want Armed", st)
	}
}

func TestAReleaseCutShortDoesNotComeBackArmedAfterAReboot(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.before = func(call string) {
		if call == "reload r-data linear" {
			if f.stores[m.Layout.devPath(suffixCowData)] {
				t.Error("the origin stops copying out while the header of its snapshot is still valid")
			}
		}
	}
	f.fail = "remove r-data-snap"
	if err := m.Release(context.Background()); err == nil {
		t.Fatal("the release did not fail")
	}
	f.before = nil
	f.reboot()
	if err := m.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := state(t, m); st != StateIdle {
		t.Errorf("state after the reboot = %s, want Idle", st)
	}
}

func TestAnArmCleansUpTheSnapshotAnInterruptedReleaseLeft(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.fail = "remove r-data-snap"
	if err := m.Release(context.Background()); err == nil {
		t.Fatal("the release did not fail")
	}
	if _, ok := f.active["r-data-snap"]; !ok {
		t.Fatal("the snapshot is gone")
	}
	if err := m.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.active["r-data-snap"] = "0 2048 snapshot /dev/d " + m.Layout.devPath(suffixCowData) + " P 8"
	if st := state(t, m); st != StateIdle {
		t.Fatalf("state = %s, want Idle", st)
	}
	if err := m.Arm(context.Background()); err != nil {
		t.Fatalf("arming over a snapshot left behind: %v", err)
	}
	if st := state(t, m); st != StateArmed {
		t.Errorf("state = %s, want Armed", st)
	}
}

func TestAnArmedLayoutComesBackArmedAfterAReboot(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.reboot()
	f.calls = nil
	if err := m.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := state(t, m); st != StateArmed {
		t.Errorf("state = %s, want Armed", st)
	}
	if snap, origin := slices.Index(f.calls, "create r-data-snap snapshot"), slices.Index(f.calls, "create r-data snapshot-origin"); snap < 0 || origin < snap {
		t.Errorf("the snapshot does not load before its origin: %q", f.calls)
	}
}

func TestARollbackMergesUnderTheSuspendedOrigin(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	if err := m.Rollback(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	want := []string{"suspend r-data-snap", "suspend r-data", "reload r-data snapshot-merge", "resume r-data", "info r-data-snap", "remove r-data-snap"}
	if i := slices.Index(f.calls, "suspend r-data-snap"); i < 0 || !slices.Equal(f.calls[i:i+len(want)], want) {
		t.Errorf("calls = %q, want them to hold %q", f.calls, want)
	}
	if st := state(t, m); st != StateIdle {
		t.Errorf("state = %s, want Idle", st)
	}
}

func TestASwapResumesTheDeviceEvenWhenTheContextIsDone(t *testing.T) {
	f := newFakeDM(t)
	ensured(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	err := f.dm.WhileSuspended(ctx, "r-data", func() error {
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if f.suspended["r-data"] {
		t.Error("the device stays suspended")
	}
}

func TestEnsureResumesALayerLeftSuspended(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	f.suspended["r-meta"] = true
	f.inactive["r-meta"] = "0 64 linear " + m.Layout.devPath(suffixMetaArea) + " 0"
	if err := m.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.suspended["r-meta"] {
		t.Error("the layer stays suspended")
	}
}

func TestAFailedMergeKeepsThePointForAnotherTry(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.fail = "reload r-data snapshot-merge"
	if err := m.Rollback(context.Background(), time.Millisecond); err == nil {
		t.Fatal("the rollback did not fail")
	}
	if st := state(t, m); st != StateArmed {
		t.Fatalf("state after the failed merge = %s, want Armed", st)
	}
	if f.suspended["r-data"] || f.suspended["r-data-snap"] {
		t.Error("a device stays suspended")
	}
	if err := m.Rollback(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("another try: %v", err)
	}
}

func TestAMergeLeftSuspendedResumesWithTheHandover(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.fail = "resume r-data"
	if err := m.Rollback(context.Background(), time.Millisecond); err == nil {
		t.Fatal("the rollback did not fail")
	}
	f.fail = ""
	if err := m.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := state(t, m); st != StateMerging {
		t.Fatalf("state = %s, want Merging", st)
	}
	if err := m.Rollback(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if st := state(t, m); st != StateIdle {
		t.Errorf("state = %s, want Idle", st)
	}
	if _, ok := f.active["r-data-snap"]; ok {
		t.Error("the snapshot past the handover stays")
	}
}

func TestAnArmCutShortDoesNotComeBackArmedAfterAReboot(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	f.fail = "reload r-meta snapshot-origin"
	if err := m.Arm(context.Background()); err == nil {
		t.Fatal("the arm did not fail")
	}
	f.reboot()
	if err := m.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := state(t, m); st != StateIdle {
		t.Errorf("state after the reboot = %s, want Idle", st)
	}
}

func TestASuspendCutShortIsUndone(t *testing.T) {
	f := newFakeDM(t)
	ensured(t, f)
	f.before = func(call string) {
		if call == "suspend r-data" {
			f.suspended["r-data"] = true
			f.fail = "suspend r-data"
		}
	}
	if err := f.dm.WhileSuspended(context.Background(), "r-data", func() error { return nil }); err == nil {
		t.Fatal("the suspend did not fail")
	}
	if f.suspended["r-data"] {
		t.Error("the device stays suspended")
	}
}

func TestAMergeThatWentLiveDropsItsSnapshotEvenIfTheCallFailed(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.before = func(call string) {
		if call == "resume r-data" && strings.Contains(f.inactive["r-data"], "snapshot-merge") {
			f.before = nil
			f.fail = "resume r-data"
			f.active["r-data"], f.suspended["r-data"] = f.inactive["r-data"], false
			delete(f.inactive, "r-data")
		}
	}
	if err := m.Rollback(context.Background(), time.Millisecond); err == nil {
		t.Fatal("the rollback did not fail")
	}
	if _, ok := f.active["r-data-snap"]; ok {
		t.Error("the snapshot past the handover stays")
	}
	if err := m.Rollback(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
}

func TestArmingHoldsTheOriginSuspendedOnlyForTheShortTimeout(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Rollback(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	for call, left := range f.left {
		if left > dmsetup.ExecTimeout {
			t.Errorf("%q had %s", call, left)
		}
	}
}

func TestASnapshotLoadedAfterARebootGetsTheTimeToReadItsStore(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	if err := m.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.reboot()
	if err := m.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left := f.left["create r-data-snap snapshot"]; left <= dmsetup.ExecTimeout {
		t.Errorf("the snapshot had %s to load", left)
	}
}

func TestEnsureRecreatesADeviceAnInterruptedCreateLeftWithoutATable(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	delete(f.active, "r-data")
	f.active["r-data"] = ""
	if err := m.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.target("r-data") != "linear" {
		t.Errorf("r-data = %q", f.active["r-data"])
	}
}

func TestALayoutOutgrowsTheLayersBuiltForASmallerVolume(t *testing.T) {
	f := newFakeDM(t)
	m := ensured(t, f)
	tables, err := f.dm.ReadTables(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.OutgrownIn(tables) {
		t.Error("the layers of the volume outgrew themselves")
	}
	grown := m
	grown.Layout.DataSectors, grown.Layout.MetaSectors = 4096, 128
	if !grown.OutgrownIn(tables) {
		t.Error("the volume grew past its layers unnoticed")
	}
}
