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

package enginesysextnodes

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/deckhouse/module-sdk/pkg/jq"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/kube-openapi/pkg/validation/spec"
	"k8s.io/kube-openapi/pkg/validation/strfmt"
	"k8s.io/kube-openapi/pkg/validation/validate"
	"sigs.k8s.io/yaml"
)

func closedSchema(s *spec.Schema) {
	if s.AdditionalProperties == nil {
		s.AdditionalProperties = &spec.SchemaOrBool{Allows: false}
	}
	for name, prop := range s.Properties {
		closedSchema(&prop)
		s.Properties[name] = prop
	}
	if s.Items != nil && s.Items.Schema != nil {
		closedSchema(s.Items.Schema)
	}
}

func valuesSchema(t *testing.T, file string) *spec.Schema {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	doc, err := yaml.YAMLToJSON(raw)
	if err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	var schema spec.Schema
	if err := json.Unmarshal(doc, &schema); err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	closedSchema(&schema)
	return &schema
}

func TestEvaluateFitsValuesSchemas(t *testing.T) {
	results := map[string]Values{
		"empty": Evaluate(nil, nil, nil),
		"populated": Evaluate(
			[]NodeGroup{
				{Name: "engine-a", SystemType: "DeckhouseEngine"},
				{Name: "engine-b", SystemType: "Immutable"},
			},
			[]DRBDSnapshot{
				{NodeName: "worker-1", NodeGroup: "engine-a", Version: "9.2.19-flant.22"},
			},
			[]NFSV3Snapshot{
				{NodeName: "worker-2", NodeGroup: "engine-b", HasLabel: true, Value: ""},
			},
		),
	}

	for _, file := range []string{"values.yaml", "values_ce.yaml"} {
		schema := valuesSchema(t, filepath.Join("..", "..", "..", "openapi", file))
		for name, vals := range results {
			t.Run(file+"/"+name, func(t *testing.T) {
				raw, err := json.Marshal(map[string]any{"internal": map[string]any{"engineSysext": vals}})
				if err != nil {
					t.Fatalf("encode: %v", err)
				}
				var values map[string]any
				if err := json.Unmarshal(raw, &values); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if err := validate.AgainstSchema(schema, values, strfmt.Default); err != nil {
					t.Fatalf("%s rejects the hook result: %v", file, err)
				}
			})
		}
	}
}

func applyJQ[T any](t *testing.T, filter string, obj map[string]any) T {
	t.Helper()
	query, err := jq.NewQuery(filter)
	if err != nil {
		t.Fatalf("compile jq filter %q: %v", filter, err)
	}
	res, err := query.FilterObject(context.Background(), obj)
	if err != nil {
		t.Fatalf("apply jq filter: %v", err)
	}
	var out T
	if err := json.Unmarshal([]byte(res.String()), &out); err != nil {
		t.Fatalf("decode jq output %q: %v", res.String(), err)
	}
	return out
}

func TestJqFilters(t *testing.T) {
	ngEngine := applyJQ[NodeGroup](t, nodeGroupsJqFilter, map[string]any{
		"metadata": map[string]any{"name": "engine-workers"},
		"spec":     map[string]any{"systemType": "DeckhouseEngine"},
	})
	if ngEngine != (NodeGroup{Name: "engine-workers", SystemType: "DeckhouseEngine"}) {
		t.Fatalf("unexpected engine NodeGroup snapshot: %+v", ngEngine)
	}

	ngDefault := applyJQ[NodeGroup](t, nodeGroupsJqFilter, map[string]any{
		"metadata": map[string]any{"name": "generic-workers"},
		"spec":     map[string]any{},
	})
	if ngDefault != (NodeGroup{Name: "generic-workers", SystemType: ""}) {
		t.Fatalf("unexpected default NodeGroup snapshot: %+v", ngDefault)
	}

	drbd := applyJQ[DRBDSnapshot](t, drbdNodesJqFilter, map[string]any{
		"metadata": map[string]any{
			"name": "worker-0",
			"labels": map[string]any{
				nodeGroupLabel:   "engine-workers",
				drbdVersionLabel: "9.2.19-flant.22",
			},
		},
	})
	wantDRBD := DRBDSnapshot{NodeName: "worker-0", NodeGroup: "engine-workers", Version: "9.2.19-flant.22"}
	if drbd != wantDRBD {
		t.Fatalf("unexpected DRBD node snapshot: got %+v, want %+v", drbd, wantDRBD)
	}

	nfsv3Present := applyJQ[NFSV3Snapshot](t, nfsv3NodesJqFilter, map[string]any{
		"metadata": map[string]any{
			"name": "worker-1",
			"labels": map[string]any{
				nodeGroupLabel: "engine-workers",
				nfsv3Label:     "",
			},
		},
	})
	wantNFSV3 := NFSV3Snapshot{NodeName: "worker-1", NodeGroup: "engine-workers", HasLabel: true, Value: ""}
	if nfsv3Present != wantNFSV3 {
		t.Fatalf("unexpected NFSv3 node snapshot: got %+v, want %+v", nfsv3Present, wantNFSV3)
	}

	nfsv3NonEmpty := applyJQ[NFSV3Snapshot](t, nfsv3NodesJqFilter, map[string]any{
		"metadata": map[string]any{
			"name": "worker-2",
			"labels": map[string]any{
				nodeGroupLabel: "engine-workers",
				nfsv3Label:     "disabled",
			},
		},
	})
	wantNonEmpty := NFSV3Snapshot{NodeName: "worker-2", NodeGroup: "engine-workers", HasLabel: true, Value: "disabled"}
	if nfsv3NonEmpty != wantNonEmpty {
		t.Fatalf("unexpected non-empty NFSv3 snapshot: got %+v, want %+v", nfsv3NonEmpty, wantNonEmpty)
	}
}

func TestEvaluateFiltersToDeckhouseEngineAndSorts(t *testing.T) {
	groups := []NodeGroup{
		{Name: "engine-new", SystemType: "DeckhouseEngine"},
		{Name: "engine-legacy", SystemType: "Immutable"},
		{Name: "generic-os", SystemType: "GenericOS"},
		{Name: "legacy-mutable", SystemType: "Mutable"},
		{Name: "default-mutable", SystemType: ""},
	}
	drbd := []DRBDSnapshot{
		{NodeName: "worker-b", NodeGroup: "engine-legacy", Version: "9.2.19-flant.22"},
		{NodeName: "worker-a", NodeGroup: "engine-new", Version: "9.2.19-flant.22"},
		{NodeName: "worker-a", NodeGroup: "engine-new", Version: "9.2.19-flant.22"}, // duplicate
		{NodeName: "worker-empty-ver", NodeGroup: "engine-new", Version: ""},
		{NodeName: "ubuntu-0", NodeGroup: "generic-os", Version: "9.2.19-flant.22"},
		{NodeName: "ubuntu-1", NodeGroup: "legacy-mutable", Version: "9.2.19-flant.22"},
		{NodeName: "ubuntu-2", NodeGroup: "default-mutable", Version: "9.2.19-flant.22"},
		{NodeName: "orphan-0", NodeGroup: "", Version: "9.2.19-flant.22"},
	}
	nfsv3 := []NFSV3Snapshot{
		{NodeName: "worker-z", NodeGroup: "engine-legacy", HasLabel: true, Value: ""},
		{NodeName: "worker-a", NodeGroup: "engine-new", HasLabel: true, Value: ""},
		{NodeName: "worker-a", NodeGroup: "engine-new", HasLabel: true, Value: ""}, // duplicate
		{NodeName: "worker-nonempty", NodeGroup: "engine-new", HasLabel: true, Value: "true"},
		{NodeName: "worker-missing-label", NodeGroup: "engine-new", HasLabel: false, Value: ""},
		{NodeName: "ubuntu-0", NodeGroup: "generic-os", HasLabel: true, Value: ""},
	}

	got := Evaluate(groups, drbd, nfsv3)
	want := Values{
		HasEngineNodeGroups: true,
		DRBDNodes: []DRBDNode{
			{NodeName: "worker-a", Version: "9.2.19-flant.22", RequestName: "storage-foundation-drbd-worker-a"},
			{NodeName: "worker-b", Version: "9.2.19-flant.22", RequestName: "storage-foundation-drbd-worker-b"},
		},
		NFSV3Nodes: []NFSV3Node{
			{NodeName: "worker-a", RequestName: "storage-foundation-nfsv3-worker-a"},
			{NodeName: "worker-z", RequestName: "storage-foundation-nfsv3-worker-z"},
		},
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Evaluate() =\n%+v\nwant:\n%+v", got, want)
	}
}

func TestEvaluateHasEngineNodeGroups(t *testing.T) {
	for name, tc := range map[string]struct {
		groups []NodeGroup
		want   bool
	}{
		"no NodeGroups":        {groups: nil, want: false},
		"unset systemType":     {groups: []NodeGroup{{Name: "worker"}}, want: false},
		"generic only":         {groups: []NodeGroup{{Name: "master", SystemType: "GenericOS"}, {Name: "worker", SystemType: "Mutable"}}, want: false},
		"engine without nodes": {groups: []NodeGroup{{Name: "master"}, {Name: "engine", SystemType: "DeckhouseEngine"}}, want: true},
		"legacy immutable":     {groups: []NodeGroup{{Name: "engine", SystemType: "Immutable"}}, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Evaluate(tc.groups, nil, nil).HasEngineNodeGroups; got != tc.want {
				t.Fatalf("HasEngineNodeGroups = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRequestNameBoundsAndUniqueness(t *testing.T) {
	base := strings.Repeat("a", 240)
	n1 := requestName(drbdRequestPrefix, base+"-1.example.com")
	n2 := requestName(drbdRequestPrefix, base+"-2.example.com")

	if len(n1) > maxRequestNameLen || len(n2) > maxRequestNameLen {
		t.Fatalf("requestName exceeded %d chars: len(n1)=%d, len(n2)=%d", maxRequestNameLen, len(n1), len(n2))
	}
	if n1 == n2 {
		t.Fatalf("distinct long node names collided on requestName %q", n1)
	}
	for _, name := range []string{n1, n2} {
		if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
			t.Fatalf("requestName %q is not a valid DNS1123 subdomain: %v", name, errs)
		}
	}
}
