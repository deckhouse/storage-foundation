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
	"os"
	"path/filepath"
	"testing"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/usermodehelper"
)

func TestUsermodeHelperFollowsProtectedResources(t *testing.T) {
	dir := shortDir(t)
	h := host(t, dir)
	p := h.Param
	bin := filepath.Join(dir, usermodehelper.BinaryName)
	param := func() string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if err := os.WriteFile(p, []byte("/sbin/drbdadm"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.Sync(); err != nil {
		t.Fatal(err)
	}
	if got := param(); got != "/sbin/drbdadm" {
		t.Errorf("usermode helper = %q without protected resources, want the foreign one kept", got)
	}
	for _, r := range []string{"a", "b"} {
		if err := h.SetProtected(r, true); err != nil {
			t.Fatal(err)
		}
	}
	if got := param(); got != bin {
		t.Errorf("usermode helper = %q with protected resources, want %q", got, bin)
	}
	if err := h.SetProtected("a", false); err != nil {
		t.Fatal(err)
	}
	if got := param(); got != bin {
		t.Errorf("usermode helper = %q while b is protected, want %q", got, bin)
	}
	if err := h.SetProtected("b", false); err != nil {
		t.Fatal(err)
	}
	if got := param(); got != "disabled" {
		t.Errorf("usermode helper = %q after the last resource, want disabled", got)
	}
}

func TestUsermodeHelperIsRestoredWhileProtected(t *testing.T) {
	dir := shortDir(t)
	h := host(t, dir)
	p := h.Param
	bin := filepath.Join(dir, usermodehelper.BinaryName)
	if err := os.WriteFile(p, []byte("disabled"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.SetProtected("a", true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("disabled"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.Sync(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != bin {
		t.Errorf("usermode helper = %q after being rewritten, want %q", b, bin)
	}
}

func TestUsermodeHelperIsNotEnabledWithoutTheBinary(t *testing.T) {
	dir := shortDir(t)
	p := filepath.Join(dir, "usermode_helper")
	h := &usermodehelper.Host{RunDir: dir, Binary: filepath.Join(dir, "missing"), Param: p}
	if err := os.WriteFile(p, []byte("disabled"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.SetProtected("a", true); err == nil {
		t.Error("SetProtected() = nil without the helper binary")
	}
	if b, _ := os.ReadFile(p); string(b) != "disabled" {
		t.Errorf("usermode helper = %q without the helper binary, want disabled", b)
	}
}
