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
	"hash/fnv"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Availability of PersistentVolumeClaims from node
// +kubebuilder:resource:scope=Cluster,shortName=vaa
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={"module=storage-foundation","heritage=deckhouse","backup.deckhouse.io/cluster-config=true"}
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Node",type="string",JSONPath=".spec.nodeName"
// +kubebuilder:printcolumn:name="PV",type="string",JSONPath=".spec.persistentVolumeName"
// +kubebuilder:printcolumn:name="Mounted",type="string",JSONPath=".status.conditions[?(@.type==\"Mounted\")].status"
// +kubebuilder:printcolumn:name="Space",type="string",JSONPath=".status.conditions[?(@.type==\"VolumeSpaceAvailable\")].message"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
// +k8s:deepcopy-gen=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +genclient
// +genclient:nonNamespaced
// +kubebuilder:validation:XValidation:rule="!has(self.status) || !has(self.status.conditions) || self.status.conditions.all(condition, condition.type in ['Ready', 'StorageBackendReady', 'MountReady', 'Mounted', 'MountWritable', 'VolumeSpaceAvailable'])",message="condition type must be one of: Ready, StorageBackendReady, MountReady, Mounted, MountWritable, VolumeSpaceAvailable"
type VolumeAttachmentAvailability struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:Required
	Spec   VolumeAttachmentAvailabilitySpec   `json:"spec,omitempty"`
	Status VolumeAttachmentAvailabilityStatus `json:"status,omitempty"`
}

// List of VolumeAttachmentAvailability items
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:deepcopy-gen=true
type VolumeAttachmentAvailabilityList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []VolumeAttachmentAvailability `json:"items,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
// +k8s:deepcopy-gen=true
type VolumeAttachmentAvailabilitySpec struct {
	// The name of the node where the volume is attached
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	NodeName string `json:"nodeName"`

	// The name of the persistent volume
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	PersistentVolumeName string `json:"persistentVolumeName"`
}

// +k8s:deepcopy-gen=true
type VolumeAttachmentAvailabilityStatus struct {
	CommonProbeStatus `json:",inline"`

	// PVCRef is a reference to the PersistentVolumeClaim
	// +kubebuilder:validation:Optional
	PVCRef *corev1.ObjectReference `json:"pvcRef,omitempty"`

	// AttachmentRefs is a list of references to resources that are currently attached (e.g., VolumeAttachment, VirtualDisk)
	// +kubebuilder:validation:Optional
	// +listType=atomic
	AttachmentRefs []corev1.ObjectReference `json:"attachmentRefs,omitempty"`

	// PodRefs is a list of references to pods that are currently using this volume on this node
	// +kubebuilder:validation:Optional
	// +listType=atomic
	PodRefs []corev1.ObjectReference `json:"podRefs,omitempty"`
}

// TruncateLabelValue truncates a string to fit Kubernetes label value constraints.
// Kubernetes label values must be 63 characters or less (RFC 1123 DNS subdomain format).
// For values longer than 63 characters, it truncates to 54 characters and appends a dash and 8-character hash.
// This preserves uniqueness while staying within the limit and maximizing readability.
func TruncateLabelValue(value string) string {
	const maxLen = 63
	const truncateLen = 54 // 54 chars + 1 dash + 8 hash = 63

	if len(value) <= maxLen {
		return value
	}

	// Calculate hash for collision avoidance
	h := fnv.New32a()
	h.Write([]byte(value))
	hash := fmt.Sprintf("%08x", h.Sum32())

	// Truncate original value, add dash, and append hash (54 + 1 + 8 = 63)
	return value[:truncateLen] + "-" + hash
}

// UpdateLabels updates the VAA labels based on the current content.
// It sets labels for node name, persistent volume name, persistent volume claim name,
// and persistent volume claim namespace from the spec and status fields.
// Returns true if any labels were changed, false otherwise.
func (v *VolumeAttachmentAvailability) UpdateLabels() bool {
	// Initialize labels map if nil
	if v.Labels == nil {
		v.Labels = make(map[string]string)
	}

	// Extract PVC name and namespace from the reference object
	var pvcName, pvcNamespace string
	if v.Status.PVCRef != nil {
		pvcName = v.Status.PVCRef.Name
		pvcNamespace = v.Status.PVCRef.Namespace
	}

	// Truncate all values to ensure they fit within Kubernetes label limits (63 chars)
	truncatedNodeName := TruncateLabelValue(v.Spec.NodeName)
	truncatedPvName := TruncateLabelValue(v.Spec.PersistentVolumeName)
	truncatedPvcName := TruncateLabelValue(pvcName)
	truncatedPvcNamespace := TruncateLabelValue(pvcNamespace)

	// Check if all required labels exist and have correct values
	// Use two-value form of map lookup to get both value and existence in one call
	nodeNameValue, hasNodeName := v.Labels[NodeNameLabel]
	pvNameValue, hasPvName := v.Labels[PvNameLabel]
	pvcNameValue, hasPvcName := v.Labels[PvcNameLabel]
	pvcNamespaceValue, hasPvcNamespace := v.Labels[PvcNamespaceLabel]

	if hasNodeName && hasPvName && hasPvcName && hasPvcNamespace &&
		nodeNameValue == truncatedNodeName &&
		pvNameValue == truncatedPvName &&
		pvcNameValue == truncatedPvcName &&
		pvcNamespaceValue == truncatedPvcNamespace {
		// All labels exist and are correct, return false without any copying
		return false
	}
	// Update labels from spec fields
	v.Labels[NodeNameLabel] = truncatedNodeName
	v.Labels[PvNameLabel] = truncatedPvName

	// Update labels from status fields
	v.Labels[PvcNameLabel] = truncatedPvcName
	v.Labels[PvcNamespaceLabel] = truncatedPvcNamespace

	return true
}

// GenerateVAAName generates a VAA resource name using the format: vaa-<sha256(node/pv)>.
// This ensures unique naming based on the node and persistent volume combination.
// The generated name is deterministic and collision-resistant.
func (s VolumeAttachmentAvailabilitySpec) GenerateVAAName() string {
	input := fmt.Sprintf("%s/%s", s.NodeName, s.PersistentVolumeName)
	hash := sha256.Sum256([]byte(input))
	return fmt.Sprintf("vaa-%x", hash)
}
