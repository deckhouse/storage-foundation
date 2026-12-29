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
	"errors"
	"strconv"
)

var (
	ErrDelPeerResourceNotFound = errors.New("resource not found")
)

// ExecuteNewPeer makes a peer node known to the resource.
func (t *Tool) ExecuteNewPeer(ctx context.Context, resource string, peerNodeID uint8, secret string, denyRemoteRead bool) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, newPeerArgs(resource, peerNodeID, secret, denyRemoteRead), nil)
	return err
}

// ExecuteDelPeer removes a peer connection.
func (t *Tool) ExecuteDelPeer(ctx context.Context, resource string, peerNodeID uint8) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, delPeerArgs(resource, peerNodeID), delPeerKnownErrors())
	return err
}

// ExecuteForgetPeer removes all references to a peer from meta-data.
func (t *Tool) ExecuteForgetPeer(ctx context.Context, resource string, peerNodeID uint8) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, forgetPeerArgs(resource, peerNodeID), nil)
	return err
}

func newPeerArgs(resource string, peerNodeID uint8, secret string, denyRemoteRead bool) []string {
	id := strconv.FormatUint(uint64(peerNodeID), 10)
	args := []string{
		"new-peer", resource, id,
		"--_name=n" + id,
		"--protocol", "A",
		"--shared-secret", secret,
		"--cram-hmac-alg", "sha256",
		"--verify-alg", "crc32c",
		"--csums-alg", "crc32c",
	}
	if denyRemoteRead {
		args = append(args, "--allow-remote-read=no")
	}
	return append(args, "--after-sb-0pri=disconnect", "--after-sb-1pri=disconnect", "--after-sb-2pri=disconnect")
}

func delPeerArgs(resource string, peerNodeID uint8) []string {
	return []string{
		"del-peer", resource,
		strconv.FormatUint(uint64(peerNodeID), 10),
	}
}

func forgetPeerArgs(resource string, peerNodeID uint8) []string {
	return []string{
		"forget-peer", resource,
		strconv.FormatUint(uint64(peerNodeID), 10),
	}
}

func delPeerKnownErrors() []knownError {
	return []knownError{
		{ExitCode: 10, OutputSubstring: "(158)", JoinErr: ErrDelPeerResourceNotFound},
	}
}
