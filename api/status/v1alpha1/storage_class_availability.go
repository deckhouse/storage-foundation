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
	"k8s.io/apimachinery/pkg/types"
)

// Aggregation of availability of StorageClass by nodes, plus the ADR's
// "Type 1" create/delete volume-lifecycle check for the StorageClass as a
// whole (see CreateVolumeAvailableCondition/DeleteVolumeAvailableCondition).
// +kubebuilder:resource:scope=Cluster,shortName=sca
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={"module=storage-foundation","heritage=deckhouse","backup.deckhouse.io/cluster-config=true"}
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
// +kubebuilder:printcolumn:name="AvailableOnNodes",type="string",JSONPath=".status.conditions[?(@.type==\"StorageClassAvailableOnSomeNodes\")].status"
// +kubebuilder:printcolumn:name="CreateVolume",type="string",JSONPath=".status.conditions[?(@.type==\"CreateVolumeAvailable\")].status"
// +kubebuilder:printcolumn:name="DeleteVolume",type="string",JSONPath=".status.conditions[?(@.type==\"DeleteVolumeAvailable\")].status"
// +k8s:deepcopy-gen=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type StorageClassAvailability struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:Required
	Spec   StorageClassAvailabilitySpec   `json:"spec,omitempty"`
	Status StorageClassAvailabilityStatus `json:"status,omitempty"`
}

// List of StorageClassAvailability items
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:deepcopy-gen=true
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={"module=storage-foundation","heritage=deckhouse","backup.deckhouse.io/cluster-config=true"}
type StorageClassAvailabilityList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []StorageClassAvailability `json:"items,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
// +k8s:deepcopy-gen=true
type StorageClassAvailabilitySpec struct {
	// The name of storage class
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	StorageClassName string `json:"storageClassName,omitempty"`
}

// +k8s:deepcopy-gen=true
type StorageClassAvailabilityStatus struct {
	CommonProbeStatus `json:",inline"`

	// LastProvisionedVolumeName is the PersistentVolume the most recent
	// volume-lifecycle cycle bound and then released by deleting its claim,
	// kept until that PersistentVolume is confirmed gone. Unlike upmeter's
	// equivalent in-memory bookkeeping, this is persisted on the object so
	// a controller restart doesn't lose track of a volume that might not
	// have been reclaimed -- an empty value means there is nothing
	// outstanding to verify.
	// +kubebuilder:validation:Optional
	LastProvisionedVolumeName string `json:"lastProvisionedVolumeName,omitempty"`

	// LastRecordedProbePodUID is the UID of the volume-lifecycle probe pod
	// whose outcome CreateVolumeAvailable already reports. It is written in
	// the same status update as that outcome, before the probe's claim and pod
	// are deleted, so a pod that is still being deleted afterwards is known to
	// be already accounted for and is not judged a second time. A probe pod
	// with any other UID that disappears before it finishes was interrupted
	// from outside. Empty when no outcome has been recorded this way yet.
	// +kubebuilder:validation:Optional
	LastRecordedProbePodUID types.UID `json:"lastRecordedProbePodUID,omitempty"`
}
