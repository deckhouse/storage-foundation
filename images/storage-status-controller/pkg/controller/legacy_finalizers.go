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

package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/status/v1alpha1"
)

// legacyFinalizerCleanupAttempts bounds retries of one list or patch step.
const legacyFinalizerCleanupAttempts = 5

var legacyFinalizerCleanupBackoff = wait.Backoff{
	Duration: 500 * time.Millisecond,
	Factor:   2,
	Jitter:   0.1,
	Steps:    legacyFinalizerCleanupAttempts,
}

// AddLegacyFinalizerCleanupToManager registers a one-shot runnable that strips
// finalizers with dev1alpha1.LegacyFinalizerPrefix from Nodes and all
// Availability objects. It runs after the manager's caches are started (and
// after leader election, if enabled). Errors are logged and never fatal.
func AddLegacyFinalizerCleanupToManager(mgr manager.Manager) error {
	log := mgr.GetLogger().WithName("legacy-finalizer-cleanup")
	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		// The API reader avoids starting informers for a one-time sweep.
		CleanupLegacyFinalizers(ctx, log, mgr.GetAPIReader(), mgr.GetClient())
		return nil
	}))
}

// legacyFinalizerPageSize is the page size of the paginated metadata-only List.
const legacyFinalizerPageSize = 500

// legacyFinalizerKinds are the kinds swept for legacy finalizers.
var legacyFinalizerKinds = []schema.GroupVersionKind{
	corev1.SchemeGroupVersion.WithKind("Node"),
	dev1alpha1.SchemeGroupVersion.WithKind("StorageClassAvailability"),
	dev1alpha1.SchemeGroupVersion.WithKind("StorageClassNodeAvailability"),
	dev1alpha1.SchemeGroupVersion.WithKind("StorageModuleAvailability"),
	dev1alpha1.SchemeGroupVersion.WithKind("VolumeAttachmentAvailability"),
	dev1alpha1.SchemeGroupVersion.WithKind("VolumeGroupAvailability"),
	dev1alpha1.SchemeGroupVersion.WithKind("DiskAvailability"),
}

// CleanupLegacyFinalizers removes legacy finalizers from Nodes and every
// Availability kind. It returns the number of objects patched.
func CleanupLegacyFinalizers(ctx context.Context, log logr.Logger, reader client.Reader, writer client.Client) int {
	removed := 0
	for _, gvk := range legacyFinalizerKinds {
		n, err := cleanupKind(ctx, log, reader, writer, gvk)
		removed += n
		if err != nil {
			log.Error(err, "legacy finalizer cleanup failed for kind, continuing", "kind", gvk.Kind)
		}
	}
	log.Info("legacy finalizer cleanup finished", "objectsPatched", removed)
	return removed
}

func cleanupKind(ctx context.Context, log logr.Logger, reader client.Reader, writer client.Client, gvk schema.GroupVersionKind) (int, error) {
	removed := 0
	var firstErr error
	cont := ""
	for {
		list := &metav1.PartialObjectMetadataList{}
		list.SetGroupVersionKind(gvk)
		err := retryBackoff(ctx, func() error {
			return reader.List(ctx, list, client.Limit(legacyFinalizerPageSize), client.Continue(cont))
		})
		if err != nil {
			return removed, fmt.Errorf("list: %w", err)
		}

		for i := range list.Items {
			item := &list.Items[i]
			if !hasLegacyFinalizer(item) {
				continue
			}
			item.SetGroupVersionKind(gvk)
			changed, err := removeLegacyFinalizers(ctx, log, reader, writer, item)
			if err != nil {
				log.Error(err, "unable to remove legacy finalizers", "kind", gvk.Kind, "object", client.ObjectKeyFromObject(item))
				if isPermanentError(err) {
					return removed, err
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if changed {
				removed++
			}
		}

		cont = list.GetContinue()
		if cont == "" {
			return removed, firstErr
		}
	}
}

func hasLegacyFinalizer(obj client.Object) bool {
	for _, f := range obj.GetFinalizers() {
		if strings.HasPrefix(f, dev1alpha1.LegacyFinalizerPrefix) {
			return true
		}
	}
	return false
}

// removeLegacyFinalizers patches one object (metadata only), re-reading it on conflict.
func removeLegacyFinalizers(ctx context.Context, log logr.Logger, reader client.Reader, writer client.Client, obj *metav1.PartialObjectMetadata) (bool, error) {
	key := client.ObjectKeyFromObject(obj)
	gvk := obj.GroupVersionKind()
	changed := false

	err := retryBackoff(ctx, func() error {
		changed = false
		fresh := &metav1.PartialObjectMetadata{}
		fresh.SetGroupVersionKind(gvk)
		if err := reader.Get(ctx, key, fresh); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}

		var keep, dropped []string
		for _, f := range fresh.GetFinalizers() {
			if strings.HasPrefix(f, dev1alpha1.LegacyFinalizerPrefix) {
				dropped = append(dropped, f)
				continue
			}
			keep = append(keep, f)
		}
		if len(dropped) == 0 {
			return nil
		}

		patch := client.MergeFromWithOptions(fresh.DeepCopy(), client.MergeFromWithOptimisticLock{})
		fresh.SetFinalizers(keep)
		if err := writer.Patch(ctx, fresh, patch); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		changed = true
		log.Info("removed legacy finalizers", "kind", gvk.Kind, "object", key, "finalizers", dropped)
		return nil
	})
	return changed, err
}

func isPermanentError(err error) bool {
	return apierrors.IsForbidden(err) || apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) || apimeta.IsNoMatchError(err)
}

// retryBackoff retries fn with exponential backoff, up to a bounded number of
// attempts. Any error is considered retriable except context cancellation.
func retryBackoff(ctx context.Context, fn func() error) error {
	var last error
	err := wait.ExponentialBackoffWithContext(ctx, legacyFinalizerCleanupBackoff, func(context.Context) (bool, error) {
		last = fn()
		if last == nil {
			return true, nil
		}
		if isPermanentError(last) {
			return false, last
		}
		return false, nil
	})
	if wait.Interrupted(err) && last != nil {
		return last
	}
	return err
}
