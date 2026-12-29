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

package csiproxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	DefaultMarkers   = "/run/storage-foundation/replication/volumes"
	DefaultBackings  = "/var/lib/kubelet/plugins/storage-foundation.deckhouse.io/replication-backing"
	DefaultPublished = "/run/storage-foundation/replication/published"
)

var errUndecodable = errors.New("decoding")

// Marker tells the proxy that a volume of the driver is replicated.
type Marker struct {
	VolumeHandle string `json:"volumeHandle"`
	// Namespace and Name are the holder pod of the volume.
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	// Volume is the number of the DRBD volume.
	Volume int `json:"volume"`
	// Holder is the uid of the holder pod: it gets the device of the driver.
	Holder string `json:"holder,omitempty"`
}

// Record is a target the proxy published a DRBD device to.
type Record struct {
	Target       string `json:"target"`
	VolumeHandle string `json:"volumeHandle"`
	PodUID       string `json:"podUID"`
	Device       string `json:"device"`
}

// Markers is the directory of the markers, shared by the agent and the proxy.
type Markers string

// Backings is the directory the driver publishes the replicated volumes to for the agent. DRBD
// devices are built over them.
type Backings string

// Records is the directory of the records of the published volumes, keyed by the target path.
type Records string

func (d Markers) Get(volumeHandle string) (*Marker, error) {
	m, err := readJSON[Marker](d.path(volumeHandle))
	if err != nil || m == nil {
		return nil, err
	}
	if m.VolumeHandle != volumeHandle {
		return nil, fmt.Errorf("the marker %s is for the volume %q", d.path(volumeHandle), m.VolumeHandle)
	}
	return m, nil
}

// Put writes the marker atomically.
func (d Markers) Put(m *Marker) error { return writeJSON(string(d), d.path(m.VolumeHandle), m) }

// Delete removes the marker of the volume.
func (d Markers) Delete(volumeHandle string) error { return removeFile(d.path(volumeHandle)) }

// List returns all markers.
func (d Markers) List() ([]*Marker, error) {
	entries, err := os.ReadDir(string(d))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Marker
	for _, e := range entries {
		if e.IsDir() || e.Name()[0] == '.' {
			continue
		}
		path := filepath.Join(string(d), e.Name())
		m, err := readJSON[Marker](path)
		if errors.Is(err, errUndecodable) {
			if err := removeFile(path); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if m != nil {
			out = append(out, m)
		}
	}
	return out, nil
}

func (d Markers) path(volumeHandle string) string { return hashPath(string(d), volumeHandle) }

func (d Backings) Path(volumeHandle string) string { return hashPath(string(d), volumeHandle) }

func (d Records) Get(target string) (*Record, error) { return readJSON[Record](d.path(target)) }

// Put writes the record of the target atomically.
func (d Records) Put(target string, r Record) error { return writeJSON(string(d), d.path(target), r) }

// Delete removes the record of the target.
func (d Records) Delete(target string) error { return removeFile(d.path(target)) }

func (d Records) path(target string) string { return hashPath(string(d), filepath.Clean(target)) }

// hashPath is the file of the key in dir.
func hashPath(dir, key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(dir, hex.EncodeToString(sum[:]))
}

// readJSON decodes the file, nil when it does not exist.
func readJSON[T any](path string) (*T, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v := new(T)
	if err := json.Unmarshal(b, v); err != nil {
		return nil, fmt.Errorf("%w %s: %w", errUndecodable, path, err)
	}
	return v, nil
}

func writeJSON(dir, path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeAtomic(dir, path, b)
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func writeAtomic(dir, path string, b []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
