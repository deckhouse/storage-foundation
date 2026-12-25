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

package dataexport

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
)

// A DataExport created again under the same name has the same generated names, so it can meet the objects of
// the previous one while they are being deleted, and the cache can show them as healthy after that.

const previousExportPVCUID = types.UID("previous-export-pvc")

func previousExportPVC(names common.Names) *corev1.PersistentVolumeClaim {
	mode := corev1.PersistentVolumeFilesystem
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: names.ExportPVCName, Namespace: createTestConfig().ControllerNamespace, UID: previousExportPVCUID,
		},
		Spec:   corev1.PersistentVolumeClaimSpec{VolumeName: sharedPVName, VolumeMode: &mode},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
}

func terminatingExportPVC(names common.Names, phase corev1.PersistentVolumeClaimPhase) *corev1.PersistentVolumeClaim {
	pvc := previousExportPVC(names)
	now := metav1.Now()
	pvc.DeletionTimestamp = &now
	pvc.Finalizers = []string{"kubernetes.io/pvc-protection"}
	pvc.Status.Phase = phase
	return pvc
}

// newStaleCacheReconciler returns a reconciler whose cache still shows the given objects, whatever the API has.
func newStaleCacheReconciler(t *testing.T, stale []client.Object, objs ...client.Object) *DataexportReconciler {
	t.Helper()
	scheme := setupTestScheme()
	require.NoError(t, storagev1.AddToScheme(scheme))
	api := newFakeClientWithStatus(t, scheme, objs...).(client.WithWatch)
	old := newFakeClientWithStatus(t, scheme, stale...)
	cached := interceptor.NewClient(api, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := old.Get(ctx, key, obj); err == nil {
				return nil
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	return createTestReconciler(cached, api, createTestConfig())
}

func TestReconcile_PreviousExportPVCTerminating(t *testing.T) {
	names := sharedExportNames(holderExportName)
	for name, tt := range map[string]struct {
		phase corev1.PersistentVolumeClaimPhase
		stale []client.Object
	}{
		"bound":                         {phase: corev1.ClaimBound},
		"lost, its PV was returned":     {phase: corev1.ClaimLost},
		"the cache shows it as healthy": {phase: corev1.ClaimLost, stale: []client.Object{previousExportPVC(names)}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r := newStaleCacheReconciler(t, tt.stale,
				sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV(), terminatingExportPVC(names, tt.phase))
			pvcBefore, pvBefore := getSharedVolume(t, r)
			key := types.NamespacedName{Namespace: dataExportNamespace, Name: holderExportName}

			// An export that takes the PVC for its own goes on to wait for a Deployment.
			tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			result, err := r.Reconcile(tctx, ctrl.Request{NamespacedName: key})

			require.NoError(t, err)
			assert.Equal(t, previousExportRequeueInterval, result.RequeueAfter)
			pvc, pv := getSharedVolume(t, r)
			assert.Equal(t, pvcBefore, pvc, "the user PVC must not be touched")
			assert.Equal(t, pvBefore, pv, "the PV must not be bound to a PVC that is being deleted")
			deployments := &appsv1.DeploymentList{}
			require.NoError(t, r.Reader.List(ctx, deployments))
			assert.Empty(t, deployments.Items)

			de := &dev1alpha1.DataExport{}
			require.NoError(t, r.Client.Get(ctx, key, de))
			ready := meta.FindStatusCondition(de.Status.Conditions, string(common.ConditionReady))
			require.NotNil(t, ready)
			assert.Equal(t, string(common.ReasonPending), ready.Reason)
			assert.Contains(t, ready.Message, names.ExportPVCName)
		})
	}
}

func TestReconcile_PreviousDeploymentTerminating(t *testing.T) {
	names := sharedExportNames(holderExportName)
	now := metav1.Now()
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: names.DeployName, Namespace: createTestConfig().ControllerNamespace,
			DeletionTimestamp: &now, Finalizers: []string{metav1.FinalizerDeleteDependents},
		},
		Spec: appsv1.DeploymentSpec{Replicas: common.Int32Ptr(1)},
	}
	r := newStaleCacheReconciler(t, nil, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV(), deployment)
	pvcBefore, pvBefore := getSharedVolume(t, r)

	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: dataExportNamespace, Name: holderExportName}})

	require.NoError(t, err)
	assert.Equal(t, previousExportRequeueInterval, result.RequeueAfter)
	pvc, pv := getSharedVolume(t, r)
	assert.Equal(t, pvcBefore, pvc, "the user PVC must not be touched")
	assert.Equal(t, pvBefore, pv, "the volume must stay with its user while the export only waits")
	exportPVCKey := types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: names.ExportPVCName}
	assert.True(t, apierrors.IsNotFound(r.Reader.Get(context.Background(), exportPVCKey, &corev1.PersistentVolumeClaim{})))
}

func TestValidateExportPVC_CacheShowsDeletedPVC(t *testing.T) {
	names := sharedExportNames(holderExportName)
	r := newStaleCacheReconciler(t, []client.Object{previousExportPVC(names)})

	pvc, err := r.validateExportPVC(context.Background(), sharedExport(holderExportName), names.ExportPVCName)

	require.NoError(t, err)
	assert.Nil(t, pvc, "the export needs a PVC of its own")
}

func TestValidateExportDeploy_PreviousDeployment(t *testing.T) {
	names := sharedExportNames(holderExportName)
	previous := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: names.DeployName, Namespace: createTestConfig().ControllerNamespace},
		Spec:       appsv1.DeploymentSpec{Replicas: common.Int32Ptr(1)},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	t.Run("deleted, but still in the cache", func(t *testing.T) {
		r := newStaleCacheReconciler(t, []client.Object{previous})
		deploy, err := r.validateExportDeploy(ctx, sharedExport(holderExportName), names.DeployName)
		require.NoError(t, err)
		assert.Nil(t, deploy)
	})
	t.Run("being deleted", func(t *testing.T) {
		terminating := previous.DeepCopy()
		now := metav1.Now()
		terminating.DeletionTimestamp = &now
		terminating.Finalizers = []string{metav1.FinalizerDeleteDependents}
		r := newStaleCacheReconciler(t, nil, terminating)
		_, err := r.validateExportDeploy(ctx, sharedExport(holderExportName), names.DeployName)
		require.ErrorIs(t, err, errPreviousExportTerminating)
	})
}

// TestEnsureExportPVReady_ClaimRefOfPreviousPVC covers a PV that names the export PVC, but the previous one: it
// is not ready for this export, and its temporary Retain must not be recorded as the original policy.
func TestEnsureExportPVReady_ClaimRefOfPreviousPVC(t *testing.T) {
	ctx := context.Background()
	names := sharedExportNames(holderExportName)
	r := newSharedReconciler(t, sharedUserPVC(sharedPVName), freeSharedPV())
	takeOver(t, r, holderExportName)
	_, pv := getSharedVolume(t, r)
	exportPVC := previousExportPVC(names)
	exportPVC.UID = "new-export-pvc"

	require.NoError(t, r.ensureExportPVReady(ctx, pv, exportPVC, names, sharedExport(holderExportName), testUserPVCName))

	_, pv = getSharedVolume(t, r)
	assert.Equal(t, exportPVC.UID, pv.Spec.ClaimRef.UID)
	assert.Equal(t, corev1.PersistentVolumeReclaimRetain, pv.Spec.PersistentVolumeReclaimPolicy)
	assert.Equal(t, string(corev1.PersistentVolumeReclaimDelete), pv.Annotations[dev1alpha1.AnnotationOriginalReclaimPolicyKey])
}

func TestGetExportPVCFromSnapshot_PreviousExportTerminating(t *testing.T) {
	de := newSnapshotDataExport("snapshot.storage.k8s.io", "VolumeSnapshot", "leaf1")
	names := common.NewNamesFromShort(dev1alpha1.KindSnapshotShort, "leaf1", de.Namespace, de.Name)
	leaf := newSnapshotLeaf("content1")
	content := newSnapshotContent("content1", "test-ns", artifactKindPersistentVolume, "pv1", "Filesystem")
	now := metav1.Now()

	t.Run("export PVC", func(t *testing.T) {
		exportPVC := terminatingExportPVC(names, corev1.ClaimBound)
		exportPVC.Namespace = testControllerNamespace
		r := newResolverReconciler(leaf.DeepCopy(), content.DeepCopy())
		r.Client = newFakeClientWithStatus(t, setupTestScheme())
		r.Reader = newFakeClientWithStatus(t, setupTestScheme(), exportPVC)
		serveVolumeRestoreRequestStatus(r, sourceVerified(metav1.ConditionTrue, 2))

		got, err := r.getExportPVCFromSnapshot(context.Background(), de, names)
		require.ErrorIs(t, err, errPreviousExportTerminating)
		assert.Nil(t, got)
	})
	t.Run("VolumeRestoreRequest", func(t *testing.T) {
		r := newResolverReconciler(leaf.DeepCopy(), content.DeepCopy())
		vrr := &unstructured.Unstructured{}
		vrr.SetGroupVersionKind(volumeRestoreRequestGVR.GroupVersion().WithKind(volumeRestoreRequestKind))
		vrr.SetNamespace(testControllerNamespace)
		vrr.SetName(volumeRestoreRequestName(names))
		vrr.SetDeletionTimestamp(&now)
		vrr.SetFinalizers([]string{"example.com/hold"})
		_, err := r.Dynamic.Resource(volumeRestoreRequestGVR).Namespace(testControllerNamespace).
			Create(context.Background(), vrr, metav1.CreateOptions{})
		require.NoError(t, err)

		_, err = r.getExportPVCFromSnapshot(context.Background(), de, names)
		require.ErrorIs(t, err, errPreviousExportTerminating)
	})
}
