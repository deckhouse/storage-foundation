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

package hooks_common

import (
	"testing"

	tlscertificate "github.com/deckhouse/module-sdk/common-hooks/tls-certificate"
	"github.com/deckhouse/module-sdk/testing/helpers"
)

func TestReplicationWebhookCert(t *testing.T) {
	for _, tc := range []struct {
		version string
		enabled bool
	}{
		{"dev", true},
		{"dev-123", true},
		{"1.77.0-dev", true},
		{"1.77.0", false},
		{"1.77.0-rc.1", false},
		{"", false},
	} {
		t.Run(tc.version, func(t *testing.T) {
			values := helpers.NewValues(map[string]any{"global": map[string]any{
				"deckhouseVersion": tc.version,
				"discovery":        map[string]any{"clusterDomain": "cluster.local"},
			}})
			input := helpers.NewInputBuilder(t).WithSnapshots(helpers.NewSnapshots()).WithValues(values).Build()
			if err := tlscertificate.GenSelfSignedTLS(replicationWebhookCertConfig)(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			patches := values.GetPatches()
			if !tc.enabled {
				if len(patches) != 0 {
					t.Fatal("unexpected certificate patch")
				}
				return
			}
			if len(patches) != 1 || patches[0].Path != "/storageFoundation/internal/replicationWebhookCert" {
				t.Fatal("missing replication webhook certificate patch")
			}
		})
	}
}
