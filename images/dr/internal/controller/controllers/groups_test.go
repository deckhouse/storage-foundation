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
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	testclock "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/sourceclaim"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/sourcepod"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/target"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/seal"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
	"github.com/deckhouse/storage-foundation/images/dr/internal/sizing"
)

func targetClaimOf(name string, uid, source types.UID, address string) *corev1.PersistentVolumeClaim {
	c := blockClaim(name, uid)
	c.Labels = map[string]string{drapi.SourceClaimUIDLabelKey: string(source)}
	c.Annotations = map[string]string{drapi.ReplicationEnabledAnnotationKey: "true", drapi.SourcePeerNameAnnotationKey: "cluster-a"}
	if address != "" {
		c.Annotations[drapi.SourceAddressAnnotationKey] = address
	}
	return c
}

func targetHolders(t *testing.T, c client.Client) []corev1.Pod {
	t.Helper()
	pods, err := holder.List(context.Background(), c, "", holder.RoleTarget)
	if err != nil {
		t.Fatal(err)
	}
	var res []corev1.Pod
	for _, p := range pods {
		res = append(res, *p)
	}
	return res
}

func reconcileTargets(t *testing.T, r *target.Reconciler) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS}}); err != nil {
		t.Fatal(err)
	}
}

func TestTheTargetClaimsOfOneSourceAddressShareAHolderInTheOrderOfTheirSources(t *testing.T) {
	c := fakeClient(t,
		targetClaimOf("b", "t-b", "u-1", "10.0.1.11:8000"),
		targetClaimOf("a", "t-a", "u-2", "10.0.1.11:8000"),
		targetClaimOf("other", "t-o", "u-3", "10.0.1.12:8000"),
	)
	reconcileTargets(t, &target.Reconciler{Client: c, Config: testConfig("d8", c)})
	holders := targetHolders(t, c)
	if len(holders) != 2 {
		t.Fatalf("got %d holders, want one per source address", len(holders))
	}
	for _, h := range holders {
		claims := holder.Claims(&h, holder.Data)
		switch h.Name {
		case holder.Name("t-b"):
			if !slices.Equal(claims, []string{"b", "a"}) {
				t.Errorf("the holder maps %v, want the claims in the order of their sources", claims)
			}
			if got := holder.Claims(&h, holder.Snapshot); !slices.Equal(got, []string{holder.SnapshotClaimName("t-b"), holder.SnapshotClaimName("t-a")}) {
				t.Errorf("the holder maps the snapshot claims %v", got)
			}
		case holder.Name("t-o"):
		default:
			t.Errorf("unexpected holder %s", h.Name)
		}
	}
	meta := &corev1.PersistentVolumeClaim{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testNS, Name: holder.MetadataClaimName("t-a")}, meta); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(meta.Finalizers, drapi.Finalizer) || meta.OwnerReferences[0].UID != "t-a" {
		t.Errorf("the metadata claim belongs to its target claim and keeps a finalizer: %+v", meta.ObjectMeta)
	}
}

func TestTheTargetClaimsWaitBeforeTheyFormANewGroup(t *testing.T) {
	clk := testclock.NewFakePassiveClock(time.Unix(1000, 0))
	a, b := targetClaimOf("a", "t-a", "u-1", "10.0.1.11:8000"), targetClaimOf("b", "t-b", "u-2", "10.0.1.11:8000")
	c := fakeClient(t, a, b)
	r := &target.Reconciler{Client: c, Config: testConfig("d8", c), Clock: clk}
	reconcileTargets(t, r)
	if len(targetHolders(t, c)) != 1 {
		t.Fatal("the two claims share a holder")
	}
	// The pod of the source started on another node: its claims get the new address one at a time.
	if err := kube.PatchAnnotations(context.Background(), c, a, map[string]string{drapi.SourceAddressAnnotationKey: "10.0.1.12:8001"}); err != nil {
		t.Fatal(err)
	}
	reconcileTargets(t, r)
	if hs := targetHolders(t, c); len(hs) != 1 || hs[0].DeletionTimestamp != nil {
		t.Fatal("the holder stays while the source moves its claims")
	}
	if err := kube.PatchAnnotations(context.Background(), c, b, map[string]string{drapi.SourceAddressAnnotationKey: "10.0.1.12:8001"}); err != nil {
		t.Fatal(err)
	}
	clk.SetTime(clk.Now().Add(time.Minute))
	reconcileTargets(t, r)
	hs := targetHolders(t, c)
	if len(hs) != 1 || !slices.Equal(holder.Claims(&hs[0], holder.Data), []string{"a", "b"}) {
		t.Fatalf("the claims keep their holder once they agree again: %v", hs)
	}
}

func TestAHolderThatNeverGotANodeGoesWithItsGroup(t *testing.T) {
	clk := testclock.NewFakePassiveClock(time.Unix(1000, 0))
	a := targetClaimOf("a", "t-a", "u-1", "10.0.1.11:8000")
	c := fakeClient(t, a)
	r := &target.Reconciler{Client: c, Config: testConfig("d8", c), Clock: clk}
	reconcileTargets(t, r)
	if err := c.Create(context.Background(), targetClaimOf("b", "t-b", "u-2", "10.0.1.11:8000")); err != nil {
		t.Fatal(err)
	}
	reconcileTargets(t, r)
	clk.SetTime(clk.Now().Add(time.Minute))
	reconcileTargets(t, r)
	reconcileTargets(t, r)
	hs := targetHolders(t, c)
	if len(hs) != 1 || hs[0].DeletionTimestamp != nil || !slices.Equal(holder.Claims(&hs[0], holder.Data), []string{"a", "b"}) {
		t.Fatalf("the holder of the old group is gone and the new group has one: %v", hs)
	}
}

func TestTheClaimsKeepTheAddressOfAHolderThatStopsRunning(t *testing.T) {
	a := targetClaimOf("a", "t-a", "u-1", "10.0.1.11:8000")
	c := fakeClient(t, a)
	r := &target.Reconciler{Client: c, Config: testConfig("d8", c)}
	reconcileTargets(t, r)
	setHolder := func(phase corev1.PodPhase) {
		t.Helper()
		h := targetHolders(t, c)[0]
		h.SetAnnotations(map[string]string{drapi.TargetAddressAnnotationKey: "10.0.2.15:8001"})
		h.Spec.NodeName = "n1"
		if err := c.Update(context.Background(), &h); err != nil {
			t.Fatal(err)
		}
		h.Status.Phase = phase
		if err := c.Status().Update(context.Background(), &h); err != nil {
			t.Fatal(err)
		}
	}
	address := func() string {
		t.Helper()
		got := &corev1.PersistentVolumeClaim{}
		if err := c.Get(context.Background(), client.ObjectKeyFromObject(a), got); err != nil {
			t.Fatal(err)
		}
		return got.Annotations[drapi.TargetAddressAnnotationKey]
	}
	setHolder(corev1.PodRunning)
	reconcileTargets(t, r)
	if address() != "10.0.2.15:8001" {
		t.Fatalf("the claim has the address of its running holder, got %q", address())
	}
	setHolder(corev1.PodPending)
	reconcileTargets(t, r)
	if address() != "10.0.2.15:8001" {
		t.Fatalf("the claim keeps the address while the holder does not run, got %q", address())
	}
}

func TestAClaimWhoseSourceStoppedStaysWithItsHolder(t *testing.T) {
	a, b := targetClaimOf("a", "t-a", "u-1", "10.0.1.11:8000"), targetClaimOf("b", "t-b", "u-2", "10.0.1.11:8000")
	c := fakeClient(t, a, b)
	r := &target.Reconciler{Client: c, Config: testConfig("d8", c)}
	reconcileTargets(t, r)
	for _, pvc := range []*corev1.PersistentVolumeClaim{a, b} {
		if err := kube.PatchAnnotations(context.Background(), c, pvc, map[string]string{drapi.SourceAddressAnnotationKey: ""}); err != nil {
			t.Fatal(err)
		}
	}
	reconcileTargets(t, r)
	if hs := targetHolders(t, c); len(hs) != 1 || hs[0].DeletionTimestamp != nil {
		t.Fatalf("the holder keeps the claims of a stopped source: %v", hs)
	}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(a), pvc); err != nil {
		t.Fatal(err)
	}
	if st, _ := drapi.TargetStatusOf(pvc); st == nil || st.Reason != drapi.ReasonStopped {
		t.Fatalf("the claim of a stopped source shows %+v", st)
	}
}

func TestTheSourceHandsTheTargetItsSecretSealed(t *testing.T) {
	ctx := context.Background()
	b := fakeClient(t, targetClaimOf("data", "t-data", "u-data", sourceAddress))
	r := &target.Reconciler{Client: b, Config: testConfig("d8", b)}
	reconcileTargets(t, r)
	// The scheduler places the holder and kubelet starts it.
	h := targetHolders(t, b)[0]
	h.Spec.NodeName = "b1"
	if err := b.Update(ctx, &h); err != nil {
		t.Fatal(err)
	}
	h.Status.Phase = corev1.PodRunning
	if err := b.Status().Update(ctx, &h); err != nil {
		t.Fatal(err)
	}
	if err := b.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "b1"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.2.15"}}}}); err != nil {
		t.Fatal(err)
	}
	reconcileTargets(t, r)

	tgt := &corev1.PersistentVolumeClaim{}
	if err := b.Get(ctx, types.NamespacedName{Namespace: testNS, Name: "data"}, tgt); err != nil {
		t.Fatal(err)
	}
	key := tgt.Annotations[drapi.SealingKeyAnnotationKey]
	if key == "" || tgt.Annotations[drapi.TargetAddressAnnotationKey] == "" {
		t.Fatalf("the target publishes its key and its address: %v", tgt.Annotations)
	}
	sealed, err := seal.Seal(key, []byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if err := kube.PatchAnnotations(ctx, b, tgt, map[string]string{drapi.SealedSecretAnnotationKey: sealed}); err != nil {
		t.Fatal(err)
	}
	reconcileTargets(t, r)
	sec := &corev1.Secret{}
	if err := b.Get(ctx, types.NamespacedName{Namespace: "d8", Name: holder.SharedSecretName(h.Name)}, sec); err != nil {
		t.Fatal(err)
	}
	if string(sec.Data[holder.SecretKey]) != "0123456789abcdef" {
		t.Fatalf("the secret of the holder is %q", sec.Data[holder.SecretKey])
	}
	reconcileTargets(t, r)
	if err := b.Get(ctx, types.NamespacedName{Namespace: testNS, Name: "data"}, tgt); err != nil {
		t.Fatal(err)
	}
	if tgt.Annotations[drapi.SealingKeyAnnotationKey] != "" || tgt.Annotations[drapi.SealedSecretAnnotationKey] != "" {
		t.Fatalf("the claim forgets the key and the sealed secret once the secret is kept: %v", tgt.Annotations)
	}
}

func TestATakeOverLetsTheClaimsGoWithTheirServiceClaims(t *testing.T) {
	ctx := context.Background()
	c := specCase{aAlive: false, bTarget: true, released: true, full: true}
	b := targetCluster(t, c)
	r := &target.Reconciler{Client: b, Config: testConfig("d8", b)}
	reconcileTargets(t, r)
	if hs := targetHolders(t, b); len(hs) != 1 || hs[0].DeletionTimestamp != nil {
		t.Fatalf("the holder stays until its agent tells the take-over: %v", hs)
	}
	replicaAgent(t, b, c)
	reconcileTargets(t, r)
	tgt := &corev1.PersistentVolumeClaim{}
	if err := b.Get(ctx, types.NamespacedName{Namespace: testNS, Name: "data"}, tgt); err != nil {
		t.Fatal(err)
	}
	st, _ := drapi.TargetStatusOf(tgt)
	if st == nil || st.Reason != drapi.ReasonTakenOver || !st.ConsistentCopy {
		t.Fatalf("the claim shows %+v", st)
	}
	for _, name := range []string{holder.MetadataClaimName("t-data"), holder.SnapshotClaimName("t-data")} {
		s := &corev1.PersistentVolumeClaim{}
		if err := b.Get(ctx, types.NamespacedName{Namespace: testNS, Name: name}, s); err != nil {
			t.Fatal(err)
		}
		if s.DeletionTimestamp == nil {
			t.Errorf("the claim %s goes with the take-over", name)
		}
	}
	if hs := targetHolders(t, b); len(hs) != 0 && hs[0].DeletionTimestamp == nil {
		t.Errorf("the holder goes with the take-over: %v", hs)
	}
}

func TestAPodGetsTheHolderOfItsClaimsOnItsNode(t *testing.T) {
	ctx := context.Background()
	src := blockClaim("data", "u-data")
	pod := appPod("u-pod", corev1.PodRunning, true)
	pod.Spec.PriorityClassName = "production-medium"
	c := fakeClient(t, src, pod, proxiedDriver(),
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-data"}, Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "d", VolumeHandle: "h-data"}}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.1.11"}}}})
	r := &sourcepod.Reconciler{Client: c, Config: testConfig("d8", c)}
	if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pod)}); err != nil {
		t.Fatal(err)
	}
	h := &corev1.Pod{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: testNS, Name: holder.Name("u-data")}, h); err != nil {
		t.Fatal(err)
	}
	if h.Spec.NodeName != "n1" || !kube.OwnedBy(h, pod.UID) || h.Spec.PriorityClassName != "production-medium" || h.Annotations[drapi.SourceAddressAnnotationKey] == "" {
		t.Fatalf("the holder runs on the node of the pod, belongs to it, has its priority and listens: %+v", h.ObjectMeta)
	}
	if got := holder.Claims(h, holder.Meta); !slices.Equal(got, []string{holder.MetadataClaimName("u-data")}) {
		t.Fatalf("the holder maps %v", got)
	}

	other := appPod("u-other", corev1.PodRunning, true)
	other.Name = "other"
	if err := c.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(other)}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: testNS, Name: holder.Name("u-data")}, h); err == nil && kube.OwnedBy(h, other.UID) {
		t.Fatal("a second pod does not get the claims of the first")
	}
}

func TestAReplicaWhoseHolderDoesNotRunIsDisconnected(t *testing.T) {
	ctx := context.Background()
	c := specCase{aAlive: true, aPod: true, aAsks: true, link: true, data: "Streaming", full: true, bTarget: true}
	a, b := sourceCluster(t, c), targetCluster(t, c)
	h := &corev1.Pod{}
	if err := b.Get(ctx, types.NamespacedName{Namespace: testNS, Name: holder.Name("t-data")}, h); err != nil {
		t.Fatal(err)
	}
	h.Status.Phase = corev1.PodPending
	if err := b.Status().Update(ctx, h); err != nil {
		t.Fatal(err)
	}
	reconcileTargets(t, &target.Reconciler{Client: b, Config: testConfig("d8", b)})
	sr := &sourceclaim.Reconciler{Client: a, Peer: peerOf(t, b, true)}
	if _, err := sr.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: "data"}}); err != nil {
		t.Fatal(err)
	}
	for name, cl := range map[string]client.Client{"source": a, "target": b} {
		pvc := &corev1.PersistentVolumeClaim{}
		if err := cl.Get(ctx, types.NamespacedName{Namespace: testNS, Name: "data"}, pvc); err != nil {
			t.Fatal(err)
		}
		var reason drapi.Reason
		if name == "source" {
			st, _ := drapi.SourceStatusOf(pvc)
			reason = st.Peers[0].Reason
		} else {
			st, _ := drapi.TargetStatusOf(pvc)
			reason = st.Reason
		}
		if reason != drapi.ReasonDisconnected {
			t.Errorf("the %s claim of a replica whose holder does not run shows %s", name, reason)
		}
	}
}

func TestAPodWaitsForAllItsClaimsBeforeItGetsAHolder(t *testing.T) {
	ctx := context.Background()
	first, second := blockClaim("data", "u-data"), blockClaim("logs", "u-logs")
	second.Spec.VolumeName = ""
	second.Status = corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending}
	pod := appPod("u-pod", corev1.PodRunning, true)
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: "logs", VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "logs"}}})
	pv := func(name string) *corev1.PersistentVolume {
		return &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-" + name}, Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "d", VolumeHandle: "h-" + name}}}}
	}
	c := fakeClient(t, first, second, pod, proxiedDriver(), pv("data"), pv("logs"),
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.1.11"}}}})
	r := &sourcepod.Reconciler{Client: c, Config: testConfig("d8", c)}
	res, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pod)})
	if err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter == 0 {
		t.Fatal("the pod is reconciled again while a claim is not bound")
	}
	if hs, err := holder.List(ctx, c, testNS, holder.RoleSource); err != nil || len(hs) != 0 {
		t.Fatalf("no holder while a claim is not bound: %v %v", hs, err)
	}

	if err := c.Delete(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, blockClaim("logs", "u-logs")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pod)}); err != nil {
		t.Fatal(err)
	}
	h := &corev1.Pod{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: testNS, Name: holder.Name("u-data")}, h); err != nil {
		t.Fatal(err)
	}
	if got := holder.Claims(h, holder.Meta); !slices.Equal(got, []string{holder.MetadataClaimName("u-data"), holder.MetadataClaimName("u-logs")}) {
		t.Fatalf("the holder maps %v", got)
	}
}

func TestServiceClaimsExcludeExtraTargetCapacity(t *testing.T) {
	tgt := targetClaimOf("a", "t-a", "u-1", "10.0.1.11:8000")
	tgt.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("1052408Ki")
	tgt.Status.Capacity[corev1.ResourceStorage] = resource.MustParse("1032Mi")
	c := fakeClient(t, tgt)
	reconcileTargets(t, &target.Reconciler{Client: c, Config: testConfig("d8", c)})
	want := map[string]int64{
		holder.MetadataClaimName("t-a"): 1 << 20,
		holder.SnapshotClaimName("t-a"): 1033 << 20,
	}
	for name, size := range want {
		pvc := &corev1.PersistentVolumeClaim{}
		if err := c.Get(context.Background(), types.NamespacedName{Namespace: testNS, Name: name}, pvc); err != nil {
			t.Fatal(err)
		}
		if got := pvc.Spec.Resources.Requests.Storage().Value(); got != size {
			t.Errorf("the claim %s asks for %d bytes, want %d for the source device", name, got, size)
		}
	}
}

func TestTheServiceClaimsGrowWhenTheSourceDeviceGrows(t *testing.T) {
	ctx := context.Background()
	tgt := targetClaimOf("a", "t-a", "u-1", "10.0.1.11:8000")
	tgt.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("1Gi")
	delete(tgt.Status.Capacity, corev1.ResourceStorage)
	c := fakeClient(t, tgt)
	r := &target.Reconciler{Client: c, Config: testConfig("d8", c)}
	reconcileTargets(t, r)
	if len(targetHolders(t, c)) != 1 {
		t.Fatal("the claims get a holder")
	}
	bound := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(tgt), bound); err != nil {
		t.Fatal(err)
	}
	bound.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("1052408Ki")
	if err := c.Update(ctx, bound); err != nil {
		t.Fatal(err)
	}
	reconcileTargets(t, r)
	want := map[string]int64{
		holder.MetadataClaimName("t-a"): sizing.MetadataSizeBytes(1052408 << 10),
		holder.SnapshotClaimName("t-a"): sizing.SnapshotSizeBytes(1052408 << 10),
	}
	for name, least := range want {
		pvc := &corev1.PersistentVolumeClaim{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: testNS, Name: name}, pvc); err != nil {
			t.Fatal(err)
		}
		if got := pvc.Spec.Resources.Requests.Storage().Value(); got < least {
			t.Errorf("the claim %s asks for %d bytes, want at least %d for the bound volume", name, got, least)
		}
	}
}

func TestSourceWaitsForDeletingMetadataBeforeReplacingTheHolder(t *testing.T) {
	ctx := t.Context()
	c := sourceCluster(t, specCase{aPod: true, aAsks: true, bTarget: true})
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.1.11"}}}}
	if err := c.Create(ctx, node); err != nil {
		t.Fatal(err)
	}
	h := &corev1.Pod{}
	hkey := client.ObjectKey{Namespace: testNS, Name: holder.Name("u-data")}
	meta := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: testNS, Name: holder.MetadataClaimName("u-data")}
	if err := c.Get(ctx, key, meta); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, meta); err != nil {
		t.Fatal(err)
	}
	claims := &sourceclaim.Reconciler{Client: c}
	release := func() {
		t.Helper()
		if _, err := claims.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	release()
	if err := c.Get(ctx, hkey, h); err != nil || h.DeletionTimestamp != nil {
		t.Fatalf("the running holder must stay: %v", err)
	}
	h.Status.Phase = corev1.PodPending
	if err := c.Status().Update(ctx, h); err != nil {
		t.Fatal(err)
	}
	release()
	if err := c.Get(ctx, hkey, h); !apierrors.IsNotFound(err) {
		t.Fatalf("the pending holder still blocks the claim: %v", err)
	}
	pods := &sourcepod.Reconciler{Client: c, Config: testConfig("d8", c)}
	req := ctrl.Request{NamespacedName: client.ObjectKey{Namespace: testNS, Name: "app"}}
	if res, err := pods.Reconcile(ctx, req); err != nil || res.RequeueAfter == 0 {
		t.Fatalf("expected a retry while the metadata claim is deleting: %v, %v", res, err)
	}
	if err := c.Get(ctx, hkey, h); !apierrors.IsNotFound(err) {
		t.Fatalf("a holder was created before the old metadata claim disappeared: %v", err)
	}
	release()
	if err := c.Get(ctx, key, meta); !apierrors.IsNotFound(err) {
		t.Fatalf("the old metadata claim still exists: %v", err)
	}
	if _, err := pods.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, key, meta); err != nil || meta.DeletionTimestamp != nil {
		t.Fatalf("expected a new metadata claim: %v", err)
	}
	if err := c.Get(ctx, hkey, h); err != nil || !holder.HasClaim(h, key.Name) {
		t.Fatalf("expected a holder for the new metadata claim: %v", err)
	}
}

func TestTakeOverWaitsForEveryClaimBeforeRegrouping(t *testing.T) {
	ctx := t.Context()
	clk := testclock.NewFakePassiveClock(time.Now())
	a, b := targetClaimOf("a", "t-a", "u-1", "10.0.1.11:8000"), targetClaimOf("b", "t-b", "u-2", "10.0.1.11:8000")
	c := fakeClient(t, a, b)
	r := &target.Reconciler{Client: c, Config: testConfig("d8", c), Clock: clk}
	reconcileTargets(t, r)
	h := targetHolders(t, c)[0]
	if err := kube.PatchAnnotations(ctx, c, a, map[string]string{drapi.ReplicationEnabledAnnotationKey: ""}); err != nil {
		t.Fatal(err)
	}
	reconcileTargets(t, r)
	for _, pvc := range []*corev1.PersistentVolumeClaim{b, a} {
		clk.SetTime(clk.Now().Add(time.Minute))
		reconcileTargets(t, r)
		if hs := targetHolders(t, c); len(hs) != 1 || hs[0].Name != h.Name || hs[0].DeletionTimestamp != nil {
			t.Fatal("the original holder must stay until both claims report take-over")
		}
		for _, kind := range []holder.Kind{holder.Meta, holder.Snapshot} {
			for _, name := range holder.Claims(&h, kind) {
				s := &corev1.PersistentVolumeClaim{}
				if err := c.Get(ctx, client.ObjectKey{Namespace: testNS, Name: name}, s); err != nil || s.DeletionTimestamp != nil {
					t.Fatalf("service claim %s removed early: %v", name, err)
				}
			}
		}
		if err := c.Get(ctx, client.ObjectKeyFromObject(pvc), pvc); err != nil {
			t.Fatal(err)
		}
		if st, _ := drapi.TargetStatusOf(pvc); st != nil && st.Reason == drapi.ReasonTakenOver {
			t.Fatal("controller reported take-over before the agent")
		}
		annotate(t, pvc, drapi.ReplicationStatusAnnotationKey, drapi.TargetStatus{SourcePeer: "cluster-a", Replication: drapi.Replication{Reason: drapi.ReasonTakenOver, LastTransitionTime: metav1.Now()}})
		if err := c.Update(ctx, pvc); err != nil {
			t.Fatal(err)
		}
	}
	reconcileTargets(t, r)
	if hs := targetHolders(t, c); len(hs) > 0 && hs[0].DeletionTimestamp == nil {
		t.Fatal("holder still active after both acknowledgements")
	}
}
