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

package optionalkind_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	"github.com/deckhouse/storage-foundation/images/storage-status-common/optionalkind"
)

var (
	blockDevice    = schema.GroupVersionKind{Group: "storage.deckhouse.io", Version: "v1alpha1", Kind: "BlockDevice"}
	lvmVolumeGroup = schema.GroupVersionKind{Group: "storage.deckhouse.io", Version: "v1alpha1", Kind: "LVMVolumeGroup"}
	errDiscovery   = errors.New("connection refused")
)

// fakeMapper serves the kinds in served, fails every lookup while err is
// set, and can be changed while a Watcher is running.
type fakeMapper struct {
	meta.RESTMapper
	mu     sync.Mutex
	served map[schema.GroupVersionKind]bool
	err    error
	calls  int
}

func newFakeMapper(served ...schema.GroupVersionKind) *fakeMapper {
	m := &fakeMapper{served: map[schema.GroupVersionKind]bool{}}
	for _, gvk := range served {
		m.served[gvk] = true
	}
	return m
}

func (m *fakeMapper) RESTMapping(gk schema.GroupKind, versions ...string) (*meta.RESTMapping, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.err != nil {
		return nil, m.err
	}
	gvk := gk.WithVersion(versions[0])
	if m.served[gvk] {
		return &meta.RESTMapping{GroupVersionKind: gvk}, nil
	}
	// The form the controller-runtime mapper returns for a missing kind
	// whose group version is not served at all.
	failed := apiutil.ErrResourceDiscoveryFailed{gvk.GroupVersion(): &meta.NoKindMatchError{GroupKind: gk}}
	return nil, &failed
}

func (m *fakeMapper) serve(gvk schema.GroupVersionKind) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.served[gvk] = true
}

func (m *fakeMapper) setErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func (m *fakeMapper) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func TestAvailable(t *testing.T) {
	m := newFakeMapper(blockDevice)

	if ok, err := optionalkind.Available(m, blockDevice); err != nil || !ok {
		t.Fatalf("served kind: got %v, %v", ok, err)
	}
	if ok, err := optionalkind.Available(m, lvmVolumeGroup); err != nil || ok {
		t.Fatalf("absent kind: got %v, %v", ok, err)
	}

	plain := meta.NewDefaultRESTMapper(nil)
	if ok, err := optionalkind.Available(plain, lvmVolumeGroup); err != nil || ok {
		t.Fatalf("absent kind, plain NoKindMatchError: got %v, %v", ok, err)
	}

	m.setErr(errDiscovery)
	if _, err := optionalkind.Available(m, blockDevice); !errors.Is(err, errDiscovery) {
		t.Fatalf("discovery failure must be an error, got %v", err)
	}
}

func TestAddServed(t *testing.T) {
	var added []string
	controllers := []optionalkind.Controller{
		{Kind: blockDevice, Add: func() error { added = append(added, "disk"); return nil }},
		{Kind: lvmVolumeGroup, Add: func() error { added = append(added, "volume-group"); return nil }},
	}

	absent, err := optionalkind.AddServed(newFakeMapper(blockDevice), logr.Discard(), controllers...)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0] != "disk" || len(absent) != 1 || absent[0] != lvmVolumeGroup {
		t.Fatalf("one kind served: added=%v absent=%v", added, absent)
	}

	added = nil
	absent, err = optionalkind.AddServed(newFakeMapper(), logr.Discard(), controllers...)
	if err != nil || len(added) != 0 || len(absent) != 2 {
		t.Fatalf("no kind served: added=%v absent=%v err=%v", added, absent, err)
	}

	added = nil
	absent, err = optionalkind.AddServed(newFakeMapper(blockDevice, lvmVolumeGroup), logr.Discard(), controllers...)
	if err != nil || len(added) != 2 || len(absent) != 0 {
		t.Fatalf("all kinds served: added=%v absent=%v err=%v", added, absent, err)
	}

	addErr := errors.New("boom")
	if _, err := optionalkind.AddServed(newFakeMapper(blockDevice), logr.Discard(),
		optionalkind.Controller{Kind: blockDevice, Add: func() error { return addErr }}); !errors.Is(err, addErr) {
		t.Fatalf("a failing Add must be returned, got %v", err)
	}

	failing := newFakeMapper()
	failing.setErr(errDiscovery)
	added = nil
	if _, err := optionalkind.AddServed(failing, logr.Discard(), controllers...); !errors.Is(err, errDiscovery) || len(added) != 0 {
		t.Fatalf("discovery failure must be an error and add nothing, got %v, added=%v", err, added)
	}
}

func startWatcher(t *testing.T, w *optionalkind.Watcher) (cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan error, 1)
	go func() { ch <- w.Start(ctx) }()
	t.Cleanup(cancel)
	return cancel, ch
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestWatcherStopsWhenAKindAppears(t *testing.T) {
	m := newFakeMapper()
	w := &optionalkind.Watcher{Mapper: m, Kinds: []schema.GroupVersionKind{blockDevice, lvmVolumeGroup}, Interval: time.Millisecond, Log: logr.Discard()}
	_, done := startWatcher(t, w)

	waitFor(t, func() bool { return m.callCount() >= 4 })
	select {
	case err := <-done:
		t.Fatalf("watcher stopped while every kind is absent: %v", err)
	default:
	}

	m.setErr(errDiscovery)
	waitFor(t, func() bool { return m.callCount() >= 8 })
	select {
	case err := <-done:
		t.Fatalf("watcher stopped on a discovery failure: %v", err)
	default:
	}
	m.setErr(nil)

	m.serve(lvmVolumeGroup)
	select {
	case err := <-done:
		if !errors.Is(err, optionalkind.ErrKindAppeared) {
			t.Fatalf("got %v, want ErrKindAppeared", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not notice the kind")
	}
}

func TestWatcherEndsWithContext(t *testing.T) {
	w := &optionalkind.Watcher{Mapper: newFakeMapper(), Kinds: []schema.GroupVersionKind{blockDevice}, Interval: time.Hour, Log: logr.Discard()}
	cancel, done := startWatcher(t, w)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("got %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watcher ignored the context")
	}
}

func TestWatcherWithNothingToWatchReturnsAtOnce(t *testing.T) {
	w := &optionalkind.Watcher{Mapper: newFakeMapper(), Log: logr.Discard()}
	if err := w.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.NeedLeaderElection() {
		t.Fatal("every replica has to restart")
	}
}
