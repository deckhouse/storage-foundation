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

package scanner

import (
	"container/list"
	"sync"
	"time"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

// maxConcurrentMountProbes bounds the mount probes running at once on the
// node. A probe against a wedged backend (hard NFS mount to a dead server,
// FUSE daemon gone, dead block device) sits in a syscall that cannot be
// cancelled and keeps its slot until the kernel gives up, so this is also
// the upper bound on such stuck threads.
const maxConcurrentMountProbes = 32

// maxQueuedMountProbes bounds the mount points waiting for a free slot. A
// request that would exceed it is answered as unknown at once.
const maxQueuedMountProbes = 1024

// defaultMountProbeTimeout is used when the configured deadline is not set.
const defaultMountProbeTimeout = 30 * time.Second

type probeKind int

const (
	probeMountStatus probeKind = iota
	probeMountSpace
	probeKindCount
)

func (k probeKind) String() string {
	switch k {
	case probeMountStatus:
		return "status"
	case probeMountSpace:
		return "space"
	default:
		return "unknown"
	}
}

// probeUnknownReason tells why a probe result is recorded as unknown.
type probeUnknownReason int

const (
	// probeTimedOut: the probe started but did not finish in time.
	probeTimedOut probeUnknownReason = iota
	// probeNotStarted: no slot or the mount's previous probe did not free up in time.
	probeNotStarted
	// probeQueueFull: too many mount points already wait for a slot.
	probeQueueFull
)

// probeTarget is a mount point together with the cache generation it was
// observed in; a result is recorded only for that generation.
type probeTarget struct {
	mount      cache.MountPoint
	generation uint64
}

// probeHandler does the work of a probe and records its outcome.
type probeHandler interface {
	// probeCurrent reports whether the target is still the mount at its
	// path; a probe of a mount that has gone or been replaced is not started.
	probeCurrent(t probeTarget) bool
	// probe runs the blocking checks and returns how to record the result.
	// commit writes the cache and returns the change notifications, which
	// are run after the write, outside the prober's locks.
	probe(kind probeKind, t probeTarget) (commit func() (notify func()))
	// probeUnknown records the result as unknown in the cache and returns
	// the change notifications, as commit does.
	probeUnknown(kind probeKind, t probeTarget, reason probeUnknownReason, timeout time.Duration) (notify func())
}

// overflowUnknown is an "unknown" owed for a request refused by a full queue.
type overflowUnknown struct {
	target probeTarget
	seq    uint64
}

type probeRequest struct {
	kind  probeKind
	seq   uint64 // order of the requests, for publish
	done  chan struct{}
	timer *time.Timer

	// target and started are guarded by mountProber.mu.
	target  probeTarget
	started bool

	// mu orders the outcome of the request: once finished is set, the
	// expiry no longer records anything, and the expiry is recorded before
	// finished can be set.
	mu       sync.Mutex
	finished bool
}

func (r *probeRequest) closeDone() {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.done:
	default:
		close(r.done)
	}
}

type probeEntry struct {
	key      string
	running  bool          // holds a slot
	elem     *list.Element // in the queue waiting for a slot
	pending  [probeKindCount]*probeRequest
	lastKind probeKind
}

func (e *probeEntry) hasPending() bool {
	for _, r := range e.pending {
		if r != nil {
			return true
		}
	}
	return false
}

// next takes the pending request of the kind after the one run last, so a
// stream of requests of one kind cannot starve the other.
func (e *probeEntry) next() *probeRequest {
	for i := 1; i <= int(probeKindCount); i++ {
		kind := (e.lastKind + probeKind(i)) % probeKindCount
		if r := e.pending[kind]; r != nil {
			e.pending[kind] = nil
			e.lastKind = kind
			return r
		}
	}
	return nil
}

// mountProber runs mount probes asynchronously within fixed bounds:
//
//   - at most one probe in flight per mount point, its kinds taking turns;
//   - at most limit probes in flight node-wide; mount points waiting for a
//     slot are queued, at most maxQueued of them, and take turns one probe
//     at a time;
//   - a request for a kind that is already waiting is folded into it, so
//     repeated requests against a stuck mount add neither goroutines nor
//     syscalls.
//
// Each request expires after timeout from the moment it is made. If it has
// not started by then it is dropped -- freeing its place in the queue -- and
// recorded as unknown; if it is running, the result is recorded as unknown and
// a result that arrives later is still recorded if the mount is unchanged.
// stop drops everything that has not started; running probes cannot be
// cancelled and record nothing once they return.
//
// Every outcome is recorded through publish, which drops an outcome of a
// mount that is no longer current, an "unknown" of a request made before the
// last result recorded for the same mount point and kind, and anything after
// stop has returned. Change notifications run after the cache write, outside
// the prober's locks, so a slow receiver delays neither stop nor other
// outcomes. A request refused by a full queue is answered "unknown" by a
// single background goroutine, so submit never waits on a publication.
type mountProber struct {
	handler   probeHandler
	limit     int
	maxQueued int
	timeout   time.Duration

	mu      sync.Mutex
	entries map[string]*probeEntry // running or queued
	queue   *list.List             // of *probeEntry
	running int
	seq     uint64
	stopped bool

	// overflow holds the "unknown" owed to requests refused by a full
	// queue, per mount point and kind; drained by one goroutine at a time.
	overflow        map[string]*[probeKindCount]*overflowUnknown
	overflowRunning bool

	// pubMu is held across the check and the cache write of an outcome
	// (not the notifications), and by stop and forget, so neither an older
	// outcome nor a stopped prober can write after a newer outcome or after
	// stop has returned.
	pubMu sync.Mutex
	// published is the request counter when the last result was recorded,
	// per mount point and kind. Written only for a current mount and
	// removed by forget when the mount goes, so it lives as long as the
	// mount does.
	published map[string][probeKindCount]uint64

	// beforePublish, if set, is called before an outcome is published; for tests.
	beforePublish func(kind probeKind, t probeTarget)
}

func newMountProber(handler probeHandler, limit, maxQueued int, timeout time.Duration) *mountProber {
	if limit <= 0 {
		limit = 1
	}
	if timeout <= 0 {
		timeout = defaultMountProbeTimeout
	}
	return &mountProber{
		handler:   handler,
		limit:     limit,
		maxQueued: maxQueued,
		timeout:   timeout,
		entries:   map[string]*probeEntry{},
		queue:     list.New(),
		published: map[string][probeKindCount]uint64{},
		overflow:  map[string]*[probeKindCount]*overflowUnknown{},
	}
}

var closedProbeDone = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// submit requests a probe of t and returns a channel closed once a probe
// started after this call has finished, or the request has expired or been
// dropped. It never blocks on the probe itself.
func (p *mountProber) submit(kind probeKind, t probeTarget) <-chan struct{} {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return closedProbeDone
	}

	key := t.mount.MountPoint
	e, ok := p.entries[key]
	if ok {
		if r := e.pending[kind]; r != nil {
			r.target = t
			p.mu.Unlock()
			return r.done
		}
	} else {
		if p.running >= p.limit && p.queue.Len() >= p.maxQueued {
			p.seq++
			owed := p.overflow[key]
			if owed == nil {
				owed = &[probeKindCount]*overflowUnknown{}
				p.overflow[key] = owed
			}
			owed[kind] = &overflowUnknown{target: t, seq: p.seq}
			if !p.overflowRunning {
				p.overflowRunning = true
				go p.drainOverflow()
			}
			p.mu.Unlock()
			return closedProbeDone
		}
		e = &probeEntry{key: key, lastKind: probeKindCount - 1}
		p.entries[key] = e
		if p.running < p.limit {
			p.running++
			e.running = true
			go p.work(e)
		} else {
			e.elem = p.queue.PushBack(e)
		}
	}

	p.seq++
	r := &probeRequest{kind: kind, seq: p.seq, target: t, done: make(chan struct{})}
	e.pending[kind] = r
	r.timer = time.AfterFunc(p.timeout, func() { p.expire(r) })
	p.mu.Unlock()
	return r.done
}

// work runs probes with one slot: one probe of a mount point per turn,
// handing the slot on to the next queued mount point in between.
func (p *mountProber) work(e *probeEntry) {
	for {
		p.mu.Lock()
		if p.stopped {
			p.running--
			p.mu.Unlock()
			return
		}
		if p.queue.Len() > 0 && e.hasPending() {
			e.running = false
			e.elem = p.queue.PushBack(e)
			e = p.popLocked()
		}
		r := e.next()
		for r == nil {
			e.running = false
			delete(p.entries, e.key)
			if e = p.popLocked(); e == nil {
				p.running--
				p.mu.Unlock()
				return
			}
			r = e.next()
		}
		r.started = true
		t := r.target
		p.mu.Unlock()

		p.execute(r, t)
	}
}

func (p *mountProber) popLocked() *probeEntry {
	front := p.queue.Front()
	if front == nil {
		return nil
	}
	e := p.queue.Remove(front).(*probeEntry)
	e.elem = nil
	e.running = true
	return e
}

func (p *mountProber) execute(r *probeRequest, t probeTarget) {
	var commit func() func()
	if p.handler.probeCurrent(t) {
		commit = p.handler.probe(r.kind, t)
	}

	r.mu.Lock()
	r.finished = true
	r.mu.Unlock()
	r.timer.Stop()

	var notify func()
	if commit != nil {
		notify = p.publish(r.kind, t, r.seq, true, commit)
	}
	r.closeDone()
	if notify != nil {
		notify()
	}
}

func (p *mountProber) expire(r *probeRequest) {
	p.mu.Lock()
	t, started, stopped := r.target, r.started, p.stopped
	if !started && !stopped {
		p.dropLocked(r)
	}
	p.mu.Unlock()

	r.mu.Lock()
	if r.finished {
		// The result is being recorded; execute closes done after it.
		r.mu.Unlock()
		return
	}
	var notify func()
	if !stopped {
		reason := probeTimedOut
		if !started {
			reason = probeNotStarted
		}
		notify = p.publish(r.kind, t, r.seq, false, func() func() { return p.handler.probeUnknown(r.kind, t, reason, p.timeout) })
	}
	r.mu.Unlock()
	r.closeDone()
	if notify != nil {
		notify()
	}
}

// drainOverflow answers the requests refused by a full queue with "unknown":
// it records everything owed so far, then runs the notifications, and
// repeats until nothing is owed.
func (p *mountProber) drainOverflow() {
	for {
		p.mu.Lock()
		if len(p.overflow) == 0 {
			p.overflowRunning = false
			p.mu.Unlock()
			return
		}
		batch := p.overflow
		p.overflow = map[string]*[probeKindCount]*overflowUnknown{}
		p.mu.Unlock()

		var notifications []func()
		for _, owed := range batch {
			for kind, o := range owed {
				if o == nil {
					continue
				}
				kind, t := probeKind(kind), o.target
				if notify := p.publish(kind, t, o.seq, false, func() func() { return p.handler.probeUnknown(kind, t, probeQueueFull, p.timeout) }); notify != nil {
					notifications = append(notifications, notify)
				}
			}
		}
		for _, notify := range notifications {
			notify()
		}
	}
}

// publish records an outcome of request seq with write and returns the
// change notifications for the caller to run once it holds no locks (nil if
// nothing was recorded). A result -- what a probe that ran returned, however
// late -- is always the latest word on the mount. An "unknown" (expiry, full
// queue) is recorded only if the request was made after the last result for
// the same mount point and kind was recorded, so it never hides a result
// newer than the request. Nothing is recorded for a mount that is no longer
// current or once the prober is stopped. The checks and the cache write are
// one step under pubMu; the notifications are not part of it.
func (p *mountProber) publish(kind probeKind, t probeTarget, seq uint64, result bool, write func() (notify func())) (notify func()) {
	if p.beforePublish != nil {
		p.beforePublish(kind, t)
	}

	p.pubMu.Lock()
	defer p.pubMu.Unlock()

	p.mu.Lock()
	stopped, now := p.stopped, p.seq
	p.mu.Unlock()
	if stopped || !p.handler.probeCurrent(t) {
		return nil
	}
	key := t.mount.MountPoint
	last := p.published[key]
	if !result && seq <= last[kind] {
		return nil
	}
	if result {
		last[kind] = now
		p.published[key] = last
	}
	return write()
}

// dropLocked removes a request that has not started, and its mount point's
// entry if nothing else is left for it.
func (p *mountProber) dropLocked(r *probeRequest) {
	e, ok := p.entries[r.target.mount.MountPoint]
	if !ok || e.pending[r.kind] != r {
		return
	}
	e.pending[r.kind] = nil
	if !e.running && !e.hasPending() {
		if e.elem != nil {
			p.queue.Remove(e.elem)
			e.elem = nil
		}
		delete(p.entries, e.key)
	}
}

// forget drops the requests of a mount point that have not started, e.g.
// because it was unmounted. A running probe is left to finish.
func (p *mountProber) forget(mountPoint string) {
	p.pubMu.Lock()
	delete(p.published, mountPoint)
	p.pubMu.Unlock()

	p.mu.Lock()
	delete(p.overflow, mountPoint)
	var dropped []*probeRequest
	if e, ok := p.entries[mountPoint]; ok {
		for _, r := range e.pending {
			if r != nil {
				dropped = append(dropped, r)
				p.dropLocked(r)
			}
		}
	}
	p.mu.Unlock()
	finishDropped(dropped)
}

// stop drops all requests that have not started and makes the prober refuse
// new ones. Probes stuck in a syscall keep their goroutine until it returns,
// then exit without recording anything. Once stop returns, nothing more is
// recorded: it waits for an outcome being written to finish.
func (p *mountProber) stop() {
	p.pubMu.Lock()
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		p.pubMu.Unlock()
		return
	}
	p.stopped = true
	var dropped []*probeRequest
	for key, e := range p.entries {
		for kind, r := range e.pending {
			if r != nil {
				dropped = append(dropped, r)
				e.pending[kind] = nil
			}
		}
		e.elem = nil
		if !e.running {
			delete(p.entries, key)
		}
	}
	p.queue.Init()
	clear(p.overflow)
	p.mu.Unlock()
	clear(p.published)
	// Released before finishing the dropped requests: an expiry may hold a
	// request's lock while it waits to publish.
	p.pubMu.Unlock()
	finishDropped(dropped)
}

func finishDropped(dropped []*probeRequest) {
	for _, r := range dropped {
		r.timer.Stop()
		r.mu.Lock()
		r.finished = true
		r.mu.Unlock()
		r.closeDone()
	}
}

// metadata returns how many mount points have a result watermark or owed
// overflow answers, for tests.
func (p *mountProber) metadata() (published, overflow int) {
	p.pubMu.Lock()
	published = len(p.published)
	p.pubMu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	return published, len(p.overflow)
}

// stats returns the probes holding a slot and the mount points tracked
// (running or queued), for tests.
func (p *mountProber) stats() (running, tracked, queued int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running, len(p.entries), p.queue.Len()
}
