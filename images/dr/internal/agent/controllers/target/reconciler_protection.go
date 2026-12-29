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
	"slices"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/replica"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
)

func (r *Reconciler) protect(ctx context.Context, resource string, layouts []resyncsnap.Layout, res *drbdutils.Resource) ([]resyncsnap.State, error) {
	states, resyncs, err := r.handleLayers(ctx, resource, layouts, replicaStatus{res})
	if err != nil {
		return nil, err
	}
	for _, minor := range resyncs {
		log.FromContext(ctx).Info("resynchronizing the blocks a volume of the replica counts out of sync", "resource", resource, "minor", minor)
		if err := r.DRBD.ExecuteInvalidateBitmap(ctx, minor, drbdconverge.SourceNodeID); err != nil {
			log.FromContext(ctx).Error(err, "resynchronizing the blocks out of sync", "resource", resource, "minor", minor)
		}
	}
	return states, nil
}

func (r *Reconciler) handleLayers(ctx context.Context, resource string, layouts []resyncsnap.Layout, res replicaStatus) ([]resyncsnap.State, []int, error) {
	unlock := r.Replicas.Lock(resource)
	defer unlock()
	states, err := r.layerStates(ctx, layouts)
	if err != nil {
		return nil, nil, err
	}
	if err := r.releaseCaughtUp(ctx, resource, layouts, states, res); err != nil {
		return nil, nil, err
	}
	resyncs := r.staleBitResyncs(resource, states, res)
	bounced, err := r.bounceStuckHandshake(ctx, resource, states, res)
	if err != nil {
		return nil, nil, err
	}
	if bounced {
		if states, err = r.layerStates(ctx, layouts); err != nil {
			return nil, nil, err
		}
	}
	return states, resyncs, nil
}

func (r *Reconciler) layerStates(ctx context.Context, layouts []resyncsnap.Layout) ([]resyncsnap.State, error) {
	t, err := r.DM.ReadTables(ctx)
	if err != nil {
		return nil, err
	}
	states := make([]resyncsnap.State, len(layouts))
	for vol, l := range layouts {
		st, err := resyncsnap.NewManager(r.DM, l).StateIn(t)
		if err != nil {
			return nil, err
		}
		states[vol] = st
	}
	return states, nil
}

// releaseCaughtUp releases the snapshots of a replica.
func (r *Reconciler) releaseCaughtUp(ctx context.Context, resource string, layouts []resyncsnap.Layout, states []resyncsnap.State, res replicaStatus) error {
	held := slices.ContainsFunc(states, func(st resyncsnap.State) bool {
		return st == resyncsnap.StateArmed || st == resyncsnap.StateInvalid
	})
	if !held || !res.inSync(len(layouts)) {
		return nil
	}
	// res may predate the arming: only the state of now tells the resync is over.
	live, err := r.DRBD.Status(ctx, resource)
	if err != nil {
		return err
	}
	if !(replicaStatus{live}).inSync(len(layouts)) {
		return nil
	}
	for vol, l := range layouts {
		if states[vol] == resyncsnap.StateArmed || states[vol] == resyncsnap.StateInvalid {
			if err := resyncsnap.NewManager(r.DM, l).Release(ctx); err != nil {
				return err
			}
			states[vol] = resyncsnap.StateIdle
		}
	}
	return nil
}

func (r *Reconciler) staleBitResyncs(resource string, states []resyncsnap.State, res replicaStatus) []int {
	var due bool
	r.Replicas.Update(resource, true, func(rs *replica.Replica) { due = rs.RehandshakeDue(time.Now()) })
	if !due {
		return nil
	}
	var resyncs []int
	for vol, st := range states {
		if dev := res.Device(vol); st == resyncsnap.StateIdle && dev != nil && res.hasStaleBits(vol) {
			resyncs = append(resyncs, dev.Minor)
		}
	}
	return resyncs
}

func (r *Reconciler) bounceStuckHandshake(ctx context.Context, resource string, states []resyncsnap.State, res replicaStatus) (bool, error) {
	for vol, st := range states {
		dev := res.Device(vol)
		if st == resyncsnap.StateMerging || dev == nil || !res.waitsForResync(vol) {
			r.Replicas.Update(resource, false, func(rs *replica.Replica) {
				if v := rs.Volumes[vol]; v != nil {
					v.HandshakeSince = time.Time{}
				}
			})
			continue
		}
		stuck := false
		r.Replicas.Update(resource, false, func(rs *replica.Replica) {
			if v := rs.Volumes[vol]; v != nil {
				stuck = v.HandshakeStuck(time.Now())
			}
		})
		if !stuck {
			continue
		}
		log.FromContext(ctx).Info("invalidating a volume of the replica: the source owes it a resync that does not start", "resource", resource, "volume", vol)
		if err := r.disconnectSource(ctx, resource); err != nil {
			return false, err
		}
		if err := r.Replicas.ArmAll(ctx, resource); err != nil {
			return false, err
		}
		return true, r.DRBD.ExecuteInvalidate(ctx, dev.Minor)
	}
	return false, nil
}

func (r *Reconciler) disconnectSource(ctx context.Context, resource string) error {
	defer r.Replicas.RequestDisconnect(resource)()
	return r.DRBD.ExecuteDisconnect(ctx, resource, drbdconverge.SourceNodeID)
}
