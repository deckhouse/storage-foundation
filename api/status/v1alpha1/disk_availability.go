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

// Availability of SMART health for one physical disk (BlockDevice) on one
// node. Like a VG, a physical disk is about a node's hardware, not a
// volume, so it doesn't fit VolumeAttachmentAvailability's shape either --
// one DiskAvailability per sds-node-configurator BlockDevice, named
// identically to it. Only the agent on the disk's own node can actually run
// smartctl against it, so unlike VolumeGroupAvailability this condition is
// written by the agent, not the controller: the controller only creates and
// deletes the object as BlockDevice comes and goes.
// +kubebuilder:resource:scope=Cluster,shortName=dka
// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels={"module=storage-foundation","heritage=deckhouse","backup.deckhouse.io/cluster-config=true"}
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Node",type="string",JSONPath=".spec.nodeName"
// +kubebuilder:printcolumn:name="BlockDevice",type="string",JSONPath=".spec.blockDeviceName"
// +kubebuilder:printcolumn:name="Path",type="string",JSONPath=".status.devicePath"
// +kubebuilder:printcolumn:name="Healthy",type="string",JSONPath=".status.conditions[?(@.type==\"DiskSMARTHealthy\")].status"
// +kubebuilder:printcolumn:name="MediaHealthy",type="string",JSONPath=".status.conditions[?(@.type==\"NVMeMediaHealthy\")].status"
// +k8s:deepcopy-gen=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +genclient
// +genclient:nonNamespaced
// +kubebuilder:validation:XValidation:rule="!has(self.status) || !has(self.status.conditions) || self.status.conditions.all(condition, condition.type in ['DiskSMARTHealthy', 'NVMeMediaHealthy'])",message="condition type must be one of: DiskSMARTHealthy, NVMeMediaHealthy"
type DiskAvailability struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:Required
	Spec   DiskAvailabilitySpec   `json:"spec,omitempty"`
	Status DiskAvailabilityStatus `json:"status,omitempty"`
}

// List of DiskAvailability items
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:deepcopy-gen=true
type DiskAvailabilityList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []DiskAvailability `json:"items,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
// +k8s:deepcopy-gen=true
type DiskAvailabilitySpec struct {
	// The name of the node the disk belongs to. Denormalized from the
	// referenced BlockDevice's own status so the agent can filter its watch
	// to its own node without an extra read.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	NodeName string `json:"nodeName"`

	// The name of the sds-node-configurator BlockDevice this resource
	// tracks. BlockDevice is already keyed uniquely per physical disk and
	// cluster-scoped, so this resource is named identically to it and
	// reuses that name directly rather than re-deriving one of its own.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	BlockDeviceName string `json:"blockDeviceName"`
}

// +k8s:deepcopy-gen=true
type DiskAvailabilityStatus struct {
	CommonProbeStatus `json:",inline"`

	// The kernel device path (e.g. /dev/nvme1n1) smartctl was last run
	// against, denormalized from the referenced BlockDevice's own status.
	// spec.blockDeviceName alone identifies the disk, but only as an
	// opaque sds-node-configurator-generated name -- this is what makes
	// the object useful to read without a second lookup. Status, not spec,
	// because a disk's device path can change across reboots even though
	// it's still the same physical disk.
	// +optional
	DevicePath string `json:"devicePath,omitempty"`

	// The disk's NVMe SMART/Health Information Log Page, present only for a
	// disk smartctl could read this log page from (never populated for a
	// SATA/SAS disk, which doesn't have one). nil, not a zero-value struct,
	// when not applicable -- an NVMe disk really can report every field as
	// zero (a fresh drive: 0% used, 0 media errors), which must stay
	// distinguishable from "this data was never collected".
	// +optional
	NVMe *NVMeHealthInfo `json:"nvme,omitempty"`
}

// NVMeHealthInfo mirrors the subset of the NVMe SMART/Health Information Log
// Page (NVMe Base Specification) storage-status surfaces. Field names and
// units match smartctl's own JSON output (nvme_smart_health_information_log)
// deliberately, so a reader cross-checking against `smartctl -a -j` output
// doesn't have to translate between two different vocabularies.
// +k8s:deepcopy-gen=true
type NVMeHealthInfo struct {
	// Bitmask of the log page's own critical-warning conditions (spare
	// below threshold, temperature out of range, reliability degraded,
	// media in read-only mode, volatile memory backup failed). Any nonzero
	// value already surfaces as DiskSMARTHealthyCondition going
	// False/Failure (smartctl derives smart_status.passed from exactly this
	// bitmask for an NVMe drive) -- kept here only for a reader who wants
	// the raw bits smartctl already condensed into that single boolean.
	//
	// int32, not the log page's native uint8: Kubernetes API types use
	// signed integers throughout (structured-merge-diff, which the API
	// server's Server-Side Apply relies on, has no unsigned-integer
	// support at all -- it panics on one via reflection), so every field
	// below follows the same convention despite the source data being
	// unsigned and comfortably within int32's range.
	CriticalWarning int32 `json:"criticalWarning"`

	// PercentageUsed is a vendor-computed 0-255 estimate of the drive's
	// rated write endurance consumed. The NVMe spec explicitly permits
	// values >=100 to mean the rated endurance has been exceeded, capped at
	// 255 ("100%" or higher) for display -- this is the field
	// NVMeMediaHealthyCondition is actually computed from.
	PercentageUsed int32 `json:"percentageUsed"`

	// Spare capacity remaining, as a percentage.
	AvailableSparePercent int32 `json:"availableSparePercent"`

	// The vendor's own threshold for the spare capacity, as a percentage;
	// availableSparePercent dropping below it is what sets bit 0 of
	// criticalWarning. The two fields are why that bit is set, not an
	// independent signal.
	AvailableSpareThresholdPercent int32 `json:"availableSpareThresholdPercent"`

	// TemperatureCelsius is the composite (primary) temperature sensor
	// reading. smartctl only includes this field at all when the drive
	// reported a nonzero value.
	// +optional
	TemperatureCelsius *int32 `json:"temperatureCelsius,omitempty"`

	// Number of unrecovered data integrity errors.
	MediaErrors int64 `json:"mediaErrors"`

	// Data read, in units of 512 KiB (the NVMe specification's own unit).
	DataUnitsRead int64 `json:"dataUnitsRead"`

	// Data written, in units of 512 KiB (the NVMe specification's own unit).
	DataUnitsWritten int64 `json:"dataUnitsWritten"`

	// Total number of hours the drive has been powered on.
	PowerOnHours int64 `json:"powerOnHours"`

	// Total number of power cycles.
	PowerCycles int64 `json:"powerCycles"`

	// Number of shutdowns without a prior Shutdown Notification.
	UnsafeShutdowns int64 `json:"unsafeShutdowns"`
}
