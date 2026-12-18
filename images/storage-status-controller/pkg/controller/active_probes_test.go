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

package controller_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

const probeNS = "d8-storage-foundation"

func statusOwner(kind, name string) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: v1alpha1.SchemeGroupVersion.String(),
		Kind:       kind,
		Name:       name,
		UID:        types.UID(name + "-uid"),
	}
}

func probeMeta(name, namespace string, labels map[string]string, owners ...metav1.OwnerReference) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels, OwnerReferences: owners}
}

type activeProbeFixture struct {
	probes    []client.Object // created by the active checks: must be deleted
	unrelated []client.Object // must survive
}

func newActiveProbeFixture() activeProbeFixture {
	scnaSpec := v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: "node-a", StorageClassName: "sc1"}
	scnaName := scnaSpec.GenerateName()
	legacySpec := v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: "node-b", StorageClassName: "sc1"}
	nodeLabels := map[string]string{v1alpha1.NodeNameLabel: "node-a", v1alpha1.StorageClassNameLabel: "sc1"}
	scLabels := map[string]string{v1alpha1.StorageClassNameLabel: "sc1"}

	return activeProbeFixture{
		probes: []client.Object{
			&v1alpha1.StorageClassNodeAvailability{ObjectMeta: probeMeta(scnaName, "", nodeLabels), Spec: scnaSpec},
			&v1alpha1.StorageClassAvailability{ObjectMeta: probeMeta("sc1", "", nil)},
			// Node probe Pod and PVC.
			&corev1.Pod{ObjectMeta: probeMeta(scnaName, probeNS, nodeLabels, statusOwner("StorageClassNodeAvailability", scnaName))},
			&corev1.PersistentVolumeClaim{ObjectMeta: func() metav1.ObjectMeta {
				m := probeMeta(scnaName, probeNS, nodeLabels, statusOwner("StorageClassNodeAvailability", scnaName))
				m.Finalizers = []string{"kubernetes.io/pvc-protection"}
				return m
			}()},
			// Node probe PVC created before it got an owner reference.
			&corev1.PersistentVolumeClaim{ObjectMeta: probeMeta(legacySpec.GenerateName(), probeNS,
				map[string]string{v1alpha1.NodeNameLabel: "node-b", v1alpha1.StorageClassNameLabel: "sc1"})},
			// Volume lifecycle Pod and PVC.
			&corev1.Pod{ObjectMeta: probeMeta("scl-sc1", probeNS, scLabels, statusOwner("StorageClassAvailability", "sc1"))},
			&corev1.PersistentVolumeClaim{ObjectMeta: probeMeta("scl-sc1", probeNS, scLabels, statusOwner("StorageClassAvailability", "sc1"))},
		},
		unrelated: []client.Object{
			// The controller's own Pod: no probe labels.
			&corev1.Pod{ObjectMeta: probeMeta("storage-status-controller-abc", probeNS, map[string]string{"app": "storage-status-controller"})},
			// Labelled, but neither a probe owner nor a probe name.
			&corev1.PersistentVolumeClaim{ObjectMeta: probeMeta("data", probeNS, scLabels)},
			&corev1.Pod{ObjectMeta: probeMeta("other", probeNS, scLabels,
				metav1.OwnerReference{APIVersion: "example.com/v1", Kind: "StorageClassAvailability", Name: "sc1", UID: "x"})},
			// Exactly the name and label of the lifecycle check, but without its owner:
			// the check refuses to mount such a claim, so cleanup must not delete it.
			&corev1.PersistentVolumeClaim{ObjectMeta: probeMeta("scl-sc2", probeNS, map[string]string{v1alpha1.StorageClassNameLabel: "sc2"})},
			&corev1.Pod{ObjectMeta: probeMeta("scl-sc2", probeNS, map[string]string{v1alpha1.StorageClassNameLabel: "sc2"})},
			// Owned by a probe kind, but without the StorageClass label.
			&corev1.Pod{ObjectMeta: probeMeta("unlabelled", probeNS, nil, statusOwner("StorageClassAvailability", "sc1"))},
			// A probe-shaped object outside the probe namespace.
			&corev1.PersistentVolumeClaim{ObjectMeta: probeMeta("scl-sc1", "default", scLabels, statusOwner("StorageClassAvailability", "sc1"))},
			// Passive status kinds.
			&v1alpha1.VolumeAttachmentAvailability{ObjectMeta: probeMeta("vaa", "", nil)},
			&v1alpha1.StorageModuleAvailability{ObjectMeta: probeMeta("sma", "", nil)},
		},
	}
}

func objectExists(t *testing.T, c client.Client, obj client.Object) (exists, deleting bool) {
	t.Helper()
	fresh := obj.DeepCopyObject().(client.Object)
	err := c.Get(context.Background(), client.ObjectKeyFromObject(obj), fresh)
	if apierrors.IsNotFound(err) {
		return false, false
	}
	if err != nil {
		t.Fatalf("get %T %s: %v", obj, client.ObjectKeyFromObject(obj), err)
	}
	return true, fresh.GetDeletionTimestamp() != nil
}

func TestCleanupActiveProbes_DeletesOnlyProbeObjects(t *testing.T) {
	fx := newActiveProbeFixture()
	c := legacyTestClient(t, append(append([]client.Object{}, fx.probes...), fx.unrelated...))

	deleted, err := controller.CleanupActiveProbes(context.Background(), logr.Discard(), c, c, probeNS)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if deleted != len(fx.probes) {
		t.Fatalf("deleted %d objects, want %d", deleted, len(fx.probes))
	}
	for _, obj := range fx.probes {
		exists, deleting := objectExists(t, c, obj)
		if exists && !deleting {
			t.Errorf("%T %s survived the cleanup", obj, client.ObjectKeyFromObject(obj))
		}
	}
	for _, obj := range fx.unrelated {
		if exists, deleting := objectExists(t, c, obj); !exists || deleting {
			t.Errorf("unrelated %T %s was deleted", obj, client.ObjectKeyFromObject(obj))
		}
	}

	// Idempotent: nothing is left to delete, and the PVC still held by its
	// protection finalizer is not deleted again.
	deleted, err = controller.CleanupActiveProbes(context.Background(), logr.Discard(), c, c, probeNS)
	if err != nil {
		t.Fatalf("second cleanup: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("second cleanup deleted %d objects, want 0", deleted)
	}
}

func TestCleanupActiveProbes_EmptyCluster(t *testing.T) {
	c := legacyTestClient(t, nil)
	deleted, err := controller.CleanupActiveProbes(context.Background(), logr.Discard(), c, c, probeNS)
	if err != nil || deleted != 0 {
		t.Fatalf("got deleted=%d err=%v, want 0, nil", deleted, err)
	}
}

func TestCleanupActiveProbes_RefusesEmptyNamespace(t *testing.T) {
	fx := newActiveProbeFixture()
	c := legacyTestClient(t, fx.probes)
	_, err := controller.CleanupActiveProbes(context.Background(), logr.Discard(), c, c, "")
	if err == nil {
		t.Fatal("expected an error for an empty probe namespace")
	}
	for _, obj := range fx.probes {
		if obj.GetNamespace() == "" {
			continue
		}
		if exists, _ := objectExists(t, c, obj); !exists {
			t.Errorf("%T %s deleted without a probe namespace", obj, client.ObjectKeyFromObject(obj))
		}
	}
}

func TestRunActiveProbeCleanup_SweepsAgain(t *testing.T) {
	var lists atomic.Int32
	c := legacyTestClientWith(t, nil, ctrlinterceptor.Funcs{
		List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			lists.Add(1)
			return cl.List(ctx, list, opts...)
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		controller.RunActiveProbeCleanup(ctx, logr.Discard(), c, c, probeNS, 10*time.Millisecond)
	}()
	defer func() { cancel(); wg.Wait() }()

	// Wait for the first sweep (one List per kind) to finish.
	for wait := time.Now().Add(5 * time.Second); lists.Load() < 4; {
		if time.Now().After(wait) {
			t.Fatal("the first sweep did not run")
		}
		time.Sleep(time.Millisecond)
	}

	// An object re-created after the first sweep, as the previous controller
	// Pod may do during a rollout.
	late := &v1alpha1.StorageClassAvailability{ObjectMeta: metav1.ObjectMeta{Name: "late"}}
	if err := c.Create(context.Background(), late); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if exists, _ := objectExists(t, c, late); !exists {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("object re-created after the first sweep was not removed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// recordingManager records what is registered with the manager.
type recordingManager struct {
	manager.Manager
	added []manager.Runnable
}

func (m *recordingManager) Add(r manager.Runnable) error {
	m.added = append(m.added, r)
	return nil
}

func newRecordingManager(t *testing.T) *recordingManager {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	// The manager is never started, so the API server is never contacted.
	mgr, err := manager.New(&rest.Config{Host: "https://127.0.0.1:1"}, manager.Options{
		Scheme:     scheme,
		Metrics:    server.Options{BindAddress: "0"},
		Controller: ctrlconfig.Controller{SkipNameValidation: ptr.To(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &recordingManager{Manager: mgr}
}

func TestAddActiveProbesToManager(t *testing.T) {
	opts := controller.ActiveProbeOptions{
		ProbeInterval:          time.Minute,
		MaxProbeDuration:       time.Minute,
		ProbeImage:             "probe:latest",
		ProbeNamespace:         probeNS,
		ProbePVCPendingTimeout: time.Minute,
	}

	t.Run("disabled registers only the cleanup", func(t *testing.T) {
		mgr := newRecordingManager(t)
		if err := controller.AddActiveProbesToManager(mgr, false, opts); err != nil {
			t.Fatal(err)
		}
		if len(mgr.added) != 1 {
			t.Fatalf("registered %d runnables, want 1", len(mgr.added))
		}
		if _, ok := mgr.added[0].(manager.RunnableFunc); !ok {
			t.Fatalf("registered %T, want the cleanup RunnableFunc", mgr.added[0])
		}
	})

	t.Run("enabled registers the three reconcilers and no cleanup", func(t *testing.T) {
		mgr := newRecordingManager(t)
		if err := controller.AddActiveProbesToManager(mgr, true, opts); err != nil {
			t.Fatal(err)
		}
		if len(mgr.added) != 3 {
			t.Fatalf("registered %d runnables, want 3", len(mgr.added))
		}
		for _, r := range mgr.added {
			if _, ok := r.(manager.RunnableFunc); ok {
				t.Fatal("the cleanup is registered while the active checks are enabled")
			}
		}
	})
}
