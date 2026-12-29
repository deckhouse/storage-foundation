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

package replica

import (
	"testing"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
)

func TestStuckHandshakeBouncesAfterTheTimeout(t *testing.T) {
	v := &Volume{}
	now := time.Now()
	if v.HandshakeStuck(now) {
		t.Fatal("stuck at once")
	}
	if v.HandshakeStuck(now.Add(handshakeTimeout / 2)) {
		t.Fatal("stuck too early")
	}
	if !v.HandshakeStuck(now.Add(handshakeTimeout)) {
		t.Fatal("not stuck after the timeout")
	}
	if v.HandshakeStuck(now.Add(handshakeTimeout + time.Second)) {
		t.Fatal("stuck again right after the bounce")
	}
	v.HandshakeSince = time.Time{}
	if v.HandshakeStuck(now.Add(3 * handshakeTimeout)) {
		t.Fatal("remembered a volume that left the handshake")
	}
}

func TestTheHelperKnowsTheVolumesPlacedOnTheirLayers(t *testing.T) {
	res := &drbdutils.Resource{Devices: []drbdutils.Device{{Volume: 0, Minor: 5}, {Volume: 1, Minor: 9}}}
	r := &Registry{}
	r.Update("sfr-r-x", true, func(rs *Replica) { rs.AddVolume(1, resyncsnap.Layout{}) })
	rs := r.Get("sfr-r-x")
	if !rs.KnowsVolume(res, "9") {
		t.Fatal("minor 9 is volume 1, placed on its layers")
	}
	if rs.KnowsVolume(res, "5") {
		t.Fatal("minor 5 is volume 0, not placed yet")
	}
	if rs.KnowsVolume(res, "7") || rs.KnowsVolume(nil, "9") {
		t.Fatal("a minor DRBD does not show is not a volume")
	}
	r.Remove("sfr-r-x")
	if rs = r.Get("sfr-r-x"); rs.KnowsVolume(res, "9") {
		t.Fatal("remove must forget the volumes of the resource")
	}
}
func TestAReplicaWithALostDiskIsNotSnapshotted(t *testing.T) {
	res := &drbdutils.Resource{Devices: []drbdutils.Device{{Volume: 0, DiskState: "UpToDate"}, {Volume: 1, DiskState: "Diskless"}}}
	if lost := LostVolumes(res, 2, nil); len(lost) != 1 || !lost[1] {
		t.Fatalf("a Diskless volume is a lost disk the agent did not see yet: %v", lost)
	}
	res.Devices[1].DiskState = "Inconsistent"
	failed := map[int]*Volume{0: {}, 1: {Failure: &DiskFailure{}}}
	if lost := LostVolumes(res, 2, failed); len(lost) != 1 || !lost[1] {
		t.Fatalf("a disk that failed counts until it is in sync again: %v", lost)
	}
	if lost := LostVolumes(res, 2, nil); len(lost) != 0 {
		t.Fatal("a resync of an attached disk is snapshotted")
	}
	if lost := LostVolumes(nil, 2, nil); len(lost) != 0 {
		t.Fatal("a replica down has no disk to lose")
	}
}

func TestAFailedDiskIsAttachedAgainAtAGrowingInterval(t *testing.T) {
	v := &Volume{}
	t0 := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	if !v.MayAttach(t0) {
		t.Fatal("a disk that did not fail is attached at once")
	}
	if _, first := v.DiskFailed(t0); !first {
		t.Fatal("the first failure is reported")
	}
	if _, first := v.DiskFailed(t0.Add(time.Second)); first {
		t.Fatal("a failure is reported once")
	}
	if v.MayAttach(t0.Add(9 * time.Second)) {
		t.Fatal("the disk waits the first interval")
	}
	if !v.MayAttach(t0.Add(10 * time.Second)) {
		t.Fatal("the disk is attached after the first interval")
	}
	if v.MayAttach(t0.Add(29*time.Second)) || !v.MayAttach(t0.Add(30*time.Second)) {
		t.Fatal("a disk failing again waits twice as long")
	}
	at := t0.Add(30 * time.Second)
	for range 10 {
		at = at.Add(attachBackoffCeiling)
		if !v.MayAttach(at) {
			t.Fatalf("the interval never exceeds %s", attachBackoffCeiling)
		}
	}
	v.Failure = nil
	if !v.MayAttach(at) {
		t.Fatal("a disk that recovered is attached at once")
	}
}

func TestAFailedDiskHoldsNoPoint(t *testing.T) {
	v := &Volume{Point: true}
	v.DiskFailed(time.Now())
	if v.Point {
		t.Fatal("the disk that failed holds what it kept then, not a point of the group")
	}
}
