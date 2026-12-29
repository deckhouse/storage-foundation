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

// ExecuteNewCurrentUUID generates a new current UUID for a DRBD device.
func (t *Tool) ExecuteNewCurrentUUID(ctx context.Context, minor uint) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, newCurrentUUIDArgs(minor), nil)
	return err
}

func newCurrentUUIDArgs(minor uint) []string {
	return []string{
		"new-current-uuid",
		strconv.FormatUint(uint64(minor), 10),
		"--clear-bitmap",
	}
}
