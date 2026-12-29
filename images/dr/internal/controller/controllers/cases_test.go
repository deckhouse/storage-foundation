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

package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"go.uber.org/mock/gomock"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/deckhouse/storage-foundation/api/drapi"
	replicaagent "github.com/deckhouse/storage-foundation/images/dr/internal/agent/controllers/target"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/sourceclaim"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/sourceclaim/sourceclaimmock"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/target"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/eligibility"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/ports"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/provision"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/replstatus"
)

const (
	testNS        = "app"
	sourceAddress = "10.0.1.11:8000"
	targetAddress = "10.0.2.15:8000"
)

var specCases = []specCase{
	{1, false, false, false, false, "", false, false, false, false, "-", "", ""},
	{2, false, false, false, false, "", false, false, true, false, "-", "Disconnected", ""},
	{3, false, false, false, false, "", false, false, true, true, "-", "TakenOver", ""},
	{4, false, false, false, false, "", false, true, true, false, "-", "Disconnected", "Pending"},
	{5, false, false, false, false, "", false, true, true, true, "-", "TakenOver", "Running"},
	{6, false, false, false, false, "", true, false, true, false, "-", "Disconnected", ""},
	{7, false, false, false, false, "", true, false, true, true, "-", "TakenOver", ""},
	{8, false, false, false, false, "", true, true, true, false, "-", "Disconnected", "Pending"},
	{9, false, false, false, false, "", true, true, true, true, "-", "TakenOver", "Running"},
	{10, false, false, false, true, "", false, false, false, false, "-", "", ""},
	{11, false, false, false, true, "", false, false, true, false, "-", "Disconnected", ""},
	{12, false, false, false, true, "", false, false, true, true, "-", "TakenOver", ""},
	{13, false, false, false, true, "", false, true, true, false, "-", "Disconnected", "Pending"},
	{14, false, false, false, true, "", false, true, true, true, "-", "TakenOver", "Running"},
	{15, false, false, false, true, "", true, false, true, false, "-", "Disconnected", ""},
	{16, false, false, false, true, "", true, false, true, true, "-", "TakenOver", ""},
	{17, false, false, false, true, "", true, true, true, false, "-", "Disconnected", "Pending"},
	{18, false, false, false, true, "", true, true, true, true, "-", "TakenOver", "Running"},
	{19, true, false, false, false, "", false, false, false, false, "", "", ""},
	{20, true, false, false, false, "", false, false, true, false, "Stopped", "Disconnected", ""},
	{21, true, false, false, false, "", false, false, true, true, "Stopped", "TakenOver", ""},
	{22, true, false, false, false, "", false, true, true, false, "Stopped", "Disconnected", "Pending"},
	{23, true, false, false, false, "", false, true, true, true, "Stopped", "TakenOver", "Running"},
	{24, true, false, false, false, "", true, false, true, false, "Stopped", "Disconnected", ""},
	{25, true, false, false, false, "", true, false, true, true, "Stopped", "TakenOver", ""},
	{26, true, false, false, false, "", true, true, true, false, "Stopped", "Disconnected", "Pending"},
	{27, true, false, false, false, "", true, true, true, true, "Stopped", "TakenOver", "Running"},
	{28, true, false, false, true, "", false, false, false, false, "", "", ""},
	{29, true, false, false, true, "", false, false, true, false, "Stopped", "Stopped", ""},
	{30, true, false, false, true, "", false, false, true, true, "TakenOver", "TakenOver", ""},
	{31, true, false, false, true, "", false, true, true, false, "Stopped", "Stopped", "Pending"},
	{32, true, false, false, true, "", false, true, true, true, "TakenOver", "TakenOver", "Running"},
	{33, true, false, false, true, "", true, false, true, false, "Stopped", "Stopped", ""},
	{34, true, false, false, true, "", true, false, true, true, "TakenOver", "TakenOver", ""},
	{35, true, false, false, true, "", true, true, true, false, "Stopped", "Stopped", "Pending"},
	{36, true, false, false, true, "", true, true, true, true, "TakenOver", "TakenOver", "Running"},
	{37, true, true, false, false, "", false, false, false, false, "", "", ""},
	{38, true, true, false, false, "", false, false, true, false, "Stopped", "Disconnected", ""},
	{39, true, true, false, false, "", false, false, true, true, "Stopped", "TakenOver", ""},
	{40, true, true, false, false, "", false, true, true, false, "Stopped", "Disconnected", "Pending"},
	{41, true, true, false, false, "", false, true, true, true, "Stopped", "TakenOver", "Running"},
	{42, true, true, false, false, "", true, false, true, false, "Stopped", "Disconnected", ""},
	{43, true, true, false, false, "", true, false, true, true, "Stopped", "TakenOver", ""},
	{44, true, true, false, false, "", true, true, true, false, "Stopped", "Disconnected", "Pending"},
	{45, true, true, false, false, "", true, true, true, true, "Stopped", "TakenOver", "Running"},
	{46, true, true, false, true, "", false, false, false, false, "", "", ""},
	{47, true, true, false, true, "", false, false, true, false, "Stopped", "Stopped", ""},
	{48, true, true, false, true, "", false, false, true, true, "TakenOver", "TakenOver", ""},
	{49, true, true, false, true, "", false, true, true, false, "Stopped", "Stopped", "Pending"},
	{50, true, true, false, true, "", false, true, true, true, "TakenOver", "TakenOver", "Running"},
	{51, true, true, false, true, "", true, false, true, false, "Stopped", "Stopped", ""},
	{52, true, true, false, true, "", true, false, true, true, "TakenOver", "TakenOver", ""},
	{53, true, true, false, true, "", true, true, true, false, "Stopped", "Stopped", "Pending"},
	{54, true, true, false, true, "", true, true, true, true, "TakenOver", "TakenOver", "Running"},
	{55, true, true, true, false, "", false, false, true, false, "Disconnected", "Disconnected", ""},
	{56, true, true, true, false, "", false, false, true, true, "Disconnected", "TakenOver", ""},
	{57, true, true, true, false, "", false, true, true, false, "Disconnected", "Disconnected", "Pending"},
	{58, true, true, true, false, "", false, true, true, true, "Disconnected", "TakenOver", "Running"},
	{59, true, true, true, false, "", true, false, true, false, "Disconnected", "Disconnected", ""},
	{60, true, true, true, false, "", true, false, true, true, "Disconnected", "TakenOver", ""},
	{61, true, true, true, false, "", true, true, true, false, "Disconnected", "Disconnected", "Pending"},
	{62, true, true, true, false, "", true, true, true, true, "Disconnected", "TakenOver", "Running"},
	{63, true, true, true, true, "InitialSync", false, false, true, false, "InitialSync", "InitialSync", ""},
	{64, true, true, true, true, "", false, false, true, true, "TakenOver", "TakenOver", ""},
	{65, true, true, true, true, "InitialSync", false, true, true, false, "InitialSync", "InitialSync", "Pending"},
	{66, true, true, true, true, "", false, true, true, true, "TakenOver", "TakenOver", "Running"},
	{67, true, true, true, true, "Resync", true, false, true, false, "Resync", "Resync", ""},
	{68, true, true, true, true, "Streaming", true, false, true, false, "Streaming", "Streaming", ""},
	{69, true, true, true, true, "", true, false, true, true, "TakenOver", "TakenOver", ""},
	{70, true, true, true, true, "Resync", true, true, true, false, "Resync", "Resync", "Pending"},
	{71, true, true, true, true, "Streaming", true, true, true, false, "Streaming", "Streaming", "Pending"},
	{72, true, true, true, true, "", true, true, true, true, "TakenOver", "TakenOver", "Running"},
}

var testPorts = &ports.Allocator{}

// specCase is a state of both clusters, and what the claims and the pod of the target show in it. The list holds every
// combination the rules of the replication allow.
type specCase struct {
	n                                     int
	aAlive, aPod, aAsks, link             bool
	data                                  string
	full, bPod, bTarget, released         bool
	wantSource, wantTarget, wantTargetPod string
}

func testConfig(namespace string, live client.Reader) provision.Config {
	return provision.Config{Namespace: namespace, APIReader: live, Ports: testPorts}
}

func fakeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithStatusSubresource(&corev1.Pod{}).WithIndex(&corev1.Pod{}, eligibility.PodClaimsIndex, eligibility.PodClaims).Build()
}

func peerOf(t *testing.T, peer client.Client, reachable bool) *sourceclaimmock.MockPeer {
	t.Helper()
	m := sourceclaimmock.NewMockPeer(gomock.NewController(t))
	var paired error
	if !reachable {
		paired = errors.New("connection refused")
	}
	m.EXPECT().Paired(gomock.Any(), gomock.Any(), gomock.Any()).Return(paired).AnyTimes()
	m.EXPECT().Client(gomock.Any(), gomock.Any()).Return(peer, "cluster-a", nil).AnyTimes()
	return m
}

func annotate(t *testing.T, o metav1.Object, key string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	ann := o.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[key] = string(b)
	o.SetAnnotations(ann)
}

func blockClaim(name string, uid types.UID) *corev1.PersistentVolumeClaim {
	block := corev1.PersistentVolumeBlock
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNS, Name: name, UID: uid},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			VolumeMode:  &block,
			VolumeName:  "pv-" + name,
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
		},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
	}
}

// proxiedDriver is the node plugin of the driver d with the DR proxy rolled out.
func proxiedDriver() *appsv1.DaemonSet {
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "d8-csi", Name: "csi-node"},
		Spec: appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: eligibility.RegistrarName, Args: []string{"--kubelet-registration-path=/var/lib/kubelet/csi-plugins/d/" + eligibility.ProxySocket}},
			{Name: eligibility.ProxyContainer},
		}}}},
		Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 1, UpdatedNumberScheduled: 1, NumberAvailable: 1},
	}
}

func appPod(uid types.UID, phase corev1.PodPhase, asks bool) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNS, Name: "app", UID: uid},
		Spec: corev1.PodSpec{NodeName: "n1", Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}}},
		Status: corev1.PodStatus{Phase: phase},
	}
	if asks {
		p.Annotations = map[string]string{drapi.ProjectPeersAnnotationKey: "cluster-b"}
	}
	return p
}

func holderPod(name string, owner metav1.Object, mounts []holder.Mount) *corev1.Pod {
	h := holder.PodSpec(testNS, name, "img", "n1", mounts)
	h.UID = types.UID("uid-" + name)
	h.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: owner.GetName(), UID: owner.GetUID()}}
	h.Annotations = map[string]string{drapi.SourceAddressAnnotationKey: sourceAddress, drapi.TargetAddressAnnotationKey: targetAddress}
	h.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	h.Status.Phase = corev1.PodRunning
	return h
}

// sourceCluster is the cluster A of a case.
func sourceCluster(t *testing.T, c specCase) client.Client {
	t.Helper()
	src := blockClaim("data", "u-data")
	objs := []client.Object{
		src,
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-data"}, Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "d", VolumeHandle: "h-data"}}}},
		proxiedDriver(),
	}
	if c.bTarget {
		meta := provision.ServiceClaim(src, holder.MetadataClaimName(src.UID), 1<<20)
		meta.UID = "m-" + src.UID
		objs = append(objs, meta)
		was := drapi.ReasonInitialSync
		if c.full {
			was = drapi.ReasonStreaming
		}
		annotate(t, src, drapi.ReplicationStatusAnnotationKey, drapi.SourceStatus{Peers: []drapi.PeerStatus{{Name: "cluster-b", Replication: drapi.Replication{Reason: was}}}})
	}
	if !c.aPod {
		return fakeClient(t, objs...)
	}
	pod := appPod("u-pod", corev1.PodRunning, c.aAsks)
	objs = append(objs, pod)
	if c.aAsks {
		h := holderPod(holder.Name(src.UID), pod,
			[]holder.Mount{{Volume: holder.Volume(holder.Meta, 0), Claim: holder.MetadataClaimName(src.UID)}})
		annotate(t, h, drapi.DeviceSizesAnnotationKey, map[types.UID]int64{src.UID: 1 << 30})
		objs = append(objs, h)
	}
	return fakeClient(t, objs...)
}

// targetCluster is the cluster B of a case.
func targetCluster(t *testing.T, c specCase) client.Client {
	t.Helper()
	if !c.bTarget {
		return fakeClient(t)
	}
	tgt := blockClaim("data", "t-data")
	tgt.Labels = map[string]string{drapi.SourceClaimUIDLabelKey: "u-data"}
	tgt.Annotations = map[string]string{
		drapi.SourcePeerNameAnnotationKey: "cluster-a", drapi.SourceAddressAnnotationKey: sourceAddress, drapi.TargetAddressAnnotationKey: targetAddress,
	}
	if !c.released {
		tgt.Annotations[drapi.ReplicationEnabledAnnotationKey] = "true"
	}
	was := drapi.ReasonInitialSync
	if c.full {
		was = drapi.ReasonStreaming
	}
	annotate(t, tgt, drapi.ReplicationStatusAnnotationKey, drapi.TargetStatus{SourcePeer: "cluster-a", ConsistentCopy: c.full, Replication: drapi.Replication{Reason: was}})
	h := holderPod(holder.Name(tgt.UID), tgt, []holder.Mount{
		{Volume: holder.Volume(holder.Data, 0), Claim: "data"},
		{Volume: holder.Volume(holder.Meta, 0), Claim: holder.MetadataClaimName(tgt.UID)},
		{Volume: holder.Volume(holder.Snapshot, 0), Claim: holder.SnapshotClaimName(tgt.UID)},
	})
	objs := []client.Object{tgt, h,
		provision.ServiceClaim(tgt, holder.MetadataClaimName(tgt.UID), 1<<20), provision.ServiceClaim(tgt, holder.SnapshotClaimName(tgt.UID), 1<<20)}
	if c.bPod {
		objs = append(objs, appPod("b-pod", corev1.PodPending, false))
	}
	return fakeClient(t, objs...)
}

// replicaVolume is the DRBD volume of the replica of a case.
func replicaVolume(c specCase) replicaagent.VolumeState {
	v := replicaagent.VolumeState{DiskState: "Inconsistent", ConnectionState: "Connecting"}
	if c.full {
		v.DiskState = "UpToDate"
	}
	if c.aAlive && c.aPod && c.aAsks && c.link {
		v.ConnectionState = "Connected"
		switch c.data {
		case "InitialSync", "Resync":
			v.ReplicationState, v.DiskState = "SyncTarget", "Inconsistent"
		case "Streaming":
			v.ReplicationState, v.DiskState = "Established", "UpToDate"
		}
	}
	return v
}

// replicaAgent tells on the target claim what the agent of its replica does.
func replicaAgent(t *testing.T, b client.Client, c specCase) {
	t.Helper()
	ctx := context.Background()
	pvc := &corev1.PersistentVolumeClaim{}
	if err := b.Get(ctx, types.NamespacedName{Namespace: testNS, Name: "data"}, pvc); err != nil {
		t.Fatal(err)
	}
	st := replicaagent.TargetStatus(pvc, replicaVolume(c), c.full, "")
	if c.released {
		st = drapi.TargetStatus{SourcePeer: "cluster-a", ConsistentCopy: c.full, Replication: drapi.Replication{Reason: drapi.ReasonTakenOver, Message: "Taken over."}}
	}
	st.LastTransitionTime = metav1.Now()
	if err := replstatus.Write(ctx, b, pvc, &st); err != nil {
		t.Fatal(err)
	}
}

func TestTheClaimsShowTheCasesOfTheSpec(t *testing.T) {
	ctx := context.Background()
	key := types.NamespacedName{Namespace: testNS, Name: "data"}
	for _, c := range specCases {
		a, b := sourceCluster(t, c), targetCluster(t, c)
		source := func() {
			if !c.aAlive {
				return
			}
			r := &sourceclaim.Reconciler{Client: a, Config: testConfig("d8-storage-foundation", a), Peer: peerOf(t, b, c.link)}
			if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
				t.Fatalf("case %d: the source: %v", c.n, err)
			}
		}
		source()
		if c.bTarget {
			replicaAgent(t, b, c)
		}
		r := &target.Reconciler{Client: b, Config: testConfig("d8-storage-foundation", b)}
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS}}); err != nil {
			t.Fatalf("case %d: the target: %v", c.n, err)
		}
		source()

		if c.wantSource != "-" {
			pvc := &corev1.PersistentVolumeClaim{}
			if err := a.Get(ctx, key, pvc); err != nil {
				t.Fatal(err)
			}
			st, err := drapi.SourceStatusOf(pvc)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if st != nil {
				got = string(st.Peers[0].Reason)
			}
			if got != c.wantSource {
				t.Errorf("case %d: the source claim shows %q, want %q (%+v)", c.n, got, c.wantSource, st)
			}
		}
		if c.wantTarget != "" {
			pvc := &corev1.PersistentVolumeClaim{}
			if err := b.Get(ctx, key, pvc); err != nil {
				t.Fatal(err)
			}
			st, err := drapi.TargetStatusOf(pvc)
			if err != nil {
				t.Fatal(err)
			}
			if st == nil || string(st.Reason) != c.wantTarget {
				t.Errorf("case %d: the target claim shows %+v, want %q", c.n, st, c.wantTarget)
			}
		}
		if c.wantTargetPod != "" {
			pod := &corev1.Pod{}
			if err := b.Get(ctx, types.NamespacedName{Namespace: testNS, Name: "app"}, pod); err != nil {
				t.Fatal(err)
			}
			waits := false
			for _, cond := range pod.Status.Conditions {
				if cond.Type == drapi.ConditionVolumesReady && cond.Status == corev1.ConditionFalse && cond.Reason == drapi.ReasonWaitingForReplica {
					waits = true
				}
			}
			if waits != (c.wantTargetPod == "Pending") {
				t.Errorf("case %d: the pod of the target waits for the replica: %v, want %s", c.n, waits, c.wantTargetPod)
			}
		}
	}
}
