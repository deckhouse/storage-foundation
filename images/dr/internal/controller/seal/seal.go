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

// Package seal hands a secret to the cluster of a replica through objects the users of the project read: the
// replica publishes an X25519 key, the source seals the secret for it with HPKE (RFC 9180).
package seal

import (
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/base64"
)

const info = "storage-foundation dr shared secret"

func kem() hpke.KEM { return hpke.DHKEM(ecdh.X25519()) }

// NewKey makes a private key.
func NewKey() ([]byte, error) {
	k, err := kem().GenerateKey()
	if err != nil {
		return nil, err
	}
	return k.Bytes()
}

// Public is the public key of a private key.
func Public(private []byte) (string, error) {
	k, err := kem().NewPrivateKey(private)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

// Seal seals the secret for the holder of the published key.
func Seal(public string, secret []byte) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(public)
	if err != nil {
		return "", err
	}
	pk, err := kem().NewPublicKey(raw)
	if err != nil {
		return "", err
	}
	out, err := hpke.Seal(pk, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(info), secret)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(out), nil
}

// Open opens a sealed secret with the private key.
func Open(private []byte, sealed string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return nil, err
	}
	k, err := kem().NewPrivateKey(private)
	if err != nil {
		return nil, err
	}
	return hpke.Open(k, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(info), raw)
}
