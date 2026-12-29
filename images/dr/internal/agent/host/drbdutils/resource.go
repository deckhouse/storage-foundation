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

// ExecuteNewResource creates a new DRBD resource.
func (t *Tool) ExecuteNewResource(ctx context.Context, resource string, nodeID uint8) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, newResourceArgs(resource, nodeID), nil)
	return err
}

func newResourceArgs(resource string, nodeID uint8) []string {
	return []string{"new-resource", resource, strconv.FormatUint(uint64(nodeID), 10)}
}
