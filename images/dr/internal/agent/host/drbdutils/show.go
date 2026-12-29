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
	"fmt"
	"math"
	"net/netip"
	"strings"
)

// ShowResource is the part of drbdsetup show --json the agent reads.
type ShowResource struct {
	Connections []ShowConnection `json:"connections"`
}

type ShowConnection struct {
	PeerNodeID int `json:"_peer_node_id"`
	// CState is the connection state (e.g. "Connected", "StandAlone").
	// drbd-utils 9.32.0 replaced the boolean "_is_standalone" with "_cstate".
	CState ConnectionState `json:"_cstate"`
	Paths  []ShowPath      `json:"paths"`
}

type ShowPath struct {
	ThisHost   Host `json:"this_host"`
	RemoteHost Host `json:"remote_host"`
}

type Host struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
}

// AddrPort is the address and the port of the host.
func (h Host) AddrPort() (netip.AddrPort, error) {
	addr, err := netip.ParseAddr(strings.Trim(h.Address, "[]"))
	if err != nil {
		return netip.AddrPort{}, err
	}
	if h.Port < 0 || h.Port > math.MaxUint16 {
		return netip.AddrPort{}, fmt.Errorf("port %d out of range", h.Port)
	}
	return netip.AddrPortFrom(addr, uint16(h.Port)), nil
}

// ExecuteShow executes drbdsetup show --json and parses the output.
func (t *Tool) ExecuteShow(ctx context.Context, resourceName string) ([]ShowResource, error) {
	output, err := t.executeCommand(ctx, drbdSetupCommand, showArgs(resourceName), nil)
	if err != nil {
		return nil, err
	}

	var results []ShowResource
	if err := json.Unmarshal(output, &results); err != nil {
		return nil, fmt.Errorf("parsing JSON output: %w", err)
	}

	return results, nil
}

func showArgs(resourceName string) []string {
	return []string{"show", "--json", "--show-defaults", resourceName}
}
