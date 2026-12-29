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
	"net/netip"
	"testing"
)

func TestPathAddress(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.1:7789":          "ipv4:10.0.0.1:7789",
		"[::ffff:10.0.0.1]:7789": "ipv4:10.0.0.1:7789",
		"[fd00::1]:7789":         "ipv6:[fd00::1]:7789",
	} {
		if got := pathAddress(netip.MustParseAddrPort(in)); got != want {
			t.Errorf("pathAddress(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestHostAddrPort(t *testing.T) {
	for _, h := range []Host{{Address: "10.0.0.1", Port: 7789}, {Address: "fd00::1", Port: 7789}, {Address: "[fd00::1]", Port: 7789}} {
		if _, err := h.AddrPort(); err != nil {
			t.Errorf("%+v: %v", h, err)
		}
	}
	for _, h := range []Host{{Address: "node-1", Port: 7789}, {Address: "10.0.0.1", Port: 70000}} {
		if _, err := h.AddrPort(); err == nil {
			t.Errorf("%+v: want an error", h)
		}
	}
}
