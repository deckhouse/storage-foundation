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

package drbdconverge

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
)

const resourcePrefix = "sfr-"

// SourceNodeID and RemoteNodeID are the DRBD nodes of the source and of the target.
const (
	SourceNodeID = 0
	RemoteNodeID = 31
)

// DRBD converges the DRBD resources of the node with drbdsetup.
type DRBD struct {
	*drbdutils.Tool
}

type Peer struct {
	NodeID         uint8
	Local, Remote  netip.AddrPort
	SharedSecret   string
	DenyRemoteRead bool
	// Down keeps the peer configured but disconnected.
	Down     bool
	CMinRate string
	Keep     bool
}

// Disk is the backing storage of a diskful resource.
type Disk struct {
	Data, Meta      string
	NewUUIDOnCreate bool
}

// Volume is a volume of the resource
type Volume struct {
	Disk         Disk
	KeepDiskless bool
}

type Resource struct {
	Name    string
	NodeID  uint8
	Volumes []Volume
	Peers   []Peer
}

// Converge brings the resource to r.
func (dr *DRBD) Converge(ctx context.Context, r Resource) error {
	cur, err := dr.Status(ctx, r.Name)
	if err != nil {
		return err
	}
	_, err = dr.ConvergeFrom(ctx, r, cur)
	return err
}

func (dr *DRBD) ConvergeFrom(ctx context.Context, r Resource, cur *drbdutils.Resource) (changed bool, err error) {
	if cur == nil {
		if err := dr.ExecuteNewResource(ctx, r.Name, r.NodeID); err != nil {
			return false, fmt.Errorf("new-resource: %w", err)
		}
		changed = true
		if cur, err = dr.Status(ctx, r.Name); err != nil {
			return changed, err
		}
		if cur == nil {
			return changed, fmt.Errorf("resource %s not found after creating it", r.Name)
		}
	}
	if cur.NodeID != int(r.NodeID) {
		return changed, fmt.Errorf("resource %s has node id %d, wants %d", r.Name, cur.NodeID, r.NodeID)
	}

	devices := map[int]drbdutils.Device{}
	for _, d := range cur.Devices {
		devices[d.Volume] = d
	}
	for i, v := range r.Volumes {
		d, ok := devices[i]
		minor := uint(d.Minor)
		if !ok {
			changed = true
			if minor, err = dr.ExecuteNewAutoMinor(ctx, r.Name, uint(i)); err != nil {
				return changed, fmt.Errorf("new-minor %d: %w", i, err)
			}
		}
		if !ok || d.DiskState == drbdutils.DiskDiskless && !v.KeepDiskless {
			changed = true
			if err := dr.attach(ctx, minor, v.Disk); err != nil {
				return changed, fmt.Errorf("volume %d: %w", i, err)
			}
		}
	}

	peersChanged, err := dr.convergePeers(ctx, r)
	return changed || peersChanged, err
}

// ForceDown disconnects every peer and takes the resource down.
func (dr *DRBD) ForceDown(ctx context.Context, resource string) error {
	if res, err := dr.Status(ctx, resource); err != nil || res == nil {
		return err
	}
	if err := dr.disconnectAll(ctx, resource); err != nil {
		return err
	}
	return dr.ExecuteDown(ctx, resource)
}

// Status is the state of a resource on the node, nil when it is down.
func (dr *DRBD) Status(ctx context.Context, resource string) (*drbdutils.Resource, error) {
	status, err := dr.ExecuteStatus(ctx, resource)
	if err != nil || len(status) == 0 {
		return nil, err
	}
	return &status[0], nil
}

// Down takes the resource down unless a process keeps its device open.
func (dr *DRBD) Down(ctx context.Context, resource string) (inUse bool, err error) {
	res, err := dr.Status(ctx, resource)
	if err != nil || res == nil {
		return false, err
	}
	for _, d := range res.Devices {
		if d.Open {
			return true, nil
		}
	}
	return false, dr.ExecuteDown(ctx, resource)
}

// Resources lists the resources of this module on the node.
func (dr *DRBD) Resources(ctx context.Context) ([]string, error) {
	status, err := dr.ExecuteStatus(ctx, "")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range status {
		if strings.HasPrefix(r.Name, resourcePrefix) {
			names = append(names, r.Name)
		}
	}
	return names, nil
}

// disconnectAll disconnects every peer of a resource that is up.
func (dr *DRBD) disconnectAll(ctx context.Context, resource string) error {
	shown, err := dr.ExecuteShow(ctx, resource)
	if err != nil || len(shown) != 1 {
		return err
	}
	for _, c := range shown[0].Connections {
		if err := dr.ExecuteDisconnectForce(ctx, resource, uint8(c.PeerNodeID)); err != nil && !errors.Is(err, drbdutils.ErrDisconnectResourceNotFound) {
			return fmt.Errorf("disconnect %d: %w", c.PeerNodeID, err)
		}
	}
	return nil
}

func (dr *DRBD) attach(ctx context.Context, minor uint, d Disk) error {
	exists, err := dr.ExecuteCheckMD(ctx, minor, d.Meta)
	if err != nil {
		return fmt.Errorf("checking the metadata on %s: %w", d.Meta, err)
	}
	if !exists {
		if err := dr.ExecuteCreateMD(ctx, minor, d.Meta); err != nil {
			return fmt.Errorf("create-md on %s: %w", d.Meta, err)
		}
	}
	err = dr.ExecuteAttach(ctx, minor, d.Data, d.Meta)
	if errors.Is(err, drbdutils.ErrAttachMetaDataUnclean) {
		if err := dr.ExecuteApplyAL(ctx, minor, d.Meta); err != nil {
			return fmt.Errorf("apply-al on %s: %w", d.Meta, err)
		}
		err = dr.ExecuteAttach(ctx, minor, d.Data, d.Meta)
	}
	if err != nil {
		return fmt.Errorf("attach %s: %w", d.Data, err)
	}
	if !exists && d.NewUUIDOnCreate {
		if err := dr.ExecuteNewCurrentUUID(ctx, minor); err != nil {
			return fmt.Errorf("new-current-uuid: %w", err)
		}
	}
	return nil
}

func (dr *DRBD) convergePeers(ctx context.Context, r Resource) (changed bool, err error) {
	shown, err := dr.ExecuteShow(ctx, r.Name)
	if err != nil {
		return false, err
	}
	have := map[uint8]drbdutils.ShowConnection{}
	if len(shown) == 1 {
		for _, c := range shown[0].Connections {
			have[uint8(c.PeerNodeID)] = c
		}
	}
	want := map[uint8]bool{}
	for _, p := range r.Peers {
		want[p.NodeID] = true
		c, ok := have[p.NodeID]
		if p.Keep {
			continue
		}
		if ok && !samePath(c, p) {
			changed = true
			if err := dr.movePath(ctx, r.Name, c, p); err != nil {
				return changed, err
			}
			c.CState = drbdutils.ConnectionStandAlone
		}
		if !ok {
			changed = true
			if err := dr.addPeer(ctx, r.Name, p, len(r.Volumes)); err != nil {
				return changed, err
			}
			continue
		}
		standAlone := c.CState == drbdutils.ConnectionStandAlone
		switch {
		case p.Down && !standAlone:
			changed = true
			if err := dr.disconnect(ctx, r.Name, p.NodeID); err != nil {
				return changed, err
			}
		case !p.Down && standAlone:
			changed = true
			if err := dr.ExecuteConnect(ctx, r.Name, p.NodeID); err != nil && !errors.Is(err, drbdutils.ErrConnectNetConfigured) {
				return changed, fmt.Errorf("connect %d: %w", p.NodeID, err)
			}
		}
	}
	for id := range have {
		if !want[id] {
			changed = true
			if err := dr.removePeer(ctx, r.Name, id); err != nil {
				return changed, err
			}
		}
	}
	return changed, nil
}

func samePath(c drbdutils.ShowConnection, p Peer) bool {
	if len(c.Paths) != 1 {
		return false
	}
	local, lerr := c.Paths[0].ThisHost.AddrPort()
	remote, rerr := c.Paths[0].RemoteHost.AddrPort()
	return lerr == nil && rerr == nil && local == p.Local && remote == p.Remote
}

// movePath points a peer to its new address.
func (dr *DRBD) movePath(ctx context.Context, resource string, c drbdutils.ShowConnection, p Peer) error {
	if c.CState != drbdutils.ConnectionStandAlone {
		if err := dr.disconnect(ctx, resource, p.NodeID); err != nil {
			return err
		}
	}
	for _, old := range c.Paths {
		local, err := old.ThisHost.AddrPort()
		if err != nil {
			return fmt.Errorf("path %d: %w", p.NodeID, err)
		}
		remote, err := old.RemoteHost.AddrPort()
		if err != nil {
			return fmt.Errorf("path %d: %w", p.NodeID, err)
		}
		if err := dr.ExecuteDelPath(ctx, resource, p.NodeID, local, remote); err != nil {
			return fmt.Errorf("del-path %d: %w", p.NodeID, err)
		}
	}
	if err := dr.ExecuteNewPath(ctx, resource, p.NodeID, p.Local, p.Remote); err != nil {
		return fmt.Errorf("new-path %d: %w", p.NodeID, err)
	}
	return nil
}

func (dr *DRBD) disconnect(ctx context.Context, resource string, id uint8) error {
	err := dr.ExecuteDisconnect(ctx, resource, id)
	if err == nil || errors.Is(err, drbdutils.ErrDisconnectResourceNotFound) {
		return nil
	}
	if ferr := dr.ExecuteDisconnectForce(ctx, resource, id); ferr != nil {
		return fmt.Errorf("disconnect %d: %w; forced: %w", id, err, ferr)
	}
	return nil
}

func (dr *DRBD) addPeer(ctx context.Context, resource string, p Peer, volumes int) error {
	if err := dr.ExecuteNewPeer(ctx, resource, p.NodeID, p.SharedSecret, p.DenyRemoteRead); err != nil {
		return fmt.Errorf("new-peer %d: %w", p.NodeID, err)
	}
	if err := dr.ExecuteNewPath(ctx, resource, p.NodeID, p.Local, p.Remote); err != nil {
		return fmt.Errorf("new-path %d: %w", p.NodeID, err)
	}
	if p.CMinRate != "" {
		for v := range volumes {
			if err := dr.ExecutePeerDeviceOptions(ctx, resource, p.NodeID, uint(v), p.CMinRate); err != nil {
				return fmt.Errorf("peer-device-options %d/%d: %w", p.NodeID, v, err)
			}
		}
	}
	if p.Down {
		return nil
	}
	if err := dr.ExecuteConnect(ctx, resource, p.NodeID); err != nil {
		return fmt.Errorf("connect %d: %w", p.NodeID, err)
	}
	return nil
}

func (dr *DRBD) removePeer(ctx context.Context, resource string, id uint8) error {
	if err := dr.disconnect(ctx, resource, id); err != nil {
		return err
	}
	if err := dr.ExecuteDelPeer(ctx, resource, id); err != nil && !errors.Is(err, drbdutils.ErrDelPeerResourceNotFound) {
		return fmt.Errorf("del-peer %d: %w", id, err)
	}
	if err := dr.ExecuteForgetPeer(ctx, resource, id); err != nil {
		log.FromContext(ctx).Info("forget-peer failed", "resource", resource, "peer", id, "err", err.Error())
	}
	return nil
}
