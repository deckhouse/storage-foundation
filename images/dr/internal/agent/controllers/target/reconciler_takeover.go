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
	"fmt"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/replica"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
	"github.com/deckhouse/storage-foundation/images/dr/internal/replstatus"
)

// release takes the replica over once a user released one of its claims, and tells all of them.
func (r *Reconciler) release(ctx context.Context, pod *corev1.Pod, resource string) error {
	// The cache may not show the take-over this holder reported yet.
	fresh, err := r.claims(ctx, r.APIReader, pod)
	if err != nil {
		return err
	}
	if !released(fresh) || takenOver(fresh, pod) {
		return nil
	}
	// DRBD is down after a take-over: a second one sees nothing, the claims not told yet get what the others got.
	if st := takeOverOf(fresh, pod); st != nil {
		return reportTakeOver(ctx, r.Client, fresh, st.Message, st.ConsistentCopy)
	}
	if rs := r.Replicas.Get(resource); !rs.HasVolumes(len(fresh)) {
		layouts, err := r.layouts(ctx, pod, resource, fresh)
		if err != nil {
			return err
		}
		if _, err := r.prepareVolumes(ctx, resource, layouts); err != nil {
			return err
		}
	}
	msg, consistent, err := r.takeOver(ctx, resource, len(fresh))
	if err != nil {
		return fmt.Errorf("taking the replica over: %w", err)
	}
	return reportTakeOver(ctx, r.Client, fresh, msg, consistent)
}

func (r *Reconciler) takeOver(ctx context.Context, resource string, volumes int) (string, bool, error) {
	unlock := r.Replicas.Lock(resource)
	defer unlock()
	defer r.Replicas.RequestDisconnect(resource)()
	rs := r.Replicas.Get(resource)
	res, err := r.DRBD.Status(ctx, resource)
	if err != nil {
		return "", false, err
	}
	if !rs.HasVolumes(volumes) {
		return "", false, fmt.Errorf("replica %s is missing volumes", resource)
	}
	lost := replica.LostVolumes(res, volumes, rs.Volumes)
	if err := r.DRBD.ForceDown(ctx, resource); err != nil {
		return "", false, fmt.Errorf("taking DRBD down: %w", err)
	}
	var rolledBack, inconsistent, failed []string
	for vol := range volumes {
		v := rs.Volumes[vol]
		m := resyncsnap.NewManager(r.DM, v.Layout)
		if lost[vol] {
			failed = append(failed, strconv.Itoa(vol))
			if err := m.Remove(ctx); err != nil {
				return "", false, fmt.Errorf("removing the snapshot layers: %w", err)
			}
			continue
		}
		has, seen := diskHoldsPoint(res.DiskState(vol))
		if !seen {
			has = v.Point
		}
		st, err := m.State(ctx)
		if err != nil {
			return "", false, err
		}
		switch st {
		case resyncsnap.StateArmed, resyncsnap.StateMerging:
			if err := m.Rollback(ctx, time.Second); err != nil {
				return "", false, fmt.Errorf("rolling the interrupted resync of volume %d back: %w", vol, err)
			}
			rolledBack = append(rolledBack, strconv.Itoa(vol))
		case resyncsnap.StateInvalid:
			inconsistent = append(inconsistent, strconv.Itoa(vol))
		default:
			if !has {
				inconsistent = append(inconsistent, strconv.Itoa(vol))
			}
		}
		if err := m.Remove(ctx); err != nil {
			return "", false, fmt.Errorf("removing the snapshot layers: %w", err)
		}
	}
	msg, consistent := takeOverVerdict(volumes, rolledBack, inconsistent, failed)
	log.FromContext(ctx).Info("took the replica over", "resource", resource, "message", msg, "consistent", consistent,
		"rolledBack", rolledBack, "inconsistent", inconsistent, "failed", failed)
	return msg, consistent, r.Replicas.Forget(resource)
}

func reportTakeOver(ctx context.Context, c client.Client, claims []*corev1.PersistentVolumeClaim, msg string, consistent bool) error {
	for _, pvc := range claims {
		st := drapi.TargetStatus{SourcePeer: pvc.Annotations[drapi.SourcePeerNameAnnotationKey], ConsistentCopy: consistent,
			Replication: drapi.Replication{Reason: drapi.ReasonTakenOver, Message: msg}}
		// A new time even over an old TakenOver: it tells the controller that this holder took its claims over.
		replstatus.Transition(nil, &st.Replication, time.Now())
		if err := replstatus.WriteTarget(ctx, c, pvc, st, time.Now()); err != nil {
			return err
		}
	}
	return nil
}

func takenOver(claims []*corev1.PersistentVolumeClaim, pod *corev1.Pod) bool {
	for _, c := range claims {
		if replstatus.TookOver(c, pod) == nil {
			return false
		}
	}
	return true
}

func takeOverOf(claims []*corev1.PersistentVolumeClaim, pod *corev1.Pod) *drapi.TargetStatus {
	for _, c := range claims {
		if st := replstatus.TookOver(c, pod); st != nil {
			return st
		}
	}
	return nil
}

func released(claims []*corev1.PersistentVolumeClaim) bool {
	for _, c := range claims {
		if !drapi.ReplicationEnabled(c) {
			return true
		}
	}
	return false
}

func takeOverVerdict(volumes int, rolledBack, inconsistent, failed []string) (string, bool) {
	msg := "Taken over."
	switch {
	case len(failed) > 0:
		msg = "Taken over while the disks of the volumes " + strings.Join(failed, ", ") + " failed: the volumes hold data of different moments."
	case len(inconsistent) > 0:
		msg = "Taken over while the data of the volumes " + strings.Join(inconsistent, ", ") + " were not consistent."
	case len(rolledBack) > 0 && len(rolledBack) < volumes:
		msg = "Taken over, the volumes " + strings.Join(rolledBack, ", ") + " were rolled back to the last point they held: the volumes may hold data of different moments."
	case len(rolledBack) > 0:
		msg = "Taken over, the volumes were rolled back to the last point they held together."
	}
	consistent := len(failed) == 0 && len(inconsistent) == 0 &&
		(len(rolledBack) == 0 || len(rolledBack) == volumes)
	return msg, consistent
}
