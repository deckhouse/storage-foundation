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
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/peering"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/provision"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/seal"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

// peerTarget is the target claim.
type peerTarget struct {
	client client.Client
	self   string
	claim  *corev1.PersistentVolumeClaim
	status *drapi.TargetStatus
	err    string
}

// absent tells whether the peer answered that the target claim does not exist.
func (t peerTarget) absent() bool { return t.err == "" && t.claim == nil }

func (r *Reconciler) target(ctx context.Context, pvc *corev1.PersistentVolumeClaim, peer string) peerTarget {
	if err := r.Peer.Paired(ctx, peer, pvc.Namespace); err != nil {
		if errors.Is(err, peering.ErrPeerNotPaired) {
			return peerTarget{err: fmt.Sprintf("The project peer %s is not paired: %v.", peer, err)}
		}
		return unreachable(peer, err)
	}
	pc, self, err := r.Peer.Client(ctx, peer)
	if err != nil {
		return unreachable(peer, err)
	}
	t := peerTarget{client: pc, self: self, claim: &corev1.PersistentVolumeClaim{}}
	err = pc.Get(ctx, client.ObjectKeyFromObject(pvc), t.claim)
	switch {
	case apierrors.IsNotFound(err):
		t.claim = nil
	case err != nil:
		return unreachable(peer, err)
	default:
		t.status, _ = drapi.TargetStatusOf(t.claim)
	}
	return t
}

func unreachable(peer string, err error) peerTarget {
	return peerTarget{err: fmt.Sprintf("The project peer %s is out of reach: %v.", peer, err)}
}

// exchangeAddresses gives the target the address of the source and its DRBD secret and the source the address of
// the target.
func (r *Reconciler) exchangeAddresses(ctx context.Context, pvc *corev1.PersistentVolumeClaim, t peerTarget, h *corev1.Pod) error {
	meta := &corev1.PersistentVolumeClaim{}
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: pvc.Namespace, Name: holder.MetadataClaimName(pvc.UID)}, meta); err != nil {
		return client.IgnoreNotFound(err)
	}
	session := string(meta.UID)
	set := map[string]string{
		drapi.SourceAddressAnnotationKey: h.Annotations[drapi.SourceAddressAnnotationKey],
		drapi.SourceSessionAnnotationKey: session,
	}
	if key := t.claim.Annotations[drapi.SealingKeyAnnotationKey]; key != "" && t.claim.Annotations[drapi.SealedSecretAnnotationKey] == "" {
		secret, err := provision.EnsureSharedSecret(ctx, r.Client, r.Config.APIReader, r.Config.Namespace, holder.SharedSecretName(h.Name))
		if err != nil {
			return err
		}
		sealed, err := seal.Seal(key, []byte(secret))
		if err != nil {
			return fmt.Errorf("sealing the DRBD secret for the target: %w", err)
		}
		set[drapi.SealedSecretAnnotationKey] = sealed
	}
	if err := kube.PatchAnnotations(ctx, t.client, t.claim, set); err != nil {
		log.FromContext(ctx).Info("updating the target claim in the project peer", "claim", t.claim.Name, "err", err.Error())
	}
	if t.claim.Annotations[drapi.ReplicaSessionAnnotationKey] != session {
		return nil
	}
	return kube.PatchAnnotations(ctx, r.Client, h, map[string]string{drapi.TargetAddressAnnotationKey: t.claim.Annotations[drapi.TargetAddressAnnotationKey]})
}

func targetClaim(src *corev1.PersistentVolumeClaim, self string, size int64) *corev1.PersistentVolumeClaim {
	block := corev1.PersistentVolumeBlock
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: src.Namespace,
			Name:      src.Name,
			Labels:    map[string]string{drapi.SourceClaimUIDLabelKey: string(src.UID)},
			Annotations: map[string]string{
				drapi.ReplicationEnabledAnnotationKey: "true",
				drapi.SourcePeerNameAnnotationKey:     self,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      src.Spec.AccessModes,
			VolumeMode:       &block,
			StorageClassName: src.Spec.StorageClassName,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: *resource.NewQuantity(size, resource.BinarySI)},
			},
		},
	}
}

func growTarget(ctx context.Context, size int64, t peerTarget, peer string) *drapi.Replication {
	need := resource.NewQuantity(size, resource.BinarySI)
	if t.claim.Spec.Resources.Requests.Storage().Cmp(*need) < 0 {
		patch := client.MergeFrom(t.claim.DeepCopy())
		if t.claim.Spec.Resources.Requests == nil {
			t.claim.Spec.Resources.Requests = corev1.ResourceList{}
		}
		t.claim.Spec.Resources.Requests[corev1.ResourceStorage] = *need
		if err := t.client.Patch(ctx, t.claim, patch); err != nil {
			return &drapi.Replication{Reason: drapi.ReasonResizingTarget, Message: fmt.Sprintf("The target claim %s in the project peer %s can not grow to %s: %v.", t.claim.Name, peer, need, err)}
		}
	}
	have := t.claim.Status.Capacity.Storage()
	if have.Cmp(*need) >= 0 {
		return nil
	}
	msg := fmt.Sprintf("The target claim %s in the project peer %s grows from %s to %s.", t.claim.Name, peer, have, need)
	for _, c := range t.claim.Status.Conditions {
		if c.Type == corev1.PersistentVolumeClaimControllerResizeError || c.Type == corev1.PersistentVolumeClaimNodeResizeError {
			msg = strings.TrimSuffix(msg, ".") + ": " + c.Message
		}
	}
	return &drapi.Replication{Reason: drapi.ReasonResizingTarget, Message: msg}
}
