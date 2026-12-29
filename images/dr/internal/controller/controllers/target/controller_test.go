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
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/deckhouse/storage-foundation/api/drapi"
)

func TestTargetClaimChanges(t *testing.T) {
	pvc := &corev1.PersistentVolumeClaim{}
	pvc.Labels = map[string]string{drapi.SourceClaimUIDLabelKey: "src"}
	pvc.Annotations = map[string]string{drapi.ReplicationEnabledAnnotationKey: "true"}
	next := pvc.DeepCopy()
	update := event.UpdateEvent{ObjectOld: pvc, ObjectNew: next}
	changes := targetClaimChanges()
	next.Annotations[drapi.ReplicationStatusAnnotationKey] = `{"reason":"InitialSync","outOfSyncBytes":1024}`
	if changes.Update(update) {
		t.Fatal("progress triggered a namespace reconcile")
	}
	next.Annotations[drapi.ReplicationStatusAnnotationKey] = `{"reason":"TakenOver"}`
	if !changes.Update(update) {
		t.Fatal("missed take-over of a sibling claim")
	}
	delete(next.Annotations, drapi.ReplicationStatusAnnotationKey)
	delete(next.Annotations, drapi.ReplicationEnabledAnnotationKey)
	if !changes.Update(update) {
		t.Fatal("missed take-over request")
	}
}

func TestTargetPodEvents(t *testing.T) {
	claim := &corev1.PersistentVolumeClaim{}
	claim.Name = "data"
	claim.Namespace = "app"
	pod := &corev1.Pod{}
	pod.Namespace = claim.Namespace
	pod.Spec.Volumes = []corev1.Volume{{VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim.Name}}}}
	check := func(want int) {
		t.Helper()
		mapper := namespaceOfTargetPod(fake.NewClientBuilder().WithObjects(claim).Build())
		if got := len(mapper(t.Context(), pod)); got != want {
			t.Fatalf("got %d requests, want %d", got, want)
		}
	}
	check(0)
	claim.Labels = map[string]string{drapi.SourceClaimUIDLabelKey: "src"}
	claim.Annotations = map[string]string{drapi.ReplicationEnabledAnnotationKey: "true"}
	check(1)
	delete(claim.Annotations, drapi.ReplicationEnabledAnnotationKey)
	check(0)
	pod.Status.Conditions = []corev1.PodCondition{{Type: drapi.ConditionVolumesReady}}
	check(1)
}
