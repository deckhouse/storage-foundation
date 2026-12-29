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
	ErrConnectNetConfigured       = errors.New("connection already configured")
	ErrDisconnectResourceNotFound = errors.New("resource not found")
)

// ExecuteConnect establishes connection to a peer.
func (t *Tool) ExecuteConnect(ctx context.Context, resource string, peerNodeID uint8) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, connectArgs(resource, peerNodeID), connectKnownErrors())
	return err
}

// ExecuteDisconnect disconnects from a peer.
func (t *Tool) ExecuteDisconnect(ctx context.Context, resource string, peerNodeID uint8) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, disconnectArgs(resource, peerNodeID), disconnectKnownErrors())
	return err
}

// ExecuteDisconnectForce disconnects from a peer without the state change the
// peers would have to agree to.
func (t *Tool) ExecuteDisconnectForce(ctx context.Context, resource string, peerNodeID uint8) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, append(disconnectArgs(resource, peerNodeID), "--force"), disconnectKnownErrors())
	return err
}

func connectArgs(resource string, peerNodeID uint8) []string {
	return []string{
		"connect", resource,
		strconv.FormatUint(uint64(peerNodeID), 10),
	}
}

func disconnectArgs(resource string, peerNodeID uint8) []string {
	return []string{
		"disconnect", resource,
		strconv.FormatUint(uint64(peerNodeID), 10),
	}
}

func connectKnownErrors() []knownError {
	return []knownError{
		{ExitCode: 10, OutputSubstring: "(125)", JoinErr: ErrConnectNetConfigured},
	}
}

func disconnectKnownErrors() []knownError {
	return []knownError{
		{ExitCode: 10, OutputSubstring: "(158)", JoinErr: ErrDisconnectResourceNotFound},
	}
}
