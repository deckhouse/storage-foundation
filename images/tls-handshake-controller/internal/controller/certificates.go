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
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type certificate struct {
	DER         []byte
	Fingerprint string
	NotAfter    time.Time
}

func validateCA(data string, now time.Time) ([]certificate, error) {
	if len(data) > 65536 {
		return nil, errors.New("CA bundle exceeds 64 KiB")
	}
	rest := []byte(data)
	var certificates []certificate
	for {
		block, next := pem.Decode(rest)
		if block == nil {
			if len(bytes.TrimSpace(rest)) != 0 {
				return nil, errors.New("input contains non-PEM data")
			}
			break
		}
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("unexpected PEM block %q", block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse certificate: %w", err)
		}
		if !isCA(cert) && !isSelfSigned(cert) {
			return nil, fmt.Errorf("certificate %q is neither a CA nor self-signed", cert.Subject)
		}
		if now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
			return nil, fmt.Errorf("certificate %q is not currently valid", cert.Subject)
		}
		sum := sha256.Sum256(cert.Raw)
		certificates = append(certificates, certificate{DER: cert.Raw, Fingerprint: hex.EncodeToString(sum[:]), NotAfter: cert.NotAfter})
		rest = next
	}
	if len(certificates) == 0 {
		return nil, errors.New("no certificates found")
	}
	return certificates, nil
}

func isCA(cert *x509.Certificate) bool {
	return cert.IsCA && cert.BasicConstraintsValid && cert.KeyUsage&x509.KeyUsageCertSign != 0
}

func isSelfSigned(cert *x509.Certificate) bool {
	return bytes.Equal(cert.RawIssuer, cert.RawSubject) && cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) == nil
}

func bundle(certificates []certificate) []byte {
	unique := make(map[string]certificate, len(certificates))
	for _, cert := range certificates {
		unique[cert.Fingerprint] = cert
	}
	keys := make([]string, 0, len(unique))
	for key := range unique {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out bytes.Buffer
	for _, key := range keys {
		_ = pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: unique[key].DER})
	}
	return out.Bytes()
}

func validateIdentity(certPEM, keyPEM []byte, now time.Time) error {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("load client identity: %w", err)
	}
	if len(pair.Certificate) == 0 {
		return errors.New("client identity has no certificate")
	}
	var leaf *x509.Certificate
	for i, raw := range pair.Certificate {
		certificate, parseErr := x509.ParseCertificate(raw)
		if parseErr != nil {
			return fmt.Errorf("parse client certificate %d: %w", i, parseErr)
		}
		if now.Before(certificate.NotBefore) || !now.Before(certificate.NotAfter) {
			return fmt.Errorf("client certificate %d is not currently valid", i)
		}
		if i == 0 {
			leaf = certificate
		}
	}
	if len(leaf.ExtKeyUsage) != 0 {
		valid := false
		for _, usage := range leaf.ExtKeyUsage {
			if usage == x509.ExtKeyUsageClientAuth || usage == x509.ExtKeyUsageAny {
				valid = true
			}
		}
		if !valid {
			return errors.New("client certificate does not allow client authentication")
		}
	}
	return nil
}

func config(hasIdentity bool, debug TLSHDDebug) []byte {
	var b strings.Builder
	b.WriteString("[authenticate]\n\n")
	b.WriteString("[authenticate.client]\n")
	b.WriteString("x509.truststore=/etc/tlshd-runtime/ca-bundle.pem\n")
	if hasIdentity {
		b.WriteString("x509.certificate=/etc/tlshd-runtime/client.crt\n")
		b.WriteString("x509.private_key=/etc/tlshd-runtime/client.key\n")
	}
	b.WriteString("\n[authenticate.server]\n")
	b.WriteString("x509.truststore=/etc/tlshd-runtime/ca-bundle.pem\n")
	b.WriteString(debug.section())
	return []byte(b.String())
}
