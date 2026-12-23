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

package controllers

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	storagev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
)

// waitForTargetPVC decides what to do while the target PVC does not exist. The external-provisioner
// creates it, but only the one whose driver the StorageClass names: with no such class no provisioner
// takes the request, and nothing but this controller can tell the user. The start of the wait for a
// missing class is kept in the Ready=Unknown condition, so it survives a restart of the controller.
func (r *VolumeRestoreRequestController) waitForTargetPVC(
	ctx context.Context,
	vrr *storagev1alpha1.VolumeRestoreRequest,
) (ctrl.Result, error) {
	l := log.FromContext(ctx).WithValues("vrr", client.ObjectKeyFromObject(vrr).String())

	missing, err := r.missingStorageClass(ctx, vrr)
	if err != nil {
		return ctrl.Result{}, err
	}

	ready := meta.FindStatusCondition(vrr.Status.Conditions, storagev1alpha1.ConditionTypeReady)
	if missing == "" {
		if ready != nil {
			base := vrr.DeepCopy()
			meta.RemoveStatusCondition(&vrr.Status.Conditions, storagev1alpha1.ConditionTypeReady)
			if err := r.patchConditions(ctx, vrr, base); err != nil {
				return ctrl.Result{}, err
			}
		}
		l.Info("Target PVC not found yet, waiting for external-provisioner", "name", vrr.Spec.PvcTemplate.Name)
		return ctrl.Result{RequeueAfter: restorePollInterval}, nil
	}

	if ready == nil {
		base := vrr.DeepCopy()
		meta.SetStatusCondition(&vrr.Status.Conditions, metav1.Condition{
			Type:    storagev1alpha1.ConditionTypeReady,
			Status:  metav1.ConditionUnknown,
			Reason:  storagev1alpha1.ConditionReasonStorageClassNotFound,
			Message: fmt.Sprintf("StorageClass %s not found, waiting for it for %s", missing, storageClassMissingGrace),
		})
		if err := r.patchConditions(ctx, vrr, base); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: restorePollInterval}, nil
	}
	if time.Since(ready.LastTransitionTime.Time) < storageClassMissingGrace {
		return ctrl.Result{RequeueAfter: restorePollInterval}, nil
	}

	started, err := r.restoreStarted(ctx, vrr)
	if err != nil {
		return ctrl.Result{}, err
	}
	if started {
		l.Info("The volume of the restore already exists, waiting for the StorageClass", "storageClass", missing)
		return ctrl.Result{RequeueAfter: restorePollInterval}, nil
	}

	message := fmt.Sprintf("StorageClass %s not found", missing)
	l.Info("Restore failed: the StorageClass of the target PVC does not exist", "storageClass", missing)
	if r.Recorder != nil {
		r.Recorder.Eventf(vrr, nil, corev1.EventTypeWarning, storagev1alpha1.ConditionReasonStorageClassNotFound, "Restore", "%s", message)
	}
	return r.markFailed(ctx, vrr, storagev1alpha1.ConditionReasonStorageClassNotFound, message)
}

// missingStorageClass returns the name of the StorageClass of the restore target if the class does not
// exist. It reads past the cache: a stale miss would fail the request for good.
func (r *VolumeRestoreRequestController) missingStorageClass(
	ctx context.Context,
	vrr *storagev1alpha1.VolumeRestoreRequest,
) (string, error) {
	name := vrr.Spec.PvcTemplate.StorageClassName
	if name == nil || *name == "" {
		return "", nil
	}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: *name}, &storagev1.StorageClass{})
	if apierrors.IsNotFound(err) {
		return *name, nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to get StorageClass %s: %w", *name, err)
	}
	return "", nil
}

// restoreStarted reports whether the external-provisioner has already created the target PVC or the PV
// pre-bound to it. It creates the PV first, and it never returns to a failed request: failing one now would
// leave the PV with the restored data behind, while the request can still complete if the class comes back.
func (r *VolumeRestoreRequestController) restoreStarted(
	ctx context.Context,
	vrr *storagev1alpha1.VolumeRestoreRequest,
) (bool, error) {
	key := client.ObjectKey{Namespace: vrr.Namespace, Name: vrr.Spec.PvcTemplate.Name}
	err := r.APIReader.Get(ctx, key, &corev1.PersistentVolumeClaim{})
	if err == nil {
		return true, nil
	}
	if !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("failed to check target PVC: %w", err)
	}

	// The cache answers while the wait goes on; only its miss, which is about to fail the request, is
	// confirmed by the API server.
	for _, reader := range []client.Reader{r.Client, r.APIReader} {
		pvs := &corev1.PersistentVolumeList{}
		if err := reader.List(ctx, pvs); err != nil {
			return false, fmt.Errorf("failed to list PersistentVolumes: %w", err)
		}
		for i := range pvs.Items {
			if ref := pvs.Items[i].Spec.ClaimRef; ref != nil && ref.Namespace == key.Namespace && ref.Name == key.Name {
				return true, nil
			}
		}
	}
	return false, nil
}

func (r *VolumeRestoreRequestController) patchConditions(
	ctx context.Context,
	vrr, base *storagev1alpha1.VolumeRestoreRequest,
) error {
	if err := r.Status().Patch(ctx, vrr, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("failed to update VRR conditions: %w", err)
	}
	return nil
}
