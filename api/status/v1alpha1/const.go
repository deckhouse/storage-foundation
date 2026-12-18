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

const (
	PvcNameLabel          = "storage.deckhouse.io/pvc-name"
	PvcNamespaceLabel     = "storage.deckhouse.io/pvc-namespace"
	NodeNameLabel         = "storage.deckhouse.io/node-name"
	PvNameLabel           = "storage.deckhouse.io/pv-name"
	StorageClassNameLabel = "storage.deckhouse.io/storage-class-name"

	// TODO: Add it when minimal k8s version will be 1.30
	// Index field names for VolumeAttachmentAvailability
	// NodeNameIndexField             = "spec.nodeName"
	// PersistentVolumeNameIndexField = "spec.persistentVolumeName"

	ProbeIntervalLabel    = "storage-status.storage.deckhouse.io/probeInterval"
	MaxProbeDurationLabel = "storage-status.storage.deckhouse.io/maxProbeDuration"
	ProbePVCSizeLabel     = "storage-status.storage.deckhouse.io/probePVCSize"
	// ProbePVCSizeAnnotation has the same key as ProbePVCSizeLabel and is
	// preferred when both metadata forms are present.
	ProbePVCSizeAnnotation = ProbePVCSizeLabel

	// SkipProbeLabel or SkipProbeAnnotation, set on a StorageClass, excludes it from active
	// probing entirely -- both the per-node mount probe
	// (StorageClassNodeAvailability) and the create/delete volume-lifecycle
	// probe (StorageClassAvailability's CreateVolumeAvailable/
	// DeleteVolumeAvailable conditions). Needed for storage classes where
	// "can a node mount this StorageClass" doesn't mean anything generic --
	// a node-local StorageClass (e.g. sds-local-volume) is either backed by
	// a disk on a specific node or it isn't, which isn't something a probe
	// pod can usefully test the same way it tests a network-attached
	// backend.
	SkipProbeLabel = "storage-status.storage.deckhouse.io/skipProbe"
	// SkipProbeAnnotation has the same key as SkipProbeLabel and takes
	// precedence when both metadata forms are present.
	SkipProbeAnnotation = SkipProbeLabel

	// AvailabilityCheckLabel, set on a Deployment or DaemonSet in the
	// namespace of a storage module, adds that workload to the module's
	// StorageModuleAvailability under the label value as the condition type.
	// The controller and node plugin a module deploys with lib-helm's CSI
	// templates are found without it.
	AvailabilityCheckLabel = "storage-status.storage.deckhouse.io/availabilityCheck"

	// LegacyFinalizerPrefix is the prefix of finalizers set by older
	// storage-status builds on Nodes and Availability objects. Nothing sets
	// them anymore; the controller removes them on startup.
	LegacyFinalizerPrefix = "storage-status.storage.deckhouse.io/"

	// The aggregation of other conditions
	//   - `True` if all expected conditions are `True`
	//   - `False` if some any of them are `False`
	//   - `Unknown` in all other cases
	ReadyCondition = "Ready"

	// CreateVolumeAvailableCondition and DeleteVolumeAvailableCondition are
	// the ADR's "Type 1" check: a StorageClass-scoped controller periodically
	// creates a PVC and a consumer pod (proving createVolume + attach +
	// mount), then deletes them and confirms the backing PersistentVolume
	// was actually reclaimed on the following cycle (proving deleteVolume).
	// They're reported separately, not as one aggregate condition, because
	// creation and reclamation are genuinely different failure modes: a
	// storage backend can provision fine but leak volumes on delete, or vice
	// versa. DeleteVolumeAvailableCondition stays Unknown until a cycle has
	// gotten far enough to create something to delete.
	CreateVolumeAvailableCondition            = "CreateVolumeAvailable"
	DeleteVolumeAvailableCondition            = "DeleteVolumeAvailable"
	StorageClassAvailableOnSomeNodesCondition = "StorageClassAvailableOnSomeNodes"
	StorageClassAvailableOnAllNodesCondition  = "StorageClassAvailableOnAllNodes"
	StorageBackendReadyCondition              = "StorageBackendReady"
	MountReadyCondition                       = "MountReady"
	MountedCondition                          = "Mounted"

	// MountWritableCondition is True if a mount's current read-write/read-only
	// mode matches how it was first observed (including a mount that has
	// always been read-only, e.g. an intentionally read-only PVC), and False
	// if it was first observed writable but is now unexpectedly read-only --
	// a remount forced by a backend failure or filesystem error, as opposed
	// to a deliberate read-only volume. It's deliberately independent from
	// MountReadyCondition (which flags filesystem *error* states) since a
	// clean remount-to-ro isn't necessarily accompanied by one.
	MountWritableCondition = "MountWritable"

	// VolumeSpaceAvailableCondition reports a volume's free capacity (bytes
	// and inodes, whichever runs lower first) against two thresholds:
	// warning (NearFullReason, still True) and critical (FailureReason,
	// False). It's read directly from statfs(2) on the agent's existing
	// per-mount health-check cycle -- no write to the volume is involved.
	VolumeSpaceAvailableCondition = "VolumeSpaceAvailable"

	// VolumeGroupSpaceAvailableCondition reports an LVM Volume Group's free
	// capacity against the same warning/critical thresholds as
	// VolumeSpaceAvailableCondition, computed from sds-node-configurator's
	// LVMVolumeGroup.Status.VGSize/VGFree -- storage-status never runs vgs/lvs
	// itself.
	VolumeGroupSpaceAvailableCondition = "VolumeGroupSpaceAvailable"

	// DiskSMARTHealthyCondition reports a physical disk's overall SMART
	// health self-assessment, as read by the agent running smartctl -H on
	// the disk's own node. True/Ready when the drive reports itself
	// healthy, False/Failure when it reports DISK FAILING, Unknown/Pending
	// until the agent has run its first check. Absent, not Unknown, for a
	// disk smartctl can't meaningfully report on at all: one attached over
	// an iSCSI session, or an NVMe namespace attached over NVMe-oF (transport
	// other than pcie) -- both see a network transport, not the physical
	// drive smartctl needs to talk to.
	DiskSMARTHealthyCondition = "DiskSMARTHealthy"

	// NVMeMediaHealthyCondition reports an NVMe drive's rated write
	// endurance (SMART/Health Information Log Page's percentage_used, per
	// the NVMe spec a 0-255 vendor estimate where >=100 means the rated
	// endurance has been used up). Only ever set for a disk that reports
	// this log page at all -- absent for a SATA/SAS disk or an NVMe drive
	// smartctl couldn't reach, not Unknown, since the condition genuinely
	// doesn't apply rather than being merely unchecked. Deliberately doesn't
	// re-derive from the log page's own critical_warning bits: those are
	// exactly what smart_status.passed (and so DiskSMARTHealthyCondition)
	// already reports for an NVMe drive, so folding them in here too would
	// just be the same verdict under a second name.
	NVMeMediaHealthyCondition = "NVMeMediaHealthy"

	ReadyReason       = "Ready"
	PendingReason     = "Pending"
	UnreachableReason = "Unreachable"
	FailureReason     = "Failure"

	// NearFullReason marks a condition that is still True but approaching a
	// threshold worth warning about (e.g. VolumeSpaceAvailableCondition
	// crossing the warning -- not yet critical -- free-space percentage).
	NearFullReason = "NearFull"

	// DegradedReason marks StorageBackendReadyCondition False when a
	// multipath device has lost one or more (but not all) of its paths --
	// still serving I/O over the paths that remain, but no longer at full
	// redundancy. A downgrade from True, not merely a message on an
	// otherwise-Ready condition: losing redundancy is itself something an
	// operator needs to see and act on before the next path goes too.
	DegradedReason = "Degraded"
)
