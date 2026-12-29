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

package target

import (
	"context"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/eligibility"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("replication-target").
		Watches(&corev1.PersistentVolumeClaim{}, handler.EnqueueRequestsFromMapFunc(namespaceOf), builder.WithPredicates(targetClaimChanges())).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(namespaceOfTargetPod(r.Client)), builder.WithPredicates(holder.PodChanges(drapi.TargetAddressAnnotationKey))).
		Complete(r)
}

// namespaceOf maps a target claim to the target groups of its namespace.
func namespaceOf(_ context.Context, o client.Object) []reconcile.Request {
	if o.GetLabels()[drapi.SourceClaimUIDLabelKey] == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: o.GetNamespace()}}}
}

func targetClaimChanges() predicate.Predicate {
	changes := holder.ClaimChanges(drapi.ReplicationEnabledAnnotationKey, drapi.SourceAddressAnnotationKey,
		drapi.TargetAddressAnnotationKey, drapi.SealingKeyAnnotationKey, drapi.SealedSecretAnnotationKey)
	return predicate.Or(changes, predicate.Funcs{UpdateFunc: takeOverReported})
}

func takeOverReported(e event.UpdateEvent) bool {
	o := e.ObjectNew
	if o.GetLabels()[drapi.SourceClaimUIDLabelKey] == "" || o.GetAnnotations()[drapi.ReplicationStatusAnnotationKey] == e.ObjectOld.GetAnnotations()[drapi.ReplicationStatusAnnotationKey] {
		return false
	}
	st, _ := drapi.TargetStatusOf(o)
	return st != nil && st.Reason == drapi.ReasonTakenOver
}

func namespaceOfTargetPod(c client.Reader) handler.MapFunc {
	return func(ctx context.Context, o client.Object) []reconcile.Request {
		pod, ok := o.(*corev1.Pod)
		if !ok || holder.Role(pod) == holder.RoleSource {
			return nil
		}
		req := []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: pod.Namespace}}}
		if holder.Role(pod) == holder.RoleTarget || slices.ContainsFunc(pod.Status.Conditions, func(cond corev1.PodCondition) bool {
			return cond.Type == drapi.ConditionVolumesReady
		}) {
			return req
		}
		for _, name := range eligibility.PodClaims(pod) {
			pvc := &corev1.PersistentVolumeClaim{}
			err := c.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: name}, pvc)
			if (err != nil && !errors.IsNotFound(err)) || holder.IsReplica(pvc) {
				return req
			}
		}
		return nil
	}
}
