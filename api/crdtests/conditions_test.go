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

package crdtests

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/v1alpha1"
)

// commonReasons returns the ConditionReason constants of the common module by name.
func commonReasons(t *testing.T) map[string]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../../common/conditions.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if typ, ok := spec.Type.(*ast.Ident); !ok || typ.Name != "ConditionReason" {
			return true
		}
		for i, name := range spec.Names {
			value, err := strconv.Unquote(spec.Values[i].(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			reasons[name.Name] = value
		}
		return true
	})
	return reasons
}

// writtenReasons returns the reasons the controller in dir puts into conditions: every reason constant
// it mentions, except where it only compares with one.
func writtenReasons(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	known := commonReasons(t)
	written := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				return n.Op != token.EQL && n.Op != token.NEQ
			case *ast.Ident:
				if value, ok := known[n.Name]; ok {
					written[value] = true
				}
			}
			return true
		})
	}
	if len(written) == 0 {
		t.Fatalf("no condition reasons found in %s", dir)
	}
	return slices.Sorted(maps.Keys(written))
}

// The reasons in the CRDs are closed lists kept in markers, apart from the controllers. A reason missing
// there makes kube-apiserver reject the whole status update.
func TestConditionReasonsOfControllersAreAdmitted(t *testing.T) {
	const controllers = "../../images/data-manager-controller/internal/controllers"
	ns := createNamespace(t, "condition-reasons")

	for _, tt := range []struct {
		dir    string
		obj    client.Object
		status func(client.Object) *v1alpha1.DataExportImportStatus
	}{
		{
			dir:    "data-export",
			obj:    pvcExport(ns, "reasons"),
			status: func(o client.Object) *v1alpha1.DataExportImportStatus { return &o.(*v1alpha1.DataExport).Status },
		},
		{
			dir:    "data-import",
			obj:    createPVCImport(ns, "reasons"),
			status: func(o client.Object) *v1alpha1.DataExportImportStatus { return &o.(*v1alpha1.DataImport).Status },
		},
	} {
		t.Run(tt.dir, func(t *testing.T) {
			createObject(t, tt.obj)
			update := func(reason string) error {
				tt.status(tt.obj).Conditions = []metav1.Condition{{
					Type:               "Ready",
					Status:             metav1.ConditionFalse,
					Reason:             reason,
					ObservedGeneration: 1,
					LastTransitionTime: metav1.Now(),
				}}
				return k8sClient.Status().Update(context.Background(), tt.obj)
			}

			for _, reason := range writtenReasons(t, filepath.Join(controllers, tt.dir)) {
				t.Run(reason, func(t *testing.T) { expectAdmission(t, update(reason)) })
			}
			t.Run("unknown reason", func(t *testing.T) {
				expectAdmission(t, update("SomethingElse"), "status.conditions[0].reason", "Unsupported value")
			})
		})
	}
}

// The namespace of snapshotRef is always the one of the DataImport, so what a client sends is dropped.
func TestDataImportSnapshotRefHasNoNamespace(t *testing.T) {
	ns := createNamespace(t, "snapshot-ref-namespace")
	di := populateDataImport(ns, "import")
	di.Spec.SnapshotRef.Namespace = "other"
	di.Spec.SnapshotRef.UID = "1234"
	created := toUnstructured(di)
	createObject(t, created)

	ref, _, err := unstructured.NestedStringMap(created.Object, "spec", "snapshotRef")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"apiVersion": "snapshot.storage.k8s.io/v1", "kind": "VolumeSnapshot", "name": "snap"}
	if !maps.Equal(ref, want) {
		t.Fatalf("want snapshotRef %v, got %v", want, ref)
	}
}
