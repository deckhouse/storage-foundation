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

package dataexport

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
)

// importTarget is the shared user PVC as a DataImport creates it.
func importTarget() *corev1.PersistentVolumeClaim {
	pvc := sharedUserPVC(sharedPVName)
	pvc.Labels = map[string]string{dev1alpha1.LabelApplicationKey: dev1alpha1.LabelDataImportValue}
	pvc.Annotations[dev1alpha1.AnnotationStorageManagerNamespaceKey] = dataExportNamespace
	pvc.Annotations[dev1alpha1.AnnotationStorageManagerNameKey] = "import"
	pvc.Finalizers = []string{dev1alpha1.StorageManagerFinalizerName}
	return pvc
}

func importOf(pvcName string, finalizers ...string) *dev1alpha1.DataImport {
	di := &dev1alpha1.DataImport{ObjectMeta: metav1.ObjectMeta{Namespace: dataExportNamespace, Name: "import", Finalizers: finalizers}}
	di.Spec.PvcTemplate = &dev1alpha1.PersistentVolumeClaimTemplateSpec{}
	di.Spec.PvcTemplate.Name = pvcName
	return di
}

func finished(di *dev1alpha1.DataImport) *dev1alpha1.DataImport {
	di.Status.Phase = string(common.PhaseCompleted)
	return di
}

func assertNoExportMarks(t *testing.T, pvc *corev1.PersistentVolumeClaim) {
	t.Helper()
	for _, key := range append([]string{DataExportInProgressKey, foreignFinalizerKey}, dataExportRequestAnnotationKeys...) {
		assert.NotContains(t, pvc.Annotations, key)
	}
}

// TestDeleteDataExport_FinalizerOfDataImport: the finalizers of an export and of a DataImport have the same name.
// An export removes only the one it has set itself, whatever the state of the DataImport.
func TestDeleteDataExport_FinalizerOfDataImport(t *testing.T) {
	for name, took := range map[string]bool{"waiting export": false, "serving export": true} {
		t.Run(name, func(t *testing.T) {
			r := newSharedReconciler(t, sharedExport(holderExportName), importTarget(), freeSharedPV())
			if took {
				takeOver(t, r, holderExportName)
			}

			deleteExport(t, r, holderExportName)

			pvc, pv := getSharedVolume(t, r)
			assert.Contains(t, pvc.Finalizers, dev1alpha1.StorageManagerFinalizerName)
			assertNoExportMarks(t, pvc)
			assert.Equal(t, testUserPVCName, pv.Spec.ClaimRef.Name)
			assert.Equal(t, corev1.PersistentVolumeReclaimDelete, pv.Spec.PersistentVolumeReclaimPolicy)
		})
	}
}

// TestDeleteDataExport_FinalizerNotLeft: a finalizer the export has set itself does not stay on the PVC, because
// nothing else might remove it.
func TestDeleteDataExport_FinalizerNotLeft(t *testing.T) {
	ctx := context.Background()
	endImport := func(t *testing.T, r *DataexportReconciler) {
		t.Helper()
		pvc, _ := getSharedVolume(t, r)
		pvc.Finalizers = nil
		require.NoError(t, r.Client.Update(ctx, pvc))
	}
	assertMarked := func(t *testing.T, r *DataexportReconciler) {
		t.Helper()
		pvc, _ := getSharedVolume(t, r)
		require.Contains(t, pvc.Finalizers, dev1alpha1.StorageManagerFinalizerName)
	}
	for name, steps := range map[string]func(t *testing.T, r *DataexportReconciler){
		// The PVC still has the label and the annotations of the DataImport, like any PVC that has a copy of them.
		"the import ended before the export took the PVC": func(t *testing.T, r *DataexportReconciler) {
			endImport(t, r)
			takeOver(t, r, holderExportName)
			assertMarked(t, r)
		},
		"the import ends while the export serves": func(t *testing.T, r *DataexportReconciler) {
			takeOver(t, r, holderExportName)
			endImport(t, r)
		},
		"the import ends while the export serves, then the PVC is marked again": func(t *testing.T, r *DataexportReconciler) {
			takeOver(t, r, holderExportName)
			endImport(t, r)
			_, pv := getSharedVolume(t, r)
			require.NoError(t, r.ensureUserPVCExportingAnnotationAndFinalizer(ctx, dataExportNamespace, testUserPVCName, pv))
			assertMarked(t, r)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSharedReconciler(t, sharedExport(holderExportName), importTarget(), freeSharedPV(),
				importOf(testUserPVCName, dev1alpha1.StorageManagerFinalizerName))
			steps(t, r)

			deleteExport(t, r, holderExportName)

			pvc, _ := getSharedVolume(t, r)
			assert.NotContains(t, pvc.Finalizers, dev1alpha1.StorageManagerFinalizerName)
			assertNoExportMarks(t, pvc)
		})
	}
}

// TestDeleteDataExport_MarkedByOlderVersion: an older version did not record whose finalizer the PVC has.
func TestDeleteDataExport_MarkedByOlderVersion(t *testing.T) {
	unrelated := sharedUserPVC(sharedPVName)
	unrelated.Labels = map[string]string{dev1alpha1.LabelApplicationKey: dev1alpha1.LabelDataImportValue}
	unrelated.Finalizers = []string{dev1alpha1.StorageManagerFinalizerName}
	for name, tt := range map[string]struct {
		pvc        *corev1.PersistentVolumeClaim
		dataImport *dev1alpha1.DataImport
		wantKept   bool
	}{
		"the import is active":               {importTarget(), importOf(testUserPVCName, dev1alpha1.StorageManagerFinalizerName), true},
		"the import has just started":        {importTarget(), importOf(testUserPVCName), true},
		"the import has finished":            {importTarget(), finished(importOf(testUserPVCName)), false},
		"the import is cleaning up":          {importTarget(), finished(importOf(testUserPVCName, dev1alpha1.StorageManagerFinalizerName)), true},
		"the import is gone":                 {importTarget(), nil, false},
		"a new import with another target":   {importTarget(), importOf("other", dev1alpha1.StorageManagerFinalizerName), false},
		"not a target, but has the same app": {unrelated, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			objs := []client.Object{sharedExport(holderExportName), tt.pvc, freeSharedPV()}
			if tt.dataImport != nil {
				objs = append(objs, tt.dataImport)
			}
			r := newSharedReconciler(t, objs...)
			takeOver(t, r, holderExportName)
			pvc, _ := getSharedVolume(t, r)
			delete(pvc.Annotations, foreignFinalizerKey)
			require.NoError(t, r.Client.Update(context.Background(), pvc))

			deleteExport(t, r, holderExportName)

			pvc, _ = getSharedVolume(t, r)
			assert.Equal(t, tt.wantKept, common.ContainsString(pvc.Finalizers, dev1alpha1.StorageManagerFinalizerName))
			assertNoExportMarks(t, pvc)
		})
	}
}

func terminating(obj client.Object) client.Object {
	now := metav1.Now()
	obj.SetDeletionTimestamp(&now)
	obj.SetFinalizers([]string{"example.com/hold"})
	return obj
}

// TestReconcile_ServerNamesTaken: an export that cannot start its server must not take the volume first.
func TestReconcile_ServerNamesTaken(t *testing.T) {
	names := sharedExportNames(holderExportName)
	legacy := serverObjects(names, dev1alpha1.LabelDataImportValue, "")[0].(*appsv1.Deployment)
	legacy.Spec.Replicas = common.Int32Ptr(1)
	own := serverObjects(names, dev1alpha1.LabelDataExportValue, "")
	for name, tt := range map[string]struct {
		object   client.Object
		reason   common.ConditionReason
		interval time.Duration
	}{
		"deployment of a legacy DataImport": {legacy, common.ReasonDeploymentFailed, dataExportRequeueInterval},
		"service is being deleted":          {terminating(own[1]), common.ReasonPending, previousExportRequeueInterval},
		"ingress is being deleted":          {terminating(own[2]), common.ReasonPending, previousExportRequeueInterval},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			de := sharedExport(holderExportName)
			de.Spec.Publish = true
			r := newPublicReconciler(t, de, sharedUserPVC(sharedPVName), freeSharedPV(), tt.object)
			pvcBefore, pvBefore := getSharedVolume(t, r)

			result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(de)})

			assert.NoError(t, err)
			assert.Equal(t, tt.interval, result.RequeueAfter)
			pvc, pv := getSharedVolume(t, r)
			assert.Equal(t, pvcBefore, pvc)
			assert.Equal(t, pvBefore, pv)
			exportPVC := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: r.Config.ControllerNamespace, Name: names.ExportPVCName}}
			assert.False(t, objectExists(t, r, exportPVC))
			require.NoError(t, r.Client.Get(context.Background(), client.ObjectKeyFromObject(de), de))
			ready := meta.FindStatusCondition(de.Status.Conditions, string(common.ConditionReady))
			require.NotNil(t, ready)
			assert.Equal(t, string(tt.reason), ready.Reason)
			assert.Contains(t, ready.Message, tt.object.GetName())
		})
	}
}

// TestReconcile_ReadyWithUnusableDeployment: an export is not Ready while its Deployment is being deleted or
// serves a DataImport, and it does not change the Deployment of the DataImport.
func TestReconcile_ReadyWithUnusableDeployment(t *testing.T) {
	names := sharedExportNames(holderExportName)
	for name, tt := range map[string]struct {
		deploy   client.Object
		reason   common.ConditionReason
		interval time.Duration
	}{
		"being deleted":          {terminating(serverObjects(names, dev1alpha1.LabelDataExportValue, "")[0]), common.ReasonPending, previousExportRequeueInterval},
		"of a legacy DataImport": {serverObjects(names, dev1alpha1.LabelDataImportValue, "")[0], common.ReasonDeploymentFailed, dataExportRequeueInterval},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			de := sharedExport(holderExportName)
			de.Status.PublicURL = "https://example.com/"
			meta.SetStatusCondition(&de.Status.Conditions, metav1.Condition{Type: string(common.ConditionReady), Status: metav1.ConditionTrue, Reason: string(common.ReasonServerReady)})
			r := newPublicReconciler(t, de, tt.deploy)
			before := &appsv1.Deployment{}
			require.NoError(t, r.Client.Get(ctx, client.ObjectKeyFromObject(tt.deploy), before))

			result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(de)})

			require.NoError(t, err)
			assert.Equal(t, tt.interval, result.RequeueAfter)
			require.NoError(t, r.Client.Get(ctx, client.ObjectKeyFromObject(de), de))
			ready := meta.FindStatusCondition(de.Status.Conditions, string(common.ConditionReady))
			require.NotNil(t, ready)
			assert.Equal(t, metav1.ConditionFalse, ready.Status)
			assert.Equal(t, string(tt.reason), ready.Reason)
			assert.Empty(t, de.Status.PublicURL)
			after := &appsv1.Deployment{}
			require.NoError(t, r.Client.Get(ctx, client.ObjectKeyFromObject(tt.deploy), after))
			assert.Equal(t, before, after)
		})
	}
}

// TestReconcile_ReadyWithStaleDeployment: the cache still shows the Deployment of the export, but a DataImport has
// already taken the name. Its Service must not be pointed to the export.
func TestReconcile_ReadyWithStaleDeployment(t *testing.T) {
	ctx := context.Background()
	names := sharedExportNames(holderExportName)
	de := sharedExport(holderExportName)
	de.Spec.Publish = true
	meta.SetStatusCondition(&de.Status.Conditions, metav1.Condition{Type: string(common.ConditionReady), Status: metav1.ConditionTrue, Reason: string(common.ReasonServerReady)})
	theirs := serverObjects(names, dev1alpha1.LabelDataImportValue, "")
	r := newPublicReconciler(t, append(theirs, de)...)
	service := &corev1.Service{}
	require.NoError(t, r.Reader.Get(ctx, client.ObjectKeyFromObject(theirs[1]), service))
	base, ok := r.Client.(client.WithWatch)
	require.True(t, ok)
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if deploy, isDeploy := obj.(*appsv1.Deployment); isDeploy {
				own, _ := serverObjects(names, dev1alpha1.LabelDataExportValue, "")[0].(*appsv1.Deployment)
				own.DeepCopyInto(deploy)
				return nil
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})

	result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(de)})

	require.NoError(t, err)
	assert.Equal(t, dataExportRequeueInterval, result.RequeueAfter)
	after := &corev1.Service{}
	require.NoError(t, r.Reader.Get(ctx, client.ObjectKeyFromObject(service), after))
	assert.Equal(t, service, after)
}
