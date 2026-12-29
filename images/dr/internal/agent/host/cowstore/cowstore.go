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
	"bytes"
	"fmt"
	"os"
)

// magic is the header magic of a dm-snapshot persistent exception store.
//
//	 ______
//	< SnAp >
//	 ------
//	        \   ^__^
//	         \  (oo)\_______
//	            (__)\       )\/\
//	                ||----w |
//	                ||     ||
const magic = "SnAp"

type Disk struct{}

// Valid reports whether dev holds a valid store
func (Disk) Valid(dev string) (bool, error) {
	f, err := os.Open(dev)
	if err != nil {
		return false, err
	}
	defer f.Close()
	hdr := make([]byte, 8)
	if _, err := f.ReadAt(hdr, 0); err != nil {
		return false, fmt.Errorf("reading cow header of %s: %w", dev, err)
	}
	return validHeader(hdr), nil
}

// Wipe zeroes the header
func (Disk) Wipe(dev string) error {
	f, err := os.OpenFile(dev, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteAt(make([]byte, 4096), 0); err != nil {
		return fmt.Errorf("wiping cow header of %s: %w", dev, err)
	}
	return f.Sync()
}

func validHeader(hdr []byte) bool {
	return len(hdr) >= 8 && bytes.Equal(hdr[:4], []byte(magic)) && (hdr[4]|hdr[5]|hdr[6]|hdr[7]) != 0
}
