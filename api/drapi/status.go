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

import (
	"encoding/json"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type Reason string

const (
	// ReasonStarting: the replication is being set up.
	ReasonStarting Reason = "Starting"
	// ReasonPeerNotReady: on a source claim, the project peer is not paired, does not offer the storage-replication
	// capability or is out of reach before the replication ever connected, or the target claim can not be created there.
	ReasonPeerNotReady Reason = "PeerNotReady"
	// ReasonUnsupportedVolume: on a source claim, the claim is not a block volume, is not a volume of a CSI driver, or
	// the node plugin of its driver does not run the replicator.
	ReasonUnsupportedVolume Reason = "UnsupportedVolume"
	// ReasonVolumeInUse: on a source claim, another pod uses the claim: a claim is replicated for one pod at a time.
	ReasonVolumeInUse Reason = "VolumeInUse"
	// ReasonTargetConflict: on a source claim, the claim of the target name in the peer is not a replica of this claim,
	// or it is being deleted.
	ReasonTargetConflict Reason = "TargetConflict"
	// ReasonResizingTarget: on a source claim, the target claim grows to the size of the source before the replication starts.
	ReasonResizingTarget Reason = "ResizingTarget"
	// ReasonConnecting: both sides are up, the DRBD connection between them is not established yet and never was.
	ReasonConnecting Reason = "Connecting"
	// ReasonInitialSync: the target receives the first copy of the data and holds no consistent copy yet.
	ReasonInitialSync Reason = "InitialSync"
	// ReasonResync: the target receives the data it missed while disconnected; its snapshot keeps the last consistent
	// copy until the resync ends.
	ReasonResync Reason = "Resync"
	// ReasonStreaming: the target is up to date and receives the writes of the source as they are made.
	ReasonStreaming Reason = "Streaming"
	// ReasonDisconnected: the connection was established once and is lost now: the peer is out of reach or the other
	// side is down.
	ReasonDisconnected Reason = "Disconnected"
	// ReasonTakenOver: the replication was disabled on the target claim and its replica was taken over.
	ReasonTakenOver Reason = "TakenOver"
	// ReasonStopped: on a source claim, no pod that asks for the replication runs on it; on a target claim, the source
	// stopped.
	ReasonStopped Reason = "Stopped"
)

// SourceStatus is the replication of a source claim to its peers.
type SourceStatus struct {
	Peers []PeerStatus `json:"peers"`
}

type PeerStatus struct {
	Name string `json:"name"`
	Replication
}

// TargetStatus is the replication of a target claim from its source.
type TargetStatus struct {
	SourcePeer string `json:"sourcePeer"`
	Replication
	// ConsistentCopy tells whether all volumes of the replica share a recovery point.
	ConsistentCopy bool `json:"consistentCopy"`
}

type Replication struct {
	Reason                     Reason      `json:"reason"`
	Message                    string      `json:"message"`
	LastTransitionTime         metav1.Time `json:"lastTransitionTime"`
	TransferRateBytesPerSecond int64       `json:"transferRateBytesPerSecond"`
	OutOfSyncBytes             int64       `json:"outOfSyncBytes"`
}

func SourceStatusOf(o metav1.Object) (*SourceStatus, error) { return statusOf[SourceStatus](o) }

func TargetStatusOf(o metav1.Object) (*TargetStatus, error) { return statusOf[TargetStatus](o) }

func statusOf[T any](o metav1.Object) (*T, error) {
	v := o.GetAnnotations()[ReplicationStatusAnnotationKey]
	if v == "" {
		return nil, nil
	}
	var st T
	if err := json.Unmarshal([]byte(v), &st); err != nil {
		return nil, fmt.Errorf("the annotation %s of %s: %w", ReplicationStatusAnnotationKey, o.GetName(), err)
	}
	return &st, nil
}
