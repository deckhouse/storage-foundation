/*
Copyright 2025 Flant JSC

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

package controller

import (
	"context"
	"sync"

	"sigs.k8s.io/controller-runtime/pkg/event"

	scannerpkg "github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner"
)

// maxQueuedScannerChanges bounds the distinct scanner changes waiting for
// delivery. Past it the queue falls back to one full resync.
const maxQueuedScannerChanges = 1024

// scannerChangeQueue receives scanner changes without ever blocking the
// scanner and hands them on to the controller's event channel from Run.
//
// A change is only a trigger to reconcile -- the reconcile reads the current
// state -- so a change already waiting is not queued twice, and a change
// arriving while its previous copy is being delivered is delivered again.
// At most maxQueuedScannerChanges distinct changes wait; when one more
// arrives, the waiting ones are dropped in favour of a single resync, which
// delivers the node-wide trigger (every VAA of the node, including those
// whose mounts are gone) followed by one change per currently mounted
// volume (which also creates missing VAAs). Changes arriving while a resync
// waits are covered by it. Once Run returns the queue is emptied and accepts
// nothing more.
type scannerChangeQueue struct {
	// current lists a change for every volume currently mounted; used by a resync.
	current func() []scannerpkg.ScannerChange
	limit   int

	mu      sync.Mutex
	pending map[scannerpkg.ScannerChange]struct{}
	order   []scannerpkg.ScannerChange
	resync  bool
	closed  bool
	wake    chan struct{}
}

var _ scannerpkg.ScannerCallback = (*scannerChangeQueue)(nil)

func newScannerChangeQueue(current func() []scannerpkg.ScannerChange) *scannerChangeQueue {
	return &scannerChangeQueue{
		current: current,
		limit:   maxQueuedScannerChanges,
		pending: map[scannerpkg.ScannerChange]struct{}{},
		wake:    make(chan struct{}, 1),
	}
}

// OnScannerChanged implements scanner.ScannerCallback. It never blocks.
func (q *scannerChangeQueue) OnScannerChanged(change scannerpkg.ScannerChange) {
	q.mu.Lock()
	switch {
	case q.closed, q.resync:
	default:
		if _, queued := q.pending[change]; queued {
			break
		}
		if len(q.order) >= q.limit {
			q.resync = true
			q.order = nil
			clear(q.pending)
			break
		}
		q.pending[change] = struct{}{}
		q.order = append(q.order, change)
	}
	q.mu.Unlock()

	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// pop returns the next change to deliver; resync means the next delivery
// is a full resync instead.
func (q *scannerChangeQueue) pop() (change scannerpkg.ScannerChange, resync, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.resync {
		q.resync = false
		return scannerpkg.ScannerChange{}, true, true
	}
	if len(q.order) == 0 {
		return scannerpkg.ScannerChange{}, false, false
	}
	change = q.order[0]
	q.order[0] = scannerpkg.ScannerChange{}
	q.order = q.order[1:]
	delete(q.pending, change)
	return change, false, true
}

func (q *scannerChangeQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.resync = false
	q.order = nil
	q.pending = map[scannerpkg.ScannerChange]struct{}{}
}

// stats returns the changes waiting and whether a resync waits, for tests.
func (q *scannerChangeQueue) stats() (waiting int, resync bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.order), q.resync
}

// Run delivers queued changes to out until ctx is done.
func (q *scannerChangeQueue) Run(ctx context.Context, out chan<- event.TypedGenericEvent[scannerpkg.ScannerChange]) error {
	defer q.close()

	send := func(change scannerpkg.ScannerChange) bool {
		select {
		case out <- event.TypedGenericEvent[scannerpkg.ScannerChange]{Object: change}:
			return true
		case <-ctx.Done():
			return false
		}
	}

	for {
		for {
			change, resync, ok := q.pop()
			if !ok {
				break
			}
			if !resync {
				if !send(change) {
					return nil
				}
				continue
			}
			if !send(scannerpkg.ScannerChange{MountPointScannedHasChanged: true}) {
				return nil
			}
			if q.current == nil {
				continue
			}
			for _, change := range q.current() {
				if !send(change) {
					return nil
				}
			}
		}
		select {
		case <-q.wake:
		case <-ctx.Done():
			return nil
		}
	}
}
