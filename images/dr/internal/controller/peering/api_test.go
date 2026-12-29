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

package peering

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

func TestTheConnectionComesFromTheStatusOfTheClusterPeer(t *testing.T) {
	obj := map[string]any{
		"apiVersion": "peering.deckhouse.io/v1alpha1",
		"kind":       "ClusterPeer",
		"metadata":   map[string]any{"name": "cluster-b"},
		"spec":       map[string]any{"capabilities": []any{"storage-replication"}},
		"status": map[string]any{
			"phase":                 "Active",
			"effectiveCapabilities": []any{"virtualization", "storage-replication"},
			"peer":                  map[string]any{"alias": "cluster-a", "endpoint": "https://b"},
			"access": map[string]any{
				"endpoint": "https://peer-cluster-b.d8-peering",
				"caBundle": "CA",
				"audiences": []any{
					map[string]any{"capability": "virtualization", "audience": "virt"},
					map[string]any{"capability": "storage-replication", "audience": "repl"},
				},
			},
		},
	}
	var cp clusterPeer
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, &cp); err != nil {
		t.Fatal(err)
	}
	if cp.Status.Peer.Alias != "cluster-a" {
		t.Errorf("alias = %q, want cluster-a", cp.Status.Peer.Alias)
	}
	cfg, audience, _, err := clusterPeerConfig("cluster-b", &cp)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "https://peer-cluster-b.d8-peering" || string(cfg.CAData) != "CA" || audience != "repl" {
		t.Errorf("config = %s %q, audience %q", cfg.Host, cfg.CAData, audience)
	}
}

func TestAProjectPeerTellsItsStateAndCapabilities(t *testing.T) {
	obj := map[string]any{"status": map[string]any{
		"state":        "Paired",
		"capabilities": []any{map[string]any{"name": "storage-replication", "projects": []any{"dr"}}},
	}}
	var pp projectPeer
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, &pp); err != nil {
		t.Fatal(err)
	}
	if pp.Status.State != "Paired" || len(pp.Status.Capabilities) != 1 || pp.Status.Capabilities[0].Name != "storage-replication" {
		t.Errorf("status = %+v", pp.Status)
	}
}
