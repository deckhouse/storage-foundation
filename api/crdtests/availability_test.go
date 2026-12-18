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
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestAvailabilitySpecImmutable(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		fields []string
	}{
		{"DiskAvailability", []string{"blockDeviceName", "nodeName"}},
		{"StorageClassAvailability", []string{"storageClassName"}},
		{"StorageClassNodeAvailability", []string{"storageClassName", "nodeName"}},
		{"StorageModuleAvailability", []string{"moduleName"}},
		{"VolumeAttachmentAvailability", []string{"persistentVolumeName", "nodeName"}},
		{"VolumeGroupAvailability", []string{"lvmVolumeGroupName"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			spec := map[string]any{}
			for _, field := range tc.fields {
				spec[field] = "original"
			}
			obj := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "storage.deckhouse.io/v1alpha1",
				"kind":       tc.kind,
				"metadata":   map[string]any{"name": "test-availability"},
				"spec":       spec,
			}}
			createObject(t, obj)
			if err := unstructured.SetNestedField(obj.Object, "changed", "spec", tc.fields[0]); err != nil {
				t.Fatal(err)
			}
			expectAdmission(t, k8sClient.Update(context.Background(), obj), "spec is immutable")
		})
	}
}
