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
	"fmt"
	"strconv"
	"strings"
)

// metaIndex is the index drbdmeta takes for the external metadata.
const metaIndex = "flex-external"

var (
	ErrNoValidMetadata = errors.New("no valid metadata found")
	errUncleanMetadata = errors.New("metadata is unclean (activity log not applied)")
)

// ExecuteCreateMD creates DRBD metadata.
func (t *Tool) ExecuteCreateMD(ctx context.Context, minor uint, metaDev string) error {
	_, err := t.executeWithin(ctx, metaTimeout, drbdMetaCommand, createMDArgs(minor, metaDev), nil)
	return err
}

// ExecuteCheckMD checks if DRBD metadata exists.
func (t *Tool) ExecuteCheckMD(ctx context.Context, minor uint, metaDev string) (bool, error) {
	_, err := t.executeCommand(ctx, drbdMetaCommand, checkMDArgs(minor, metaDev), dumpMDKnownErrors())
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrNoValidMetadata) {
		return false, nil
	}
	if errors.Is(err, errUncleanMetadata) {
		return true, nil
	}
	return false, err
}

// ExecuteApplyAL replays the DRBD activity log.
func (t *Tool) ExecuteApplyAL(ctx context.Context, minor uint, metaDev string) error {
	_, err := t.executeCommand(ctx, drbdMetaCommand, applyALArgs(minor, metaDev), nil)
	return err
}

// ExecuteDState reads the state of a disk that is not attached.
func (t *Tool) ExecuteDState(ctx context.Context, metaDev string) (DiskState, error) {
	out, err := t.executeCommand(ctx, drbdMetaCommand, dstateArgs(metaDev), dumpMDKnownErrors())
	if err != nil {
		return "", err
	}
	lines := strings.Fields(string(out))
	if len(lines) == 0 {
		return "", fmt.Errorf("no disk state in drbdmeta output: %q", string(out))
	}
	return DiskState(lines[len(lines)-1]), nil
}

func createMDArgs(minor uint, metaDev string) []string {
	return []string{
		strconv.FormatUint(uint64(minor), 10),
		"v09",
		metaDev,
		metaIndex,
		"create-md",
		"--force",
		// number-of-bitmap-slots: a resource has one peer.
		"1",
	}
}

// checkMDArgs probes a device for metadata.
func checkMDArgs(minor uint, metaDev string) []string {
	return []string{strconv.FormatUint(uint64(minor), 10), "v09", metaDev, metaIndex, "dstate"}
}

func applyALArgs(minor uint, metaDev string) []string {
	return []string{
		"-f",
		strconv.FormatUint(uint64(minor), 10),
		"v09",
		metaDev,
		metaIndex,
		"apply-al",
	}
}

func dstateArgs(metaDev string) []string {
	return []string{"-", "v09", metaDev, metaIndex, "dstate"}
}

func dumpMDKnownErrors() []knownError {
	return []knownError{
		{ExitCode: 1, OutputSubstring: "No valid meta data found", JoinErr: ErrNoValidMetadata},
		{ExitCode: 255, OutputSubstring: "No valid meta data found", JoinErr: ErrNoValidMetadata},
		{ExitCode: 1, OutputSubstring: "unclean", JoinErr: errUncleanMetadata},
		{ExitCode: 255, OutputSubstring: "unclean", JoinErr: errUncleanMetadata},
	}
}
