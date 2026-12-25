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
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
)

const (
	sharedPVName      = "shared-pv"
	holderExportName  = "holder"
	waitingExportName = "waiting"
)

func sharedExportNames(name string) common.Names {
	return common.NewNames(dev1alpha1.KindPVC, testUserPVCName, dataExportNamespace, name)
}

// sharedExport is a DataExport of the shared user PVC that has been through its first reconcile.
func sharedExport(name string) *dev1alpha1.DataExport {
	de := createDataExport(dev1alpha1.DataExportSpec{
		TTL:       "1h",
		TargetRef: dev1alpha1.DataExportTargetRefSpec{Kind: dev1alpha1.KindPVC, Name: testUserPVCName},
	})
	de.Name = name
	de.Finalizers = []string{dev1alpha1.StorageManagerFinalizerName}
	de.Status.Conditions = []metav1.Condition{{
		Type: string(common.ConditionReady), Status: metav1.ConditionFalse,
		Reason: string(common.ReasonPending), LastTransitionTime: metav1.Now(),
	}}
	return de
}

func sharedUserPVC(volumeName string) *corev1.PersistentVolumeClaim {
	mode := corev1.PersistentVolumeFilesystem
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: testUserPVCName, Namespace: dataExportNamespace, UID: "user-pvc-uid",
			Annotations: map[string]string{"example.com/keep": "true"},
		},
		Spec:   corev1.PersistentVolumeClaimSpec{VolumeName: volumeName, VolumeMode: &mode},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending},
	}
	if volumeName != "" {
		pvc.Status.Phase = corev1.ClaimBound
		pvc.Annotations[annBindCompleted] = "yes"
	}
	return pvc
}

// freeSharedPV is the PV as its user has it: bound to the user PVC, with the reclaim policy Delete.
func freeSharedPV() *corev1.PersistentVolume {
	pv := createTestPV(sharedPVName, nil, nil)
	pv.Spec.ClaimRef = &corev1.ObjectReference{Namespace: dataExportNamespace, Name: testUserPVCName, UID: "user-pvc-uid"}
	pv.Status.Phase = corev1.VolumeBound
	return pv
}

func newSharedReconciler(t *testing.T, objs ...client.Object) *DataexportReconciler {
	t.Helper()
	scheme := setupTestScheme()
	require.NoError(t, storagev1.AddToScheme(scheme))
	c := newFakeClientWithStatus(t, scheme, objs...)
	return createTestReconciler(c, c, createTestConfig())
}

// takeOver makes the named DataExport the holder of the shared PV through the code that does it in a
// reconcile: the export PVC, the marks on the user PVC and the patch of the PV.
func takeOver(t *testing.T, r *DataexportReconciler, name string) {
	t.Helper()
	ctx := context.Background()
	names := sharedExportNames(name)
	exportPVC, pv, err := r.getExportPVCFromUserPVC(ctx, dataExportNamespace, testUserPVCName, names.ExportPVCName, name)
	require.NoError(t, err)
	require.NoError(t, r.ensureExportPVReady(ctx, pv, exportPVC, names, sharedExport(name), testUserPVCName))
}

func reconcileExport(r *DataexportReconciler, name string) error {
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: dataExportNamespace, Name: name}})
	return err
}

// deleteExport deletes the DataExport as a user does and reconciles it, which must let the object go.
func deleteExport(t *testing.T, r *DataexportReconciler, name string) {
	t.Helper()
	key := types.NamespacedName{Namespace: dataExportNamespace, Name: name}
	de := &dev1alpha1.DataExport{}
	require.NoError(t, r.Client.Get(context.Background(), key, de))
	require.NoError(t, r.Client.Delete(context.Background(), de))
	require.NoError(t, reconcileExport(r, name))
	err := r.Client.Get(context.Background(), key, de)
	require.True(t, apierrors.IsNotFound(err), "DataExport %s must be gone, got err=%v finalizers=%v", name, err, de.Finalizers)
}

func getSharedVolume(t *testing.T, r *DataexportReconciler) (*corev1.PersistentVolumeClaim, *corev1.PersistentVolume) {
	t.Helper()
	pvc, pv := &corev1.PersistentVolumeClaim{}, &corev1.PersistentVolume{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{Namespace: dataExportNamespace, Name: testUserPVCName}, pvc))
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{Name: sharedPVName}, pv))
	return pvc, pv
}

func assertUserPVCReleased(t *testing.T, pvc *corev1.PersistentVolumeClaim) {
	t.Helper()
	assert.NotContains(t, pvc.Finalizers, dev1alpha1.StorageManagerFinalizerName)
	annotations := maps.Clone(pvc.Annotations)
	delete(annotations, annBindCompleted)
	assert.Equal(t, map[string]string{"example.com/keep": "true"}, annotations)
}

func assertVolumeReturned(t *testing.T, r *DataexportReconciler) {
	t.Helper()
	pvc, pv := getSharedVolume(t, r)
	assertUserPVCReleased(t, pvc)
	assertPVExportMetadataRemoved(t, pv)
	assert.NotContains(t, pv.Labels, dev1alpha1.LabelPVDataExporterInconsistent)
	assert.Equal(t, corev1.PersistentVolumeReclaimDelete, pv.Spec.PersistentVolumeReclaimPolicy)
	require.NotNil(t, pv.Spec.ClaimRef)
	assert.Equal(t, testUserPVCName, pv.Spec.ClaimRef.Name)
	assert.Equal(t, dataExportNamespace, pv.Spec.ClaimRef.Namespace)
}

func TestDeleteDataExport_UnboundPVC(t *testing.T) {
	pvc := sharedUserPVC("")
	pvc.Annotations[DataExportRequestAnnotationKey] = "true"
	r := newSharedReconciler(t, sharedExport(waitingExportName), pvc)

	deleteExport(t, r, waitingExportName)

	got := &corev1.PersistentVolumeClaim{}
	require.NoError(t, r.Client.Get(context.Background(), client.ObjectKeyFromObject(pvc), got))
	assertUserPVCReleased(t, got)
}

func TestDeleteDataExport_PVIsGone(t *testing.T) {
	pvc := sharedUserPVC(sharedPVName)
	pvc.Finalizers = []string{dev1alpha1.StorageManagerFinalizerName}
	pvc.Annotations[DataExportInProgressKey] = "true"
	r := newSharedReconciler(t, sharedExport(waitingExportName), pvc)

	deleteExport(t, r, waitingExportName)

	got := &corev1.PersistentVolumeClaim{}
	require.NoError(t, r.Client.Get(context.Background(), client.ObjectKeyFromObject(pvc), got))
	assertUserPVCReleased(t, got)
}

// TestDeleteDataExport_PVNotTakenOver covers a PV without export metadata next to a marked user PVC. That is
// both an export that never got to the PV and one whose cleanup was interrupted after the PV was returned.
func TestDeleteDataExport_PVNotTakenOver(t *testing.T) {
	pvc := sharedUserPVC(sharedPVName)
	pvc.Finalizers = []string{dev1alpha1.StorageManagerFinalizerName}
	pvc.Annotations[DataExportInProgressKey] = "true"
	pvc.Annotations[DataExportRequestAnnotationKey] = "true"
	r := newSharedReconciler(t, sharedExport(waitingExportName), pvc, freeSharedPV())

	deleteExport(t, r, waitingExportName)

	assertVolumeReturned(t, r)
}

func TestDeleteDataExport_WaitingBeforeHolder(t *testing.T) {
	r := newSharedReconciler(t, sharedExport(holderExportName), sharedExport(waitingExportName), sharedUserPVC(sharedPVName), freeSharedPV())
	takeOver(t, r, holderExportName)
	pvcBefore, pvBefore := getSharedVolume(t, r)
	require.Contains(t, pvcBefore.Finalizers, dev1alpha1.StorageManagerFinalizerName)
	require.Equal(t, corev1.PersistentVolumeReclaimRetain, pvBefore.Spec.PersistentVolumeReclaimPolicy)

	deleteExport(t, r, waitingExportName)

	pvc, pv := getSharedVolume(t, r)
	assert.Equal(t, pvcBefore, pvc, "the user PVC belongs to the holder")
	assert.Equal(t, pvBefore, pv, "the PV belongs to the holder")

	deleteExport(t, r, holderExportName)
	assertVolumeReturned(t, r)
}

func TestDeleteDataExport_HolderBeforeWaiting(t *testing.T) {
	r := newSharedReconciler(t, sharedExport(holderExportName), sharedExport(waitingExportName), sharedUserPVC(sharedPVName), freeSharedPV())
	takeOver(t, r, holderExportName)

	deleteExport(t, r, holderExportName)
	assertVolumeReturned(t, r)

	// The volume is free again, so the waiting export takes it, and its deletion returns it.
	takeOver(t, r, waitingExportName)
	_, pv := getSharedVolume(t, r)
	require.Equal(t, waitingExportName, pv.Annotations[dev1alpha1.AnnotationStorageManagerNameKey])

	deleteExport(t, r, waitingExportName)
	assertVolumeReturned(t, r)
}

// TestReconcile_LostRaceForPV covers two DataExports that both created an export PVC before either took the
// PV. The loser must not take the PV from the holder on its next reconcile.
func TestReconcile_LostRaceForPV(t *testing.T) {
	r := newSharedReconciler(t, sharedExport(holderExportName), sharedExport(waitingExportName), sharedUserPVC(sharedPVName), freeSharedPV())
	names := sharedExportNames(waitingExportName)
	_, _, err := r.getExportPVCFromUserPVC(context.Background(), dataExportNamespace, testUserPVCName, names.ExportPVCName, waitingExportName)
	require.NoError(t, err)
	takeOver(t, r, holderExportName)
	pvcBefore, pvBefore := getSharedVolume(t, r)

	require.NoError(t, reconcileExport(r, waitingExportName))

	pvc, pv := getSharedVolume(t, r)
	assert.Equal(t, pvcBefore, pvc)
	assert.Equal(t, pvBefore, pv)
	exportPVCKey := types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: names.ExportPVCName}
	assert.True(t, apierrors.IsNotFound(r.Client.Get(context.Background(), exportPVCKey, &corev1.PersistentVolumeClaim{})),
		"the export PVC of the loser must be deleted, so that the next attempt validates the user PVC again")
	de := &dev1alpha1.DataExport{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{Namespace: dataExportNamespace, Name: waitingExportName}, de))
	ready := meta.FindStatusCondition(de.Status.Conditions, string(common.ConditionReady))
	require.NotNil(t, ready)
	assert.Equal(t, string(common.ReasonPVConflict), ready.Reason)
}

// TestReconcile_PVCHeldByAnotherExport covers a DataExport created after another one took the volume. The user
// PVC is Lost by then, and the reason must name the other export and not the state of the PVC.
func TestReconcile_PVCHeldByAnotherExport(t *testing.T) {
	r := newSharedReconciler(t, sharedExport(holderExportName), sharedExport(waitingExportName), sharedUserPVC(sharedPVName), freeSharedPV())
	takeOver(t, r, holderExportName)
	pvc, _ := getSharedVolume(t, r)
	pvc.Status.Phase = corev1.ClaimLost
	require.NoError(t, r.Client.Status().Update(context.Background(), pvc))

	key := types.NamespacedName{Namespace: dataExportNamespace, Name: waitingExportName}
	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})

	require.NoError(t, err)
	assert.Equal(t, 10*time.Second, result.RequeueAfter, "the volume may become free at any moment")
	de := &dev1alpha1.DataExport{}
	require.NoError(t, r.Client.Get(context.Background(), key, de))
	ready := meta.FindStatusCondition(de.Status.Conditions, string(common.ConditionReady))
	require.NotNil(t, ready)
	assert.Equal(t, string(common.ReasonPVConflict), ready.Reason)
	assert.Contains(t, ready.Message, holderExportName)
}

// TestDeleteDataExport_ConcurrentTakeover starts the takeover by one DataExport at the moment another one,
// which is being deleted, reads the still free PV. The deletion must not strip the marks the takeover puts
// on the user PVC.
func TestDeleteDataExport_ConcurrentTakeover(t *testing.T) {
	ctx := context.Background()
	names := sharedExportNames(holderExportName)
	var r *DataexportReconciler
	var once sync.Once
	taken := make(chan error, 1)
	c := fake.NewClientBuilder().WithScheme(setupTestScheme()).
		WithObjects(sharedExport(holderExportName), sharedExport(waitingExportName), sharedUserPVC(sharedPVName), freeSharedPV()).
		WithStatusSubresource(&dev1alpha1.DataExport{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				err := c.Get(ctx, key, obj, opts...)
				if _, isPV := obj.(*corev1.PersistentVolume); isPV {
					once.Do(func() {
						done := make(chan struct{})
						go func() {
							defer close(done)
							pv, exportPVC := &corev1.PersistentVolume{}, &corev1.PersistentVolumeClaim{}
							if err := c.Get(ctx, key, pv); err != nil {
								taken <- err
								return
							}
							if err := c.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: names.ExportPVCName}, exportPVC); err != nil {
								taken <- err
								return
							}
							taken <- r.ensureExportPVReady(ctx, pv, exportPVC, names, sharedExport(holderExportName), testUserPVCName)
						}()
						// Unserialized, the takeover finishes here; serialized, it waits for the deletion.
						select {
						case <-done:
						case <-time.After(300 * time.Millisecond):
						}
					})
				}
				return err
			},
		}).Build()
	r = createTestReconciler(c, c, createTestConfig())
	require.NoError(t, c.Create(ctx, &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: r.Config.ControllerNamespace, Name: names.ExportPVCName},
		Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: sharedPVName},
	}))

	deleteExport(t, r, waitingExportName)
	require.NoError(t, <-taken)

	pvc, pv := getSharedVolume(t, r)
	assert.Equal(t, holderExportName, pv.Annotations[dev1alpha1.AnnotationStorageManagerNameKey])
	assert.Equal(t, "true", pvc.Annotations[DataExportInProgressKey])
	assert.Contains(t, pvc.Finalizers, dev1alpha1.StorageManagerFinalizerName)
}

// TestDeleteDataExport_DamagedOwnerMetadata covers a PV that lost or got wrong one of the two annotations
// naming its holder. The hash of the holder, which the PV carries as well, still tells the exports apart.
func TestDeleteDataExport_DamagedOwnerMetadata(t *testing.T) {
	damages := map[string]func(annotations map[string]string){
		"no name":                    func(a map[string]string) { delete(a, dev1alpha1.AnnotationStorageManagerNameKey) },
		"no namespace":               func(a map[string]string) { delete(a, dev1alpha1.AnnotationStorageManagerNamespaceKey) },
		"wrong name":                 func(a map[string]string) { a[dev1alpha1.AnnotationStorageManagerNameKey] = "damaged" },
		"wrong namespace":            func(a map[string]string) { a[dev1alpha1.AnnotationStorageManagerNamespaceKey] = "damaged" },
		"name of the waiting export": func(a map[string]string) { a[dev1alpha1.AnnotationStorageManagerNameKey] = waitingExportName },
		"wrong hash":                 func(a map[string]string) { a[dev1alpha1.AnnotationPVHashSuffixKey] = "damaged" },
	}
	for name, damage := range damages {
		t.Run(name, func(t *testing.T) {
			r := newSharedReconciler(t, sharedExport(holderExportName), sharedExport(waitingExportName), sharedUserPVC(sharedPVName), freeSharedPV())
			ctx := context.Background()
			waitingNames := sharedExportNames(waitingExportName)
			waitingPVC, _, err := r.getExportPVCFromUserPVC(ctx, dataExportNamespace, testUserPVCName, waitingNames.ExportPVCName, waitingExportName)
			require.NoError(t, err)
			takeOver(t, r, holderExportName)
			_, pv := getSharedVolume(t, r)
			damage(pv.Annotations)
			require.NoError(t, r.Client.Update(ctx, pv))
			pvcBefore, pvBefore := getSharedVolume(t, r)

			err = r.ensureExportPVReady(ctx, pvBefore.DeepCopy(), waitingPVC, waitingNames, sharedExport(waitingExportName), testUserPVCName)
			require.ErrorIs(t, err, ErrPVConflict)
			deleteExport(t, r, waitingExportName)

			pvc, pv := getSharedVolume(t, r)
			assert.Equal(t, pvcBefore, pvc, "the user PVC belongs to the holder")
			assert.Equal(t, pvBefore, pv, "the PV belongs to the holder")

			deleteExport(t, r, holderExportName)
			assertVolumeReturned(t, r)
		})
	}
}
