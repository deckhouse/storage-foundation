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
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/sourceclaim"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

func TestTheSourceConnectsOnlyOnceTheReplicaJoinedTheSessionOfItsMetadata(t *testing.T) {
	ctx := context.Background()
	i := slices.IndexFunc(specCases, func(c specCase) bool { return c.n == 63 })
	a, b := sourceCluster(t, specCases[i]), targetCluster(t, specCases[i])
	key := types.NamespacedName{Namespace: testNS, Name: "data"}
	hkey := types.NamespacedName{Namespace: testNS, Name: holder.Name("u-data")}
	h := &corev1.Pod{}
	if err := a.Get(ctx, hkey, h); err != nil {
		t.Fatal(err)
	}
	if err := kube.PatchAnnotations(ctx, a, h, map[string]string{drapi.TargetAddressAnnotationKey: ""}); err != nil {
		t.Fatal(err)
	}
	r := &sourceclaim.Reconciler{Client: a, Config: testConfig("d8-storage-foundation", a), Peer: peerOf(t, b, true)}
	reconcile := func() (*corev1.PersistentVolumeClaim, *corev1.Pod) {
		t.Helper()
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
		tgt, src := &corev1.PersistentVolumeClaim{}, &corev1.Pod{}
		if err := b.Get(ctx, key, tgt); err != nil {
			t.Fatal(err)
		}
		if err := a.Get(ctx, hkey, src); err != nil {
			t.Fatal(err)
		}
		return tgt, src
	}

	pvc := &corev1.PersistentVolumeClaim{}
	if err := a.Get(ctx, key, pvc); err != nil {
		t.Fatal(err)
	}
	meta := &corev1.PersistentVolumeClaim{}
	if err := a.Get(ctx, types.NamespacedName{Namespace: testNS, Name: holder.MetadataClaimName(pvc.UID)}, meta); err != nil {
		t.Fatal(err)
	}
	if meta.UID == "" {
		t.Fatal("the metadata claim has a UID")
	}
	tgt, src := reconcile()
	if tgt.Annotations[drapi.SourceSessionAnnotationKey] != string(meta.UID) {
		t.Fatalf("the target claim names the session of the metadata claim %s: %v", meta.UID, tgt.Annotations)
	}
	if src.Annotations[drapi.TargetAddressAnnotationKey] != "" {
		t.Fatalf("the source does not connect before the replica joined its session: %v", src.Annotations)
	}
	if err := kube.PatchAnnotations(ctx, b, tgt, map[string]string{drapi.ReplicaSessionAnnotationKey: string(meta.UID)}); err != nil {
		t.Fatal(err)
	}
	if _, src = reconcile(); src.Annotations[drapi.TargetAddressAnnotationKey] != targetAddress {
		t.Fatalf("the source connects once the replica joined its session: %v", src.Annotations)
	}
}
