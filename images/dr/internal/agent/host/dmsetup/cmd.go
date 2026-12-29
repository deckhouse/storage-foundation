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

package dmsetup

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/execx"
)

const (
	// ExecTimeout is per-invocation timeout.
	ExecTimeout = 10 * time.Second
	// loadTimeout bounds loading a snapshot over the exception store.
	loadTimeout = 30 * time.Minute

	dmsetupCommand = "dmsetup"
	devDir         = "/dev/mapper/"
)

// RunFunc runs a command to completion within the deadline of ctx.
type RunFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

// Tool runs dmsetup.
type Tool struct {
	Run RunFunc
}

func New() *Tool { return &Tool{Run: execx.Run} }

// DevPath is the node dmsetup makes for the device.
func DevPath(name string) string { return devDir + name }

func (t *Tool) run(ctx context.Context, timeout time.Duration, args ...string) error {
	out, err := t.output(ctx, timeout, args...)
	if err != nil {
		return execx.WithOutput(fmt.Errorf("dmsetup %s: %w", strings.Join(args, " "), err), out)
	}
	return nil
}

func (t *Tool) output(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return t.Run(ctx, dmsetupCommand, args...)
}

func noUdev() []string { return []string{"--noudevsync", "--noudevrules"} }
