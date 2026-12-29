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

package drbdutils

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const (
	DiskUpToDate     DiskState = "UpToDate"
	DiskOutdated     DiskState = "Outdated"
	DiskConsistent   DiskState = "Consistent"
	DiskInconsistent DiskState = "Inconsistent"
	DiskDiskless     DiskState = "Diskless"
)

const (
	ConnectionConnected  ConnectionState = "Connected"
	ConnectionStandAlone ConnectionState = "StandAlone"
)

const (
	ReplicationEstablished ReplicationState = "Established"
	ReplicationOff         ReplicationState = "Off"
	ReplicationSyncSource  ReplicationState = "SyncSource"
	ReplicationSyncTarget  ReplicationState = "SyncTarget"
	ReplicationPausedSyncS ReplicationState = "PausedSyncS"
	ReplicationPausedSyncT ReplicationState = "PausedSyncT"
	ReplicationWFBitMapS   ReplicationState = "WFBitMapS"
	ReplicationWFBitMapT   ReplicationState = "WFBitMapT"
	ReplicationWFSyncUUID  ReplicationState = "WFSyncUUID"
)

var (
	errStatusNoSuchResource = errors.New("no such resource")
)

type DiskState string

type ConnectionState string

type ReplicationState string

type StatusResult []Resource

type Resource struct {
	Name        string       `json:"name"`
	NodeID      int          `json:"node-id"`
	Devices     []Device     `json:"devices"`
	Connections []Connection `json:"connections"`
}

type Device struct {
	Volume    int       `json:"volume"`
	Minor     int       `json:"minor"`
	DiskState DiskState `json:"disk-state"`
	Open      bool      `json:"open"`
}

type Connection struct {
	PeerNodeID      int             `json:"peer-node-id"`
	ConnectionState ConnectionState `json:"connection-state"`
	PeerDevices     []PeerDevice    `json:"peer_devices"`
}

type PeerDevice struct {
	Volume           int              `json:"volume"`
	ReplicationState ReplicationState `json:"replication-state"`
	PeerDiskState    DiskState        `json:"peer-disk-state"`
	Received         int              `json:"received"`
	OutOfSync        int              `json:"out-of-sync"`
}

func (r *Resource) Device(vol int) *Device {
	if r == nil {
		return nil
	}
	return find(r.Devices, func(d Device) bool { return d.Volume == vol })
}

func (r *Resource) DeviceByMinor(minor int) *Device {
	if r == nil {
		return nil
	}
	return find(r.Devices, func(d Device) bool { return d.Minor == minor })
}

func (r *Resource) DiskState(vol int) DiskState {
	if d := r.Device(vol); d != nil {
		return d.DiskState
	}
	return ""
}

func (r *Resource) Connection(peer int) *Connection {
	if r == nil {
		return nil
	}
	return find(r.Connections, func(c Connection) bool { return c.PeerNodeID == peer })
}

func (c *Connection) PeerDevice(vol int) *PeerDevice {
	if c == nil {
		return nil
	}
	return find(c.PeerDevices, func(pd PeerDevice) bool { return pd.Volume == vol })
}

func find[T any](s []T, f func(T) bool) *T {
	if i := slices.IndexFunc(s, f); i >= 0 {
		return &s[i]
	}
	return nil
}

// ExecuteStatus runs "drbdsetup status --json <resourceName>". Pass "" to query
// all resources. Returns empty if resource not found.
func (t *Tool) ExecuteStatus(ctx context.Context, resourceName string) (StatusResult, error) {
	if resourceName == "" {
		resourceName = "all"
	}
	jsonBytes, err := t.executeCommand(ctx, drbdSetupCommand, statusArgs(resourceName), statusKnownErrors())
	if err != nil {
		if resourceName != "all" && errors.Is(err, errStatusNoSuchResource) {
			return StatusResult{}, nil
		}
		return nil, err
	}

	var result StatusResult
	if err := json.Unmarshal(jsonBytes, &result); err != nil {
		return nil, fmt.Errorf("unmarshaling command output: %w; output: %q", err, string(jsonBytes))
	}

	return result, nil
}

func statusArgs(resourceName string) []string {
	return []string{"status", "--json", resourceName}
}

func statusKnownErrors() []knownError {
	return []knownError{
		{ExitCode: 10, OutputSubstring: "No such resource", JoinErr: errStatusNoSuchResource},
	}
}
