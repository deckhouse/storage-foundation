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

package dataimport

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
	"github.com/deckhouse/storage-foundation/common/config"
)

// TestTerminalImportReleasesDeletedTargetPVC pins that a CreatePVC import in any persisted terminal phase
// lets a delete of its target PVC complete, and only a delete: the target PVC of a terminal import that
// nobody deletes keeps this module's finalizer until the DataImport itself goes. The Completed and Expired
// cases of a deleted PVC are also covered end to end in TestReconcileCreatePVCTargetPVCDeletedByUser.
func TestTerminalImportReleasesDeletedTargetPVC(t *testing.T) {
	t.Parallel()

	const (
		namespace = "ns"
		pvcName   = "target-pvc"
	)

	tests := []struct {
		name          string
		phase         common.Phase
		serverState   common.ServerState
		ready         metav1.Condition
		deletePVC     bool
		wantFinalizer bool
	}{
		{
			name:  "Failed releases a deleted target PVC",
			phase: common.PhaseFailed,
			ready: metav1.Condition{
				Type: string(common.ConditionReady), Status: metav1.ConditionFalse,
				Reason: string(common.ReasonTargetFailed), Message: "target PVC is being deleted",
			},
			deletePVC:     true,
			wantFinalizer: false,
		},
		{
			name:  "Expired without the idle signal releases a deleted target PVC and does not recreate it",
			phase: common.PhaseExpired,
			ready: metav1.Condition{
				Type: string(common.ConditionReady), Status: metav1.ConditionFalse,
				Reason: string(common.ReasonPending), Message: "inconsistent: phase Expired, no idle signal",
			},
			deletePVC:     true,
			wantFinalizer: false,
		},
		{
			name:        "Expired keeps the finalizer on a target PVC nobody deletes",
			phase:       common.PhaseExpired,
			serverState: common.ServerStateIdleExpired,
			ready: metav1.Condition{
				Type: string(common.ConditionReady), Status: metav1.ConditionFalse,
				Reason: string(common.ReasonExpired), Message: "DataImport idle timeout expired",
			},
			deletePVC:     false,
			wantFinalizer: true,
		},
		{
			name:  "Completed keeps the finalizer on a target PVC nobody deletes",
			phase: common.PhaseCompleted,
			ready: metav1.Condition{
				Type: string(common.ConditionReady), Status: metav1.ConditionFalse,
				Reason: string(common.ReasonPending), Message: "import completed",
			},
			deletePVC:     false,
			wantFinalizer: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			di := &dev1alpha1.DataImport{
				ObjectMeta: metav1.ObjectMeta{Name: "importer", Namespace: namespace},
				Spec: dev1alpha1.DataImportSpec{
					Mode: dev1alpha1.DataImportModeCreatePVC,
					TTL:  "30m",
					PvcTemplate: &dev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: dev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: pvcName},
					},
				},
			}
			di.Status.Phase = string(tt.phase)
			di.Status.ServerState = string(tt.serverState)
			di.Status.CompletionTimestamp = &fixedNow
			ready := tt.ready
			ready.LastTransitionTime = fixedNow
			di.Status.Conditions = []metav1.Condition{ready, {
				Type: string(common.ConditionCompleted), Status: metav1.ConditionFalse,
				Reason: string(common.ReasonInProgress), Message: "Data import in progress", LastTransitionTime: fixedNow,
			}}

			pvc := pvcFinalizerTestPVC(namespace, pvcName)
			pvc.Annotations = map[string]string{
				dev1alpha1.AnnotationStorageManagerNamespaceKey: namespace,
				dev1alpha1.AnnotationStorageManagerNameKey:      di.Name,
			}

			c := fake.NewClientBuilder().WithScheme(teardownScheme(t)).WithStatusSubresource(di).
				WithObjects(di, pvc).Build()
			if tt.deletePVC {
				require.NoError(t, c.Delete(context.Background(), pvc))
			}

			r := &DataImportReconciler{Client: c, Reader: c, Config: &config.Options{ControllerNamespace: "d8"}, Now: func() metav1.Time { return fixedNow }}
			_, err := r.Reconcile(context.Background(), diReq(di))
			require.NoError(t, err)

			got := &corev1.PersistentVolumeClaim{}
			getErr := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: pvcName}, got)
			if tt.wantFinalizer {
				require.NoError(t, getErr)
				assert.True(t, controllerutil.ContainsFinalizer(got, dev1alpha1.StorageManagerFinalizerName))
				return
			}
			// The fake client, like the API server, removes a deleted object once its last finalizer goes.
			assert.True(t, apierrors.IsNotFound(getErr), "the deleted target PVC must be gone once the finalizer is released, got %v", getErr)
		})
	}
}
