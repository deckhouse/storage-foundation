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

package seal

import "testing"

func TestOnlyTheHolderOfTheKeyOpens(t *testing.T) {
	k, _ := NewKey()
	pub, _ := Public(k)
	sealed, err := Seal(pub, []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Open(k, sealed)
	if err != nil || string(got) != "secret" {
		t.Fatalf("%q %v", got, err)
	}
	other, _ := NewKey()
	if _, err := Open(other, sealed); err == nil {
		t.Fatal("another key opens it")
	}
}

func TestAShortSealDoesNotOpen(t *testing.T) {
	k, _ := NewKey()
	for _, sealed := range []string{"", "AAAA", "not base64"} {
		if _, err := Open(k, sealed); err == nil {
			t.Fatalf("Open(%q) error = nil", sealed)
		}
	}
}
