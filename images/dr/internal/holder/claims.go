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

package holder

import (
	"context"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/drapi"
)

const (
	ClaimIndex          = "dr.holder.claim"
	metadataClaimPrefix = "d8sf-meta-"
	snapshotClaimPrefix = "d8sf-snap-"
)

// MetadataClaimName is the claim of the DRBD metadata.
func MetadataClaimName(claimUID types.UID) string { return metadataClaimPrefix + string(claimUID) }

func SourceUID(meta string) types.UID {
	uid, ok := strings.CutPrefix(meta, metadataClaimPrefix)
	if !ok {
		return ""
	}
	return types.UID(uid)
}

// SnapshotClaimName is the claim of the copy-on-write areas of the resync snapshots of a target claim.
func SnapshotClaimName(claimUID types.UID) string { return snapshotClaimPrefix + string(claimUID) }

// IsServiceClaim tells whether the claim is one the module keeps for a replicated claim.
func IsServiceClaim(name string) bool {
	return strings.HasPrefix(name, metadataClaimPrefix) || strings.HasPrefix(name, snapshotClaimPrefix)
}

// IsReplica tells whether the claim is a target claim that is not taken over yet.
func IsReplica(pvc metav1.Object) bool {
	return pvc.GetLabels()[drapi.SourceClaimUIDLabelKey] != "" && drapi.ReplicationEnabled(pvc)
}

func MountedClaims(o client.Object) []string {
	pod, ok := o.(*corev1.Pod)
	if !ok || !IsHolder(pod) {
		return nil
	}
	return append(Claims(pod, Data), Claims(pod, Meta)...)
}

func ForClaim(ctx context.Context, c client.Reader, ns, name string) ([]corev1.Pod, error) {
	pods := &corev1.PodList{}
	err := c.List(ctx, pods, client.InNamespace(ns), client.MatchingFields{ClaimIndex: name})
	return pods.Items, err
}
