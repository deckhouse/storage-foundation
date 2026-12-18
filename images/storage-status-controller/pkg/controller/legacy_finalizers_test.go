/*
Copyright 2025 Flant JSC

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

package controller_test

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

const (
	legacyFin    = v1alpha1.LegacyFinalizerPrefix + "volume-attachment-availability-cleanup"
	unrelatedFin = "example.com/keep-me"
)

func legacyTestObjects(finalizers []string) []client.Object {
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Finalizers: append([]string(nil), finalizers...)}
	}
	return []client.Object{
		&corev1.Node{ObjectMeta: meta("node")},
		&v1alpha1.StorageClassAvailability{ObjectMeta: meta("sca")},
		&v1alpha1.StorageClassNodeAvailability{ObjectMeta: meta("scna")},
		&v1alpha1.StorageModuleAvailability{ObjectMeta: meta("sma")},
		&v1alpha1.VolumeAttachmentAvailability{ObjectMeta: meta("vaa")},
		&v1alpha1.VolumeGroupAvailability{ObjectMeta: meta("vga")},
		&v1alpha1.DiskAvailability{ObjectMeta: meta("da")},
	}
}

func legacyTestClient(t *testing.T, objs []client.Object) client.Client {
	t.Helper()
	return legacyTestClientWith(t, objs, ctrlinterceptor.Funcs{})
}

func legacyTestClientWith(t *testing.T, objs []client.Object, funcs ctrlinterceptor.Funcs) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestCleanupLegacyFinalizers(t *testing.T) {
	cases := []struct {
		name    string
		in      []string
		want    []string
		patched int
	}{
		{"legacy only", []string{legacyFin}, nil, 7},
		{"legacy and unrelated", []string{unrelatedFin, legacyFin}, []string{unrelatedFin}, 7},
		{"other legacy-prefixed name", []string{v1alpha1.LegacyFinalizerPrefix + "something-else", unrelatedFin}, []string{unrelatedFin}, 7},
		{"unrelated only", []string{unrelatedFin}, []string{unrelatedFin}, 0},
		{"none", nil, nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			objs := legacyTestObjects(tc.in)
			c := legacyTestClient(t, objs)
			got := controller.CleanupLegacyFinalizers(context.Background(), logr.Discard(), c, c)
			if got != tc.patched {
				t.Fatalf("patched = %d, want %d", got, tc.patched)
			}
			for _, o := range objs {
				fresh := o.DeepCopyObject().(client.Object)
				if err := c.Get(context.Background(), client.ObjectKeyFromObject(o), fresh); err != nil {
					t.Fatal(err)
				}
				if !equalStrings(fresh.GetFinalizers(), tc.want) {
					t.Errorf("%T %s finalizers = %v, want %v", o, o.GetName(), fresh.GetFinalizers(), tc.want)
				}
			}
			// Second run is a no-op.
			if again := controller.CleanupLegacyFinalizers(context.Background(), logr.Discard(), c, c); again != 0 {
				t.Errorf("second run patched %d objects, want 0", again)
			}
		})
	}
}

func finalizersOf(t *testing.T, c client.Client, o client.Object) []string {
	t.Helper()
	fresh := o.DeepCopyObject().(client.Object)
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(o), fresh); err != nil {
		t.Fatal(err)
	}
	return fresh.GetFinalizers()
}

func TestCleanupLegacyFinalizersRetriesConflict(t *testing.T) {
	objs := legacyTestObjects([]string{legacyFin})
	conflicts := 0
	c := legacyTestClientWith(t, objs, ctrlinterceptor.Funcs{
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if obj.GetName() == "node" && conflicts == 0 {
				conflicts++
				return apierrors.NewConflict(schema.GroupResource{Resource: "nodes"}, "node", nil)
			}
			return cl.Patch(ctx, obj, patch, opts...)
		},
	})
	if got := controller.CleanupLegacyFinalizers(context.Background(), logr.Discard(), c, c); got != 7 {
		t.Fatalf("patched = %d, want 7", got)
	}
	if conflicts != 1 {
		t.Fatalf("conflicts injected = %d, want 1", conflicts)
	}
	for _, o := range objs {
		if f := finalizersOf(t, c, o); len(f) != 0 {
			t.Errorf("%T %s finalizers = %v, want none", o, o.GetName(), f)
		}
	}
}

func TestCleanupLegacyFinalizersSkipsPermanentErrorKind(t *testing.T) {
	cases := map[string]error{
		"no match":  &apimeta.NoKindMatchError{GroupKind: schema.GroupKind{Group: v1alpha1.SchemeGroupVersion.Group, Kind: "DiskAvailability"}},
		"forbidden": apierrors.NewForbidden(schema.GroupResource{Resource: "diskavailabilities"}, "", nil),
	}
	for name, listErr := range cases {
		t.Run(name, func(t *testing.T) {
			objs := legacyTestObjects([]string{legacyFin})
			c := legacyTestClientWith(t, objs, ctrlinterceptor.Funcs{
				List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					if pl, ok := list.(*metav1.PartialObjectMetadataList); ok && pl.GroupVersionKind().Kind == "DiskAvailability" {
						return listErr
					}
					return cl.List(ctx, list, opts...)
				},
			})
			start := time.Now()
			if got := controller.CleanupLegacyFinalizers(context.Background(), logr.Discard(), c, c); got != 6 {
				t.Fatalf("patched = %d, want 6", got)
			}
			if d := time.Since(start); d > 400*time.Millisecond {
				t.Errorf("permanent error was retried (took %s)", d)
			}
			for _, o := range objs {
				_, isDisk := o.(*v1alpha1.DiskAvailability)
				f := finalizersOf(t, c, o)
				if isDisk && len(f) != 1 {
					t.Errorf("skipped kind must stay untouched, got %v", f)
				}
				if !isDisk && len(f) != 0 {
					t.Errorf("%T %s finalizers = %v, want none", o, o.GetName(), f)
				}
			}
		})
	}
}

func TestCleanupLegacyFinalizersStopsKindOnPermanentPatchError(t *testing.T) {
	objs := []client.Object{
		&v1alpha1.DiskAvailability{ObjectMeta: metav1.ObjectMeta{Name: "d1", Finalizers: []string{legacyFin}}},
		&v1alpha1.DiskAvailability{ObjectMeta: metav1.ObjectMeta{Name: "d2", Finalizers: []string{legacyFin}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node", Finalizers: []string{legacyFin}}},
	}
	patchCalls := 0
	c := legacyTestClientWith(t, objs, ctrlinterceptor.Funcs{
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if obj.GetObjectKind().GroupVersionKind().Kind == "DiskAvailability" {
				patchCalls++
				return apierrors.NewForbidden(schema.GroupResource{Resource: "diskavailabilities"}, obj.GetName(), nil)
			}
			return cl.Patch(ctx, obj, patch, opts...)
		},
	})
	if got := controller.CleanupLegacyFinalizers(context.Background(), logr.Discard(), c, c); got != 1 {
		t.Fatalf("patched = %d, want 1 (node only)", got)
	}
	if patchCalls != 1 {
		t.Fatalf("patch attempts on the failing kind = %d, want 1", patchCalls)
	}
}

func TestCleanupLegacyFinalizersTerminatingObject(t *testing.T) {
	now := metav1.NewTime(time.Now())
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
		Name: "node", DeletionTimestamp: &now, Finalizers: []string{legacyFin},
	}}
	c := legacyTestClient(t, []client.Object{node})
	controller.CleanupLegacyFinalizers(context.Background(), logr.Discard(), c, c)
	// With the last finalizer gone the fake client completes the deletion.
	err := c.Get(context.Background(), client.ObjectKeyFromObject(node), &corev1.Node{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("terminating node must be released and deleted, Get err = %v", err)
	}
}
