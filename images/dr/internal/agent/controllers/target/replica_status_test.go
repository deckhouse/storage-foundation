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

package target

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/replica"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
)

func TestWaitsForResync(t *testing.T) {
	res := func(disk drbdutils.DiskState, pd drbdutils.PeerDevice) *drbdutils.Resource {
		return &drbdutils.Resource{
			Devices:     []drbdutils.Device{{DiskState: disk}},
			Connections: []drbdutils.Connection{{PeerNodeID: drbdconverge.SourceNodeID, PeerDevices: []drbdutils.PeerDevice{pd}}},
		}
	}
	est := func(peerDisk drbdutils.DiskState) drbdutils.PeerDevice {
		return drbdutils.PeerDevice{ReplicationState: "Established", PeerDiskState: peerDisk}
	}
	cases := []struct {
		name string
		res  *drbdutils.Resource
		want bool
	}{
		{"up to date and established", res("UpToDate", est("UpToDate")), false},
		{"waiting for the bitmap", res("Outdated", drbdutils.PeerDevice{ReplicationState: "WFBitMapT", PeerDiskState: "UpToDate"}), true},
		{"inconsistent with no resync", res("Inconsistent", est("UpToDate")), true},
		{"inconsistent while a resync runs", res("Inconsistent", drbdutils.PeerDevice{ReplicationState: "SyncTarget", PeerDiskState: "UpToDate"}), false},
		{"inconsistent with a diskless source", res("Inconsistent", est("Diskless")), false},
	}
	for _, c := range cases {
		if got := (replicaStatus{c.res}).waitsForResync(0); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestVolumesOfAResourceAreJudgedApart(t *testing.T) {
	res := &drbdutils.Resource{
		Devices: []drbdutils.Device{{Volume: 0, Minor: 5, DiskState: "UpToDate"}, {Volume: 1, Minor: 6, DiskState: "Inconsistent"}},
		Connections: []drbdutils.Connection{{PeerNodeID: 0, PeerDevices: []drbdutils.PeerDevice{
			{Volume: 0, ReplicationState: "Established", PeerDiskState: "UpToDate", OutOfSync: 8},
			{Volume: 1, ReplicationState: "Established", PeerDiskState: "UpToDate"},
		}}},
	}
	st := replicaStatus{res}
	if st.waitsForResync(0) {
		t.Error("volume 0 is in sync")
	}
	if !st.waitsForResync(1) {
		t.Error("volume 1 waits for a resync that does not start")
	}
	if !st.consistent(0) || st.consistent(1) {
		t.Error("only volume 0 is consistent")
	}
	if !st.hasStaleBits(0) {
		t.Error("volume 0 has stale bits")
	}
}

func TestInSyncNeedsEveryVolumeAndAConnectedSource(t *testing.T) {
	res := func(conn drbdutils.ConnectionState, disks []drbdutils.DiskState, repl ...drbdutils.ReplicationState) *drbdutils.Resource {
		r := &drbdutils.Resource{}
		c := drbdutils.Connection{ConnectionState: conn}
		for i, d := range disks {
			r.Devices = append(r.Devices, drbdutils.Device{Volume: i, DiskState: d})
			c.PeerDevices = append(c.PeerDevices, drbdutils.PeerDevice{Volume: i, ReplicationState: repl[i]})
		}
		r.Connections = []drbdutils.Connection{c}
		return r
	}
	cases := []struct {
		name string
		res  *drbdutils.Resource
		want bool
	}{
		{"all in sync", res("Connected", []drbdutils.DiskState{"UpToDate", "UpToDate"}, "Established", "Established"), true},
		{"one volume still resyncs", res("Connected", []drbdutils.DiskState{"UpToDate", "Inconsistent"}, "Established", "SyncTarget"), false},
		{"disconnected", res("Connecting", []drbdutils.DiskState{"UpToDate", "UpToDate"}, "Off", "Off"), false},
	}
	for _, c := range cases {
		if got := (replicaStatus{c.res}).inSync(2); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAReplicaStillConnectedToAStoppedSourceShowsItStopped(t *testing.T) {
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{}}}
	v := VolumeState{DiskState: drbdutils.DiskUpToDate, ConnectionState: drbdutils.ConnectionConnected, ReplicationState: drbdutils.ReplicationEstablished}
	if st := TargetStatus(pvc, v, true, ""); st.Reason != drapi.ReasonStopped || !st.ConsistentCopy {
		t.Errorf("the replica shows %+v", st)
	}
	pvc.Annotations[drapi.SourceAddressAnnotationKey] = "10.0.1.11:8000"
	if st := TargetStatus(pvc, v, true, ""); st.Reason != drapi.ReasonStreaming {
		t.Errorf("the replica of a running source shows %+v", st)
	}
}

func TestRecoveryRequiresACommonPoint(t *testing.T) {
	claims := []*corev1.PersistentVolumeClaim{}
	for _, name := range []string{"data", "logs"} {
		claims = append(claims, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "app", Annotations: map[string]string{drapi.SourceAddressAnnotationKey: "source"}}})
	}
	r := &Reconciler{Client: fake.NewClientBuilder().WithObjects(claims[0], claims[1]).Build(), Replicas: &replica.Node{}}
	const resource = "test"
	r.Replicas.Update(resource, true, func(rs *replica.Replica) {
		for i := range claims {
			rs.AddVolume(i, resyncsnap.Layout{})
		}
	})
	res := &drbdutils.Resource{Devices: []drbdutils.Device{{Volume: 0, DiskState: "UpToDate"}, {Volume: 1, DiskState: "Inconsistent"}},
		Connections: []drbdutils.Connection{{PeerNodeID: drbdconverge.SourceNodeID, ConnectionState: "Connected", PeerDevices: []drbdutils.PeerDevice{{Volume: 0, ReplicationState: "Established"}, {Volume: 1, ReplicationState: "SyncTarget"}}}}}
	check := func(step string, states []resyncsnap.State, want bool) {
		t.Helper()
		if err := r.report(t.Context(), resource, claims, res, states, nil); err != nil {
			t.Fatal(err)
		}
		for i, c := range claims {
			got := &corev1.PersistentVolumeClaim{}
			if err := r.Client.Get(t.Context(), client.ObjectKeyFromObject(c), got); err != nil {
				t.Fatal(err)
			}
			st, err := drapi.TargetStatusOf(got)
			if err != nil || st == nil || st.ConsistentCopy != want || i == 0 && st.Reason != drapi.ReasonStreaming {
				t.Errorf("%s: claim %s: got %+v, %v, want consistentCopy=%t", step, c.Name, st, err, want)
			}
		}
	}
	idle := []resyncsnap.State{resyncsnap.StateIdle, resyncsnap.StateIdle}
	armed := []resyncsnap.State{resyncsnap.StateArmed, resyncsnap.StateArmed}
	r.observe(t.Context(), resource, 2, res)
	check("first sync", idle, false)
	res.Devices[1].DiskState = "UpToDate"
	res.Connections[0].PeerDevices[1].ReplicationState = "Established"
	r.observe(t.Context(), resource, 2, res)
	check("both current", idle, true)
	res.Connections[0].PeerDevices[1].ReplicationState = "SyncTarget"
	check("resync without a snapshot", idle, false)
	res.Connections[0].PeerDevices[1].ReplicationState = "Established"
	check("ready again", idle, true)
	check("partial snapshots", []resyncsnap.State{resyncsnap.StateArmed, resyncsnap.StateIdle}, false)
	check("invalid snapshot", []resyncsnap.State{resyncsnap.StateInvalid, resyncsnap.StateIdle}, false)
	res.Devices[1].DiskState = "Inconsistent"
	res.Connections[0].PeerDevices[1].ReplicationState = "SyncTarget"
	r.observe(t.Context(), resource, 2, res)
	check("protected resync", armed, true)
	check("rolling back", []resyncsnap.State{resyncsnap.StateMerging, resyncsnap.StateArmed}, true)
	res.Devices[1].DiskState = "Diskless"
	check("diskless before observation", armed, false)
	r.Replicas.Update(resource, false, func(rs *replica.Replica) { rs.Volumes[1].Failure = &replica.DiskFailure{} })
	check("invalid snapshot", []resyncsnap.State{resyncsnap.StateInvalid, resyncsnap.StateIdle}, false)
	res.Devices[1].DiskState = "Inconsistent"
	check("failed disk reattaching", armed, false)
	res.Devices[1].DiskState = "UpToDate"
	res.Connections[0].PeerDevices[1].ReplicationState = "Established"
	r.observe(t.Context(), resource, 2, res)
	check("recovered", idle, true)
	res.Devices = res.Devices[:1]
	check("missing device", idle, false)
}
