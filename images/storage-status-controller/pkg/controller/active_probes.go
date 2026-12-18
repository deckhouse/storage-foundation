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

package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
)

// ActiveProbeOptions configures the active StorageClass checks: the
// per-node probe behind StorageClassNodeAvailability and the volume
// lifecycle check behind StorageClassAvailability.
type ActiveProbeOptions struct {
	ProbeInterval          time.Duration
	MaxProbeDuration       time.Duration
	ProbeImage             string
	ProbeNamespace         string
	ProbePVCPendingTimeout time.Duration
}

// AddActiveProbesToManager registers the active StorageClass checks. They
// provision real volumes on the cluster's storage, so they run only when
// enabled. When disabled, none of their reconcilers is registered and a
// cleanup runnable removes what an earlier run with the checks enabled left
// behind (see CleanupActiveProbes).
func AddActiveProbesToManager(mgr manager.Manager, enabled bool, opts ActiveProbeOptions) error {
	if !enabled {
		if err := AddActiveProbeCleanupToManager(mgr, opts.ProbeNamespace); err != nil {
			return fmt.Errorf("add active probe cleanup: %w", err)
		}
		return nil
	}

	if err := AddStorageClassAvailabilityReconcilerToManager(mgr); err != nil {
		return fmt.Errorf("add StorageClassAvailability reconciler: %w", err)
	}
	if err := AddStorageClassNodeAvailabilityReconcilerToManager(
		mgr, opts.ProbeInterval, opts.MaxProbeDuration, opts.ProbeImage, opts.ProbeNamespace, opts.ProbePVCPendingTimeout,
	); err != nil {
		return fmt.Errorf("add StorageClassNodeAvailability reconciler: %w", err)
	}
	if err := AddStorageClassVolumeLifecycleReconcilerToManager(
		mgr, opts.ProbeInterval, opts.MaxProbeDuration, opts.ProbeImage, opts.ProbeNamespace,
	); err != nil {
		return fmt.Errorf("add StorageClassVolumeLifecycle reconciler: %w", err)
	}
	return nil
}

// activeProbeCleanupInterval is the period of the sweeps that follow the
// first one. The controller Deployment rolls out with a surge, so after the
// checks are switched off the previous controller Pod, which still has them
// on, can keep re-creating probe objects until it is gone. Repeating the
// sweep removes those too; a sweep over nothing costs four List calls.
var activeProbeCleanupInterval = time.Minute

// activeProbeCleanupPageSize is the page size of the metadata-only Lists.
const activeProbeCleanupPageSize = 500

// activeProbeOwnerKinds are the kinds that own the probe PVCs and Pods.
var activeProbeOwnerKinds = []string{"StorageClassNodeAvailability", "StorageClassAvailability"}

// AddActiveProbeCleanupToManager registers a runnable that calls
// CleanupActiveProbes once the manager starts and then every
// activeProbeCleanupInterval until the manager stops. Errors are logged and
// never fatal.
func AddActiveProbeCleanupToManager(mgr manager.Manager, probeNamespace string) error {
	log := mgr.GetLogger().WithName("active-probe-cleanup")
	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		// The API reader avoids starting informers for these kinds.
		reader, writer := mgr.GetAPIReader(), mgr.GetClient()
		RunActiveProbeCleanup(ctx, log, reader, writer, probeNamespace, activeProbeCleanupInterval)
		return nil
	}))
}

// RunActiveProbeCleanup sweeps immediately and then every interval until ctx
// is done.
func RunActiveProbeCleanup(ctx context.Context, log logr.Logger, reader client.Reader, writer client.Client, probeNamespace string, interval time.Duration) {
	deleted, err := CleanupActiveProbes(ctx, log, reader, writer, probeNamespace)
	if err != nil {
		log.Error(err, "active probe cleanup incomplete, will retry", "retryIn", interval)
	}
	log.Info("active probe cleanup finished", "objectsDeleted", deleted)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		deleted, err := CleanupActiveProbes(ctx, log, reader, writer, probeNamespace)
		if err != nil && ctx.Err() == nil {
			log.Error(err, "active probe cleanup incomplete, will retry", "retryIn", interval)
		}
		if deleted > 0 {
			log.Info("active probe cleanup removed objects re-created after the first sweep", "objectsDeleted", deleted)
		}
	}
}

// CleanupActiveProbes deletes everything the active StorageClass checks
// create, in an order that lets every deletion complete:
//
//  1. probe Pods in probeNamespace, so that the PVCs they mount are no longer
//     in use and the PersistentVolumeClaim protection finalizer is released;
//  2. probe PVCs in probeNamespace;
//  3. all StorageClassNodeAvailability and StorageClassAvailability objects.
//     Only the active checks create these kinds.
//
// A Pod is a probe object only if isActiveProbePod says so and a PVC only if
// isActiveProbePVC does; nothing else in the namespace is touched. Deletion is asynchronous: the call does
// not wait for the objects to disappear, and an object already being deleted
// is left alone. It returns the number of delete requests that succeeded.
// Safe to call repeatedly.
func CleanupActiveProbes(ctx context.Context, log logr.Logger, reader client.Reader, writer client.Client, probeNamespace string) (int, error) {
	hasStorageClassLabel, err := labels.NewRequirement(v1alpha1.StorageClassNameLabel, selection.Exists, nil)
	if err != nil {
		return 0, err
	}
	namespaced := []client.ListOption{
		client.InNamespace(probeNamespace),
		client.MatchingLabelsSelector{Selector: labels.NewSelector().Add(*hasStorageClassLabel)},
	}

	steps := []struct {
		gvk    schema.GroupVersionKind
		opts   []client.ListOption
		filter func(*metav1.PartialObjectMetadata) bool
	}{
		{corev1.SchemeGroupVersion.WithKind("Pod"), namespaced, isActiveProbePod},
		{corev1.SchemeGroupVersion.WithKind("PersistentVolumeClaim"), namespaced, isActiveProbePVC},
		{v1alpha1.SchemeGroupVersion.WithKind("StorageClassNodeAvailability"), nil, nil},
		{v1alpha1.SchemeGroupVersion.WithKind("StorageClassAvailability"), nil, nil},
	}

	deleted := 0
	var errs []error
	for _, step := range steps {
		if probeNamespace == "" && step.opts != nil {
			// An empty namespace would list the probe kinds cluster-wide.
			errs = append(errs, fmt.Errorf("%s: probe namespace is not set", step.gvk.Kind))
			continue
		}
		n, err := deleteMatching(ctx, log, reader, writer, step.gvk, step.opts, step.filter)
		deleted += n
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", step.gvk.Kind, err))
			if ctx.Err() != nil {
				break
			}
		}
	}
	return deleted, errors.Join(errs...)
}

// isActiveProbePod reports whether a Pod was created by the active
// StorageClass checks: it carries v1alpha1.StorageClassNameLabel and an owner
// reference to a StorageClassNodeAvailability or a StorageClassAvailability.
// Both checks have always set that reference on their Pods, so a name or a
// label alone never makes a Pod a probe Pod.
func isActiveProbePod(obj *metav1.PartialObjectMetadata) bool {
	return hasProbeLabelAndOwner(obj)
}

// isActiveProbePVC reports whether a PVC was created by the active
// StorageClass checks. Like a Pod it needs v1alpha1.StorageClassNameLabel and
// an owner reference to a probe kind; the volume lifecycle check has always
// set the reference, so a PVC that only carries its name and label is a
// foreign object the check refuses to mount and is not deleted.
//
// The one exception is the node probe PVC created before that probe set an
// owner reference, which the node probe still adopts on its next cycle: it
// carries v1alpha1.NodeNameLabel and the name that
// StorageClassNodeAvailabilitySpec.GenerateName derives from both labels.
func isActiveProbePVC(obj *metav1.PartialObjectMetadata) bool {
	if hasProbeLabelAndOwner(obj) {
		return true
	}
	storageClassName := obj.GetLabels()[v1alpha1.StorageClassNameLabel]
	nodeName := obj.GetLabels()[v1alpha1.NodeNameLabel]
	if storageClassName == "" || nodeName == "" || len(obj.GetOwnerReferences()) > 0 {
		return false
	}
	spec := v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: nodeName, StorageClassName: storageClassName}
	return obj.GetName() == spec.GenerateName()
}

func hasProbeLabelAndOwner(obj *metav1.PartialObjectMetadata) bool {
	if obj.GetLabels()[v1alpha1.StorageClassNameLabel] == "" {
		return false
	}
	for _, owner := range obj.GetOwnerReferences() {
		gv, err := schema.ParseGroupVersion(owner.APIVersion)
		if err != nil || gv.Group != v1alpha1.SchemeGroupVersion.Group {
			continue
		}
		for _, kind := range activeProbeOwnerKinds {
			if owner.Kind == kind {
				return true
			}
		}
	}
	return false
}

func deleteMatching(
	ctx context.Context,
	log logr.Logger,
	reader client.Reader,
	writer client.Client,
	gvk schema.GroupVersionKind,
	listOpts []client.ListOption,
	filter func(*metav1.PartialObjectMetadata) bool,
) (int, error) {
	deleted := 0
	var firstErr error
	cont := ""
	for {
		list := &metav1.PartialObjectMetadataList{}
		list.SetGroupVersionKind(gvk)
		opts := append([]client.ListOption{client.Limit(activeProbeCleanupPageSize), client.Continue(cont)}, listOpts...)
		if err := retryBackoff(ctx, func() error { return reader.List(ctx, list, opts...) }); err != nil {
			return deleted, fmt.Errorf("list: %w", err)
		}

		for i := range list.Items {
			item := &list.Items[i]
			if filter != nil && !filter(item) {
				continue
			}
			if item.GetDeletionTimestamp() != nil {
				continue
			}
			item.SetGroupVersionKind(gvk)
			ok, err := deleteOne(ctx, writer, item)
			if err != nil {
				log.Error(err, "unable to delete active probe object", "kind", gvk.Kind, "object", client.ObjectKeyFromObject(item))
				if isPermanentError(err) || ctx.Err() != nil {
					return deleted, err
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if ok {
				deleted++
				log.Info("deleted active probe object", "kind", gvk.Kind, "object", client.ObjectKeyFromObject(item))
			}
		}

		cont = list.GetContinue()
		if cont == "" {
			return deleted, firstErr
		}
	}
}

// deleteOne deletes obj if it is still the object that was listed. A UID
// precondition keeps an object re-created under the same name in between
// out of this sweep; the next sweep looks at it again.
func deleteOne(ctx context.Context, writer client.Client, obj *metav1.PartialObjectMetadata) (bool, error) {
	uid := obj.GetUID()
	var deleteOpts []client.DeleteOption
	if uid != "" {
		deleteOpts = append(deleteOpts, client.Preconditions{UID: &uid})
	}
	deleted := false
	err := retryBackoff(ctx, func() error {
		err := writer.Delete(ctx, obj, deleteOpts...)
		switch {
		case err == nil:
			deleted = true
			return nil
		case apierrors.IsNotFound(err), apierrors.IsConflict(err):
			return nil
		default:
			return err
		}
	})
	return deleted, err
}
