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
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
	"github.com/deckhouse/storage-foundation/images/dr/internal/replstatus"
)

// reportClaim tells the state of a target claim no agent reports on.
func (r *Reconciler) reportClaim(ctx context.Context, c *corev1.PersistentVolumeClaim, h *corev1.Pod) error {
	if holder.Running(h) {
		return nil
	}
	old, _ := drapi.TargetStatusOf(c)
	enabled := drapi.ReplicationEnabled(c)
	if !enabled && (h != nil || old != nil && old.Reason == drapi.ReasonTakenOver) {
		return nil
	}
	st := replstatus.NotUp(c, "The holder of the replica does not run.", h != nil)
	if !enabled {
		// Nothing ran on the claim: it holds what it held when the source stopped.
		if err := deleteServiceClaims(ctx, r.Client, c); err != nil {
			return err
		}
		st.Reason, st.Message = drapi.ReasonTakenOver, "Taken over."
		if !st.ConsistentCopy {
			st.Message += " The data are not consistent."
		}
	}
	return replstatus.WriteTarget(ctx, r.Client, c, st, kube.Now(r.Clock))
}

// markWaitingPods tell the pods of the target claims that they wait for the take-over.
func (r *Reconciler) markWaitingPods(ctx context.Context, ns string, claims map[string]*corev1.PersistentVolumeClaim) error {
	pods := &corev1.PodList{}
	if err := r.Client.List(ctx, pods, client.InNamespace(ns)); err != nil {
		return err
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if holder.IsHolder(p) || !kube.Live(p) {
			continue
		}
		var waiting []string
		for _, v := range p.Spec.Volumes {
			if v.PersistentVolumeClaim == nil {
				continue
			}
			if c := claims[v.PersistentVolumeClaim.ClaimName]; c != nil && drapi.ReplicationEnabled(c) {
				waiting = append(waiting, c.Name)
			}
		}
		if err := setVolumesReady(ctx, r.Client, p, waiting); err != nil {
			return err
		}
	}
	return nil
}

// setVolumesReady sets the condition of a pod that waits for the replicas, and removes it from a pod that does not.
func setVolumesReady(ctx context.Context, c client.Client, p *corev1.Pod, waiting []string) error {
	i := slices.IndexFunc(p.Status.Conditions, func(c corev1.PodCondition) bool { return c.Type == drapi.ConditionVolumesReady })
	var patch any
	switch {
	case len(waiting) == 0 && i < 0:
		return nil
	case len(waiting) == 0:
		patch = map[string]any{"status": map[string]any{"conditions": []any{map[string]any{"type": drapi.ConditionVolumesReady, "$patch": "delete"}}}}
	default:
		msg := fmt.Sprintf("The claims %s are replicas: the pod starts once they are taken over by removing their annotation %s.",
			strings.Join(waiting, ", "), drapi.ReplicationEnabledAnnotationKey)
		if i >= 0 && p.Status.Conditions[i].Message == msg && p.Status.Conditions[i].Status == corev1.ConditionFalse {
			return nil
		}
		patch = map[string]any{"status": map[string]any{"conditions": []any{map[string]any{
			"type": drapi.ConditionVolumesReady, "status": corev1.ConditionFalse, "reason": drapi.ReasonWaitingForReplica,
			"message": msg, "lastTransitionTime": time.Now().UTC().Format(time.RFC3339),
		}}}}
	}
	b, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	return client.IgnoreNotFound(c.Status().Patch(ctx, p, client.RawPatch(types.StrategicMergePatchType, b)))
}
