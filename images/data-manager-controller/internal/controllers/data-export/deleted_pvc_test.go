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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
)

// The user may delete the PVC while it is being exported. The finalizer of the module keeps the PVC until the
// export ends, and then the volume must get the fate its reclaim policy gives it.

func setOriginalPolicy(pv *corev1.PersistentVolume, policy corev1.PersistentVolumeReclaimPolicy) *corev1.PersistentVolume {
	pv.Spec.PersistentVolumeReclaimPolicy = policy
	return pv
}

func getPV(t *testing.T, r *DataexportReconciler) *corev1.PersistentVolume {
	t.Helper()
	pv := &corev1.PersistentVolume{}
	require.NoError(t, r.Reader.Get(context.Background(), types.NamespacedName{Name: sharedPVName}, pv))
	return pv
}

// deleteUserPVC deletes the PVC the way its user does: it stays while it has finalizers.
func deleteUserPVC(t *testing.T, r *DataexportReconciler) {
	t.Helper()
	pvc := &corev1.PersistentVolumeClaim{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{Namespace: dataExportNamespace, Name: testUserPVCName}, pvc))
	require.NoError(t, r.Client.Delete(context.Background(), pvc))
}

// loseUserPVC removes the PVC although the export still holds it, as removing its finalizers by hand does.
func loseUserPVC(t *testing.T, r *DataexportReconciler) {
	t.Helper()
	pvc := &corev1.PersistentVolumeClaim{}
	key := types.NamespacedName{Namespace: dataExportNamespace, Name: testUserPVCName}
	require.NoError(t, r.Client.Get(context.Background(), key, pvc))
	pvc.Finalizers = nil
	require.NoError(t, r.Client.Update(context.Background(), pvc))
	require.NoError(t, r.Client.Delete(context.Background(), pvc))
}

func assertClaimRefToUserPVC(t *testing.T, pv *corev1.PersistentVolume) {
	t.Helper()
	require.NotNil(t, pv.Spec.ClaimRef)
	assert.Equal(t, dataExportNamespace, pv.Spec.ClaimRef.Namespace)
	assert.Equal(t, testUserPVCName, pv.Spec.ClaimRef.Name)
	assert.Equal(t, types.UID("user-pvc-uid"), pv.Spec.ClaimRef.UID)
}

func TestDeleteDataExport_UserPVCDeleted(t *testing.T) {
	for _, policy := range []corev1.PersistentVolumeReclaimPolicy{corev1.PersistentVolumeReclaimDelete, corev1.PersistentVolumeReclaimRetain} {
		for name, remove := range map[string]func(*testing.T, *DataexportReconciler){"terminating": deleteUserPVC, "gone": loseUserPVC} {
			t.Run(string(policy)+"/"+name, func(t *testing.T) {
				r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), setOriginalPolicy(freeSharedPV(), policy))
				takeOver(t, r, holderExportName)
				remove(t, r)

				deleteExport(t, r, holderExportName)

				err := r.Client.Get(context.Background(), types.NamespacedName{Namespace: dataExportNamespace, Name: testUserPVCName}, &corev1.PersistentVolumeClaim{})
				assert.True(t, apierrors.IsNotFound(err), "the export must let the deleted PVC go")
				pv := getPV(t, r)
				assert.Equal(t, policy, pv.Spec.PersistentVolumeReclaimPolicy)
				assertPVExportMetadataRemoved(t, pv)
				assert.NotContains(t, pv.Annotations, dev1alpha1.AnnotationUserPVCUIDKey)
				if policy == corev1.PersistentVolumeReclaimDelete {
					assertClaimRefToUserPVC(t, pv)
				}
			})
		}
	}
}

// TestDeleteDataExport_PVConflicts fails each write of the PV in turn. Whatever fails, the PV must have its
// policy back before the PVC disappears, and a later reconcile must finish the job.
func TestDeleteDataExport_PVConflicts(t *testing.T) {
	for failFrom := 1; failFrom <= 2; failFrom++ {
		r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV())
		takeOver(t, r, holderExportName)
		deleteUserPVC(t, r)
		api := r.Client
		patches := 0
		r.Client = interceptor.NewClient(api.(client.WithWatch), interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, isPV := obj.(*corev1.PersistentVolume); isPV {
					if patches++; patches >= failFrom {
						return apierrors.NewConflict(schema.GroupResource{Resource: "persistentvolumes"}, obj.GetName(), nil)
					}
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		key := types.NamespacedName{Namespace: dataExportNamespace, Name: holderExportName}
		de := &dev1alpha1.DataExport{}
		require.NoError(t, api.Get(context.Background(), key, de))
		require.NoError(t, api.Delete(context.Background(), de))

		require.Error(t, reconcileExport(r, holderExportName), "conflict from write %d", failFrom)

		pvcErr := api.Get(context.Background(), types.NamespacedName{Namespace: dataExportNamespace, Name: testUserPVCName}, &corev1.PersistentVolumeClaim{})
		if apierrors.IsNotFound(pvcErr) {
			assert.Equal(t, corev1.PersistentVolumeReclaimDelete, getPV(t, r).Spec.PersistentVolumeReclaimPolicy)
		} else {
			require.NoError(t, pvcErr)
			assert.Equal(t, corev1.PersistentVolumeReclaimRetain, getPV(t, r).Spec.PersistentVolumeReclaimPolicy)
		}
		require.NoError(t, api.Get(context.Background(), key, de), "the DataExport must stay until its volume is returned")

		r.Client = api
		require.NoError(t, reconcileExport(r, holderExportName))
		pv := getPV(t, r)
		assert.Equal(t, corev1.PersistentVolumeReclaimDelete, pv.Spec.PersistentVolumeReclaimPolicy)
		assertPVExportMetadataRemoved(t, pv)
		assertClaimRefToUserPVC(t, pv)
		assert.True(t, apierrors.IsNotFound(api.Get(context.Background(), key, de)))
	}
}

// TestDeleteDataExport_AnotherPVCOfSameName covers a PVC the user created after the exported one was gone.
func TestDeleteDataExport_AnotherPVCOfSameName(t *testing.T) {
	for name, volume := range map[string]string{"without a volume": "", "with a volume of its own": "another-pv", "asking for the old volume": sharedPVName} {
		t.Run(name, func(t *testing.T) {
			another := createTestPV("another-pv", nil, nil)
			another.Spec.ClaimRef = &corev1.ObjectReference{Namespace: dataExportNamespace, Name: testUserPVCName, UID: "another-uid"}
			r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV(), another)
			takeOver(t, r, holderExportName)
			loseUserPVC(t, r)
			pvc := sharedUserPVC(volume)
			pvc.UID = "another-uid"
			require.NoError(t, r.Client.Create(context.Background(), pvc))

			deleteExport(t, r, holderExportName)

			got := &corev1.PersistentVolumeClaim{}
			require.NoError(t, r.Client.Get(context.Background(), client.ObjectKeyFromObject(pvc), got))
			assert.Equal(t, pvc.Spec, got.Spec)
			pv := getPV(t, r)
			assertClaimRefToUserPVC(t, pv)
			assert.Equal(t, corev1.PersistentVolumeReclaimDelete, pv.Spec.PersistentVolumeReclaimPolicy)
			gotAnother := &corev1.PersistentVolume{}
			require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{Name: "another-pv"}, gotAnother))
			assert.Equal(t, types.UID("another-uid"), gotAnother.Spec.ClaimRef.UID)
		})
	}
}

// TestReleaseVolume_NoProof covers everything that leaves a doubt about whose volume it is. Restoring Delete
// would delete the volume, so the PV must not change.
func TestReleaseVolume_NoProof(t *testing.T) {
	doubts := map[string]func(pv *corev1.PersistentVolume){
		"no UID recorded, as left by an older version": func(pv *corev1.PersistentVolume) {
			delete(pv.Annotations, dev1alpha1.AnnotationUserPVCUIDKey)
			pv.Spec.ClaimRef = &corev1.ObjectReference{Namespace: dataExportNamespace, Name: testUserPVCName, UID: "user-pvc-uid"}
		},
		"claimRef of another PVC": func(pv *corev1.PersistentVolume) {
			pv.Spec.ClaimRef = &corev1.ObjectReference{Namespace: "other-ns", Name: "other", UID: "other"}
		},
		"claimRef with another UID": func(pv *corev1.PersistentVolume) {
			pv.Spec.ClaimRef = &corev1.ObjectReference{Namespace: dataExportNamespace, Name: testUserPVCName, UID: "other"}
		},
		"no claimRef": func(pv *corev1.PersistentVolume) { pv.Spec.ClaimRef = nil },
	}
	for name, spoil := range doubts {
		for _, orphan := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV())
				takeOver(t, r, holderExportName)
				loseUserPVC(t, r)
				pv := getPV(t, r)
				spoil(pv)
				require.NoError(t, r.Client.Update(context.Background(), pv))
				before := getPV(t, r)

				if orphan {
					de := sharedExport(holderExportName)
					de.Finalizers = nil
					require.NoError(t, r.Client.Update(context.Background(), withVersionOf(t, r, de)))
					require.NoError(t, r.Client.Delete(context.Background(), de))
					require.NoError(t, reconcileExport(r, holderExportName))
				} else {
					deleteExport(t, r, holderExportName)
				}

				assert.Equal(t, before, getPV(t, r))
			})
		}
	}
}

func withVersionOf(t *testing.T, r *DataexportReconciler, de *dev1alpha1.DataExport) *dev1alpha1.DataExport {
	t.Helper()
	current := &dev1alpha1.DataExport{}
	require.NoError(t, r.Client.Get(context.Background(), client.ObjectKeyFromObject(de), current))
	de.ResourceVersion = current.ResourceVersion
	return de
}

// TestDeleteDataExport_LeavesVolumeOfAnotherExport covers a PV without a PVC that another DataExport holds.
func TestDeleteDataExport_LeavesVolumeOfAnotherExport(t *testing.T) {
	r := newSharedReconciler(t, sharedExport(holderExportName), sharedExport(waitingExportName), sharedUserPVC(sharedPVName), freeSharedPV())
	takeOver(t, r, holderExportName)
	loseUserPVC(t, r)
	before := getPV(t, r)

	deleteExport(t, r, waitingExportName)

	assert.Equal(t, before, getPV(t, r))
}

// TestRemoveOrphanResources_UserPVCDeleted covers a DataExport that disappeared before its volume was returned.
func TestRemoveOrphanResources_UserPVCDeleted(t *testing.T) {
	r := newSharedReconciler(t, sharedUserPVC(sharedPVName), freeSharedPV())
	takeOver(t, r, holderExportName)
	deleteUserPVC(t, r)

	require.NoError(t, reconcileExport(r, holderExportName))

	pv := getPV(t, r)
	assertClaimRefToUserPVC(t, pv)
	assert.Equal(t, corev1.PersistentVolumeReclaimDelete, pv.Spec.PersistentVolumeReclaimPolicy)
	assertPVExportMetadataRemoved(t, pv)
}

// TestDeleteDataExport_VirtualDiskDeleted covers a VirtualDisk deleted during its export together with its PVC:
// the PVC cannot be found through the disk any more.
func TestDeleteDataExport_VirtualDiskDeleted(t *testing.T) {
	names := common.NewNames(dev1alpha1.KindVirtualDisk, testUserVirtualDiskName, dataExportNamespace, holderExportName)
	de := sharedExport(holderExportName)
	de.Spec.TargetRef = dev1alpha1.DataExportTargetRefSpec{Group: virtualDisksGroup, Kind: virtualDiskKind, Name: testUserVirtualDiskName}
	c := newFakeClientWithStatus(t, setupTestSchemeWithVirtualization(t), de, sharedUserPVC(sharedPVName), freeSharedPV())
	r := createTestReconciler(c, c, createTestConfig())
	exportPVC := previousExportPVC(names)
	require.NoError(t, r.Client.Create(context.Background(), exportPVC))
	require.NoError(t, r.ensureExportPVReady(context.Background(), getPV(t, r), exportPVC, names, de, testUserPVCName))
	deleteUserPVC(t, r)

	deleteExport(t, r, holderExportName)

	pv := getPV(t, r)
	assertClaimRefToUserPVC(t, pv)
	assert.Equal(t, corev1.PersistentVolumeReclaimDelete, pv.Spec.PersistentVolumeReclaimPolicy)
	assertPVExportMetadataRemoved(t, pv)
}

func deleteExportObject(t *testing.T, r *DataexportReconciler, name string) {
	t.Helper()
	de := &dev1alpha1.DataExport{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{Namespace: dataExportNamespace, Name: name}, de))
	require.NoError(t, r.Client.Delete(context.Background(), de))
}

func setPVPhase(t *testing.T, r *DataexportReconciler, phase corev1.PersistentVolumePhase) {
	t.Helper()
	pv := getPV(t, r)
	pv.Status.Phase = phase
	require.NoError(t, r.Client.Status().Update(context.Background(), pv))
}

// TestDeleteDataExport_ReleasedPVOfLivePVC covers a PV that became Released when the export PVC disappeared.
// external-provisioner deletes the volume of a Released PV with the policy Delete, so the PV must keep Retain
// until Kubernetes has bound it to the user PVC again.
func TestDeleteDataExport_ReleasedPVOfLivePVC(t *testing.T) {
	for _, phase := range []corev1.PersistentVolumePhase{corev1.VolumeReleased, corev1.VolumeFailed} {
		t.Run(string(phase), func(t *testing.T) {
			r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV())
			takeOver(t, r, holderExportName)
			setPVPhase(t, r, phase)
			deleteExportObject(t, r, holderExportName)

			for range 2 {
				require.Error(t, reconcileExport(r, holderExportName))

				pvc, pv := getSharedVolume(t, r)
				assertClaimRefToUserPVC(t, pv)
				assert.Equal(t, corev1.PersistentVolumeReclaimRetain, pv.Spec.PersistentVolumeReclaimPolicy)
				assert.True(t, isPVTrackedByDataExport(pv))
				assert.Contains(t, pvc.Finalizers, dev1alpha1.StorageManagerFinalizerName)
			}

			setPVPhase(t, r, corev1.VolumeBound)
			require.NoError(t, reconcileExport(r, holderExportName))
			assertVolumeReturned(t, r)
		})
	}
}

// TestDeleteDataExport_PVReleasedBetweenWrites releases the PV right after its claimRef is returned.
func TestDeleteDataExport_PVReleasedBetweenWrites(t *testing.T) {
	r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV())
	takeOver(t, r, holderExportName)
	deleteExportObject(t, r, holderExportName)
	api := r.Client
	released := false
	r.Client = interceptor.NewClient(api.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			err := c.Patch(ctx, obj, patch, opts...)
			if _, isPV := obj.(*corev1.PersistentVolume); isPV && err == nil && !released {
				released = true
				setPVPhase(t, r, corev1.VolumeReleased)
			}
			return err
		},
	})

	require.Error(t, reconcileExport(r, holderExportName))

	require.True(t, released)
	assert.Equal(t, corev1.PersistentVolumeReclaimRetain, getPV(t, r).Spec.PersistentVolumeReclaimPolicy)
}

func forgetUserPVCUID(t *testing.T, r *DataexportReconciler) {
	t.Helper()
	pv := getPV(t, r)
	delete(pv.Annotations, dev1alpha1.AnnotationUserPVCUIDKey)
	require.NoError(t, r.Client.Update(context.Background(), pv))
}

// TestDeleteDataExport_StartedByOlderVersion covers an export without a recorded UID whose PVC is alive.
func TestDeleteDataExport_StartedByOlderVersion(t *testing.T) {
	r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV())
	takeOver(t, r, holderExportName)
	forgetUserPVCUID(t, r)

	deleteExport(t, r, holderExportName)

	assertVolumeReturned(t, r)
}

// recreateUserPVC creates a PVC of the same name that asks for the exported volume and was never bound to it.
func recreateUserPVC(t *testing.T, r *DataexportReconciler) *corev1.PersistentVolumeClaim {
	t.Helper()
	loseUserPVC(t, r)
	pvc := sharedUserPVC(sharedPVName)
	pvc.UID = "another-uid"
	pvc.Status.Phase = corev1.ClaimPending
	delete(pvc.Annotations, annBindCompleted)
	require.NoError(t, r.Client.Create(context.Background(), pvc))
	return pvc
}

func TestDeleteDataExport_StartedByOlderVersion_AnotherPVC(t *testing.T) {
	r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV())
	takeOver(t, r, holderExportName)
	forgetUserPVCUID(t, r)
	recreateUserPVC(t, r)
	pvcBefore, pvBefore := getSharedVolume(t, r)

	deleteExport(t, r, holderExportName)

	pvc, pv := getSharedVolume(t, r)
	assert.Equal(t, pvcBefore, pvc)
	assert.Equal(t, pvBefore, pv)
}

// TestEnsureExportPVReady_DoesNotMarkAnotherPVC repeats the step of a running export after its PVC was replaced.
func TestEnsureExportPVReady_DoesNotMarkAnotherPVC(t *testing.T) {
	for _, olderVersion := range []bool{false, true} {
		r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV())
		takeOver(t, r, holderExportName)
		if olderVersion {
			forgetUserPVCUID(t, r)
		}
		recreateUserPVC(t, r)
		before, pv := getSharedVolume(t, r)
		names := sharedExportNames(holderExportName)
		exportPVC := &corev1.PersistentVolumeClaim{}
		require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: names.ExportPVCName}, exportPVC))

		require.NoError(t, r.ensureExportPVReady(context.Background(), pv, exportPVC, names, sharedExport(holderExportName), testUserPVCName))

		after, _ := getSharedVolume(t, r)
		assert.Equal(t, before, after)
	}
}

// TestTakeOver_StaleUserPVCUID covers a UID left on a free PV by an older version, which does not know it.
func TestTakeOver_StaleUserPVCUID(t *testing.T) {
	pv := freeSharedPV()
	pv.Annotations = map[string]string{dev1alpha1.AnnotationUserPVCUIDKey: "previous-uid"}
	r := newSharedReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), pv)

	takeOver(t, r, holderExportName)

	assert.Equal(t, "user-pvc-uid", getPV(t, r).Annotations[dev1alpha1.AnnotationUserPVCUIDKey])
	deleteExport(t, r, holderExportName)
	assertVolumeReturned(t, r)
}
