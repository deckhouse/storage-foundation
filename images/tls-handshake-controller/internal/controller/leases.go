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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	LeaseNodeAnnotation     = "storage.deckhouse.io/node-name"
	LeasePodUIDAnnotation   = "storage.deckhouse.io/pod-uid"
	LeaseChecksumAnnotation = "storage.deckhouse.io/applied-checksum"
	LeaseStateAnnotation    = "storage.deckhouse.io/state"
)

func leaseName(nodeUID string) string {
	sum := sha256.Sum256([]byte(nodeUID))
	return "tlshd-" + hex.EncodeToString(sum[:8])
}

func (r *Reconciler) aggregateLeases(ctx context.Context, checksum string, now time.Time) (string, string, string, error) {
	reader := r.reader()
	var nodes corev1.NodeList
	if err := reader.List(ctx, &nodes); err != nil {
		return "False", "DaemonUnavailable", "Unable to list target nodes", err
	}
	var pods corev1.PodList
	if err := reader.List(ctx, &pods, client.InNamespace(ControllerNamespace), client.MatchingLabels{"app": "tlshd"}); err != nil {
		return "False", "DaemonUnavailable", "Unable to list tlshd Pods", err
	}
	var leases coordinationv1.LeaseList
	if err := reader.List(ctx, &leases, client.InNamespace(ControllerNamespace)); err != nil {
		return "False", "DaemonUnavailable", "Unable to list node acknowledgements", err
	}
	podsByNode := make(map[string]corev1.Pod)
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp.IsZero() && pod.Spec.NodeName != "" {
			podsByNode[pod.Spec.NodeName] = pod
		}
	}
	leasesByName := make(map[string]coordinationv1.Lease)
	for _, lease := range leases.Items {
		if strings.HasPrefix(lease.Name, "tlshd-") {
			leasesByName[lease.Name] = lease
		}
	}
	var missing []string
	var unsupported []string
	for _, node := range nodes.Items {
		if node.Labels[corev1.LabelOSStable] != "linux" {
			continue
		}
		if node.Labels["storage.deckhouse.io/tls-handshake"] == "unsupported" {
			unsupported = append(unsupported, node.Name)
			continue
		}
		pod, ok := podsByNode[node.Name]
		lease, leaseOK := leasesByName[leaseName(string(node.UID))]
		valid := ok && leaseOK && lease.Annotations[LeaseNodeAnnotation] == node.Name && lease.Annotations[LeasePodUIDAnnotation] == string(pod.UID) && lease.Annotations[LeaseChecksumAnnotation] == checksum && lease.Annotations[LeaseStateAnnotation] == "Active" && lease.Spec.RenewTime != nil && now.Sub(lease.Spec.RenewTime.Time) <= 30*time.Second && now.Sub(lease.Spec.RenewTime.Time) >= 0
		if valid {
			valid = false
			for _, owner := range lease.OwnerReferences {
				if owner.Kind == "Pod" && owner.UID == pod.UID {
					valid = true
					break
				}
			}
		}
		if !valid {
			missing = append(missing, node.Name)
		}
	}
	if len(missing) == 0 {
		if len(unsupported) != 0 {
			sort.Strings(unsupported)
			return "False", "UnsupportedNodes", fmt.Sprintf("%d Linux nodes do not support kernel TLS handshake: %s", len(unsupported), strings.Join(unsupported, ", ")), nil
		}
		return "True", "Active", "TLS handshake service has applied the current configuration on all target nodes", nil
	}
	sort.Strings(missing)
	shown := missing
	if len(shown) > 10 {
		shown = shown[:10]
	}
	return "False", "DaemonUnavailable", fmt.Sprintf("%d target nodes have no fresh acknowledgement for the current checksum: %s", len(missing), strings.Join(shown, ", ")), nil
}
