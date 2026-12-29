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

package cowstore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidHeader(t *testing.T) {
	if !validHeader(append([]byte("SnAp"), 1, 0, 0, 0)) {
		t.Error("valid header not recognised")
	}
	if validHeader(append([]byte("SnAp"), 0, 0, 0, 0)) {
		t.Error("header marked invalid recognised as valid")
	}
	if validHeader(make([]byte, 8)) {
		t.Error("wiped header recognised as valid")
	}
}

func TestAWipedStoreIsNotValid(t *testing.T) {
	dev := filepath.Join(t.TempDir(), "cow")
	if err := os.WriteFile(dev, append(append([]byte("SnAp"), 1, 0, 0, 0), make([]byte, 8184)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := (Disk{}).Valid(dev); err != nil || !ok {
		t.Fatalf("Valid = %v, %v before the wipe", ok, err)
	}
	if err := (Disk{}).Wipe(dev); err != nil {
		t.Fatal(err)
	}
	if ok, err := (Disk{}).Valid(dev); err != nil || ok {
		t.Errorf("Valid = %v, %v after the wipe", ok, err)
	}
}
