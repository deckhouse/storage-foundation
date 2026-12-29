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

package webhooks

import (
	"context"
	"encoding/json"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/eligibility"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

func drPod(name string, asks bool, claims ...string) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: name}}
	for _, c := range claims {
		p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: c, VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: c}}})
	}
	if asks {
		p.Annotations = map[string]string{drapi.ProjectPeersAnnotationKey: "cluster-b"}
	}
	return p
}

func drClaim(name string, block bool) *corev1.PersistentVolumeClaim {
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: name, UID: types.UID("u-" + name)}}
	if block {
		m := corev1.PersistentVolumeBlock
		pvc.Spec.VolumeMode = &m
	}
	return pvc
}

func podRequest(t *testing.T, pod *corev1.Pod) admission.Request {
	t.Helper()
	raw, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Create, Namespace: "app", Object: runtime.RawExtension{Raw: raw}}}
}

func TestAReplicatedClaimIsUsedByOnePod(t *testing.T) {
	c := fake.NewClientBuilder().WithIndex(&corev1.Pod{}, eligibility.PodClaimsIndex, eligibility.PodClaims).WithObjects(drClaim("data", true), drClaim("files", false),
		drPod("app", true, "data", "files")).Build()
	v := &PodValidator{Client: c}
	for _, tc := range []struct {
		name string
		pod  *corev1.Pod
		ok   bool
	}{
		{"a second pod on the replicated claim", drPod("other", false, "data"), false},
		{"a second pod asking for the replicated claim", drPod("other", true, "data"), false},
		{"a pod on a claim that is not block", drPod("other", false, "files"), true},
		{"a pod on other claims", drPod("other", true, "logs"), true},
	} {
		res := v.Handle(context.Background(), podRequest(t, tc.pod))
		if res.Allowed != tc.ok {
			t.Errorf("%s: allowed %v, want %v (%s)", tc.name, res.Allowed, tc.ok, res.Result.Message)
		}
	}
	gone := drPod("app", true, "data")
	gone.Name = "going"
	now := metav1.Now()
	gone.DeletionTimestamp = &now
	gone.Finalizers = []string{"x"}
	c = fake.NewClientBuilder().WithIndex(&corev1.Pod{}, eligibility.PodClaimsIndex, eligibility.PodClaims).WithObjects(drClaim("data", true), gone).Build()
	if res := (&PodValidator{Client: c}).Handle(context.Background(), podRequest(t, drPod("next", true, "data"))); !res.Allowed {
		t.Errorf("the pod that follows a pod that is going waits for its claims: %s", res.Result.Message)
	}
}

func TestAReplicatedClaimDoesNotGrow(t *testing.T) {
	grow := func(c client.Reader, pvc *corev1.PersistentVolumeClaim, groups ...string) bool {
		old := pvc.DeepCopy()
		old.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}
		oldRaw, err := json.Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		pvc.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("2Gi")}
		raw, err := json.Marshal(pvc)
		if err != nil {
			t.Fatal(err)
		}
		req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: raw}, OldObject: runtime.RawExtension{Raw: oldRaw},
			UserInfo: authenticationv1.UserInfo{Groups: groups}}}
		res := (&ClaimValidator{Client: c}).Handle(context.Background(), req)
		if res.Result != nil && res.Result.Code >= 500 {
			t.Fatal(res.Result.Message)
		}
		return res.Allowed
	}
	src := drClaim("data", true)
	meta := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: holder.MetadataClaimName(src.UID)}}
	if grow(fake.NewClientBuilder().WithObjects(meta).Build(), src.DeepCopy()) {
		t.Error("a source claim grew")
	}
	if !grow(fake.NewClientBuilder().Build(), src.DeepCopy()) {
		t.Error("a claim never replicated may grow")
	}
	tgt := drClaim("replica", true)
	tgt.Labels = map[string]string{drapi.SourceClaimUIDLabelKey: "u-data"}
	tgt.Annotations = map[string]string{drapi.ReplicationEnabledAnnotationKey: "true"}
	if grow(fake.NewClientBuilder().Build(), tgt.DeepCopy()) {
		t.Error("a target claim grew")
	}
	if !grow(fake.NewClientBuilder().Build(), tgt.DeepCopy(), "peering:peer:cluster-a:cap:storage-replication") {
		t.Error("the source peer could not grow its target claim")
	}
	if grow(fake.NewClientBuilder().Build(), tgt.DeepCopy(), "peering:peer:cluster-a:cap:other") {
		t.Error("a peer of another capability grew a target claim")
	}
	delete(tgt.Annotations, drapi.ReplicationEnabledAnnotationKey)
	if !grow(fake.NewClientBuilder().Build(), tgt.DeepCopy()) {
		t.Error("a claim taken over may grow")
	}
}
