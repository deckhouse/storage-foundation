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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
)

func TestStorageClassOptions(t *testing.T) {
	tests := []struct {
		name        string
		labels      map[string]string
		annotations map[string]string
		skipped     bool
		size        string
	}{
		{
			name:    "legacy labels",
			labels:  map[string]string{v1alpha1.SkipProbeLabel: "true", v1alpha1.ProbePVCSizeLabel: "2Gi"},
			skipped: true,
			size:    "2Gi",
		},
		{
			name:        "annotations",
			annotations: map[string]string{v1alpha1.SkipProbeAnnotation: "true", v1alpha1.ProbePVCSizeAnnotation: "3Gi"},
			skipped:     true,
			size:        "3Gi",
		},
		{
			name:        "annotation overrides label",
			labels:      map[string]string{v1alpha1.SkipProbeLabel: "true", v1alpha1.ProbePVCSizeLabel: "2Gi"},
			annotations: map[string]string{v1alpha1.SkipProbeAnnotation: "false", v1alpha1.ProbePVCSizeAnnotation: "4Gi"},
			size:        "4Gi",
		},
		{
			name:    "annotation removal falls back to label",
			labels:  map[string]string{v1alpha1.SkipProbeLabel: "true", v1alpha1.ProbePVCSizeLabel: "2Gi"},
			skipped: true,
			size:    "2Gi",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			object := &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{
				Labels: tt.labels, Annotations: tt.annotations,
			}}
			if got := isProbeSkipped(object); got != tt.skipped {
				t.Fatalf("isProbeSkipped() = %v, want %v", got, tt.skipped)
			}
			if got := probePVCSize(object); got != tt.size {
				t.Fatalf("probePVCSize() = %q, want %q", got, tt.size)
			}
		})
	}
}
