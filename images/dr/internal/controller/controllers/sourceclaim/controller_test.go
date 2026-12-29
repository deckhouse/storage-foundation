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

package sourceclaim

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/eligibility"
)

func TestClaimEventsBeforeReplicationStatus(t *testing.T) {
	pvc := &corev1.PersistentVolumeClaim{}
	pvc.Name, pvc.Namespace = "data", "app"
	other := &corev1.Pod{}
	other.Name, other.Namespace, other.UID = "other", "app", "other"
	other.Spec.Volumes = []corev1.Volume{{VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvc.Name}}}}
	c := fake.NewClientBuilder().WithIndex(&corev1.Pod{}, eligibility.PodClaimsIndex, eligibility.PodClaims).WithObjects(pvc, other).Build()
	ctx := t.Context()
	fromClaim, fromPod := sourceClaim(c), claimsOfPod(c)
	if len(fromClaim(ctx, pvc)) != 0 || len(fromPod(ctx, other)) != 0 {
		t.Fatal("unrelated claim was queued")
	}

	source := other.DeepCopy()
	source.Name, source.UID, source.ResourceVersion = "source", "source", ""
	source.Annotations = map[string]string{drapi.ProjectPeersAnnotationKey: "peer"}
	if err := c.Create(ctx, source); err != nil {
		t.Fatal(err)
	}
	if len(fromClaim(ctx, pvc)) != 1 || len(fromPod(ctx, other)) != 1 {
		t.Fatal("missed a shared claim before its first status")
	}

	next := other.DeepCopy()
	update := event.UpdateEvent{ObjectOld: other, ObjectNew: next}
	next.Status.PodIP = "10.0.0.1"
	if sourcePodChanges().Update(update) {
		t.Fatal("pod IP triggered replication")
	}
	next.Status.Phase = corev1.PodSucceeded
	if !sourcePodChanges().Update(update) {
		t.Fatal("missed the end of volume use")
	}
	next = other.DeepCopy()
	next.Annotations = map[string]string{drapi.DeviceSizesAnnotationKey: "{}"}
	if !sourcePodChanges().Update(event.UpdateEvent{ObjectOld: other, ObjectNew: next}) {
		t.Fatal("missed device sizes")
	}
}
