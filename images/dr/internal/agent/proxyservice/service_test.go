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

package proxyservice

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/csiproxy"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

const ns = "app"

func proxyService(t *testing.T, objs ...client.Object) *Service {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return &Service{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithIndex(&corev1.Pod{}, PodUIDIndex, PodUID).
			WithIndex(&corev1.Pod{}, holder.ClaimIndex, holder.MountedClaims).Build(), NodeName: "node-1",
		Markers: csiproxy.Markers(t.TempDir()), Backings: csiproxy.Backings(t.TempDir()),
	}
}

// boundClaim is a claim bound to the CSI volume h-<name>.
func boundClaim(name string, uid types.UID) []client.Object {
	return []client.Object{
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: uid}, Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-" + name}},
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-" + name}, Spec: corev1.PersistentVolumeSpec{PersistentVolumeSource: corev1.PersistentVolumeSource{
			CSI: &corev1.CSIPersistentVolumeSource{Driver: "d", VolumeHandle: "h-" + name}}}},
	}
}

func podOf(name string, uid types.UID, asks bool, claims ...string) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: uid}, Spec: corev1.PodSpec{NodeName: "node-1"}}
	for _, c := range claims {
		p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: c, VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: c}}})
	}
	if asks {
		p.Annotations = map[string]string{drapi.ProjectPeersAnnotationKey: "cluster-b"}
	}
	return p
}

func holderOf(of types.UID, owner types.UID, mounts ...holder.Mount) *corev1.Pod {
	name := holder.Name(of)
	h := holder.PodSpec(ns, name, "img", "node-1", mounts)
	h.UID = types.UID("uid-" + name)
	h.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: "app", UID: owner}}
	return h
}

func metaClaim(of types.UID) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: holder.MetadataClaimName(of),
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "PersistentVolumeClaim", Name: "data", UID: of}}}}
}

func codeOf(err error) codes.Code { return status.Code(err) }

func TestTheHoldersOfTheNodeMarkTheirClaims(t *testing.T) {
	objs := append(boundClaim("data", "u-data"), boundClaim("replica", "t-replica")...)
	objs = append(objs, metaClaim("u-data"),
		holderOf("u-data", "u-pod", holder.Mount{Volume: holder.Volume(holder.Meta, 0), Claim: holder.MetadataClaimName("u-data")}),
		holderOf("t-replica", "t-replica", holder.Mount{Volume: holder.Volume(holder.Data, 0), Claim: "replica"}))
	s := proxyService(t, objs...)
	if err := s.sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	src, err := s.Markers.Get("h-data")
	if err != nil || src == nil || src.Kind != holder.RoleSource || src.Name != holder.Name("u-data") || src.Volume != 0 {
		t.Fatalf("the source claim is marked for its holder: %+v, %v", src, err)
	}
	tgt, err := s.Markers.Get("h-replica")
	if err != nil || tgt == nil || tgt.Kind != holder.RoleTarget || tgt.Holder == "" {
		t.Fatalf("the target claim is marked for its holder: %+v, %v", tgt, err)
	}
}

func TestAPodThatAsksWaitsForItsHolder(t *testing.T) {
	objs := append(boundClaim("data", "u-data"), podOf("app", "u-pod", true, "data"))
	s := proxyService(t, objs...)
	if _, err := s.DeviceFor(context.Background(), "h-data", "u-pod"); codeOf(err) != codes.Unavailable {
		t.Fatalf("got %v, want the pod to wait", err)
	}
}

func TestATargetClaimWaitsForItsTakeOver(t *testing.T) {
	objs := boundClaim("replica", "t-replica")
	pvc, ok := objs[0].(*corev1.PersistentVolumeClaim)
	if !ok {
		t.Fatalf("%T is not a claim", objs[0])
	}
	pvc.Labels = map[string]string{drapi.SourceClaimUIDLabelKey: "u-data"}
	pvc.Annotations = map[string]string{drapi.ReplicationEnabledAnnotationKey: "true"}
	h := holderOf("t-replica", "t-replica", holder.Mount{Volume: holder.Volume(holder.Data, 0), Claim: "replica"})
	objs = append(objs, podOf("app", "u-pod", false, "replica"), h)
	s := proxyService(t, objs...)
	ctx := context.Background()
	if _, err := s.DeviceFor(ctx, "h-replica", "u-pod"); codeOf(err) != codes.FailedPrecondition {
		t.Fatalf("got %v, want a pod on a replica to wait before the holder is up", err)
	}
	if err := s.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeviceFor(ctx, "h-replica", "u-pod"); codeOf(err) != codes.FailedPrecondition {
		t.Fatalf("got %v, want a pod on a replica to wait", err)
	}
	if dev, err := s.DeviceFor(ctx, "h-replica", string(h.UID)); err != nil || dev != "" {
		t.Fatalf("the holder gets the device of the driver: %q, %v", dev, err)
	}
}

func TestUnmarkedTargetWaitsForTakeOverAndServiceClaimDeletion(t *testing.T) {
	for _, tc := range []struct {
		name, report          string
		meta, snapshot, ready bool
	}{
		{"requested", "", true, true, false},
		{"no status", "", false, false, false},
		{"invalid status", "{", false, false, false},
		{"still streaming", `{"reason":"Streaming"}`, false, false, false},
		{"metadata remains", `{"reason":"TakenOver"}`, true, false, false},
		{"snapshot remains", `{"reason":"TakenOver"}`, false, true, false},
		{"released", `{"reason":"TakenOver"}`, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := boundClaim("replica", "t-replica")
			objs[0].SetLabels(map[string]string{drapi.SourceClaimUIDLabelKey: "u-data"})
			objs[0].SetAnnotations(map[string]string{drapi.ReplicationStatusAnnotationKey: tc.report})
			objs = append(objs, podOf("app", "u-pod", false, "replica"))
			if tc.meta {
				objs = append(objs, metaClaim("t-replica"))
			}
			if tc.snapshot {
				objs = append(objs, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: holder.SnapshotClaimName("t-replica")}})
			}
			s := proxyService(t, objs...)
			dev, err := s.DeviceFor(t.Context(), "h-replica", "u-pod")
			if dev != "" || (tc.ready && err != nil) || (!tc.ready && codeOf(err) != codes.Unavailable) {
				t.Errorf("device %q, error %v, ready %t", dev, err, tc.ready)
			}
			for _, obj := range objs[3:] {
				pvc := &corev1.PersistentVolumeClaim{}
				if err := s.Client.Get(t.Context(), client.ObjectKeyFromObject(obj), pvc); err != nil || pvc.DeletionTimestamp != nil {
					t.Errorf("service claim %s was removed: %v", obj.GetName(), err)
				}
			}
		})
	}
}

func TestAPodWritingPastDRBDStartsTheReplicationAnew(t *testing.T) {
	objs := append(boundClaim("data", "u-data"), podOf("app", "u-pod", false, "data"), metaClaim("u-data"))
	s := proxyService(t, objs...)
	ctx := context.Background()
	if dev, err := s.DeviceFor(ctx, "h-data", "u-pod"); err != nil || dev != "" {
		t.Fatalf("a pod that does not ask gets the device of the driver: %q, %v", dev, err)
	}
	meta := &corev1.PersistentVolumeClaim{}
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: holder.MetadataClaimName("u-data")}, meta); !apierrors.IsNotFound(err) {
		t.Fatalf("the DRBD metadata of the claim goes: %v", err)
	}
}

func TestOnlyThePodOfTheHolderGetsTheDevice(t *testing.T) {
	objs := append(boundClaim("data", "u-data"), metaClaim("u-data"),
		podOf("app", "u-pod", true, "data"), podOf("other", "u-other", true, "data"), podOf("past", "u-past", false, "data"),
		holderOf("u-data", "u-pod", holder.Mount{Volume: holder.Volume(holder.Meta, 0), Claim: holder.MetadataClaimName("u-data")}))
	s := proxyService(t, objs...)
	ctx := context.Background()
	if err := s.sync(ctx); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{"u-other", "u-past"} {
		if _, err := s.DeviceFor(ctx, "h-data", uid); codeOf(err) != codes.Unavailable {
			t.Fatalf("%s: got %v, want the pod to wait for the claim", uid, err)
		}
	}
	if _, err := s.DeviceFor(ctx, "h-data", "u-pod"); codeOf(err) != codes.Unavailable {
		t.Fatalf("got %v, want the pod of the holder to wait for the device of the driver", err)
	}
}

func TestOnlyLocalHolderEventsResyncMarkers(t *testing.T) {
	src := holderOf("src", "app", holder.Mount{Volume: holder.Volume(holder.Meta, 0), Claim: holder.MetadataClaimName("src")})
	dst := holderOf("dst", "dst", holder.Mount{Volume: holder.Volume(holder.Data, 0), Claim: "replica"})
	s := proxyService(t, src, dst)
	s.resyncFor(toolscache.DeletedFinalStateUnknown{Obj: podOf("app", "app", false, "data")})
	s.resyncClaim(t.Context(), boundClaim("other", "other")[0])
	if len(s.events()) != 0 {
		t.Fatal("unrelated objects triggered a resync")
	}
	for _, obj := range []any{boundClaim("data", "src")[0], metaClaim("src"), boundClaim("replica", "dst")[0]} {
		s.resyncClaim(t.Context(), toolscache.DeletedFinalStateUnknown{Obj: obj})
		select {
		case <-s.events():
		default:
			t.Fatalf("missed holder claim %v", obj)
		}
	}
	s.resyncFor(toolscache.DeletedFinalStateUnknown{Obj: src})
	if len(s.events()) == 0 {
		t.Fatal("missed holder deletion")
	}
}
