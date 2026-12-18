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
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

const probeTestTimeout = 100 * time.Millisecond

func podMountPath(pv string) string {
	return "/var/lib/kubelet/pods/pod-" + pv + "/volumes/kubernetes.io~csi/" + pv + "/mount"
}

func rwMount(pv string) cache.MountPoint {
	return cache.MountPoint{MountID: 100, Device: "/dev/" + pv, MountPoint: podMountPath(pv), FSType: "ext4", Options: []string{"rw"}}
}

// fakeMountBackend stands in for the blocking checks of the probes: a mount
// point listed in hung blocks in its "syscall" until release is closed.
type fakeMountBackend struct {
	mu      sync.Mutex
	hung    map[string]bool
	calls   map[string]int // by mount point
	kinds   map[string]int // by mount point and kind
	active  int
	maxSeen int
	work    time.Duration
	release chan struct{}
}

func newFakeMountBackend(hung ...string) *fakeMountBackend {
	b := &fakeMountBackend{hung: map[string]bool{}, calls: map[string]int{}, kinds: map[string]int{}, release: make(chan struct{})}
	for _, mp := range hung {
		b.hung[mp] = true
	}
	return b
}

// enter returns the number of this call for the mount point.
func (b *fakeMountBackend) enter(mountPoint string, kind probeKind) int {
	b.mu.Lock()
	b.calls[mountPoint]++
	call := b.calls[mountPoint]
	b.kinds[mountPoint+"/"+kind.String()]++
	b.active++
	b.maxSeen = max(b.maxSeen, b.active)
	hung, work, release := b.hung[mountPoint], b.work, b.release
	b.mu.Unlock()

	if hung {
		<-release
	}
	time.Sleep(work)

	b.mu.Lock()
	b.active--
	b.mu.Unlock()
	return call
}

func (b *fakeMountBackend) setHung(mountPoint string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hung[mountPoint] = true
}

func (b *fakeMountBackend) callCount(mountPoint string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[mountPoint]
}

func (b *fakeMountBackend) kindCount(mountPoint string, kind probeKind) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.kinds[mountPoint+"/"+kind.String()]
}

func (b *fakeMountBackend) maxConcurrent() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.maxSeen
}

func (b *fakeMountBackend) releaseAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case <-b.release:
	default:
		close(b.release)
	}
}

func (b *fakeMountBackend) install(s *ScannerImpl) {
	s.testMountStatus = func(mp *cache.MountPoint, _ map[string]*cache.DiskStatsCache, _ map[string]*cache.FilesystemStats, _ logger.Logger) (cache.MountStatus, error) {
		call := b.enter(mp.MountPoint, probeMountStatus)
		return cache.MountStatus{OK: true, Reason: fmt.Sprintf("checked %s id %d #%d", mp.Device, mp.MountID, call)}, nil
	}
	s.readMountSpace = func(mountPoint string, _ logger.Logger) (cache.MountSpace, error) {
		b.enter(mountPoint, probeMountSpace)
		return cache.MountSpace{TotalBytes: 100, FreeBytes: 50, TotalInodes: 10, FreeInodes: 5}, nil
	}
}

// recordingCallback counts the scanner changes per PV.
type recordingCallback struct {
	mu    sync.Mutex
	byPV  map[string]int
	total int
}

func (c *recordingCallback) OnScannerChanged(change ScannerChange) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byPV[change.PvName]++
	c.total++
}

func (c *recordingCallback) count(pv string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byPV[pv]
}

// gatedCommitHandler holds every result's cache write until gate is closed.
type gatedCommitHandler struct {
	*ScannerImpl
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func (h *gatedCommitHandler) probe(kind probeKind, t probeTarget) func() func() {
	commit := h.ScannerImpl.probe(kind, t)
	if commit == nil {
		return nil
	}
	return func() func() {
		h.once.Do(func() { close(h.entered) })
		<-h.gate
		return commit()
	}
}

var _ = Describe("mount probes", func() {
	var (
		s       *ScannerImpl
		backend *fakeMountBackend
		hung    cache.MountPoint
		healthy cache.MountPoint
		ctx     context.Context
	)

	newScanner := func(limit, maxQueued int) {
		log := logger.NewLoggerWrap(GinkgoLogr)
		s = NewScannerImpl(nil, log, config.Config{NodeName: "probe-node", CmdDeadlineDuration: probeTestTimeout}, nil)
		s.prober = newMountProber(s, limit, maxQueued, probeTestTimeout)
		backend.install(s)
	}

	running := func() int {
		r, _, _ := s.prober.stats()
		return r
	}

	statusReason := func(mp cache.MountPoint) string {
		st, ok := s.GetMountStatus(mp.MountPoint)
		if !ok {
			return "unknown"
		}
		return st.Reason
	}

	BeforeEach(func() {
		ctx = context.Background()
		hung = rwMount("pv-hung")
		healthy = rwMount("pv-healthy")
		backend = newFakeMountBackend(hung.MountPoint)
		DeferCleanup(func() {
			backend.releaseAll()
			Eventually(running).Should(BeZero())
		})
		newScanner(maxConcurrentMountProbes, maxQueuedMountProbes)
	})

	It("does not block first detection of a hung mount and still checks the healthy one", func() {
		start := time.Now()
		s.ReplaceAllMountPoints([]cache.MountPoint{hung, healthy})
		Expect(time.Since(start)).To(BeNumerically("<", probeTestTimeout))

		Eventually(func() bool {
			st, ok := s.GetMountStatus(healthy.MountPoint)
			return ok && st.IsOK()
		}).Should(BeTrue())

		Consistently(func() bool {
			_, ok := s.GetMountStatus(hung.MountPoint)
			return ok
		}, 2*probeTestTimeout).Should(BeFalse(), "hung mount must stay unknown")
		Expect(backend.callCount(hung.MountPoint)).To(Equal(1))
	})

	It("marks a known mount unknown when it hangs on a later check", func() {
		s.ReplaceAllMountPoints([]cache.MountPoint{hung})
		s.SetMountStatus(hung.MountPoint, cache.NewMountStatusOK())
		s.cache.SetMountSpace(hung.MountPoint, cache.MountSpace{TotalBytes: 1})

		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())

		_, statusKnown := s.GetMountStatus(hung.MountPoint)
		_, spaceKnown := s.GetMountSpace(hung.MountPoint)
		Expect(statusKnown).To(BeFalse())
		Expect(spaceKnown).To(BeFalse())
	})

	It("does not pile up syscalls or goroutines on a hung mount that is rescanned", func() {
		s.ReplaceAllMountPoints([]cache.MountPoint{hung, healthy})

		for range 5 {
			start := time.Now()
			Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
			Expect(time.Since(start)).To(BeNumerically("<", 3*probeTestTimeout))

			_, ok := s.GetMountSpace(healthy.MountPoint)
			Expect(ok).To(BeTrue(), "the healthy mount keeps being checked")
		}

		Expect(backend.callCount(hung.MountPoint)).To(Equal(1), "one stuck call, never a second one")
		r, tracked, queued := s.prober.stats()
		Expect(r).To(Equal(1), "only the stuck probe holds a slot")
		Expect(tracked).To(Equal(1), "expired requests behind it are released")
		Expect(queued).To(BeZero())

		By("the mount recovers: the late result lands and the next pass checks it again")
		backend.releaseAll()
		Eventually(func() bool {
			st, ok := s.GetMountStatus(hung.MountPoint)
			return ok && st.IsOK()
		}).Should(BeTrue())
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		_, ok := s.GetMountSpace(hung.MountPoint)
		Expect(ok).To(BeTrue())
	})

	It("drops a late result of a mount that was replaced by a different one", func() {
		s.ReplaceAllMountPoints([]cache.MountPoint{hung})
		Eventually(func() int { return backend.callCount(hung.MountPoint) }).Should(Equal(1))

		By("the same path is now a read-only mount of another device")
		replaced := hung
		replaced.MountID = 101
		replaced.Device = "/dev/other"
		replaced.Options = []string{"ro"}
		s.ReplaceAllMountPoints([]cache.MountPoint{replaced})

		backend.releaseAll()
		Eventually(func() string { return statusReason(replaced) }).Should(Equal("checked /dev/other id 101 #2"),
			"the new mount is checked on its own, not given the old result")
		Consistently(func() string { return statusReason(replaced) }, probeTestTimeout).Should(Equal("checked /dev/other id 101 #2"))
	})

	It("tells a remount with the same source, path and options apart by its mount ID", func() {
		s.ReplaceAllMountPoints([]cache.MountPoint{hung})
		Eventually(func() int { return backend.callCount(hung.MountPoint) }).Should(Equal(1))
		s.SetMountStatus(hung.MountPoint, cache.NewMountStatusOK())

		remounted := hung
		remounted.MountID = 222
		s.ReplaceAllMountPoints([]cache.MountPoint{remounted})
		Expect(statusReason(remounted)).To(Equal("unknown"), "nothing of the previous mount is kept for the new one")

		backend.releaseAll()
		Eventually(func() string { return statusReason(remounted) }).Should(Equal("checked /dev/pv-hung id 222 #2"))
	})

	It("tells a mount that reappeared with a reused mount ID apart from the one that was removed", func() {
		s.ReplaceAllMountPoints([]cache.MountPoint{hung})
		Eventually(func() int { return backend.callCount(hung.MountPoint) }).Should(Equal(1))

		By("removed in one scan, back with the same ID and parameters in the next")
		s.ReplaceAllMountPoints(nil)
		Expect(statusReason(hung)).To(Equal("unknown"))
		s.ReplaceAllMountPoints([]cache.MountPoint{hung})
		s.SetMountStatus(hung.MountPoint, cache.NewMountStatusError("set for the reappeared mount"))

		By("the first mount's late result is not recorded for the reappeared one")
		backend.mu.Lock()
		delete(backend.hung, hung.MountPoint)
		backend.mu.Unlock()
		backend.releaseAll()
		Eventually(func() int { return backend.callCount(hung.MountPoint) }).Should(Equal(2))
		Eventually(func() int { return running() }).Should(BeZero())
		Expect(backend.callCount(hung.MountPoint)).To(Equal(2))
		// Its own probe, the second call, ran after the manual value and replaced it.
		Expect(statusReason(hung)).To(Equal("checked /dev/pv-hung id 100 #2"))
	})

	It("drops status and space of an unmounted mount and gives it no late result", func() {
		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		_, ok := s.GetMountSpace(healthy.MountPoint)
		Expect(ok).To(BeTrue())

		s.ReplaceAllMountPoints([]cache.MountPoint{hung})
		Expect(statusReason(healthy)).To(Equal("unknown"))
		_, ok = s.GetMountSpace(healthy.MountPoint)
		Expect(ok).To(BeFalse())

		Eventually(func() int { return backend.callCount(hung.MountPoint) }).Should(Equal(1))
		s.ReplaceAllMountPoints(nil)
		backend.releaseAll()
		Eventually(running).Should(BeZero())
		Expect(statusReason(hung)).To(Equal("unknown"))
	})

	It("bounds the probes in flight node-wide and frees the slots afterwards", func() {
		newScanner(2, maxQueuedMountProbes)
		var mounts []cache.MountPoint
		for _, pv := range []string{"pv-h1", "pv-h2", "pv-h3"} {
			mp := rwMount(pv)
			backend.setHung(mp.MountPoint)
			mounts = append(mounts, mp)
		}
		s.ReplaceAllMountPoints(mounts)
		Eventually(running).Should(Equal(2))
		Eventually(backend.maxConcurrent).Should(Equal(2))
		s.ReplaceAllMountPoints(append(mounts, healthy))

		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Expect(running()).To(Equal(2))
		Expect(backend.maxConcurrent()).To(Equal(2))
		Expect(statusReason(healthy)).To(Equal("unknown"), "no free slot in time: unknown, not a stale value")

		backend.releaseAll()
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Eventually(func() bool {
			st, ok := s.GetMountStatus(healthy.MountPoint)
			return ok && st.IsOK()
		}).Should(BeTrue())
		Eventually(running).Should(BeZero())
		Expect(backend.maxConcurrent()).To(Equal(2))
	})

	It("keeps memory bounded under churn while all slots are stuck", func() {
		const maxQueued = 8
		newScanner(2, maxQueued)
		stuck := []cache.MountPoint{rwMount("pv-s1"), rwMount("pv-s2")}
		for _, mp := range stuck {
			backend.setHung(mp.MountPoint)
		}
		s.ReplaceAllMountPoints(stuck)
		Eventually(running).Should(Equal(2))

		By("volumes come and go")
		for i := range 500 {
			churn := rwMount(fmt.Sprintf("pv-churn-%d", i))
			s.ReplaceAllMountPoints(append(stuck[:2:2], churn))
			_, tracked, queued := s.prober.stats()
			Expect(queued).To(BeNumerically("<=", maxQueued))
			Expect(tracked).To(BeNumerically("<=", 2+maxQueued))
		}
		_, tracked, queued := s.prober.stats()
		Expect(queued).To(BeNumerically("<=", 1), "requests of unmounted volumes are released at once")
		Expect(tracked).To(BeNumerically("<=", 3))

		By("volumes that stay but never get a slot are released when their requests expire")
		var waiting []cache.MountPoint
		for i := range 3 * maxQueued {
			waiting = append(waiting, rwMount(fmt.Sprintf("pv-wait-%d", i)))
		}
		s.ReplaceAllMountPoints(append(stuck[:2:2], waiting...))
		_, _, queued = s.prober.stats()
		Expect(queued).To(Equal(maxQueued), "the queue is bounded; the rest are answered unknown at once")
		Eventually(func() int { _, tracked, _ := s.prober.stats(); return tracked }).Should(Equal(2))
		Expect(running()).To(Equal(2))
		for _, mp := range waiting {
			Expect(statusReason(mp)).To(Equal("unknown"))
		}
	})

	It("takes turns between mount points and between kinds under a stream of requests", func() {
		newScanner(1, maxQueuedMountProbes)
		backend.work = time.Millisecond
		busy := rwMount("pv-busy")
		s.ReplaceAllMountPoints([]cache.MountPoint{busy, healthy})
		busyPod, err := ConvertMountPointToPodMount(&busy)
		Expect(err).NotTo(HaveOccurred())
		healthyPod, err := ConvertMountPointToPodMount(&healthy)
		Expect(err).NotTo(HaveOccurred())

		stopFlood := make(chan struct{})
		flooded := make(chan struct{})
		go func() {
			defer close(flooded)
			for {
				select {
				case <-stopFlood:
					return
				default:
					s.requestMountStatus(&busyPod)
				}
			}
		}()
		DeferCleanup(func() {
			close(stopFlood)
			<-flooded
		})

		s.requestMountSpace(&busyPod)
		s.requestMountSpace(&healthyPod)
		Eventually(func() int { return backend.kindCount(busy.MountPoint, probeMountSpace) }).Should(BeNumerically(">=", 1))
		Eventually(func() int { return backend.kindCount(healthy.MountPoint, probeMountSpace) }).Should(BeNumerically(">=", 1))
	})

	It("drops queued requests and records nothing once stopped", func() {
		newScanner(1, maxQueuedMountProbes)
		s.ReplaceAllMountPoints([]cache.MountPoint{hung})
		Eventually(func() int { return backend.callCount(hung.MountPoint) }).Should(Equal(1))
		s.ReplaceAllMountPoints([]cache.MountPoint{hung, healthy})
		healthyPod, err := ConvertMountPointToPodMount(&healthy)
		Expect(err).NotTo(HaveOccurred())
		done := s.requestMountSpace(&healthyPod)

		s.Stop()
		Eventually(done).Should(BeClosed())
		_, tracked, queued := s.prober.stats()
		Expect(queued).To(BeZero())
		Expect(tracked).To(Equal(1), "only the stuck probe is left")
		Expect(s.requestMountSpace(&healthyPod)).To(BeClosed(), "no new probes after stop")

		backend.releaseAll()
		Eventually(running).Should(BeZero())
		Expect(statusReason(hung)).To(Equal("unknown"), "a probe returning after stop records nothing")
		Expect(backend.callCount(healthy.MountPoint)).To(BeZero())
	})

	It("notifies when mount space becomes known or unknown", func() {
		cb := &recordingCallback{byPV: map[string]int{}}
		s.SetCallback(cb)
		s.testMountStatus = func(mp *cache.MountPoint, _ map[string]*cache.DiskStatsCache, _ map[string]*cache.FilesystemStats, _ logger.Logger) (cache.MountStatus, error) {
			backend.enter(mp.MountPoint, probeMountStatus)
			return cache.NewMountStatusOK(), nil
		}
		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		Eventually(func() bool { _, ok := s.GetMountStatus(healthy.MountPoint); return ok }).Should(BeTrue())
		// Notifications run right after the cache write that closes the wait.
		Eventually(func() int { return cb.count("pv-healthy") }).Should(BeNumerically(">", 0))
		Consistently(func() int { return cb.count("pv-healthy") }, 20*time.Millisecond).Should(Equal(cb.count("pv-healthy")))
		before := cb.count("pv-healthy")

		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Eventually(func() int { return cb.count("pv-healthy") }).Should(Equal(before+1), "space became known")

		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Consistently(func() int { return cb.count("pv-healthy") }, 50*time.Millisecond).Should(Equal(before+1), "unchanged space is not notified")

		backend.setHung(healthy.MountPoint)
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Eventually(func() int { return cb.count("pv-healthy") }).Should(BeNumerically(">=", before+2), "space became unknown")
	})

	It("does not let an older expiry overwrite a newer known result of the same mount and kind", func() {
		newScanner(1, maxQueuedMountProbes)
		const stale = "stale"
		reached := make(chan struct{})
		gate := make(chan struct{})
		var once sync.Once
		s.prober.beforePublish = func(kind probeKind, t probeTarget) {
			if kind == probeMountStatus && t.mount.MountPoint == healthy.MountPoint {
				first := false
				once.Do(func() { first = true })
				if first {
					close(reached)
					<-gate
				}
			}
		}

		By("the slot is held by a hung mount, so the first request for the healthy one expires unstarted")
		s.ReplaceAllMountPoints([]cache.MountPoint{hung})
		Eventually(func() int { return backend.callCount(hung.MountPoint) }).Should(Equal(1))
		s.ReplaceAllMountPoints([]cache.MountPoint{hung, healthy})
		Eventually(reached).Should(BeClosed(), "its Unknown is held right before publication")

		By("a newer request runs and records a known status")
		backend.releaseAll()
		healthyPod, err := ConvertMountPointToPodMount(&healthy)
		Expect(err).NotTo(HaveOccurred())
		Eventually(s.requestMountStatus(&healthyPod)).Should(BeClosed())
		Expect(statusReason(healthy)).NotTo(Equal("unknown"))
		known := statusReason(healthy)

		By("the held Unknown of the older request is then dropped")
		close(gate)
		Consistently(func() string { return statusReason(healthy) }, probeTestTimeout).Should(Equal(known))
		Expect(known).NotTo(Equal(stale))
	})

	It("records nothing after Stop has returned, and Stop waits for a write in progress", func() {
		By("an outcome held before publication is dropped once Stop has returned")
		reached := make(chan struct{})
		gate := make(chan struct{})
		var once sync.Once
		s.prober.beforePublish = func(_ probeKind, t probeTarget) {
			if t.mount.MountPoint == healthy.MountPoint {
				once.Do(func() {
					close(reached)
					<-gate
				})
			}
		}
		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		Eventually(reached).Should(BeClosed())
		s.Stop()
		close(gate)
		Eventually(running).Should(BeZero())
		Expect(statusReason(healthy)).To(Equal("unknown"))

		By("a write already under way finishes before Stop returns")
		backend = newFakeMountBackend()
		newScanner(maxConcurrentMountProbes, maxQueuedMountProbes)
		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		Eventually(func() bool { _, ok := s.GetMountStatus(healthy.MountPoint); return ok }).Should(BeTrue())
		s.testMountStatus = func(mp *cache.MountPoint, _ map[string]*cache.DiskStatsCache, _ map[string]*cache.FilesystemStats, _ logger.Logger) (cache.MountStatus, error) {
			backend.enter(mp.MountPoint, probeMountStatus)
			return cache.NewMountStatusError("now failing"), nil
		}
		inWrite := make(chan struct{})
		unblockWrite := make(chan struct{})
		s.prober.handler = &gatedCommitHandler{ScannerImpl: s, entered: inWrite, gate: unblockWrite}
		healthyPod, err := ConvertMountPointToPodMount(&healthy)
		Expect(err).NotTo(HaveOccurred())
		s.requestMountStatus(&healthyPod)
		Eventually(inWrite).Should(BeClosed(), "the status write is under way")

		stopped := make(chan struct{})
		go func() {
			s.Stop()
			close(stopped)
		}()
		Consistently(stopped, probeTestTimeout).ShouldNot(BeClosed())
		close(unblockWrite)
		Eventually(stopped).Should(BeClosed())
		Expect(statusReason(healthy)).To(Equal("now failing"))

		By("a blocked notification receiver does not hold Stop up")
		backend = newFakeMountBackend()
		newScanner(maxConcurrentMountProbes, maxQueuedMountProbes)
		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		Eventually(func() bool { _, ok := s.GetMountStatus(healthy.MountPoint); return ok }).Should(BeTrue())
		s.testMountStatus = func(mp *cache.MountPoint, _ map[string]*cache.DiskStatsCache, _ map[string]*cache.FilesystemStats, _ logger.Logger) (cache.MountStatus, error) {
			backend.enter(mp.MountPoint, probeMountStatus)
			return cache.NewMountStatusError("now failing"), nil
		}
		inCallback := make(chan struct{})
		unblock := make(chan struct{})
		DeferCleanup(func() { close(unblock) })
		var cbOnce sync.Once
		s.SetCallback(NewFunctionCallback(func(ScannerChange) {
			cbOnce.Do(func() { close(inCallback) })
			<-unblock
		}))
		healthyPod, err = ConvertMountPointToPodMount(&healthy)
		Expect(err).NotTo(HaveOccurred())
		s.requestMountStatus(&healthyPod)
		Eventually(inCallback).Should(BeClosed())
		Expect(statusReason(healthy)).To(Equal("now failing"), "written before its notification")
		stopped = make(chan struct{})
		go func() {
			s.Stop()
			close(stopped)
		}()
		Eventually(stopped).Should(BeClosed())
	})

	It("ends a health pass at its own deadline even if a callback blocks, and checks the context before submitting", func() {
		unblock := make(chan struct{})
		DeferCleanup(func() { close(unblock) })
		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		Eventually(func() bool { _, ok := s.GetMountStatus(healthy.MountPoint); return ok }).Should(BeTrue())
		s.testMountStatus = func(mp *cache.MountPoint, _ map[string]*cache.DiskStatsCache, _ map[string]*cache.FilesystemStats, _ logger.Logger) (cache.MountStatus, error) {
			backend.enter(mp.MountPoint, probeMountStatus)
			return cache.NewMountStatusError("now failing"), nil
		}
		s.SetCallback(NewFunctionCallback(func(ScannerChange) { <-unblock }))

		start := time.Now()
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Expect(time.Since(start)).To(BeNumerically("<", probeTestTimeout+healthPassGrace+time.Second))

		calls := backend.callCount(healthy.MountPoint)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		Expect(s.checkFilesystemHealth(cancelled)).To(MatchError(context.Canceled))
		Expect(backend.callCount(healthy.MountPoint)).To(Equal(calls), "nothing submitted")
	})

	It("notifies every real space change, including 94.99% to 95.01% full, while the status stays the same", func() {
		cb := &recordingCallback{byPV: map[string]int{}}
		s.SetCallback(cb)
		s.testMountStatus = func(mp *cache.MountPoint, _ map[string]*cache.DiskStatsCache, _ map[string]*cache.FilesystemStats, _ logger.Logger) (cache.MountStatus, error) {
			backend.enter(mp.MountPoint, probeMountStatus)
			return cache.NewMountStatusOK(), nil
		}
		var spaceMu sync.Mutex
		free := uint64(501) // 94.99% full
		s.readMountSpace = func(mountPoint string, _ logger.Logger) (cache.MountSpace, error) {
			backend.enter(mountPoint, probeMountSpace)
			spaceMu.Lock()
			defer spaceMu.Unlock()
			return cache.MountSpace{TotalBytes: 10000, FreeBytes: free, TotalInodes: 10, FreeInodes: 5}, nil
		}
		setFree := func(v uint64) {
			spaceMu.Lock()
			defer spaceMu.Unlock()
			free = v
		}

		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Eventually(func() bool { _, ok := s.GetMountSpace(healthy.MountPoint); return ok }).Should(BeTrue())
		// Notifications run right after the cache write that closes the wait.
		var base int
		Eventually(func() int { base = cb.count("pv-healthy"); return base }).Should(BeNumerically(">", 0))
		Consistently(func() int { return cb.count("pv-healthy") }, 20*time.Millisecond).Should(Equal(base))
		base = cb.count("pv-healthy")

		By("unchanged space: no notification")
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Consistently(func() int { return cb.count("pv-healthy") }, 50*time.Millisecond).Should(Equal(base))

		By("95.01% full: across a 95% threshold, notified")
		setFree(499)
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Eventually(func() int { return cb.count("pv-healthy") }).Should(Equal(base + 1))
		space, ok := s.GetMountSpace(healthy.MountPoint)
		Expect(ok).To(BeTrue())
		Expect(100 - space.FreePercent()).To(BeNumerically("~", 95.01, 0.001))

		By("any other change of the value: notified as well")
		setFree(498)
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Eventually(func() int { return cb.count("pv-healthy") }).Should(Equal(base + 2))
	})

	It("keeps no watermark for unmounted volumes whose results arrive late", func() {
		newScanner(64, maxQueuedMountProbes)
		var mounts []cache.MountPoint
		for i := range 40 {
			mp := rwMount(fmt.Sprintf("pv-late-%d", i))
			backend.setHung(mp.MountPoint)
			mounts = append(mounts, mp)
		}
		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		Eventually(func() bool { _, ok := s.GetMountStatus(healthy.MountPoint); return ok }).Should(BeTrue())

		for _, mp := range mounts {
			s.ReplaceAllMountPoints([]cache.MountPoint{healthy, mp})
			Eventually(func() int { return backend.callCount(mp.MountPoint) }).Should(Equal(1))
		}
		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		backend.releaseAll()
		Eventually(running).Should(BeZero())

		published, overflow := s.prober.metadata()
		Expect(published).To(BeNumerically("<=", 1), "only the mounted volume keeps one")
		Expect(overflow).To(BeZero())
		for _, mp := range mounts {
			Expect(statusReason(mp)).To(Equal("unknown"))
		}
	})

	It("answers a full queue without blocking the pass on a blocked receiver, and honours the context", func() {
		newScanner(1, 1)
		var mounts []cache.MountPoint
		for i := range 20 {
			mounts = append(mounts, rwMount(fmt.Sprintf("pv-full-%d", i)))
		}
		s.ReplaceAllMountPoints([]cache.MountPoint{hung})
		Eventually(running).Should(Equal(1))
		s.ReplaceAllMountPoints(append([]cache.MountPoint{hung}, mounts...))
		for _, mp := range mounts {
			s.SetMountStatus(mp.MountPoint, cache.NewMountStatusOK())
		}

		unblock := make(chan struct{})
		s.SetCallback(NewFunctionCallback(func(ScannerChange) { <-unblock }))

		start := time.Now()
		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		Expect(time.Since(start)).To(BeNumerically("<", probeTestTimeout+healthPassGrace+time.Second))
		Eventually(func() int {
			unknown := 0
			for _, mp := range mounts {
				if statusReason(mp) == "unknown" {
					unknown++
				}
			}
			return unknown
		}).Should(BeNumerically(">=", 1), "refused requests are answered unknown")

		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		start = time.Now()
		Expect(s.checkFilesystemHealth(cancelled)).To(MatchError(context.Canceled))
		Expect(time.Since(start)).To(BeNumerically("<", probeTestTimeout))

		By("once the receiver moves again, every refused request has been answered")
		close(unblock)
		Eventually(func() int {
			unknown := 0
			for _, mp := range mounts {
				if statusReason(mp) == "unknown" {
					unknown++
				}
			}
			return unknown
		}).Should(BeNumerically(">=", len(mounts)-1), "all but the one that got the queue's place")

		stopped := make(chan struct{})
		go func() {
			s.Stop()
			close(stopped)
		}()
		Eventually(stopped).Should(BeClosed())
	})

	It("records a failed check as unknown", func() {
		s.testMountStatus = func(*cache.MountPoint, map[string]*cache.DiskStatsCache, map[string]*cache.FilesystemStats, logger.Logger) (cache.MountStatus, error) {
			return cache.MountStatus{}, errors.New("boom")
		}
		s.ReplaceAllMountPoints([]cache.MountPoint{healthy})
		s.SetMountStatus(healthy.MountPoint, cache.NewMountStatusOK())

		Expect(s.checkFilesystemHealth(ctx)).To(Succeed())
		_, ok := s.GetMountStatus(healthy.MountPoint)
		Expect(ok).To(BeFalse())
	})
})
