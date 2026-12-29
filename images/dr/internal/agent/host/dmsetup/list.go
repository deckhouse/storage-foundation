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
	"strconv"
	"strings"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/execx"
)

type Devices struct {
	tool  *Tool
	infos map[string]deviceInfo
}

type Tables struct {
	tables, statuses map[string]string
}

func (t *Tool) List(ctx context.Context) (Devices, error) {
	out, err := t.output(ctx, ExecTimeout, "info", "--columns", "--noheadings", "--separator=:", "--options=name,attr")
	if err != nil {
		return Devices{}, execx.WithOutput(fmt.Errorf("dmsetup info: %w", err), out)
	}
	return Devices{tool: t, infos: parseDevices(string(out))}, nil
}

func parseDevices(out string) map[string]deviceInfo {
	devs := map[string]deviceInfo{}
	for line := range strings.SplitSeq(out, "\n") {
		i := strings.LastIndex(line, ":")
		if i <= 0 {
			continue
		}
		attr := line[i+1:]
		devs[line[:i]] = deviceInfo{
			liveTable: strings.HasPrefix(attr, "L"),
			suspended: len(attr) > 2 && attr[2] == 's',
		}
	}
	return devs
}

func (d Devices) ResumeIfSuspended(ctx context.Context, name string) error {
	if i, ok := d.infos[name]; !ok || !i.suspended {
		return nil
	}
	return d.tool.Resume(ctx, name)
}

func (d Devices) Ensure(ctx context.Context, name string, table Table) error {
	return d.ensure(ctx, ExecTimeout, name, table)
}

func (d Devices) EnsureSnapshot(ctx context.Context, name string, table Table) error {
	return d.ensure(ctx, loadTimeout, name, table)
}

func (d Devices) RemoveIfExists(ctx context.Context, name string) error {
	if _, ok := d.infos[name]; !ok {
		return nil
	}
	return d.tool.removeRetry(ctx, name)
}

func (d Devices) ensure(ctx context.Context, timeout time.Duration, name string, table Table) error {
	if i, ok := d.infos[name]; ok {
		if i.liveTable {
			return nil
		}
		if err := d.tool.removeRetry(ctx, name); err != nil {
			return err
		}
	}
	return d.tool.create(ctx, timeout, name, table)
}

func (t *Tool) ReadTables(ctx context.Context) (Tables, error) {
	tables, err := t.queryAll(ctx, "table")
	if err != nil {
		return Tables{}, err
	}
	statuses, err := t.queryAll(ctx, "status")
	if err != nil {
		return Tables{}, err
	}
	return Tables{tables: tables, statuses: statuses}, nil
}

func (t *Tool) queryAll(ctx context.Context, cmd string) (map[string]string, error) {
	out, err := t.output(ctx, ExecTimeout, cmd)
	if err != nil {
		return nil, execx.WithOutput(fmt.Errorf("dmsetup %s: %w", cmd, err), out)
	}
	res := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		name, value, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		if prev, dup := res[name]; dup {
			value = prev + "\n" + value
		}
		res[name] = strings.TrimSpace(value)
	}
	return res, nil
}

func (t Tables) Target(name string) (Target, error) {
	table := t.tables[name]
	if table == "" {
		return "", nil
	}
	return parseTableTarget(table)
}

func (t Tables) Sectors(name string) (uint64, bool) {
	table := t.tables[name]
	if table == "" || strings.Contains(table, "\n") {
		return 0, false
	}
	f := strings.Fields(table)
	if len(f) < 2 {
		return 0, false
	}
	n, err := strconv.ParseUint(f[1], 10, 64)
	return n, err == nil
}

func (t Tables) SnapshotStatus(name string) (*SnapshotUsage, error) {
	status := t.statuses[name]
	if status == "" {
		return nil, nil
	}
	u, err := parseSnapshotStatus(status)
	if err != nil {
		return nil, err
	}
	return &u, nil
}
