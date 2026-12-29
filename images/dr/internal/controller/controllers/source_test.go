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

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/sourceclaim"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

func caseClusters(t *testing.T, n int) (client.Client, client.Client) {
	t.Helper()
	i := slices.IndexFunc(specCases, func(c specCase) bool { return c.n == n })
	return sourceCluster(t, specCases[i]), targetCluster(t, specCases[i])
}

func reconcileSource(t *testing.T, a, b client.Client) (*drapi.SourceStatus, *corev1.PersistentVolumeClaim) {
	t.Helper()
	ctx := context.Background()
	key := types.NamespacedName{Namespace: testNS, Name: "data"}
	r := &sourceclaim.Reconciler{Client: a, Config: testConfig("d8-storage-foundation", a), Peer: peerOf(t, b, true)}
	if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	src, tgt := &corev1.PersistentVolumeClaim{}, &corev1.PersistentVolumeClaim{}
	if err := a.Get(ctx, key, src); err != nil {
		t.Fatal(err)
	}
	if err := b.Get(ctx, key, tgt); err != nil {
		t.Fatal(err)
	}
	st, err := drapi.SourceStatusOf(src)
	if err != nil || st == nil {
		t.Fatalf("the source claim shows %v %v", st, err)
	}
	return st, tgt
}

func TestASourceWhosePodDoesNotRunYetIsStopped(t *testing.T) {
	ctx := context.Background()
	a, b := caseClusters(t, 68)
	pod := &corev1.Pod{}
	if err := a.Get(ctx, types.NamespacedName{Namespace: testNS, Name: "app"}, pod); err != nil {
		t.Fatal(err)
	}
	pod.Status.Phase = corev1.PodPending
	if err := a.Status().Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	st, tgt := reconcileSource(t, a, b)
	if st.Peers[0].Reason != drapi.ReasonStopped {
		t.Errorf("the source claim shows %+v", st.Peers[0])
	}
	if tgt.Annotations[drapi.SourceAddressAnnotationKey] != "" {
		t.Errorf("the target keeps the address of a source whose pod does not run: %v", tgt.Annotations)
	}
}

func setDeviceSizes(t *testing.T, a client.Client, sizes map[types.UID]int64) {
	t.Helper()
	h := &corev1.Pod{}
	if err := a.Get(t.Context(), types.NamespacedName{Namespace: testNS, Name: holder.Name("u-data")}, h); err != nil {
		t.Fatal(err)
	}
	annotate(t, h, drapi.DeviceSizesAnnotationKey, sizes)
	if err := a.Update(t.Context(), h); err != nil {
		t.Fatal(err)
	}
}

func TestTargetWaitsForItsSourceDeviceSize(t *testing.T) {
	a := sourceCluster(t, specCase{aPod: true, aAsks: true})
	b := fakeClient(t)
	key := types.NamespacedName{Namespace: testNS, Name: "data"}
	r := &sourceclaim.Reconciler{Client: a, Config: testConfig("d8", a), Peer: peerOf(t, b, true)}
	setDeviceSizes(t, a, map[types.UID]int64{"other": 1 << 30})
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if err := b.Get(t.Context(), key, &corev1.PersistentVolumeClaim{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected no target before measurement, got %v", err)
	}
	setDeviceSizes(t, a, map[types.UID]int64{"other": 1 << 30, "u-data": 1077665792})
	_, tgt := reconcileSource(t, a, b)
	if got := tgt.Spec.Resources.Requests.Storage().Value(); got != 1077665792 {
		t.Fatalf("target requests %d bytes, want the measured 1077665792", got)
	}
}

func TestTheSourceGrowsItsTargetBeforeItNamesTheSession(t *testing.T) {
	ctx := context.Background()
	a, b := caseClusters(t, 63)
	setDeviceSizes(t, a, map[types.UID]int64{"u-data": 2 << 30})
	st, tgt := reconcileSource(t, a, b)
	if st.Peers[0].Reason != drapi.ReasonResizingTarget {
		t.Errorf("the source claim shows %+v", st.Peers[0])
	}
	if got := tgt.Spec.Resources.Requests[corev1.ResourceStorage]; got.Cmp(resource.MustParse("2Gi")) != 0 {
		t.Errorf("the target claim asks for %s", got.String())
	}
	if tgt.Annotations[drapi.SourceSessionAnnotationKey] != "" {
		t.Errorf("the source named its session before its target grew: %v", tgt.Annotations)
	}
	tgt.Status.Capacity[corev1.ResourceStorage] = resource.MustParse("2Gi")
	if err := b.Status().Update(ctx, tgt); err != nil {
		t.Fatal(err)
	}
	if st, tgt = reconcileSource(t, a, b); st.Peers[0].Reason == drapi.ReasonResizingTarget || tgt.Annotations[drapi.SourceSessionAnnotationKey] == "" {
		t.Errorf("the source does not go on once its target grew: %+v %v", st.Peers[0], tgt.Annotations)
	}
}
