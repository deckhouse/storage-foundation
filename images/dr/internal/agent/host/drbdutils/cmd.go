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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/execx"
)

const (
	execTimeout = 10 * time.Second
	metaTimeout = 30 * time.Minute

	drbdSetupCommand = "drbdsetup"
	drbdMetaCommand  = "drbdmeta"
)

// RunFunc runs a command to completion.
type RunFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

// Tool runs drbdsetup and drbdmeta.
type Tool struct {
	Run          RunFunc
	SysBlockPath string
	SysBDIPath   string

	minorMu sync.Mutex
}

type knownError struct {
	ExitCode        int
	OutputSubstring string
	JoinErr         error
}

func New() *Tool {
	return &Tool{Run: execx.Run, SysBlockPath: "/sys/block", SysBDIPath: "/sys/devices/virtual/bdi"}
}

func (t *Tool) executeCommand(ctx context.Context, name string, args []string, knownErrors []knownError) ([]byte, error) {
	return t.executeWithin(ctx, execTimeout, name, args, knownErrors)
}

func (t *Tool) executeWithin(ctx context.Context, timeout time.Duration, name string, args []string, knownErrors []knownError) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := t.Run(ctx, name, args...)
	if err != nil {
		exitCode := errToExitCode(err)
		outStr := string(out)

		for _, ke := range knownErrors {
			if ke.ExitCode == exitCode && strings.Contains(outStr, ke.OutputSubstring) {
				err = errors.Join(ke.JoinErr, err)
				break
			}
		}

		return nil, fmt.Errorf("running command %s: %w", strings.Join(append([]string{name}, redact(args)...), " "), execx.WithOutput(err, out))
	}

	return out, nil
}

func redact(args []string) []string {
	res := slices.Clone(args)
	for i, a := range res {
		switch {
		case a == "--shared-secret" && i+1 < len(res):
			res[i+1] = "***"
		case strings.HasPrefix(a, "--shared-secret="):
			res[i] = "--shared-secret=***"
		}
	}
	return res
}

func errToExitCode(err error) int {
	var exitErr interface{ ExitCode() int }
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}

	return 0
}
