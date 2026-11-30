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

// KernelTrustedCA adds one or more public CA certificates to the
// cluster-wide storage TLS trust domain.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=ktca
// +kubebuilder:metadata:labels=module=storage-foundation
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Certificates",type="integer",JSONPath=".status.certificateCount"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +crd-enricher:crd:minimal=true
// +crd-enricher:crd:preserveUnknownFields=false
type KernelTrustedCA struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KernelTrustedCASpec   `json:"spec"`
	Status KernelTrustedCAStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type KernelTrustedCAList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KernelTrustedCA `json:"items"`
}

// +k8s:deepcopy-gen=true
type KernelTrustedCASpec struct {
	// PEM-encoded CA or self-signed certificates. The entire value is rejected if
	// any block is malformed, is neither a CA nor self-signed, or is outside its
	// validity period.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=65536
	CA string `json:"ca"`
}

// +k8s:deepcopy-gen=true
type KernelTrustedCAStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +optional
	CertificateCount int32 `json:"certificateCount,omitempty"`
	// +optional
	Certificates []KernelTrustedCACertificateStatus `json:"certificates,omitempty"`
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +k8s:deepcopy-gen=true
type KernelTrustedCACertificateStatus struct {
	// SHA-256 fingerprint of the DER-encoded certificate.
	Fingerprint string      `json:"fingerprint"`
	NotAfter    metav1.Time `json:"notAfter"`
}
