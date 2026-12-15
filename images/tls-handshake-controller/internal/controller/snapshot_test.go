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
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

func makeCertificate(t *testing.T, name string, serial int64, isCA bool, usage x509.KeyUsage, now time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), BasicConstraintsValid: true, IsCA: isCA, KeyUsage: usage}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw})
}

func makeNonSelfSignedCertificate(t *testing.T, name string, serial int64, now time.Time) []byte {
	t.Helper()
	parentKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	parentTemplate := &x509.Certificate{SerialNumber: big.NewInt(serial + 1), Subject: pkix.Name{CommonName: "parent"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	parentRaw, err := x509.CreateCertificate(rand.Reader, parentTemplate, parentTemplate, &parentKey.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := x509.ParseCertificate(parentRaw)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	raw, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw})
}

func makeLegacySelfSignedCertificate(t *testing.T, name string, serial int64, now time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour)}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw})
}

func TestValidateCAIsAtomic(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	valid := makeCertificate(t, "valid", 1, true, x509.KeyUsageCertSign, now)
	invalid := makeNonSelfSignedCertificate(t, "leaf", 2, now)
	if _, err := validateCA(string(append(valid, invalid...)), now); err == nil {
		t.Fatal("mixed bundle must be rejected")
	}
	certificates, err := validateCA(string(valid), now)
	if err != nil {
		t.Fatalf("valid CA rejected: %v", err)
	}
	if len(certificates) != 1 {
		t.Fatalf("got %d certificates", len(certificates))
	}
}

func TestValidateCAAcceptsLegacySelfSignedCertificate(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	legacy := makeLegacySelfSignedCertificate(t, "legacy", 1, now)
	certificates, err := validateCA(string(legacy), now)
	if err != nil {
		t.Fatalf("self-signed certificate rejected: %v", err)
	}
	if len(certificates) != 1 {
		t.Fatalf("got %d certificates", len(certificates))
	}
}

func TestValidateCARejectsMoreThan64KiB(t *testing.T) {
	if _, err := validateCA(strings.Repeat("x", 65537), time.Now()); err == nil {
		t.Fatal("oversized bundle must be rejected")
	}
}

func TestBundleIsDeduplicatedAndDeterministic(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	a, _ := validateCA(string(makeCertificate(t, "a", 1, true, x509.KeyUsageCertSign, now)), now)
	b, _ := validateCA(string(makeCertificate(t, "b", 2, true, x509.KeyUsageCertSign, now)), now)
	first := bundle([]certificate{a[0], b[0], a[0]})
	second := bundle([]certificate{b[0], a[0]})
	if string(first) != string(second) {
		t.Fatal("bundle depends on event order")
	}
}

func TestSnapshotManifestV1(t *testing.T) {
	files, checksum, err := buildSnapshot([]byte("ca"), nil, nil, TLSHDDebug{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files[ClientCertificateKey]; ok {
		t.Fatal("unexpected client certificate")
	}
	var got manifest
	if err := json.Unmarshal(files[ManifestKey], &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.Checksum != checksum {
		t.Fatalf("unexpected manifest: %#v", got)
	}
	if len(got.Files) != 2 || got.Files[ManifestKey] != "" {
		t.Fatalf("unexpected files map: %#v", got.Files)
	}
	files2, checksum2, err := buildSnapshot([]byte("ca"), []byte("cert"), []byte("key"), TLSHDDebug{})
	if err != nil {
		t.Fatal(err)
	}
	if checksum2 == checksum {
		t.Fatal("identity must affect checksum")
	}
	if len(files2) != 5 {
		t.Fatalf("got %d files", len(files2))
	}
	if !bytes.Contains(files2[ConfigKey], []byte("/etc/tlshd-runtime/ca-bundle.pem")) || !bytes.Contains(files2[ConfigKey], []byte("/etc/tlshd-runtime/client.key")) {
		t.Fatalf("config uses an unexpected runtime path:\n%s", files2[ConfigKey])
	}
}
