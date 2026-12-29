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

package usermodehelper_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/usermodehelper"
)

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

// host installs the helper into dir.
func host(t *testing.T, dir string) *usermodehelper.Host {
	t.Helper()
	bin := filepath.Join(dir, usermodehelper.BinaryName)
	_ = os.WriteFile(bin, nil, 0o755)
	param := filepath.Join(dir, "usermode_helper")
	_ = os.WriteFile(param, []byte("disabled"), 0o644)
	return &usermodehelper.Host{RunDir: dir, Binary: bin, Param: param}
}

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "drh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestRunUnprotectedResourceNeverAsksTheAgent(t *testing.T) {
	dir := shortDir(t)
	if code := usermodehelper.Run(t.Context(), dir, []string{usermodehelper.EventBeforeResyncTarget, "sfr-x"}, env(nil), time.Second); code != 0 {
		t.Errorf("Run() = %d, want 0 for an unprotected resource", code)
	}
}

func TestRunIgnoresOtherEvents(t *testing.T) {
	dir := shortDir(t)
	h := host(t, dir)
	if err := h.SetProtected("dr", true); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []string{"before-resync-source", "fence-peer", "disconnected"} {
		if code := usermodehelper.Run(t.Context(), dir, []string{ev, "dr"}, env(nil), time.Second); code != 0 {
			t.Errorf("Run(%s) = %d, want 0", ev, code)
		}
	}
}

func TestRunProtectedResourceWithoutAgentRefusesTheResync(t *testing.T) {
	dir := shortDir(t)
	h := host(t, dir)
	if err := h.SetProtected("dr", true); err != nil {
		t.Fatal(err)
	}
	if code := usermodehelper.Run(t.Context(), dir, []string{usermodehelper.EventBeforeResyncTarget, "dr"}, env(nil), 200*time.Millisecond); code != usermodehelper.ExitAgentUnavailable {
		t.Errorf("Run() = %d, want %d without an agent", code, usermodehelper.ExitAgentUnavailable)
	}
	if code := usermodehelper.Run(t.Context(), dir, []string{"after-resync-target", "dr"}, env(nil), 200*time.Millisecond); code != 0 {
		t.Errorf("Run(after-resync-target) = %d, want 0 without an agent", code)
	}
}

func TestRunAsksTheAgent(t *testing.T) {
	dir := shortDir(t)
	h := host(t, dir)
	if err := h.SetProtected("dr", true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got := make(chan usermodehelper.Request, 1)
	go func() {
		_ = usermodehelper.Serve(ctx, filepath.Join(dir, usermodehelper.SocketName), func(_ context.Context, req usermodehelper.Request) usermodehelper.Response {
			got <- req
			return usermodehelper.Response{ExitCode: 7, Message: "no snapshot"}
		})
	}()
	var code int
	for range 50 {
		code = usermodehelper.Run(t.Context(), dir, []string{usermodehelper.EventBeforeResyncTarget, "dr"},
			env(map[string]string{"DRBD_MINOR": "101"}), time.Second)
		if code != usermodehelper.ExitAgentUnavailable {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if code != 7 {
		t.Fatalf("Run() = %d, want the agent's exit code 7", code)
	}
	req := <-got
	if req.Event != usermodehelper.EventBeforeResyncTarget || req.Resource != "dr" || req.Minor != "101" {
		t.Errorf("agent got %+v", req)
	}

	h = host(t, dir)
	if err := h.SetProtected("dr", false); err != nil {
		t.Fatal(err)
	}
	if usermodehelper.IsProtected(dir, "dr") {
		t.Error("IsProtected() = true after SetProtected(false)")
	}
}
