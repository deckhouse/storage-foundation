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

package sourcepod

import (
	"context"
	"errors"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/eligibility"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/provision"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
	"github.com/deckhouse/storage-foundation/images/dr/internal/sizing"
)

type Reconciler struct {
	Client client.Client
	Config provision.Config
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pod := &corev1.Pod{}
	if err := r.Client.Get(ctx, req.NamespacedName, pod); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if holder.IsHolder(pod) || drapi.ProjectPeer(pod) == "" || pod.Spec.NodeName == "" {
		return ctrl.Result{}, nil
	}
	holders, err := holder.List(ctx, r.Client, pod.Namespace, holder.RoleSource)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !kube.Live(pod) || pod.DeletionTimestamp != nil {
		return ctrl.Result{}, r.deleteHolders(ctx, pod, holders)
	}
	claims, refused, err := eligibility.SourceClaims(ctx, r.Client, pod)
	if err != nil {
		return ctrl.Result{}, err
	}
	if starting(refused) {
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
	if len(claims) == 0 {
		return ctrl.Result{}, nil
	}
	if inUse, err := eligibility.UsedByOthers(ctx, r.Client, pod, claims); err != nil || inUse {
		return ctrl.Result{RequeueAfter: 10 * time.Second}, err
	}
	mounts, err := r.ensureMetaClaims(ctx, claims)
	if errors.Is(err, provision.ErrClaimDeleting) {
		return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	name := holder.Name(claims[0].UID)
	if _, err := provision.EnsureSharedSecret(ctx, r.Client, r.Config.APIReader, r.Config.Namespace, holder.SharedSecretName(name)); err != nil {
		return ctrl.Result{}, err
	}
	if res, settled, err := r.settleHolders(ctx, pod, name, mounts, holders); settled || err != nil {
		return res, err
	}
	return ctrl.Result{}, r.createHolder(ctx, pod, name, mounts)
}

// deleteHolders deletes the holders of a pod that is gone.
func (r *Reconciler) deleteHolders(ctx context.Context, pod *corev1.Pod, holders []*corev1.Pod) error {
	for _, h := range holders {
		if kube.OwnedBy(h, pod.UID) && h.DeletionTimestamp == nil {
			if err := provision.DeleteHolder(ctx, r.Client, h); err != nil {
				return err
			}
		}
	}
	return nil
}

// ensureMetaClaims makes the metadata claims of the claims and returns how the holder mounts them.
func (r *Reconciler) ensureMetaClaims(ctx context.Context, claims []*corev1.PersistentVolumeClaim) ([]holder.Mount, error) {
	var mounts []holder.Mount
	for i, pvc := range claims {
		size := pvc.Status.Capacity.Storage().Value()
		if size == 0 {
			size = pvc.Spec.Resources.Requests.Storage().Value()
		}
		meta := provision.ServiceClaim(pvc, holder.MetadataClaimName(pvc.UID), sizing.MetadataSizeBytes(size))
		if err := provision.EnsureClaim(ctx, r.Client, r.Config.APIReader, meta); err != nil {
			return nil, err
		}
		mounts = append(mounts, holder.Mount{Volume: holder.Volume(holder.Meta, i), Claim: meta.Name})
	}
	return mounts, nil
}

func (r *Reconciler) settleHolders(ctx context.Context, pod *corev1.Pod, name string, mounts []holder.Mount, holders []*corev1.Pod) (res ctrl.Result, settled bool, err error) {
	for _, h := range holders {
		claimsOf := holder.Claims(h, holder.Meta)
		overlaps := slices.ContainsFunc(mounts, func(m holder.Mount) bool { return slices.Contains(claimsOf, m.Claim) })
		switch {
		case !overlaps && h.Name != name:
		case h.DeletionTimestamp != nil:
			return ctrl.Result{RequeueAfter: 2 * time.Second}, true, provision.ReleaseUnscheduled(ctx, r.Client, h)
		case kube.OwnedBy(h, pod.UID) && h.Name == name && h.Spec.NodeName == pod.Spec.NodeName && slices.Equal(claimsOf, holder.ClaimNames(mounts)):
			return ctrl.Result{}, true, nil
		case kube.OwnedBy(h, pod.UID) || !podExists(ctx, r.Client, h):
			if err := provision.DeleteHolder(ctx, r.Client, h); err != nil {
				return ctrl.Result{}, true, err
			}
			return ctrl.Result{RequeueAfter: 2 * time.Second}, true, nil
		default:
			return ctrl.Result{RequeueAfter: 10 * time.Second}, true, nil
		}
	}
	return ctrl.Result{}, false, nil
}

// createHolder creates the holder of the pod on its node.
func (r *Reconciler) createHolder(ctx context.Context, pod *corev1.Pod, name string, mounts []holder.Mount) error {
	addr, err := r.Config.Ports.Address(ctx, r.Client, pod.Spec.NodeName)
	if err != nil {
		return err
	}
	h := holder.PodSpec(pod.Namespace, name, r.Config.HolderImage, pod.Spec.NodeName, mounts)
	h.Spec.PriorityClassName = pod.Spec.PriorityClassName
	h.Annotations = map[string]string{drapi.SourceAddressAnnotationKey: addr}
	if err := provision.CreateHolder(ctx, r.Client, "Pod", pod, h); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

func podExists(ctx context.Context, c client.Reader, h *corev1.Pod) bool {
	for _, ref := range h.OwnerReferences {
		if ref.Kind != "Pod" {
			continue
		}
		p := &corev1.Pod{}
		err := c.Get(ctx, types.NamespacedName{Namespace: h.Namespace, Name: ref.Name}, p)
		return err == nil && p.UID == ref.UID && kube.Live(p) && p.DeletionTimestamp == nil
	}
	return false
}

func starting(refused map[string]eligibility.Refusal) bool {
	for _, why := range refused {
		if why.Reason == drapi.ReasonStarting {
			return true
		}
	}
	return false
}
