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

package replica

import (
	"strconv"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
)

const (
	// MaxVolumes bounds the volumes of a resource.
	MaxVolumes = 16

	// reconnectBackoff is how long a replica stays disconnected after the helper
	// refused a resync, before the agent connects it again.
	reconnectBackoff = 15 * time.Second

	// rehandshakeInterval bounds how often the stale bits of a replica are dropped.
	rehandshakeInterval = 30 * time.Second

	// handshakeTimeout is how long a replica may wait for a resync its source owes it before the connection is bounced.
	handshakeTimeout = 60 * time.Second

	// A disk that failed is attached again at a growing interval.
	attachBackoffFirst   = 10 * time.Second
	attachBackoffCeiling = 5 * time.Minute
)

func LayoutName(resource string, vol int) string { return resource + "-" + strconv.Itoa(vol) }

// HoldingReconnects tells whether the replica waits out a refused resync.
func (r *Replica) HoldingReconnects(now time.Time) bool {
	return !r.RefusedAt.IsZero() && now.Sub(r.RefusedAt) < reconnectBackoff
}

// RehandshakeDue tells whether the stale bits of the replica may be dropped now, and counts it.
func (r *Replica) RehandshakeDue(now time.Time) bool {
	if !r.RehandshakeAt.IsZero() && now.Sub(r.RehandshakeAt) < rehandshakeInterval {
		return false
	}
	r.RehandshakeAt = now
	return true
}

func (r *Replica) KnowsVolume(res *drbdutils.Resource, minor string) bool {
	m, err := strconv.Atoi(minor)
	if err != nil {
		return false
	}
	d := res.DeviceByMinor(m)
	return d != nil && r.Volumes[d.Volume] != nil
}

// HandshakeStuck tells whether the volume, waiting for a resync from its source, has waited longer than
// handshakeTimeout, and restarts its clock then.
func (v *Volume) HandshakeStuck(now time.Time) bool {
	if v.HandshakeSince.IsZero() {
		v.HandshakeSince = now
	}
	if now.Sub(v.HandshakeSince) < handshakeTimeout {
		return false
	}
	v.HandshakeSince = now
	return true
}

// DiskFailed records that the disk of the volume failed: the volume holds no point until it is UpToDate again.
func (v *Volume) DiskFailed(now time.Time) (f DiskFailure, first bool) {
	v.Point = false
	if v.Failure != nil {
		return *v.Failure, false
	}
	v.Failure = &DiskFailure{Since: now, Next: now.Add(attachBackoff(0))}
	return *v.Failure, true
}

// MayAttach tells whether the volume whose disk failed may get it now.
func (v *Volume) MayAttach(now time.Time) bool {
	if v.Failure == nil {
		return true
	}
	if now.Before(v.Failure.Next) {
		return false
	}
	v.Failure.Attempts++
	v.Failure.Next = now.Add(attachBackoff(v.Failure.Attempts))
	return true
}

// attachBackoff is how long a volume whose disk failed waits after attempt n to attach it.
func attachBackoff(n int) time.Duration {
	d := attachBackoffFirst
	for range n {
		if d *= 2; d >= attachBackoffCeiling {
			return attachBackoffCeiling
		}
	}
	return d
}

// LostVolumes are the volumes whose disk failed: recorded as failed, or Diskless in DRBD before the agent saw it.
func LostVolumes(res *drbdutils.Resource, volumes int, vols map[int]*Volume) map[int]bool {
	lost := map[int]bool{}
	for vol, v := range vols {
		if v.Failure != nil {
			lost[vol] = true
		}
	}
	for vol := range volumes {
		if res.DiskState(vol) == drbdutils.DiskDiskless {
			lost[vol] = true
		}
	}
	return lost
}
