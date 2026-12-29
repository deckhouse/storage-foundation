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
	ErrAttachMetaDataUnclean = errors.New("meta-data unclean")
)

// ExecuteAttach attaches a backing device and meta-data device to a volume.
func (t *Tool) ExecuteAttach(ctx context.Context, minor uint, lowerDev, metaDev string) error {
	_, err := t.executeCommand(ctx, drbdSetupCommand, attachArgs(minor, lowerDev, metaDev), attachKnownErrors())
	return err
}

func attachArgs(minor uint, lowerDev, metaDev string) []string {
	return []string{
		"attach",
		strconv.FormatUint(uint64(minor), 10),
		lowerDev,
		metaDev,
		"flexible",
	}
}

func attachKnownErrors() []knownError {
	return []knownError{
		{ExitCode: 10, OutputSubstring: "(165)", JoinErr: ErrAttachMetaDataUnclean},
	}
}
