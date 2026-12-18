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
	"crypto/sha256"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Availability of StorageClass from node
// +kubebuilder:resource:scope=Cluster,shortName=scna
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={"module=storage-foundation","heritage=deckhouse","backup.deckhouse.io/cluster-config=true"}
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Host",type="string",JSONPath=".spec.nodeName"
// +kubebuilder:printcolumn:name="StorageClass",type="string",JSONPath=".spec.storageClassName"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
// +kubebuilder:printcolumn:name="Reason",type="string",JSONPath=".status.conditions[?(@.type==\"Ready\")].reason"
// +kubebuilder:printcolumn:name="Device",type="string",JSONPath=".status.volumeHandle"
// +k8s:deepcopy-gen=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type StorageClassNodeAvailability struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:Required
	Spec   StorageClassNodeAvailabilitySpec   `json:"spec,omitempty"`
	Status StorageClassNodeAvailabilityStatus `json:"status,omitempty"`
}

// List of StorageClassNodeAvailability items
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:deepcopy-gen=true
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={"module=storage-foundation","heritage=deckhouse","backup.deckhouse.io/cluster-config=true"}
type StorageClassNodeAvailabilityList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []StorageClassNodeAvailability `json:"items,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
// +k8s:deepcopy-gen=true
type StorageClassNodeAvailabilitySpec struct {
	// The name of the node
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	NodeName string `json:"nodeName,omitempty"`

	// The name of the storage class
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	StorageClassName string `json:"storageClassName,omitempty"`
}

// +k8s:deepcopy-gen=true
type StorageClassNodeAvailabilityStatus struct {
	CommonProbeStatus `json:",inline"`

	// VolumeHandle is the CSI driver's own identifier for the probe PVC's
	// bound volume (PersistentVolume.spec.csi.volumeHandle), once it has
	// bound. Its format is entirely driver-specific (e.g. a LUN WWN, an
	// opaque backend-assigned string, or a local LV path) -- it is not a
	// Linux device path, just whatever cross-referenceable identifier the
	// backend itself uses for this volume. Left unset while the PVC
	// hasn't bound yet.
	// +optional
	VolumeHandle string `json:"volumeHandle,omitempty"`
}

// GenerateName generates a StorageClassNodeAvailability resource name using
// the format: scna-<sha256(node/storageClass)>, mirroring
// VolumeAttachmentAvailabilitySpec.GenerateVAAName.
func (s StorageClassNodeAvailabilitySpec) GenerateName() string {
	input := fmt.Sprintf("%s/%s", s.NodeName, s.StorageClassName)
	hash := sha256.Sum256([]byte(input))
	return fmt.Sprintf("scna-%x", hash)
}
