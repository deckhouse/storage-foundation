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
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/dmsetup"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/usermodehelper"
)

var ErrInUse = errors.New("a process keeps a DRBD device of the resource open")

type Node struct {
	Registry

	DRBD   *drbdconverge.DRBD
	DM     *dmsetup.Tool
	Helper *usermodehelper.Host

	locks resourceLocks
}

type resourceLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (n *Node) Lock(resource string) (unlock func()) { return n.locks.lock(resource) }

// Refused records that the helper refused a resync of a replica.
func (n *Node) Refused(resource string) {
	n.Update(resource, true, func(rs *Replica) { rs.RefusedAt = time.Now() })
}

// RequestDisconnect tells the helper that the agent itself disconnects a resource, until done.
func (n *Node) RequestDisconnect(resource string) (done func()) {
	n.Update(resource, true, func(rs *Replica) { rs.Disconnecting = true })
	return func() {
		n.Update(resource, false, func(rs *Replica) { rs.Disconnecting = false })
	}
}

func (n *Node) Teardown(ctx context.Context, resource string, force bool) error {
	unlock := n.Lock(resource)
	defer unlock()
	defer n.RequestDisconnect(resource)()
	if err := n.takeDRBDDown(ctx, resource, force); err != nil {
		return err
	}
	if err := n.removeLayers(ctx, resource); err != nil {
		return err
	}
	return n.Forget(resource)
}

func (n *Node) Forget(resource string) error {
	n.Remove(resource)
	return n.Helper.SetProtected(resource, false)
}

func (n *Node) ArmAll(ctx context.Context, resource string) error {
	vols := n.Get(resource).Volumes
	if len(vols) == 0 {
		return errors.New("replica not reconciled yet")
	}
	res, err := n.DRBD.Status(ctx, resource)
	if err != nil {
		log.FromContext(ctx).Error(err, "reading the disks of the replica before snapshotting it", "resource", resource)
		res = nil
	}
	if lost := LostVolumes(res, len(vols), vols); len(lost) > 0 {
		log.FromContext(ctx).Info("not snapshotting the replica: the disk of a volume failed", "resource", resource, "volumes", slices.Sorted(maps.Keys(lost)))
		return nil
	}
	for vol, v := range vols {
		if err := armIfPoint(ctx, resyncsnap.NewManager(n.DM, v.Layout), v.Point); err != nil {
			return fmt.Errorf("volume %d: %w", vol, err)
		}
	}
	return nil
}

func (l *resourceLocks) lock(resource string) (unlock func()) {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*sync.Mutex{}
	}
	m, ok := l.locks[resource]
	if !ok {
		m = &sync.Mutex{}
		l.locks[resource] = m
	}
	l.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (n *Node) takeDRBDDown(ctx context.Context, resource string, force bool) error {
	if force {
		return n.DRBD.ForceDown(ctx, resource)
	}
	inUse, err := n.DRBD.Down(ctx, resource)
	if err == nil && inUse {
		return ErrInUse
	}
	return err
}

func (n *Node) removeLayers(ctx context.Context, resource string) error {
	devs, err := n.DM.List(ctx)
	if err != nil {
		return err
	}
	for vol := range MaxVolumes {
		if err := resyncsnap.NewManager(n.DM, resyncsnap.Layout{Name: LayoutName(resource, vol)}).RemoveIn(ctx, devs); err != nil {
			return err
		}
	}
	return nil
}

// armIfPoint snapshots a volume of the replica.
func armIfPoint(ctx context.Context, m resyncsnap.Manager, point bool) error {
	st, err := m.State(ctx)
	if err != nil {
		return err
	}
	switch st {
	case resyncsnap.StateArmed, resyncsnap.StateMerging:
		return nil
	case resyncsnap.StateInvalid:
		if err := m.Release(ctx); err != nil {
			return err
		}
	default:
	}
	if !point {
		return nil
	}
	return m.Arm(ctx)
}
