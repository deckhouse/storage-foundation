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
	"time"
)

func (t *Tool) CreateTable(ctx context.Context, name string, table Table) error {
	return t.create(ctx, ExecTimeout, name, table)
}

// Ensure creates the device unless it is live already.
func (t *Tool) Ensure(ctx context.Context, name string, table Table) error {
	return t.ensure(ctx, ExecTimeout, name, table)
}

func (t *Tool) EnsureSnapshot(ctx context.Context, name string, table Table) error {
	return t.ensure(ctx, loadTimeout, name, table)
}

func (t *Tool) ensure(ctx context.Context, timeout time.Duration, name string, table Table) error {
	i, err := t.info(ctx, name)
	if err != nil {
		return err
	}
	if i != nil {
		if i.liveTable {
			return nil
		}
		if err := t.removeRetry(ctx, name); err != nil {
			return err
		}
	}
	return t.create(ctx, timeout, name, table)
}

func (t *Tool) create(ctx context.Context, timeout time.Duration, name string, table Table) error {
	return t.run(ctx, timeout, append([]string{"create", name, "--table", string(table)}, noUdev()...)...)
}
