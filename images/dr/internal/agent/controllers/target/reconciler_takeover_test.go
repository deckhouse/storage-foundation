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
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/replica"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

func TestATakeOverWithAFailedDiskIsNotConsistent(t *testing.T) {
	msg, consistent := takeOverVerdict(2, nil, nil, []string{"1"})
	if consistent || !strings.Contains(msg, "disks of the volumes 1 failed") {
		t.Fatalf("%q %v", msg, consistent)
	}
	msg, consistent = takeOverVerdict(2, []string{"0"}, nil, []string{"1"})
	if consistent || !strings.Contains(msg, "failed") {
		t.Fatalf("a rollback of the others does not make it consistent: %q %v", msg, consistent)
	}
	if msg, consistent = takeOverVerdict(2, []string{"0", "1"}, nil, nil); !consistent || !strings.Contains(msg, "together") {
		t.Fatalf("all the volumes rolled back hold one moment: %q %v", msg, consistent)
	}
}

func TestTakeOverWaitsForDevicesAfterAgentRestart(t *testing.T) {
	ctx := t.Context()
	pvc := &corev1.PersistentVolumeClaim{}
	pvc.Name = "data"
	pvc.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}
	pod := &corev1.Pod{}
	for _, k := range []holder.Kind{holder.Data, holder.Meta, holder.Snapshot} {
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
			Name: holder.Volume(k, 0),
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: string(k)},
			},
		})
	}
	c := fake.NewClientBuilder().WithObjects(pvc).Build()
	tool := &drbdutils.Tool{Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		t.Fatalf("unexpected command before devices are ready: %s %v", name, args)
		return nil, nil
	}}
	r := &Reconciler{Client: c, APIReader: c, Replicas: &replica.Node{}, DRBD: &drbdconverge.DRBD{Tool: tool}}
	if err := r.release(ctx, pod, "test"); err == nil || !strings.Contains(err.Error(), "not bound yet") {
		t.Errorf("expected to wait for the data device, got %v", err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(pvc), pvc); err != nil {
		t.Fatal(err)
	}
	if st, _ := drapi.TargetStatusOf(pvc); st != nil && st.Reason == drapi.ReasonTakenOver {
		t.Fatal("reported take-over without checking snapshots")
	}
}
