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
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestModuleStatusPublisherPreservesForeignConditions(t *testing.T) {
	module := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1alpha1", "kind": "Module",
		"metadata": map[string]interface{}{"name": "storage-foundation"},
		"status":   map[string]interface{}{"phase": "Ready", "conditions": []interface{}{map[string]interface{}{"type": "IsReady", "status": "True", "reason": "Deckhouse", "message": "owned elsewhere"}}},
	}}
	module.SetGroupVersionKind(moduleGVK)
	k8sClient := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithRuntimeObjects(module).WithStatusSubresource(module).Build()
	publisher := &ModuleStatusPublisher{Client: k8sClient, Reader: k8sClient, Now: func() time.Time { return time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC) }}
	if err := publisher.Publish(context.Background(), "False", "DaemonUnavailable", "waiting for nodes"); err != nil {
		t.Fatal(err)
	}
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(moduleGVK)
	if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: "storage-foundation"}, got); err != nil {
		t.Fatal(err)
	}
	conditions, _, err := unstructured.NestedSlice(got.Object, "status", "conditions")
	if err != nil {
		t.Fatal(err)
	}
	if len(conditions) != 2 {
		t.Fatalf("foreign condition was lost: %#v", conditions)
	}
	phase, _, err := unstructured.NestedString(got.Object, "status", "phase")
	if err != nil || phase != "Ready" {
		t.Fatalf("phase changed: %q, %v", phase, err)
	}
}
