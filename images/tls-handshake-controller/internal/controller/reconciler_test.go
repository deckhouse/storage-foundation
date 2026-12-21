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

package controller

import (
	"context"
	"crypto/x509"
	"errors"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	storagev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
)

type listRejectingClient struct {
	client.Client
}

func TestReconcileModuleV2UsesEffectiveEnablementAndLeavesModuleStatusUntouched(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	csiNFS := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1beta1", "kind": "Module",
		"metadata": map[string]interface{}{"name": "csi-nfs"},
		"spec":     map[string]interface{}{"enabled": false},
		"status":   map[string]interface{}{"enabled": true},
	}}
	foundationV1 := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1alpha1", "kind": "Module",
		"metadata": map[string]interface{}{"name": "storage-foundation"},
	}}
	foundationV2 := foundationV1.DeepCopy()
	foundationV2.SetAPIVersion("deckhouse.io/v1beta1")
	if err := unstructured.SetNestedField(foundationV2.Object, true, "status", "enabled"); err != nil {
		t.Fatal(err)
	}

	kube := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(foundationV1, foundationV2).
		WithObjects(csiNFS, foundationV1, foundationV2).Build()
	reconciler := &Reconciler{
		Client: kube, ModuleV2Enabled: true,
		Publisher: &ModuleStatusPublisher{Client: kube, Reader: kube},
	}
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{}); err != nil {
		t.Fatal(err)
	}
	if got := reconciler.lastReadiness.reason; got != "IncompatibleCsiNfs" {
		t.Fatalf("expected enabled csi-nfs without a handover to be incompatible, got %q", got)
	}
	for _, module := range []*unstructured.Unstructured{foundationV1, foundationV2} {
		before := module.DeepCopy()
		if err := kube.Get(ctx, client.ObjectKeyFromObject(module), module); err != nil {
			t.Fatal(err)
		}
		if _, found, err := unstructured.NestedSlice(module.Object, "status", "conditions"); err != nil || found {
			t.Fatalf("Module %s status was patched: before=%v after=%v err=%v",
				module.GetAPIVersion(), before.Object["status"], module.Object["status"], err)
		}
	}
}

func (c *listRejectingClient) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("cached List must not be used")
}

func TestReconcileBuildsRuntimeSecretAndStatus(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ca := &storagev1alpha1.KernelTrustedCA{ObjectMeta: metav1.ObjectMeta{Name: "test", Generation: 3}, Spec: storagev1alpha1.KernelTrustedCASpec{CA: string(makeCertificate(t, "ca", 1, true, x509.KeyUsageCertSign, now))}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(ca).WithObjects(ca).Build()
	reconciler := &Reconciler{Client: client, Now: func() time.Time { return now }}
	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{}); err != nil {
		t.Fatal(err)
	}
	var updated storagev1alpha1.KernelTrustedCA
	if err := client.Get(context.Background(), types.NamespacedName{Name: "test"}, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.ObservedGeneration != 3 || len(updated.Status.Conditions) == 0 || updated.Status.Conditions[0].Status != metav1.ConditionTrue {
		t.Fatalf("unexpected status: %#v", updated.Status)
	}
	var secret corev1.Secret
	if err := client.Get(context.Background(), types.NamespacedName{Namespace: ControllerNamespace, Name: RuntimeSecretName}, &secret); err != nil {
		t.Fatal(err)
	}
	if len(secret.Data[ManifestKey]) == 0 || len(secret.Data[BundleKey]) == 0 {
		t.Fatalf("incomplete runtime Secret: %#v", secret.Data)
	}
}

func TestHandoverContract(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	module := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1alpha1", "kind": "Module", "metadata": map[string]interface{}{"name": "csi-nfs"},
		"status": map[string]interface{}{"conditions": []interface{}{map[string]interface{}{"type": "EnabledByModuleManager", "status": "True"}}},
	}}
	module.SetGroupVersionKind(moduleGVK)
	handover := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: NFSHandoverName, Namespace: NFSNamespace, UID: "handover-uid"}, Data: map[string]string{"protocolVersion": "1", "desiredOwner": "csi-nfs"}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(module).WithObjects(handover).Build()
	reconciler := &Reconciler{Client: client}
	state := reconciler.readHandover(context.Background())
	if state.Err != nil || !state.ModuleEnabled || state.UID != "handover-uid" || state.DesiredOwner != "csi-nfs" {
		t.Fatalf("unexpected state: %#v", state)
	}
	handover.Data["protocolVersion"] = "2"
	if err := client.Update(context.Background(), handover); err != nil {
		t.Fatal(err)
	}
	state = reconciler.readHandover(context.Background())
	if state.Err == nil {
		t.Fatal("unknown protocolVersion must fail closed")
	}
	handover.Data = map[string]string{"protocolVersion": "1", "desiredOwner": "unknown"}
	if err := client.Update(context.Background(), handover); err != nil {
		t.Fatal(err)
	}
	state = reconciler.readHandover(context.Background())
	if state.Err == nil {
		t.Fatal("unknown desiredOwner must fail closed")
	}
}

func TestManagedTrustFailsClosedOnUnknownHandoverProtocol(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	module := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1alpha1", "kind": "Module", "metadata": map[string]interface{}{"name": "csi-nfs"},
		"status": map[string]interface{}{"conditions": []interface{}{map[string]interface{}{"type": "EnabledByModuleManager", "status": "True"}}},
	}}
	module.SetGroupVersionKind(moduleGVK)
	handover := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: NFSHandoverName, Namespace: NFSNamespace, UID: "handover-uid"}, Data: map[string]string{"protocolVersion": "2", "desiredOwner": "storage-foundation"}}
	ca := &storagev1alpha1.KernelTrustedCA{ObjectMeta: metav1.ObjectMeta{Name: "csi-nfs-module", Labels: map[string]string{ManagedByLabel: "csi-nfs"}, Annotations: map[string]string{HandoverUIDAnnotation: "handover-uid"}}, Spec: storagev1alpha1.KernelTrustedCASpec{CA: string(makeCertificate(t, "ca", 1, true, x509.KeyUsageCertSign, now))}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(module).WithStatusSubresource(ca).WithObjects(handover, ca).Build()
	reconciler := &Reconciler{Client: client, Now: func() time.Time { return now }}
	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{}); err != nil {
		t.Fatal(err)
	}
	var updated storagev1alpha1.KernelTrustedCA
	if err := client.Get(context.Background(), types.NamespacedName{Name: ca.Name}, &updated); err != nil {
		t.Fatal(err)
	}
	if len(updated.Status.Conditions) == 0 || updated.Status.Conditions[0].Status != metav1.ConditionFalse {
		t.Fatalf("managed trust unexpectedly ready: %#v", updated.Status)
	}
	err := client.Get(context.Background(), types.NamespacedName{Namespace: ControllerNamespace, Name: RuntimeSecretName}, &corev1.Secret{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("runtime Secret must not contain incompatible trust: %v", err)
	}
}

func TestLeaseAggregationRequiresCurrentPodAndChecksum(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := coordinationv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a", UID: "node-uid", Labels: map[string]string{corev1.LabelOSStable: "linux"}}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "tlshd-a", Namespace: ControllerNamespace, UID: "pod-uid", Labels: map[string]string{"app": "tlshd"}}, Spec: corev1.PodSpec{NodeName: node.Name}}
	renew := metav1.NewMicroTime(now.Add(-10 * time.Second))
	lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: leaseName(string(node.UID)), Namespace: ControllerNamespace, Annotations: map[string]string{LeaseNodeAnnotation: node.Name, LeasePodUIDAnnotation: string(pod.UID), LeaseChecksumAnnotation: "sum", LeaseStateAnnotation: "Active"}, OwnerReferences: []metav1.OwnerReference{{Kind: "Pod", UID: pod.UID}}}, Spec: coordinationv1.LeaseSpec{RenewTime: &renew}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(node, pod, lease).Build()
	reconciler := &Reconciler{Client: &listRejectingClient{Client: client}, Reader: client}
	status, reason, _, err := reconciler.aggregateLeases(context.Background(), "sum", now)
	if err != nil {
		t.Fatal(err)
	}
	if status != "True" || reason != "Active" {
		t.Fatalf("got %s/%s", status, reason)
	}
	status, reason, _, err = reconciler.aggregateLeases(context.Background(), "other", now)
	if err != nil {
		t.Fatal(err)
	}
	if status != "False" || reason != "DaemonUnavailable" {
		t.Fatalf("got %s/%s", status, reason)
	}
}

func TestReconcileRemovesRuntimeSecretWithoutValidCA(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ca := &storagev1alpha1.KernelTrustedCA{ObjectMeta: metav1.ObjectMeta{Name: "invalid"}, Spec: storagev1alpha1.KernelTrustedCASpec{CA: "not PEM"}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ControllerNamespace, Name: RuntimeSecretName}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(ca).WithObjects(ca, secret).Build()
	reconciler := &Reconciler{Client: client, Now: func() time.Time { return now }}
	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{}); err != nil {
		t.Fatal(err)
	}
	err := client.Get(context.Background(), types.NamespacedName{Namespace: ControllerNamespace, Name: RuntimeSecretName}, &corev1.Secret{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("runtime Secret was not deleted: %v", err)
	}
}

func TestManagedIdentityFailsClosed(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	csiModule := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1alpha1", "kind": "Module", "metadata": map[string]interface{}{"name": "csi-nfs"},
		"status": map[string]interface{}{"conditions": []interface{}{map[string]interface{}{"type": "EnabledByModuleManager", "status": "True"}}},
	}}
	csiModule.SetGroupVersionKind(moduleGVK)
	foundationModule := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1alpha1", "kind": "Module", "metadata": map[string]interface{}{"name": "storage-foundation"},
	}}
	foundationModule.SetGroupVersionKind(moduleGVK)
	handover := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: NFSHandoverName, Namespace: NFSNamespace, UID: "handover-uid"}, Data: map[string]string{"protocolVersion": "1", "desiredOwner": "storage-foundation"}}
	ca := &storagev1alpha1.KernelTrustedCA{ObjectMeta: metav1.ObjectMeta{Name: "csi-nfs-module", Labels: map[string]string{ManagedByLabel: "csi-nfs"}, Annotations: map[string]string{HandoverUIDAnnotation: "handover-uid"}}, Spec: storagev1alpha1.KernelTrustedCASpec{CA: string(makeCertificate(t, "ca", 1, true, x509.KeyUsageCertSign, now))}}
	identity := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: NFSIdentityName, Namespace: NFSNamespace}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{corev1.TLSCertKey: []byte("invalid"), corev1.TLSPrivateKeyKey: []byte("invalid")}}
	client := fake.NewClientBuilder().WithScheme(scheme).
		WithRuntimeObjects(csiModule, foundationModule).
		WithStatusSubresource(ca, foundationModule).
		WithObjects(handover, ca, identity).Build()
	publisher := &ModuleStatusPublisher{Client: client, Reader: client, Now: func() time.Time { return now }}
	reconciler := &Reconciler{Client: client, Reader: client, Publisher: publisher, Now: func() time.Time { return now }}
	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{}); err != nil {
		t.Fatal(err)
	}
	var secret corev1.Secret
	if err := client.Get(context.Background(), types.NamespacedName{Namespace: ControllerNamespace, Name: RuntimeSecretName}, &secret); err != nil {
		t.Fatal(err)
	}
	if len(secret.Data[ClientCertificateKey]) != 0 || len(secret.Data[ClientPrivateKeyKey]) != 0 {
		t.Fatalf("invalid client identity reached the runtime snapshot: %#v", secret.Data)
	}
	var module unstructured.Unstructured
	module.SetGroupVersionKind(moduleGVK)
	if err := client.Get(context.Background(), types.NamespacedName{Name: "storage-foundation"}, &module); err != nil {
		t.Fatal(err)
	}
	conditions, _, err := unstructured.NestedSlice(module.Object, "status", "conditions")
	if err != nil {
		t.Fatal(err)
	}
	if len(conditions) != 1 {
		t.Fatalf("unexpected module conditions: %#v", conditions)
	}
	condition := conditions[0].(map[string]interface{})
	if condition["status"] != "False" || condition["reason"] != "ClientIdentityUnavailable" {
		t.Fatalf("invalid identity did not fail closed: %#v", condition)
	}
}
