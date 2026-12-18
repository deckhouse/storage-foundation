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

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// Availability of a storage module's own components (controllers, node plugins)
// +kubebuilder:resource:scope=Cluster,shortName=sma
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={"module=storage-foundation","heritage=deckhouse","backup.deckhouse.io/cluster-config=true"}
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Components",type="string",JSONPath=".status.conditions[*].type"
// +kubebuilder:printcolumn:name="NotReady",type="string",JSONPath=".status.conditions[?(@.status!=\"True\")].type"
// +k8s:deepcopy-gen=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type StorageModuleAvailability struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:Required
	Spec   StorageModuleAvailabilitySpec   `json:"spec,omitempty"`
	Status StorageModuleAvailabilityStatus `json:"status,omitempty"`
}

// List of StorageModuleAvailability items
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:deepcopy-gen=true
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={"module=storage-foundation","heritage=deckhouse","backup.deckhouse.io/cluster-config=true"}
type StorageModuleAvailabilityList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []StorageModuleAvailability `json:"items,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
// +k8s:deepcopy-gen=true
type StorageModuleAvailabilitySpec struct {
	// The name of the Deckhouse storage module, e.g. csi-ceph
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ModuleName string `json:"moduleName,omitempty"`
}

// +k8s:deepcopy-gen=true
type StorageModuleAvailabilityStatus struct {
	// Conditions carry one entry per component of the module (e.g.
	// "csi-controller-rbd", "csi-node-rbd" for csi-ceph), keyed by the
	// component's name as the condition Type -- there is no fixed, shared
	// set of component names across every module, so the condition list
	// itself is the schema.
	CommonProbeStatus `json:",inline"`
}
