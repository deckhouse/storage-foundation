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

package sourceclaim

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/eligibility"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

const workers = 8

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("replication-source-claim").
		// A peer out of reach holds a reconcile up to the request timeout: the other claims go on meanwhile.
		WithOptions(controller.Options{MaxConcurrentReconciles: workers}).
		Watches(&corev1.PersistentVolumeClaim{}, handler.EnqueueRequestsFromMapFunc(sourceClaim(r.Client)), builder.WithPredicates(holder.ClaimChanges())).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(claimsOfPod(r.Client)), builder.WithPredicates(sourcePodChanges())).
		Complete(r)
}

func sourcePodChanges() predicate.Predicate {
	return holder.PodChanges(drapi.ProjectPeersAnnotationKey, drapi.DeviceSizesAnnotationKey,
		drapi.SourceAddressAnnotationKey, drapi.TargetAddressAnnotationKey)
}

func sourceClaim(c client.Reader) handler.MapFunc {
	return func(ctx context.Context, o client.Object) []reconcile.Request {
		if holder.IsServiceClaim(o.GetName()) {
			if o.GetDeletionTimestamp().IsZero() {
				return nil
			}
		} else if o.GetLabels()[drapi.SourceClaimUIDLabelKey] != "" || !hasReplication(ctx, c, o, "") {
			return nil
		}
		return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(o)}}
	}
}

func claimsOfPod(c client.Reader) handler.MapFunc {
	return func(ctx context.Context, o client.Object) []reconcile.Request {
		pod, ok := o.(*corev1.Pod)
		if !ok {
			return nil
		}
		role := holder.Role(pod)
		all := role != "" || drapi.ProjectPeer(pod) != ""
		var reqs []reconcile.Request
		if role == holder.RoleSource {
			for _, ref := range pod.OwnerReferences {
				if ref.Kind != "Pod" {
					continue
				}
				owner := &corev1.Pod{}
				if err := c.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: ref.Name}, owner); err == nil && owner.UID == ref.UID {
					for _, name := range eligibility.PodClaims(owner) {
						reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: pod.Namespace, Name: name}})
					}
				}
			}
		}
		for _, name := range eligibility.PodClaims(pod) {
			if role == holder.RoleTarget && !holder.IsServiceClaim(name) {
				continue
			}
			if all || replicationConcerns(ctx, c, pod, name) {
				reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: pod.Namespace, Name: name}})
			}
		}
		return reqs
	}
}

func replicationConcerns(ctx context.Context, c client.Reader, pod *corev1.Pod, claim string) bool {
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: claim}, pvc); err != nil {
		return !apierrors.IsNotFound(err)
	}
	return pvc.Labels[drapi.SourceClaimUIDLabelKey] == "" && hasReplication(ctx, c, pvc, pod.UID)
}

func hasReplication(ctx context.Context, c client.Reader, pvc client.Object, exclude types.UID) bool {
	if _, ok := pvc.GetAnnotations()[drapi.ReplicationStatusAnnotationKey]; ok {
		return true
	}
	pods, err := eligibility.PodsWithClaim(ctx, c, pvc.GetNamespace(), pvc.GetName())
	if err != nil {
		return true
	}
	for i := range pods {
		p := &pods[i]
		if p.UID != exclude && !holder.IsHolder(p) && drapi.ProjectPeer(p) != "" {
			return true
		}
	}
	return false
}
