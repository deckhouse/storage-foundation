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

package usermodehelper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	binDir     = "/opt/deckhouse/storage-foundation/replication"
	binaryName = "drbd-helper"
)

const syncInterval = time.Minute

// Host is the usermode helper as the node sees it.
type Host struct {
	Binary string
	RunDir string
	// Param is the DRBD module parameter holding the usermode helper.
	Param string

	mu sync.Mutex
}

func NewHost() *Host {
	return &Host{Binary: filepath.Join(binDir, binaryName), RunDir: RunDir, Param: "/sys/module/drbd/parameters/usermode_helper"}
}

// Install copies the usermode helper binary to the host.
func (h *Host) Install(src string) error {
	dst := h.Binary
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	return h.Sync()
}

// SetProtected creates or removes the marker of a resource and syncs the
// usermode helper.
func (h *Host) SetProtected(resource string, protected bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := markerPath(h.RunDir, resource)
	if protected {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			return err
		}
	} else if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return h.sync()
}

// Sync points the DRBD usermode helper at the helper binary when
// there is a protected resource. Otherwise it disables the helper.
func (h *Host) Sync() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sync()
}

func (h *Host) Keep(ctx context.Context) error {
	wait.UntilWithContext(ctx, func(ctx context.Context) {
		if err := h.Sync(); err != nil {
			log.FromContext(ctx).Error(err, "syncing the DRBD usermode helper")
		}
	}, syncInterval)
	return nil
}

func (h *Host) sync() error {
	markers, err := os.ReadDir(filepath.Join(h.RunDir, protectedDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := os.ReadFile(h.Param)
	if err != nil {
		return err
	}
	cur := strings.TrimSpace(string(raw))
	want := h.Binary
	if len(markers) == 0 {
		if cur != h.Binary {
			return nil
		}
		want = "disabled"
	} else if _, err := os.Stat(h.Binary); err != nil {
		return fmt.Errorf("usermode helper: %w", err)
	}
	if cur == want {
		return nil
	}
	return os.WriteFile(h.Param, []byte(want), 0o644)
}
