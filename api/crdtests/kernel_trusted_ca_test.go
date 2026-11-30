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

package crdtests

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/v1alpha1"
)

func TestKernelTrustedCASchema(t *testing.T) {
	valid := func(name string) *v1alpha1.KernelTrustedCA {
		return &v1alpha1.KernelTrustedCA{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.KernelTrustedCASpec{CA: "pem"}}
	}
	t.Run("cluster scoped", func(t *testing.T) { createObject(t, valid("cluster-scoped")) })
	t.Run("empty CA", func(t *testing.T) {
		object := toUnstructured(valid("empty-ca"))
		setField(object, "", "spec", "ca")
		expectCreate(t, object, "spec.ca")
	})
	t.Run("over 64 KiB", func(t *testing.T) {
		object := valid("too-large")
		object.Spec.CA = strings.Repeat("x", 65537)
		expectCreate(t, object, "spec.ca")
	})
	t.Run("status subresource", func(t *testing.T) {
		object := valid("status-subresource")
		createObject(t, object)
		object.Status.ObservedGeneration = object.Generation
		if err := k8sClient.Status().Update(context.Background(), object, &client.SubResourceUpdateOptions{}); err != nil {
			t.Fatalf("update status: %v", err)
		}
	})
}
