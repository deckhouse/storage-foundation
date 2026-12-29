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

// Package replstatus derives the replication status the claims show.
package replstatus

import (
	"context"
	"encoding/json"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

// WasConnected tells whether a replication with the reason made its DRBD connection once.
func WasConnected(r drapi.Reason) bool {
	switch r {
	case drapi.ReasonInitialSync, drapi.ReasonResync, drapi.ReasonStreaming, drapi.ReasonDisconnected:
		return true
	default:
	}
	return false
}

func NotUp(c *corev1.PersistentVolumeClaim, disconnected string, mayDisconnect bool) drapi.TargetStatus {
	old, _ := drapi.TargetStatusOf(c)
	st := drapi.TargetStatus{SourcePeer: c.Annotations[drapi.SourcePeerNameAnnotationKey], ConsistentCopy: old != nil && old.ConsistentCopy}
	var was drapi.Reason
	if old != nil {
		was = old.Reason
	}
	switch {
	case c.Annotations[drapi.SourceAddressAnnotationKey] == "":
		st.Reason, st.Message = drapi.ReasonStopped, "The source stopped."
	case mayDisconnect && WasConnected(was):
		st.Reason, st.Message = drapi.ReasonDisconnected, disconnected
	default:
		st.Reason, st.Message = drapi.ReasonStarting, "Waiting for the replica to be placed."
	}
	return st
}

func WriteTarget(ctx context.Context, c client.Client, pvc *corev1.PersistentVolumeClaim, st drapi.TargetStatus, now time.Time) error {
	if st.LastTransitionTime.IsZero() {
		var prev *drapi.Replication
		if old, _ := drapi.TargetStatusOf(pvc); old != nil {
			prev = &old.Replication
		}
		Transition(prev, &st.Replication, now)
	}
	return Write(ctx, c, pvc, &st)
}

// Write puts the status on the claim when it changed.
func Write(ctx context.Context, c client.Client, pvc *corev1.PersistentVolumeClaim, st any) error {
	value := ""
	if st != nil {
		b, err := json.Marshal(st)
		if err != nil {
			return err
		}
		value = string(b)
	}
	return kube.PatchAnnotations(ctx, c, pvc, map[string]string{drapi.ReplicationStatusAnnotationKey: value})
}

// TookOver is the status of the target claim when the holder pod took it over, nil until then.
func TookOver(pvc *corev1.PersistentVolumeClaim, holder *corev1.Pod) *drapi.TargetStatus {
	st, _ := drapi.TargetStatusOf(pvc)
	if st == nil || st.Reason != drapi.ReasonTakenOver || st.LastTransitionTime.Before(&holder.CreationTimestamp) {
		return nil
	}
	return st
}

// Transition keeps the time of the last change of the reason.
func Transition(old *drapi.Replication, cur *drapi.Replication, now time.Time) {
	if old != nil && old.Reason == cur.Reason {
		cur.LastTransitionTime = old.LastTransitionTime
		return
	}
	cur.LastTransitionTime = metav1.NewTime(now.UTC().Truncate(time.Second))
}
