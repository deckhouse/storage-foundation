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

package target

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/replica"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
	"github.com/deckhouse/storage-foundation/images/dr/internal/replstatus"
)

// replicaStatus is the DRBD status of a replica as it sees its source.
type replicaStatus struct{ *drbdutils.Resource }

// VolumeState is the state of a DRBD volume of a replica.
type VolumeState struct {
	DiskState, PeerDiskState                   drbdutils.DiskState
	ConnectionState                            drbdutils.ConnectionState
	ReplicationState                           drbdutils.ReplicationState
	OutOfSyncBytes, TransferRateBytesPerSecond int64
}

// inSync tells whether every volume of a replica is up to date and connected to a source, no resync running.
func (s replicaStatus) inSync(volumes int) bool {
	if s.Resource == nil {
		return false
	}
	if c := s.Connection(drbdconverge.SourceNodeID); c == nil || c.ConnectionState != drbdutils.ConnectionConnected {
		return false
	}
	for vol := range volumes {
		if !s.consistent(vol) {
			return false
		}
	}
	return true
}

func (s replicaStatus) consistentCopy(n int, rs replica.Replica, states []resyncsnap.State) bool {
	if n == 0 || len(states) != n || len(replica.LostVolumes(s.Resource, n, rs.Volumes)) != 0 {
		return false
	}
	snapshots := 0
	for vol, st := range states {
		v := rs.Volumes[vol]
		if v == nil || s.DiskState(vol) == "" {
			return false
		}
		switch st {
		case resyncsnap.StateArmed, resyncsnap.StateMerging:
			snapshots++
		case resyncsnap.StateIdle:
			if has, _ := diskHoldsPoint(s.DiskState(vol)); !has || !v.Point || s.resyncing(vol) {
				return false
			}
		default:
			return false
		}
	}
	return snapshots == 0 || snapshots == n
}

// consistent tells whether the volume is UpToDate and nothing resyncs to it.
func (s replicaStatus) consistent(vol int) bool {
	return s.DiskState(vol) == drbdutils.DiskUpToDate && !s.resyncing(vol)
}

func (s replicaStatus) resyncing(vol int) bool {
	pd := s.sourceDevice(vol)
	if pd == nil {
		return false
	}
	rs := pd.ReplicationState
	return rs != "" && rs != drbdutils.ReplicationEstablished && rs != drbdutils.ReplicationOff
}

// sourceDevice is the volume vol of the source as the replica sees it, nil when it is not connected.
func (s replicaStatus) sourceDevice(vol int) *drbdutils.PeerDevice {
	return s.Connection(drbdconverge.SourceNodeID).PeerDevice(vol)
}

// waitsForResync tells whether a volume of the replica waits for a resync.
func (s replicaStatus) waitsForResync(vol int) bool {
	pd := s.sourceDevice(vol)
	if pd == nil {
		return false
	}
	switch pd.ReplicationState {
	case drbdutils.ReplicationWFBitMapT, drbdutils.ReplicationWFBitMapS, drbdutils.ReplicationWFSyncUUID:
		return true
	case drbdutils.ReplicationEstablished:
		ds := s.DiskState(vol)
		return pd.PeerDiskState == drbdutils.DiskUpToDate && (ds == drbdutils.DiskInconsistent || ds == drbdutils.DiskOutdated)
	default:
	}
	return false
}

// hasStaleBits tells whether the source still counts out-of-sync blocks for a volume.
func (s replicaStatus) hasStaleBits(vol int) bool {
	if !s.consistent(vol) {
		return false
	}
	pd := s.sourceDevice(vol)
	return pd != nil && pd.ReplicationState == drbdutils.ReplicationEstablished && pd.PeerDiskState == drbdutils.DiskUpToDate && pd.OutOfSync > 0
}

func (r *Reconciler) volumeStates(resource string, res *drbdutils.Resource, n int) []VolumeState {
	now := time.Now()
	vols := make([]VolumeState, n)
	for i := range vols {
		v := &vols[i]
		if res == nil {
			continue
		}
		v.DiskState = res.DiskState(i)
		c := res.Connection(drbdconverge.SourceNodeID)
		if c == nil {
			continue
		}
		v.ConnectionState = c.ConnectionState
		pd := c.PeerDevice(i)
		if pd == nil {
			continue
		}
		v.ReplicationState, v.PeerDiskState = pd.ReplicationState, pd.PeerDiskState
		v.OutOfSyncBytes = int64(pd.OutOfSync) * 1024
		r.Replicas.Update(resource, false, func(rs *replica.Replica) {
			if vs := rs.Volumes[i]; vs != nil {
				v.TransferRateBytesPerSecond = transferRate(&vs.Received, int64(pd.Received)*1024, now)
			}
		})
	}
	return vols
}

// transferRate is how fast the counter grew since the last sample at least a few seconds old.
func transferRate(s *replica.RateSample, bytes int64, now time.Time) int64 {
	switch {
	case s.At.IsZero() || bytes < s.Bytes:
		*s = replica.RateSample{Bytes: bytes, At: now}
		return 0
	case now.Sub(s.At) < 2*time.Second:
		return s.Rate
	}
	rate := int64(float64(bytes-s.Bytes) / now.Sub(s.At).Seconds())
	*s = replica.RateSample{Bytes: bytes, At: now, Rate: rate}
	return rate
}

func (r *Reconciler) readPoint(ctx context.Context, metaDev string) (has, known bool) {
	st, err := r.DRBD.ExecuteDState(ctx, metaDev)
	if errors.Is(err, drbdutils.ErrNoValidMetadata) {
		return false, true
	}
	if err != nil {
		return false, false
	}
	return diskHoldsPoint(st)
}

// diskHoldsPoint tells whether a disk in this state is consistent.
func diskHoldsPoint(diskState drbdutils.DiskState) (has, known bool) {
	switch diskState {
	case drbdutils.DiskUpToDate, drbdutils.DiskOutdated, drbdutils.DiskConsistent:
		return true, true
	case drbdutils.DiskInconsistent:
		return false, true
	default:
	}
	return false, false
}

// TargetStatus is the status of the target claim c from the state of its DRBD volume v. point means the replica has
// a consistent copy; msg is why the volume is not up.
func TargetStatus(c *corev1.PersistentVolumeClaim, v VolumeState, point bool, msg string) drapi.TargetStatus {
	old, _ := drapi.TargetStatusOf(c)
	var was drapi.Reason
	st := drapi.TargetStatus{SourcePeer: c.Annotations[drapi.SourcePeerNameAnnotationKey], ConsistentCopy: point}
	if old != nil {
		was = old.Reason
	}
	source := c.Annotations[drapi.SourceAddressAnnotationKey]
	if v.DiskState == "" {
		st = replstatus.NotUp(c, "The DRBD volume of the replica is not up.", true)
		st.ConsistentCopy = false
		if msg != "" {
			st.Message = strings.TrimSuffix(st.Message, ".") + ": " + msg
		}
		return st
	}
	st.TransferRateBytesPerSecond, st.OutOfSyncBytes = v.TransferRateBytesPerSecond, v.OutOfSyncBytes
	switch {
	case source == "":
		st.Reason, st.Message = drapi.ReasonStopped, "The source stopped."
	case v.ConnectionState == drbdutils.ConnectionConnected && v.ReplicationState == drbdutils.ReplicationEstablished && v.DiskState == drbdutils.DiskUpToDate:
		st.Reason, st.Message = drapi.ReasonStreaming, "The replica receives the writes of the source as they are made."
	case v.ConnectionState == drbdutils.ConnectionConnected && point:
		st.Reason, st.Message = drapi.ReasonResync, "The replica receives the data it misses: its snapshot keeps the last consistent copy until it has all of them."
	case v.ConnectionState == drbdutils.ConnectionConnected:
		st.Reason, st.Message = drapi.ReasonInitialSync, "The replica receives the first copy of the data."
	case replstatus.WasConnected(was):
		st.Reason, st.Message = drapi.ReasonDisconnected, fmt.Sprintf("The source is not connected (%s): the replica keeps the data it received.", v.ConnectionState)
	default:
		st.Reason, st.Message = drapi.ReasonConnecting, fmt.Sprintf("Waiting for the source to connect (%s).", v.ConnectionState)
	}
	return st
}
