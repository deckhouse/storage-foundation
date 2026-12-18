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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Availability of free space in an LVM Volume Group. A VG is about a node's
// physical storage, not a volume, so it doesn't fit VolumeAttachmentAvailability's
// (node, PersistentVolume) shape -- it gets its own resource instead, one per
// sds-node-configurator LVMVolumeGroup. storage-status has no LVM tooling of
// its own: VGSize/VGFree are already collected fresh (seconds, not hours) by
// that module's own agent from real vgs/lvs output; this only adds the
// space-pressure verdict (NearFull/Failure) that sds-node-configurator
// doesn't compute today.
// +kubebuilder:resource:scope=Cluster,shortName=vga
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={"module=storage-foundation","heritage=deckhouse","backup.deckhouse.io/cluster-config=true"}
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="LVMVolumeGroup",type="string",JSONPath=".spec.lvmVolumeGroupName"
// +kubebuilder:printcolumn:name="SpaceAvailable",type="string",JSONPath=".status.conditions[?(@.type==\"VolumeGroupSpaceAvailable\")].status"
// +kubebuilder:printcolumn:name="Space",type="string",JSONPath=".status.conditions[?(@.type==\"VolumeGroupSpaceAvailable\")].message"
// +k8s:deepcopy-gen=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +genclient
// +genclient:nonNamespaced
// +kubebuilder:validation:XValidation:rule="!has(self.status) || !has(self.status.conditions) || self.status.conditions.all(condition, condition.type in ['VolumeGroupSpaceAvailable'])",message="condition type must be one of: VolumeGroupSpaceAvailable"
type VolumeGroupAvailability struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:Required
	Spec   VolumeGroupAvailabilitySpec   `json:"spec,omitempty"`
	Status VolumeGroupAvailabilityStatus `json:"status,omitempty"`
}

// List of VolumeGroupAvailability items
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:deepcopy-gen=true
type VolumeGroupAvailabilityList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []VolumeGroupAvailability `json:"items,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
// +k8s:deepcopy-gen=true
type VolumeGroupAvailabilitySpec struct {
	// The name of the sds-node-configurator LVMVolumeGroup this resource
	// tracks. LVMVolumeGroup is already keyed uniquely by (node, VG) pair
	// and cluster-scoped, so this resource is named identically to it and
	// reuses that name directly rather than re-deriving one of its own.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	LVMVolumeGroupName string `json:"lvmVolumeGroupName"`
}

// +k8s:deepcopy-gen=true
type VolumeGroupAvailabilityStatus struct {
	CommonProbeStatus `json:",inline"`
}
