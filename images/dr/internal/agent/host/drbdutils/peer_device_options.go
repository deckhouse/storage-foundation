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
	"strconv"
)

// ExecutePeerDeviceOptions changes peer-device options on an existing connection volume.
func (t *Tool) ExecutePeerDeviceOptions(ctx context.Context, resource string, peerNodeID uint8, volumeNr uint, cMinRate string) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, peerDeviceOptionsArgs(resource, peerNodeID, volumeNr, cMinRate), nil)
	return err
}

func peerDeviceOptionsArgs(resource string, peerNodeID uint8, volumeNr uint, cMinRate string) []string {
	return []string{
		"peer-device-options", resource,
		strconv.FormatUint(uint64(peerNodeID), 10),
		strconv.FormatUint(uint64(volumeNr), 10),
		"--c-min-rate=" + cMinRate,
	}
}
