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

package sourceclaim

import (
	"context"

	corev1 "k8s.io/api/core/v1"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
	"github.com/deckhouse/storage-foundation/images/dr/internal/replstatus"
)

// report writes the replication of the claim to the peer into its status.
func (r *Reconciler) report(ctx context.Context, pvc *corev1.PersistentVolumeClaim, peer string, old *drapi.SourceStatus, cur drapi.Replication) error {
	var was *drapi.Replication
	if old != nil && len(old.Peers) > 0 && old.Peers[0].Name == peer {
		was = &old.Peers[0].Replication
	}
	replstatus.Transition(was, &cur, kube.Now(r.Clock))
	return replstatus.Write(ctx, r.Client, pvc, &drapi.SourceStatus{Peers: []drapi.PeerStatus{{Name: peer, Replication: cur}}})
}

// replicatedPeer is the peer the claim is replicated to: the one its pod asks for, or the one it went to before.
func replicatedPeer(pod *corev1.Pod, old *drapi.SourceStatus) string {
	switch {
	case pod != nil:
		return drapi.ProjectPeer(pod)
	case old != nil && len(old.Peers) > 0:
		return old.Peers[0].Name
	}
	return ""
}

func linkReplication(t peerTarget, was drapi.Reason, listening bool) drapi.Replication {
	switch {
	case t.err != "" && replstatus.WasConnected(was):
		return drapi.Replication{Reason: drapi.ReasonDisconnected, Message: t.err}
	case t.err != "":
		return drapi.Replication{Reason: drapi.ReasonPeerNotReady, Message: t.err}
	case t.status == nil:
		return drapi.Replication{Reason: drapi.ReasonStarting, Message: "Waiting for the target to tell how it receives the data."}
	}
	cur := drapi.Replication{TransferRateBytesPerSecond: t.status.TransferRateBytesPerSecond, OutOfSyncBytes: t.status.OutOfSyncBytes}
	switch t.status.Reason {
	case drapi.ReasonStreaming:
		cur.Reason, cur.Message = drapi.ReasonStreaming, "The target receives the writes as they are made."
	case drapi.ReasonResync:
		cur.Reason, cur.Message = drapi.ReasonResync, "The target receives the data it misses: it keeps its last consistent copy until it has all of them."
	case drapi.ReasonInitialSync:
		cur.Reason, cur.Message = drapi.ReasonInitialSync, "The target receives the first copy of the data."
	case drapi.ReasonDisconnected:
		cur.Reason, cur.Message = drapi.ReasonDisconnected, "The target is not connected: the data it misses are sent once it is back."
	case drapi.ReasonStarting:
		cur.Reason, cur.Message = drapi.ReasonStarting, "Waiting for the target: "+t.status.Message
	default:
		cur.Reason, cur.Message = drapi.ReasonConnecting, "Connecting to the target."
		if !listening {
			cur.Message = "Waiting for the target to listen in the project peer."
		}
	}
	return cur
}
