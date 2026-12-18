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

	corev1 "k8s.io/api/core/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// errProbePVCDeleting is returned by the probe PVC helpers when the PVC left
// by an earlier cycle is still being deleted: a pod created on it would
// never be schedulable, so the caller waits and retries instead.
var errProbePVCDeleting = errors.New("probe PVC is being deleted")

// probePodOverdue reports whether a probe pod has been around for longer than
// maxProbeDuration. The pod's own creation time decides: LastProbeTime is
// persisted in a separate status update after the pod is created, so it can be
// missing (the update was lost) or stale (left from the previous cycle), and
// judging by it would either never time the pod out or kill a fresh pod.
// LastProbeTime is only the fallback for a pod with no creation time.
func probePodOverdue(pod *corev1.Pod, lastProbeTime *metav1.Time, now time.Time, maxProbeDuration time.Duration) bool {
	if !pod.CreationTimestamp.IsZero() {
		return now.Sub(pod.CreationTimestamp.Time) > maxProbeDuration
	}
	return lastProbeTime != nil && now.Sub(lastProbeTime.Time) > maxProbeDuration
}

// stalledProbePodMessage explains why an overdue probe pod has not finished:
// its PVC is gone (so the pod can never be scheduled), the pod was never
// scheduled, or it simply did not finish.
func stalledProbePodMessage(ctx context.Context, c client.Client, namespace string, pod *corev1.Pod, maxProbeDuration time.Duration) string {
	var pvc corev1.PersistentVolumeClaim
	err := c.Get(ctx, types.NamespacedName{Name: pod.Name, Namespace: namespace}, &pvc)
	switch {
	case k8errors.IsNotFound(err):
		return fmt.Sprintf("probe PVC %q is missing, the probe pod cannot run (did not finish within maxProbeDuration %s)", pod.Name, maxProbeDuration)
	case err == nil && pvc.DeletionTimestamp != nil:
		return fmt.Sprintf("probe PVC %q is being deleted, the probe pod cannot run (did not finish within maxProbeDuration %s)", pod.Name, maxProbeDuration)
	}

	if pod.Status.Phase == corev1.PodPending {
		for _, condition := range pod.Status.Conditions {
			if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
				return fmt.Sprintf("probe pod was not scheduled within %s: %s", maxProbeDuration, condition.Message)
			}
		}
	}

	return fmt.Sprintf("probe pod did not finish within maxProbeDuration (%s)", maxProbeDuration)
}
