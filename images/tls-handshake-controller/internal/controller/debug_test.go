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
	"context"
	"crypto/x509"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/deckhouse/sds-common-lib/logger"
	storagev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
)

func TestTLSHDDebugForModuleLogLevels(t *testing.T) {
	for _, tc := range []struct {
		level logger.Verbosity
		want  TLSHDDebug
	}{
		{logger.ErrorLevel, TLSHDDebug{}},
		{logger.WarningLevel, TLSHDDebug{}},
		{logger.InfoLevel, TLSHDDebug{}},
		{logger.DebugLevel, TLSHDDebug{LogLevel: 1}},
		{logger.TraceLevel, TLSHDDebug{LogLevel: 1, TLS: 4}},
		{"", TLSHDDebug{}},
		{"verbose", TLSHDDebug{}},
	} {
		if got := TLSHDDebugFor(tc.level); got != tc.want {
			t.Errorf("TLSHDDebugFor(%q) = %+v, want %+v", tc.level, got, tc.want)
		}
	}
}

// TestConfigWithoutDebugIsUnchanged pins tlshd.conf at the quiet levels byte for byte: the checksum of
// the runtime snapshot is taken over it, so any drift would reload tlshd on every node after an upgrade.
func TestConfigWithoutDebugIsUnchanged(t *testing.T) {
	want := "[authenticate]\n\n" +
		"[authenticate.client]\n" +
		"x509.truststore=/etc/tlshd-runtime/ca-bundle.pem\n" +
		"x509.certificate=/etc/tlshd-runtime/client.crt\n" +
		"x509.private_key=/etc/tlshd-runtime/client.key\n" +
		"\n[authenticate.server]\n" +
		"x509.truststore=/etc/tlshd-runtime/ca-bundle.pem\n"
	for _, level := range []logger.Verbosity{logger.ErrorLevel, logger.WarningLevel, logger.InfoLevel} {
		if got := string(config(true, TLSHDDebugFor(level))); got != want {
			t.Fatalf("level %s:\n%s\nwant:\n%s", level, got, want)
		}
	}
}

func TestConfigDebugSection(t *testing.T) {
	for _, tc := range []struct {
		level logger.Verbosity
		want  string
	}{
		{logger.DebugLevel, "\n[debug]\nloglevel=1\ntls=0\n"},
		{logger.TraceLevel, "\n[debug]\nloglevel=1\ntls=4\n"},
	} {
		got := string(config(false, TLSHDDebugFor(tc.level)))
		if !strings.HasSuffix(got, tc.want) || strings.Count(got, "[debug]") != 1 {
			t.Fatalf("level %s:\n%s\nwant the suffix:\n%s", tc.level, got, tc.want)
		}
		if !strings.HasPrefix(got, string(config(false, TLSHDDebug{}))) {
			t.Fatalf("level %s changed the authentication sections:\n%s", tc.level, got)
		}
	}
}

func TestTLSHDDebugNeverLogsGnuTLSSecrets(t *testing.T) {
	for _, level := range []logger.Verbosity{logger.ErrorLevel, logger.WarningLevel, logger.InfoLevel, logger.DebugLevel, logger.TraceLevel} {
		if tls := TLSHDDebugFor(level).TLS; tls >= gnutlsSecretLogLevel {
			t.Fatalf("level %s sets tls=%d, GnuTLS prints key material from %d", level, tls, gnutlsSecretLogLevel)
		}
	}
	got := TLSHDDebug{LogLevel: 1, TLS: 99}.section()
	if !strings.Contains(got, "\ntls=8\n") {
		t.Fatalf("an out-of-range GnuTLS level is not capped:\n%s", got)
	}
}

// TestReconcileAppliesTLSHDDebugAndRevertsIt walks the module logLevel INFO -> DEBUG -> INFO through the
// runtime Secret: the change has to reach tlshd.conf and the checksum tlshd reloads on, and the way back
// has to restore the very snapshot it started from.
func TestReconcileAppliesTLSHDDebugAndRevertsIt(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ca := &storagev1alpha1.KernelTrustedCA{ObjectMeta: metav1.ObjectMeta{Name: "test"}, Spec: storagev1alpha1.KernelTrustedCASpec{CA: string(makeCertificate(t, "ca", 1, true, x509.KeyUsageCertSign, now))}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(ca).WithObjects(ca).Build()

	render := func(level logger.Verbosity) (config, checksum string) {
		t.Helper()
		r := &Reconciler{Client: c, Now: func() time.Time { return now }, TLSHDDebug: TLSHDDebugFor(level)}
		if _, err := r.Reconcile(context.Background(), ctrl.Request{}); err != nil {
			t.Fatal(err)
		}
		var s corev1.Secret
		if err := c.Get(context.Background(), types.NamespacedName{Namespace: ControllerNamespace, Name: RuntimeSecretName}, &s); err != nil {
			t.Fatal(err)
		}
		return string(s.Data[ConfigKey]), s.Annotations[ChecksumAnnotation]
	}

	infoConfig, infoChecksum := render(logger.InfoLevel)
	if strings.Contains(infoConfig, "[debug]") {
		t.Fatalf("INFO renders a debug section:\n%s", infoConfig)
	}
	debugConfig, debugChecksum := render(logger.DebugLevel)
	if !strings.Contains(debugConfig, "[debug]\nloglevel=1\n") || debugChecksum == infoChecksum {
		t.Fatalf("DEBUG did not reach the runtime Secret (checksum changed: %v):\n%s", debugChecksum != infoChecksum, debugConfig)
	}
	backConfig, backChecksum := render(logger.InfoLevel)
	if backConfig != infoConfig || backChecksum != infoChecksum {
		t.Fatalf("returning to INFO did not restore the original snapshot:\n%s", backConfig)
	}
}
