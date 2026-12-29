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

package drapi

const (
	// ProjectPeersAnnotationKey on a pod asks for the replication of its block claims to the project peer.
	ProjectPeersAnnotationKey = "storage-foundation.deckhouse.io/replication-project-peers"

	// ReplicationStatusAnnotationKey on a source claim holds a SourceStatus, on a target claim a TargetStatus.
	ReplicationStatusAnnotationKey = "storage-replication.deckhouse.io/replication-status"
	// ReplicationEnabledAnnotationKey on a target claim keeps it a replica; removing it takes the replica over.
	ReplicationEnabledAnnotationKey = "storage-replication.deckhouse.io/pvc-replication-enabled"

	SourcePeerNameAnnotationKey = "internal.storage-replication.deckhouse.io/source-peer-name"
	SourceAddressAnnotationKey  = "internal.storage-replication.deckhouse.io/source-address"
	TargetAddressAnnotationKey  = "internal.storage-replication.deckhouse.io/target-address"
	SourceSessionAnnotationKey  = "internal.storage-replication.deckhouse.io/source-session"
	ReplicaSessionAnnotationKey = "internal.storage-replication.deckhouse.io/replica-session"
	// DeviceSizesAnnotationKey maps source PVC UIDs to the byte sizes of the DRBD devices on a source holder.
	DeviceSizesAnnotationKey = "internal.storage-replication.deckhouse.io/device-sizes"
	// SealingKeyAnnotationKey on a target claim is the public key the source seals the DRBD secret with.
	SealingKeyAnnotationKey = "internal.storage-replication.deckhouse.io/sealing-key"
	// SealedSecretAnnotationKey on a target claim is the DRBD secret of the source.
	SealedSecretAnnotationKey = "internal.storage-replication.deckhouse.io/sealed-shared-secret"
)
