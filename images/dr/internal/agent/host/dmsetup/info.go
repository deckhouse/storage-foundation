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

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/execx"
)

type deviceInfo struct {
	suspended bool
	liveTable bool
}

// ResumeIfSuspended resumes a device an interrupted swap of its table left suspended.
func (t *Tool) ResumeIfSuspended(ctx context.Context, name string) error {
	i, err := t.info(ctx, name)
	if err != nil || i == nil || !i.suspended {
		return err
	}
	return t.Resume(ctx, name)
}

func (t *Tool) info(ctx context.Context, name string) (*deviceInfo, error) {
	out, err := t.output(ctx, ExecTimeout, "info", name)
	if err != nil {
		if isNoDevice(string(out)) {
			return nil, nil
		}
		return nil, execx.WithOutput(fmt.Errorf("dmsetup info %q: %w", name, err), out)
	}
	return parseInfo(string(out)), nil
}

func parseInfo(out string) *deviceInfo {
	i := &deviceInfo{}
	for line := range strings.SplitSeq(out, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "State":
			i.suspended = strings.HasPrefix(value, "SUSPENDED")
		case "Tables present":
			i.liveTable = strings.HasPrefix(value, "LIVE")
		}
	}
	return i
}
