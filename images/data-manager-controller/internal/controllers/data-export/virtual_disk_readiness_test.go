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
	"errors"
	"testing"

	virtv1alpha2 "github.com/deckhouse/virtualization/api/core/v1alpha2"
	"github.com/deckhouse/virtualization/api/core/v1alpha2/vdcondition"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
)

const testVirtualDiskGeneration = 2

func vdCondition(conditionType vdcondition.Type, status metav1.ConditionStatus, reason, message string) metav1.Condition {
	return metav1.Condition{
		Type:               conditionType.String(),
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: testVirtualDiskGeneration,
		LastTransitionTime: metav1.Now(),
	}
}

func vdReady() metav1.Condition {
	return vdCondition(vdcondition.ReadyType, metav1.ConditionTrue, vdcondition.Ready.String(), "")
}

func vdInUse(reason vdcondition.InUseReason) metav1.Condition {
	return vdCondition(vdcondition.InUseType, metav1.ConditionTrue, reason.String(), "")
}

func newTestVirtualDisk(machines []virtv1alpha2.AttachedVirtualMachine, conditions ...metav1.Condition) *virtv1alpha2.VirtualDisk {
	vd := &virtv1alpha2.VirtualDisk{
		ObjectMeta: metav1.ObjectMeta{Name: testUserVirtualDiskName, Namespace: dataExportNamespace, Generation: testVirtualDiskGeneration},
	}
	vd.Status.Target.PersistentVolumeClaim = testUserPVCName
	vd.Status.AttachedToVirtualMachines = machines
	vd.Status.Conditions = conditions

	return vd
}

func TestWaitVirtualDiskReadyForExport(t *testing.T) {
	staleExport := vdInUse(vdcondition.UsedForDataExport)
	staleExport.ObservedGeneration--

	withoutPVC := newTestVirtualDisk(nil)
	withoutPVC.Status.Target.PersistentVolumeClaim = ""

	tests := []struct {
		name        string
		vd          *virtv1alpha2.VirtualDisk
		wantMessage string
	}{
		{
			name: "released for export",
			vd:   newTestVirtualDisk(nil, vdReady(), vdInUse(vdcondition.UsedForDataExport)),
		},
		{
			name: "already exporting",
			vd: newTestVirtualDisk(nil,
				vdCondition(vdcondition.ReadyType, metav1.ConditionFalse, vdcondition.Exporting.String(), ""),
				vdInUse(vdcondition.UsedForDataExport)),
		},
		{
			name: "attached: only the machine that holds the disk is named",
			vd: newTestVirtualDisk(
				[]virtv1alpha2.AttachedVirtualMachine{{Name: "vm-stopped"}, {Name: "vm-running", Mounted: true}},
				vdReady(), vdInUse(vdcondition.AttachedToVirtualMachine)),
			wantMessage: "VirtualDisk test-ns/test-vd is attached to a running virtual machine (vm-running). " +
				"Stop the virtual machine, and the export starts automatically, or export a VirtualDiskSnapshot of the disk instead",
		},
		{
			name: "attached: virtualization without the mounted flag",
			vd: newTestVirtualDisk(
				[]virtv1alpha2.AttachedVirtualMachine{{Name: "vm-b"}, {Name: "vm-a"}},
				vdReady(), vdInUse(vdcondition.AttachedToVirtualMachine)),
			wantMessage: "VirtualDisk test-ns/test-vd is attached to a running virtual machine (vm-a, vm-b). " +
				"Stop the virtual machine, and the export starts automatically, or export a VirtualDiskSnapshot of the disk instead",
		},
		{
			name: "image creation",
			vd:   newTestVirtualDisk(nil, vdReady(), vdInUse(vdcondition.UsedForImageCreation)),
			wantMessage: "VirtualDisk test-ns/test-vd is being used to create an image. " +
				"The export starts automatically when the image creation finishes",
		},
		{
			name: "not ready wins over attached",
			vd: newTestVirtualDisk(
				[]virtv1alpha2.AttachedVirtualMachine{{Name: "vm-a", Mounted: true}},
				vdCondition(vdcondition.ReadyType, metav1.ConditionFalse, vdcondition.Provisioning.String(), "DVCR import is in progress"),
				vdInUse(vdcondition.AttachedToVirtualMachine)),
			wantMessage: "VirtualDisk test-ns/test-vd is not ready (Provisioning): DVCR import is in progress",
		},
		{
			name:        "in use is not reported yet",
			vd:          newTestVirtualDisk(nil, vdReady(), vdCondition(vdcondition.InUseType, metav1.ConditionFalse, vdcondition.NotInUse.String(), "")),
			wantMessage: "VirtualDisk test-ns/test-vd is not released for export by the virtualization module yet",
		},
		{
			name:        "the release belongs to an older generation",
			vd:          newTestVirtualDisk(nil, vdReady(), staleExport),
			wantMessage: "VirtualDisk test-ns/test-vd is not released for export by the virtualization module yet",
		},
		{
			name:        "no volume",
			vd:          withoutPVC,
			wantMessage: "VirtualDisk test-ns/test-vd has no PersistentVolumeClaim in its status yet",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fakeClient := fake.NewClientBuilder().WithScheme(setupTestSchemeWithVirtualization(t)).WithObjects(tt.vd).Build()
			reconciler := createTestReconciler(fakeClient, fakeClient, createTestConfig())

			err := reconciler.waitVirtualDiskReadyForExport(context.Background(), dataExportNamespace, testUserVirtualDiskName)
			if tt.wantMessage == "" {
				require.NoError(t, err)
				return
			}

			var notReady *virtualDiskNotReadyError
			require.ErrorAs(t, err, &notReady)
			require.ErrorIs(t, err, ErrTargetNotReady)
			assert.Equal(t, tt.wantMessage, notReady.Error())
		})
	}
}

// An API failure says nothing about the disk, so it must not turn into TargetNotReady — not even when an
// earlier poll has already read the disk.
func TestWaitVirtualDiskReadyForExport_KeepsAPIErrors(t *testing.T) {
	for _, tt := range []struct {
		apiErr   error
		failFrom int
	}{
		{apiErr: errors.New("api server is down"), failFrom: 1},
		{apiErr: errors.New("api server is down"), failFrom: 2},
		{apiErr: context.DeadlineExceeded, failFrom: 2},
		{apiErr: context.Canceled, failFrom: 2},
	} {
		gets := 0
		fakeClient := fake.NewClientBuilder().
			WithScheme(setupTestSchemeWithVirtualization(t)).
			WithObjects(newTestVirtualDisk(nil, vdReady())).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					gets++
					if gets >= tt.failFrom {
						return tt.apiErr
					}
					return c.Get(ctx, key, obj, opts...)
				},
			}).
			Build()

		err := createTestReconciler(fakeClient, fakeClient, createTestConfig()).
			waitVirtualDiskReadyForExport(context.Background(), dataExportNamespace, testUserVirtualDiskName)
		require.ErrorIs(t, err, tt.apiErr)
		require.NotErrorIs(t, err, ErrTargetNotReady)
	}
}

// The whole path the user sees: a running virtual machine keeps the export Pending with the reason in the
// status and the volume untouched, and once the disk is released the same DataExport goes on by itself.
func TestReconcile_VirtualDiskExportStartsAfterDiskIsReleased(t *testing.T) {
	ctx := context.Background()
	scheme := setupTestSchemeWithVirtualization(t)
	require.NoError(t, storagev1.AddToScheme(scheme))

	block := corev1.PersistentVolumeBlock
	storage := corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}
	userPVC := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: testUserPVCName, Namespace: dataExportNamespace, UID: "user-pvc-uid"},
		Spec: corev1.PersistentVolumeClaimSpec{
			VolumeName: testUserPVName, VolumeMode: &block,
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: storage},
		},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: testUserPVName},
		Spec: corev1.PersistentVolumeSpec{
			Capacity: storage, VolumeMode: &block,
			AccessModes:                   []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
			ClaimRef:                      &corev1.ObjectReference{Name: testUserPVCName, Namespace: dataExportNamespace, UID: "user-pvc-uid"},
		},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound},
	}

	dataExport := createDataExport(dev1alpha1.DataExportSpec{
		TTL:       "10m",
		TargetRef: dev1alpha1.DataExportTargetRefSpec{Group: virtv1alpha2.SchemeGroupVersion.Group, Kind: dev1alpha1.KindVirtualDisk, Name: testUserVirtualDiskName},
	})
	dataExport.Finalizers = []string{dev1alpha1.StorageManagerFinalizerName}
	dataExport.Status.Conditions = []metav1.Condition{{
		Type: string(common.ConditionReady), Status: metav1.ConditionFalse, Reason: string(common.ReasonPending), LastTransitionTime: metav1.Now(),
	}}

	virtualDisk := newTestVirtualDisk([]virtv1alpha2.AttachedVirtualMachine{{Name: "vm-a", Mounted: true}},
		vdReady(), vdInUse(vdcondition.AttachedToVirtualMachine))
	crd := &apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "virtualdisks.virtualization.deckhouse.io"}}

	fakeClient := newFakeClientWithStatus(t, scheme, userPVC, pv, virtualDisk, dataExport, crd)
	reconciler := createTestReconciler(fakeClient, fakeClient, createTestConfig())
	request := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: dataExportNamespace, Name: dataExportName}}
	exportPVCKey := types.NamespacedName{
		Namespace: createTestConfig().ControllerNamespace,
		Name:      common.NewNames(dev1alpha1.KindVirtualDisk, testUserVirtualDiskName, dataExportNamespace, dataExportName).ExportPVCName,
	}

	result, err := reconciler.Reconcile(ctx, request)
	require.NoError(t, err)
	assert.Equal(t, dataExportRequeueInterval, result.RequeueAfter, "the disk must be checked again at a fixed pace, not with a growing backoff")

	got := &dev1alpha1.DataExport{}
	require.NoError(t, fakeClient.Get(ctx, request.NamespacedName, got))
	ready := meta.FindStatusCondition(got.Status.Conditions, string(common.ConditionReady))
	require.NotNil(t, ready)
	assert.Equal(t, string(common.ReasonTargetNotReady), ready.Reason)
	assert.Contains(t, ready.Message, "(vm-a)")
	assert.Contains(t, ready.Message, "Stop the virtual machine")
	assert.Equal(t, string(common.PhasePending), got.Status.Phase)
	assert.True(t, apierrors.IsNotFound(fakeClient.Get(ctx, exportPVCKey, &corev1.PersistentVolumeClaim{})),
		"the volume of a running virtual machine must not be taken over")

	released := &virtv1alpha2.VirtualDisk{}
	require.NoError(t, fakeClient.Get(ctx, client.ObjectKeyFromObject(virtualDisk), released))
	released.Status.AttachedToVirtualMachines = nil
	released.Status.Conditions = []metav1.Condition{vdReady(), vdInUse(vdcondition.UsedForDataExport)}
	require.NoError(t, fakeClient.Update(ctx, released))

	// The pass stops later, at the exporter Deployment: its image is not part of this fixture.
	_, err = reconciler.Reconcile(ctx, request)
	require.ErrorContains(t, err, "data-exporter-image")
	require.NoError(t, fakeClient.Get(ctx, exportPVCKey, &corev1.PersistentVolumeClaim{}), "the export must take the released disk without the DataExport being recreated")
}
