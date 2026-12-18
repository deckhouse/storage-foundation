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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
)

// storageClassOption returns the annotation value when the annotation is
// present, and otherwise falls back to the legacy label. This makes an
// annotation an explicit override when both forms are set.
func storageClassOption(object metav1.Object, annotation, label string) string {
	if annotations := object.GetAnnotations(); annotations != nil {
		if value, present := annotations[annotation]; present {
			return value
		}
	}
	return object.GetLabels()[label]
}

func isProbeSkipped(object metav1.Object) bool {
	return storageClassOption(object, v1alpha1.SkipProbeAnnotation, v1alpha1.SkipProbeLabel) == "true"
}

func probePVCSize(object metav1.Object) string {
	return storageClassOption(object, v1alpha1.ProbePVCSizeAnnotation, v1alpha1.ProbePVCSizeLabel)
}
