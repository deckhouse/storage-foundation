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
	"context"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The fields of the peering API the replication reads.

const (
	clusterPeerKind = "ClusterPeer"
	projectPeerKind = "ProjectPeer"
)

type clusterPeer struct {
	Status struct {
		Phase                 string   `json:"phase"`
		EffectiveCapabilities []string `json:"effectiveCapabilities"`
		Peer                  struct {
			Alias string `json:"alias"`
		} `json:"peer"`
		Access struct {
			Endpoint  string `json:"endpoint"`
			CABundle  string `json:"caBundle"`
			Audiences []struct {
				Capability string `json:"capability"`
				Audience   string `json:"audience"`
			} `json:"audiences"`
		} `json:"access"`
	} `json:"status"`
}

type projectPeer struct {
	Status struct {
		State        string `json:"state"`
		Capabilities []struct {
			Name string `json:"name"`
		} `json:"capabilities"`
	} `json:"status"`
}

// get reads an object of the peering API into out.
func get(ctx context.Context, r client.Reader, kind string, key client.ObjectKey, out any) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "peering.deckhouse.io", Version: "v1alpha1", Kind: kind})
	if err := r.Get(ctx, key, u); err != nil {
		return err
	}
	return runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, out)
}
