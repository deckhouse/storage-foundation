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
	"net/netip"
	"strconv"
)

// ExecuteNewPath adds a network path (address pair) to a peer.
func (t *Tool) ExecuteNewPath(ctx context.Context, resource string, peerNodeID uint8, local, remote netip.AddrPort) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, newPathArgs(resource, peerNodeID, local, remote), nil)
	return err
}

// ExecuteDelPath removes a network path from a disconnected peer.
func (t *Tool) ExecuteDelPath(ctx context.Context, resource string, peerNodeID uint8, local, remote netip.AddrPort) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, delPathArgs(resource, peerNodeID, local, remote), nil)
	return err
}

func newPathArgs(resource string, peerNodeID uint8, local, remote netip.AddrPort) []string {
	return []string{
		"new-path", resource,
		strconv.FormatUint(uint64(peerNodeID), 10),
		pathAddress(local),
		pathAddress(remote),
	}
}

func delPathArgs(resource string, peerNodeID uint8, local, remote netip.AddrPort) []string {
	return []string{
		"del-path", resource,
		strconv.FormatUint(uint64(peerNodeID), 10),
		pathAddress(local),
		pathAddress(remote),
	}
}

func pathAddress(a netip.AddrPort) string {
	addr := a.Addr().Unmap()
	family := "ipv6:"
	if addr.Is4() {
		family = "ipv4:"
	}
	return family + netip.AddrPortFrom(addr, a.Port()).String()
}
