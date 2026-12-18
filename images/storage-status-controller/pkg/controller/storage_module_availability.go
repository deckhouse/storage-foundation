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
	"fmt"
	"slices"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/conditions"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/reconcileutil"
)

const (
	storageModuleAvailabilityControllerName = "storage-module-availability"

	// lastProbeTimeMinInterval bounds how often LastProbeTime is written when
	// nothing else about the status changed. This reconciler polls far more
	// often (seconds) than StorageClassNodeAvailability's real PVC+Pod probe
	// (minutes), so writing LastProbeTime on every single reconcile would be
	// a steady stream of no-op status updates; this caps it to roughly once
	// a minute in the steady state while still updating immediately whenever
	// a condition actually changes.
	lastProbeTimeMinInterval = time.Minute
)

// StorageModuleAvailabilityReconciler drives the
// component-readiness check: for every storage module discoverStorageModules
// finds, whether each of its components (controller, node plugin) has at least
// one ready pod -- and, if not, whether its workload asks for pods at all.
//
// The set of objects follows the modules deployed in the cluster:
// EnsureModuleAvailabilities creates the object of a module once it appears,
// and Reconcile re-checks each one on a timer and deletes the object of a
// module that is gone.
type StorageModuleAvailabilityReconciler interface {
	reconcile.Reconciler
	EnsureModuleAvailabilities(ctx context.Context) error
}

type storageModuleAvailabilityReconciler struct {
	client       client.Client
	log          logr.Logger
	pollInterval time.Duration
}

func NewStorageModuleAvailabilityReconciler(c client.Client, log logr.Logger, pollInterval time.Duration) StorageModuleAvailabilityReconciler {
	return &storageModuleAvailabilityReconciler{
		client:       c,
		log:          log,
		pollInterval: pollInterval,
	}
}

func AddStorageModuleAvailabilityReconcilerToManager(mgr manager.Manager, pollInterval time.Duration) error {
	log := mgr.GetLogger().WithValues("controller", storageModuleAvailabilityControllerName)
	reconciler := NewStorageModuleAvailabilityReconciler(mgr.GetClient(), log, pollInterval).(*storageModuleAvailabilityReconciler)

	if err := mgr.Add(manager.RunnableFunc(reconciler.ensureModuleAvailabilitiesUntilDone)); err != nil {
		return fmt.Errorf("adding StorageModuleAvailability seeding runnable: %w", err)
	}

	return builder.
		ControllerManagedBy(mgr).
		Named(storageModuleAvailabilityControllerName).
		For(&v1alpha1.StorageModuleAvailability{}).
		Complete(reconciler)
}

// ensureModuleAvailabilitiesUntilDone runs EnsureModuleAvailabilities every
// poll interval until ctx is done, so a module enabled after the controller
// started gets its object too.
func (r *storageModuleAvailabilityReconciler) ensureModuleAvailabilitiesUntilDone(ctx context.Context) error {
	ticker := time.NewTicker(r.pollInterval)
	defer ticker.Stop()
	for {
		if err := r.EnsureModuleAvailabilities(ctx); err != nil {
			r.log.Error(err, "Unable to create StorageModuleAvailability objects for the storage modules")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// EnsureModuleAvailabilities creates the StorageModuleAvailability object for
// every storage module deployed in the cluster that has none yet.
func (r *storageModuleAvailabilityReconciler) EnsureModuleAvailabilities(ctx context.Context) error {
	modules, err := discoverStorageModules(ctx, r.client)
	if err != nil {
		return err
	}

	for _, module := range modules {
		var existing v1alpha1.StorageModuleAvailability
		err := r.client.Get(ctx, types.NamespacedName{Name: module.Name}, &existing)
		if err == nil {
			continue
		}
		if !k8errors.IsNotFound(err) {
			return fmt.Errorf("getting StorageModuleAvailability %q: %w", module.Name, err)
		}

		sma := &v1alpha1.StorageModuleAvailability{
			ObjectMeta: metav1.ObjectMeta{Name: module.Name},
			Spec:       v1alpha1.StorageModuleAvailabilitySpec{ModuleName: module.Name},
		}
		if err := r.client.Create(ctx, sma); err != nil && !k8errors.IsAlreadyExists(err) {
			return fmt.Errorf("creating StorageModuleAvailability %q: %w", module.Name, err)
		}
		r.log.Info("Created StorageModuleAvailability", "name", module.Name)
	}
	return nil
}

// Reconcile implements reconcile.Reconciler. A status write conflict (the
// agent and the controller update the same objects) is a quiet retry, not an
// error.
func (r *storageModuleAvailabilityReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	result, err := r.reconcileObject(ctx, req)
	return reconcileutil.QuietConflict(r.log, result, err)
}

func (r *storageModuleAvailabilityReconciler) reconcileObject(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("requestName", req.Name)

	var sma v1alpha1.StorageModuleAvailability
	if err := r.client.Get(ctx, req.NamespacedName, &sma); err != nil {
		if k8errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, err
	}

	modules, err := discoverStorageModules(ctx, r.client)
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("discovering storage modules: %w", err)
	}

	module, known := moduleByName(modules, sma.Spec.ModuleName)
	if !known {
		// The module was disabled or removed. Nothing can check it any more,
		// so delete the object instead of leaving it reporting whatever it
		// last saw: nobody looks at the availability of a module that is
		// gone, and left in place it would stay forever.
		log.Info("Module is no longer deployed, deleting StorageModuleAvailability", "moduleName", sma.Spec.ModuleName)
		if err := r.client.Delete(ctx, &sma); err != nil && !k8errors.IsNotFound(err) {
			return reconcile.Result{}, fmt.Errorf("deleting orphaned StorageModuleAvailability: %w", err)
		}
		return reconcile.Result{}, nil
	}

	statusChanged := false
	checks := make(map[string]bool, len(module.Components))
	for _, component := range module.Components {
		checks[component.Check] = true
		condition, err := r.checkComponent(ctx, module, component)
		if err != nil {
			return reconcile.Result{}, fmt.Errorf("checking component %q: %w", component.Check, err)
		}
		if conditions.SetConditionIfChanged(&sma.Status, condition) {
			statusChanged = true
		}
	}
	for _, condition := range slices.Clone(sma.Status.Conditions) {
		if !checks[condition.Type] && conditions.RemoveIfPresent(&sma.Status, condition.Type) {
			statusChanged = true
		}
	}

	now := metav1.Now()
	stale := sma.Status.LastProbeTime == nil || now.Sub(sma.Status.LastProbeTime.Time) >= lastProbeTimeMinInterval
	if statusChanged || stale {
		sma.Status.LastProbeTime = &now
		if err := r.client.Status().Update(ctx, &sma); err != nil {
			return reconcile.Result{}, fmt.Errorf("updating StorageModuleAvailability status: %w", err)
		}
		log.V(1).Info("Updated StorageModuleAvailability status", "statusChanged", statusChanged)
	}

	return reconcile.Result{RequeueAfter: r.pollInterval}, nil
}

// checkComponent reports whether one component of a module has a ready pod.
// Ported from upmeter's StorageComponentReady: an empty pod list is only an
// outage if the component's workload asks for pods -- otherwise a component
// scaled to zero, or a node plugin whose nodeSelector matches no node, would
// read as a permanent, unrecoverable outage.
func (r *storageModuleAvailabilityReconciler) checkComponent(ctx context.Context, module StorageModule, component StorageComponent) (metav1.Condition, error) {
	if component.Workload == "" {
		return metav1.Condition{
			Type:   component.Check,
			Status: metav1.ConditionUnknown,
			Reason: v1alpha1.UnreachableReason,
			Message: fmt.Sprintf(
				"no Deployment or DaemonSet of module %q in %q has the %s role: the module does not deploy this component",
				module.Name, module.Namespace, component.Check),
		}, nil
	}

	selector, err := component.podSelector()
	if err != nil {
		return metav1.Condition{}, fmt.Errorf("parsing selector %q: %w", component.Selector, err)
	}

	var pods corev1.PodList
	if err := r.client.List(ctx, &pods, client.InNamespace(module.Namespace), client.MatchingLabelsSelector{Selector: selector}); err != nil {
		return metav1.Condition{}, fmt.Errorf("listing pods %q in %q: %w", component.Selector, module.Namespace, err)
	}

	for i := range pods.Items {
		if isPodReady(&pods.Items[i]) {
			return metav1.Condition{
				Type:    component.Check,
				Status:  metav1.ConditionTrue,
				Reason:  v1alpha1.ReadyReason,
				Message: fmt.Sprintf("component has a ready pod matching %q in %q", component.Selector, module.Namespace),
			}, nil
		}
	}

	if len(pods.Items) > 0 || component.WantsPods {
		return metav1.Condition{
			Type:    component.Check,
			Status:  metav1.ConditionFalse,
			Reason:  v1alpha1.FailureReason,
			Message: fmt.Sprintf("no ready pods matching %q in %q", component.Selector, module.Namespace),
		}, nil
	}

	return metav1.Condition{
		Type:   component.Check,
		Status: metav1.ConditionUnknown,
		Reason: v1alpha1.PendingReason,
		Message: fmt.Sprintf(
			"%s in %q asks for no pods matching %q: the module deploys this component nowhere",
			component.Workload, module.Namespace, component.Selector),
	}, nil
}

func moduleByName(modules []StorageModule, name string) (StorageModule, bool) {
	for _, module := range modules {
		if module.Name == name {
			return module, true
		}
	}
	return StorageModule{}, false
}

// isPodReady reports whether a pod's Ready condition is True.
func isPodReady(pod *corev1.Pod) bool {
	for _, cond := range pod.Status.Conditions {
		if cond.Type != corev1.PodReady {
			continue
		}
		return cond.Status == corev1.ConditionTrue
	}
	return false
}
