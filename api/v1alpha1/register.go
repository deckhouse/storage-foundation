/*
Copyright 2025 Flant JSC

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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	APIGroup   = "storage-foundation.deckhouse.io"
	APIVersion = "v1alpha1"
)

var (
	// GroupVersion is group version used to register these objects
	GroupVersion = schema.GroupVersion{Group: APIGroup, Version: APIVersion}
	// SchemeGroupVersion is an alias of GroupVersion kept for compatibility with code
	// migrated from storage-volume-data-manager that referenced SchemeGroupVersion.
	SchemeGroupVersion = GroupVersion
	SchemeBuilder      = runtime.NewSchemeBuilder(AddKnownTypes)
	AddToScheme        = SchemeBuilder.AddToScheme
)

// AddKnownTypes adds the set of types defined in this package to the given scheme.
func AddKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(GroupVersion,
		&VolumeCaptureRequest{},
		&VolumeCaptureRequestList{},
		&VolumeRestoreRequest{},
		&VolumeRestoreRequestList{},
		&DataExport{},
		&DataExportList{},
		&DataImport{},
		&DataImportList{},
		&KernelTrustedCA{},
		&KernelTrustedCAList{},
	)
	metav1.AddToGroupVersion(scheme, GroupVersion)
	return nil
}
