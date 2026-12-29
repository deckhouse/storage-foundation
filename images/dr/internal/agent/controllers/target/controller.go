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

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	changes := holder.ClaimChanges(drapi.ReplicationEnabledAnnotationKey, drapi.SourceAddressAnnotationKey,
		drapi.SourcePeerNameAnnotationKey, drapi.SourceSessionAnnotationKey, drapi.ReplicaSessionAnnotationKey)
	return ctrl.NewControllerManagedBy(mgr).
		Named("replication-target").
		For(&corev1.Pod{}, builder.WithPredicates(holder.WithRole(holder.RoleTarget), holder.PodChanges(drapi.TargetAddressAnnotationKey))).
		// The target claims of a holder tell its source and its take-over.
		Watches(&corev1.PersistentVolumeClaim{}, handler.EnqueueRequestsFromMapFunc(holdersOfTargetClaim(r.Client)), builder.WithPredicates(changes)).
		Complete(r)
}

func holdersOfTargetClaim(c client.Reader) handler.MapFunc {
	return func(ctx context.Context, o client.Object) []reconcile.Request {
		if o.GetLabels()[drapi.SourceClaimUIDLabelKey] == "" {
			return nil
		}
		pods, err := holder.ForClaim(ctx, c, o.GetNamespace(), o.GetName())
		if err != nil {
			return nil
		}
		var reqs []reconcile.Request
		for i := range pods {
			h := &pods[i]
			if holder.Role(h) == holder.RoleTarget {
				reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(h)})
			}
		}
		return reqs
	}
}
