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
	"fmt"
	"strings"

	"github.com/deckhouse/sds-common-lib/logger"
)

// gnutlsSecretLogLevel is the first GnuTLS log level that prints key material: GnuTLS logs the premaster
// and traffic secrets through _gnutls_hard_log, which is level 9 (lib/errors.h of GnuTLS 3.8).
// TLSHDDebug.TLS must stay below it.
const gnutlsSecretLogLevel = 9

// TLSHDDebug is the [debug] section of tlshd.conf (ktls-utils, see tlshd.conf(5)).
type TLSHDDebug struct {
	// LogLevel is [debug] loglevel: any non-zero value turns on the diagnostics of tlshd itself — the
	// outcome of every handshake, received TLS alerts, the certificates and keys it loads (paths only).
	LogLevel int
	// TLS is [debug] tls: the GnuTLS log level of the handshake children.
	TLS int
}

// TLSHDDebugFor maps the module logLevel, delivered as LOG_LEVEL, onto the tlshd [debug] section.
// ERROR, WARN and INFO keep tlshd quiet, so tlshd.conf stays exactly what it was before the setting
// existed; DEBUG adds the tlshd diagnostics; TRACE adds the GnuTLS handshake log on top of them.
func TLSHDDebugFor(level logger.Verbosity) TLSHDDebug {
	switch level {
	case logger.DebugLevel:
		return TLSHDDebug{LogLevel: 1}
	case logger.TraceLevel:
		return TLSHDDebug{LogLevel: 1, TLS: 4}
	default:
		return TLSHDDebug{}
	}
}

func (d TLSHDDebug) section() string {
	if d == (TLSHDDebug{}) {
		return ""
	}
	tls := d.TLS
	if tls >= gnutlsSecretLogLevel {
		tls = gnutlsSecretLogLevel - 1
	}
	var b strings.Builder
	b.WriteString("\n[debug]\n")
	fmt.Fprintf(&b, "loglevel=%d\n", d.LogLevel)
	fmt.Fprintf(&b, "tls=%d\n", tls)
	return b.String()
}
