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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/event"

	scannerpkg "github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner"
)

var _ = Describe("scannerChangeQueue", func() {
	change := func(pod, pv string) scannerpkg.ScannerChange {
		return scannerpkg.ScannerChange{PodMountInfo: scannerpkg.PodMountInfo{PodUID: types.UID(pod), PvName: pv}}
	}
	resyncTrigger := scannerpkg.ScannerChange{MountPointScannedHasChanged: true}

	receive := func(out chan event.TypedGenericEvent[scannerpkg.ScannerChange]) scannerpkg.ScannerChange {
		var e event.TypedGenericEvent[scannerpkg.ScannerChange]
		EventuallyWithOffset(1, out).Should(Receive(&e))
		return e.Object
	}

	It("stays bounded with 10k distinct changes and a full downstream, then resyncs once", func() {
		mounted := []scannerpkg.ScannerChange{change("pod-live", "pv-live")}
		q := newScannerChangeQueue(func() []scannerpkg.ScannerChange { return mounted })
		out := make(chan event.TypedGenericEvent[scannerpkg.ScannerChange])
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		go func() { _ = q.Run(ctx, out) }()

		By("the first change is taken out for delivery and blocks on the full downstream")
		q.OnScannerChanged(change("pod-0", "pv-0"))
		Eventually(func() int { waiting, _ := q.stats(); return waiting }).Should(BeZero())

		start := time.Now()
		for i := 1; i <= 10000; i++ {
			q.OnScannerChanged(change(fmt.Sprintf("pod-%d", i), fmt.Sprintf("pv-%d", i)))
			waiting, _ := q.stats()
			Expect(waiting).To(BeNumerically("<=", maxQueuedScannerChanges))
		}
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
		waiting, resync := q.stats()
		Expect(resync).To(BeTrue(), "overflow is turned into a resync")
		Expect(waiting).To(BeZero(), "the changes it covers are released")

		Expect(receive(out)).To(Equal(change("pod-0", "pv-0")))
		Expect(receive(out)).To(Equal(resyncTrigger), "every VAA of the node, including unmounted ones")
		Expect(receive(out)).To(Equal(mounted[0]), "every currently mounted volume")
		Consistently(out, 50*time.Millisecond).ShouldNot(Receive())
	})

	It("delivers every distinct change, and a change repeated during delivery again", func() {
		q := newScannerChangeQueue(nil)
		out := make(chan event.TypedGenericEvent[scannerpkg.ScannerChange])
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		go func() { _ = q.Run(ctx, out) }()

		q.OnScannerChanged(change("pod", "pv-a"))
		q.OnScannerChanged(change("pod", "pv-b"))
		q.OnScannerChanged(change("pod", "pv-a"))

		Expect(receive(out).PvName).To(Equal("pv-a"))
		// pv-a was taken out for delivery; repeating it now must not be lost.
		q.OnScannerChanged(change("pod", "pv-a"))
		Expect(receive(out).PvName).To(Equal("pv-b"))
		Expect(receive(out).PvName).To(Equal("pv-a"))
		Consistently(out, 50*time.Millisecond).ShouldNot(Receive())
	})

	It("stops with the context while blocked, releases what waits and accepts nothing more", func() {
		q := newScannerChangeQueue(nil)
		out := make(chan event.TypedGenericEvent[scannerpkg.ScannerChange]) // nobody reads
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan error, 1)
		go func() { stopped <- q.Run(ctx, out) }()

		for i := range 10 {
			q.OnScannerChanged(change("pod", fmt.Sprintf("pv-%d", i)))
		}
		cancel()
		Eventually(stopped).Should(Receive(BeNil()))

		waiting, _ := q.stats()
		Expect(waiting).To(BeZero())
		q.OnScannerChanged(change("pod", "pv-late"))
		waiting, resync := q.stats()
		Expect(waiting).To(BeZero())
		Expect(resync).To(BeFalse())
	})
})
