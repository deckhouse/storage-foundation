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

// ExecuteInvalidate marks the whole device out of date.
func (t *Tool) ExecuteInvalidate(ctx context.Context, minor int) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, invalidateArgs(minor), nil)
	return err
}

// ExecuteInvalidateBitmap resynchronizes the blocks marked out of sync.
func (t *Tool) ExecuteInvalidateBitmap(ctx context.Context, minor int, peerNodeID uint8) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, invalidateBitmapArgs(minor, peerNodeID), nil)
	return err
}

func invalidateArgs(minor int) []string {
	return []string{"invalidate", strconv.Itoa(minor)}
}

func invalidateBitmapArgs(minor int, peerNodeID uint8) []string {
	return []string{"invalidate", strconv.Itoa(minor), "--sync-from-peer-node-id=" + strconv.FormatUint(uint64(peerNodeID), 10), "--reset-bitmap=no"}
}
