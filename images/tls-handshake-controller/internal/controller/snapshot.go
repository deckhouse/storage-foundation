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

package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
)

type manifest struct {
	Version  int               `json:"version"`
	Checksum string            `json:"checksum"`
	Files    map[string]string `json:"files"`
}

func buildSnapshot(bundle, cert, key []byte, debug TLSHDDebug) (map[string][]byte, string, error) {
	if (len(cert) == 0) != (len(key) == 0) {
		return nil, "", errors.New("client certificate and private key must be supplied together")
	}
	files := map[string][]byte{BundleKey: bundle, ConfigKey: config(len(cert) != 0, debug)}
	if len(cert) != 0 && len(key) != 0 {
		files[ClientCertificateKey] = cert
		files[ClientPrivateKeyKey] = key
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	all := sha256.New()
	fileSums := make(map[string]string, len(files))
	for _, name := range names {
		sum := sha256.Sum256(files[name])
		fileSums[name] = hex.EncodeToString(sum[:])
		all.Write([]byte(name))
		all.Write([]byte{0})
		all.Write(files[name])
		all.Write([]byte{0})
	}
	checksum := hex.EncodeToString(all.Sum(nil))
	encoded, err := json.Marshal(manifest{Version: 1, Checksum: checksum, Files: fileSums})
	if err != nil {
		return nil, "", err
	}
	files[ManifestKey] = encoded
	return files, checksum, nil
}
