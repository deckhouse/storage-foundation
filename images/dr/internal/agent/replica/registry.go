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

// Package replica keeps what the agent knows of the replicas of its node.
package replica

import (
	"sync"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
)

type DiskFailure struct {
	Since, Next time.Time
	Attempts    int
}

type Replica struct {
	// RefusedAt is when the helper last refused a resync of the replica.
	RefusedAt time.Time
	// RehandshakeAt is when the stale bits of the replica were last dropped.
	RehandshakeAt time.Time
	// Disconnecting tells that the agent is disconnecting the replica.
	Disconnecting bool
	Volumes       map[int]*Volume
}

type Volume struct {
	Layout resyncsnap.Layout
	// Point tells whether the disk was last seen consistent.
	Point bool
	// HandshakeSince is when the volume was first seen waiting for a resync from its source.
	HandshakeSince time.Time
	Failure        *DiskFailure
	// Received is the last sample of the data the volume received.
	Received RateSample
}

// RateSample is a sample of a growing counter and the rate it grew at before.
type RateSample struct {
	Bytes int64
	At    time.Time
	Rate  int64
}

type Registry struct {
	mu       sync.Mutex
	replicas map[string]*Replica
}

func (r *Replica) HasVolumes(count int) bool {
	for vol := range count {
		if r.Volumes[vol] == nil {
			return false
		}
	}
	return true
}

func (r *Replica) AddVolume(vol int, l resyncsnap.Layout) *Volume {
	if r.Volumes == nil {
		r.Volumes = map[int]*Volume{}
	}
	v := r.Volumes[vol]
	if v == nil {
		v = &Volume{}
		r.Volumes[vol] = v
	}
	v.Layout = l
	return v
}

func (r *Replica) clone() Replica {
	c := *r
	c.Volumes = make(map[int]*Volume, len(r.Volumes))
	for vol, v := range r.Volumes {
		cv := *v
		if v.Failure != nil {
			f := *v.Failure
			cv.Failure = &f
		}
		c.Volumes[vol] = &cv
	}
	return c
}

func (r *Registry) Get(resource string) Replica {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rs := r.replicas[resource]; rs != nil {
		return rs.clone()
	}
	return Replica{}
}

// Update runs fn on a replica under the lock of the registry; create makes a missing one, otherwise fn is not run.
// fn must not call the registry.
func (r *Registry) Update(resource string, create bool, fn func(*Replica)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rs := r.replicas[resource]
	if rs == nil {
		if !create {
			return
		}
		if r.replicas == nil {
			r.replicas = map[string]*Replica{}
		}
		rs = &Replica{}
		r.replicas[resource] = rs
	}
	fn(rs)
}

// Remove forgets a replica. It may be called during a requested disconnect only once DRBD is down.
func (r *Registry) Remove(resource string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.replicas, resource)
}
