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

package webhooks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/eligibility"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

const (
	PodPath   = "/replication-pod-validate"
	ClaimPath = "/replication-claim-validate"
)

var peerGroup = regexp.MustCompile(`^peering:peer:[^:]+:cap:storage-replication$`)

type PodValidator struct {
	Client client.Reader
}

type ClaimValidator struct {
	Client client.Reader
}

func SetupWithManager(mgr ctrl.Manager) error {
	s := mgr.GetWebhookServer()
	s.Register(PodPath, &admission.Webhook{Handler: &PodValidator{Client: mgr.GetClient()}})
	s.Register(ClaimPath, &admission.Webhook{Handler: &ClaimValidator{Client: mgr.GetClient()}})
	return nil
}

func (v *PodValidator) Handle(ctx context.Context, req admission.Request) admission.Response {
	pod := &corev1.Pod{}
	if err := json.Unmarshal(req.Object.Raw, pod); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the pod: %w", err))
	}
	if req.Operation != admissionv1.Create || holder.IsHolder(pod) {
		return admission.Allowed("")
	}
	ns := pod.Namespace
	if ns == "" {
		ns = req.Namespace
	}
	claims := map[string]bool{}
	for _, vol := range pod.Spec.Volumes {
		if vol.PersistentVolumeClaim != nil {
			claims[vol.PersistentVolumeClaim.ClaimName] = true
		}
	}
	if len(claims) == 0 {
		return admission.Allowed("")
	}
	asks := drapi.ProjectPeer(pod) != ""
	var pods []corev1.Pod
	seen := map[types.UID]bool{}
	for claim := range claims {
		list := &corev1.PodList{}
		if err := v.Client.List(ctx, list, client.InNamespace(ns), client.MatchingFields{eligibility.PodClaimsIndex: claim}); err != nil {
			return admission.Errored(http.StatusInternalServerError, fmt.Errorf("listing the pods: %w", err))
		}
		for _, p := range list.Items {
			if !seen[p.UID] {
				seen[p.UID] = true
				pods = append(pods, p)
			}
		}
	}
	for i := range pods {
		p := &pods[i]
		// A pod that is going keeps its claims only until it is gone: the new one waits for them.
		if holder.IsHolder(p) || p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if !asks && drapi.ProjectPeer(p) == "" {
			continue
		}
		for _, vol := range p.Spec.Volumes {
			if vol.PersistentVolumeClaim == nil || !claims[vol.PersistentVolumeClaim.ClaimName] {
				continue
			}
			claim := vol.PersistentVolumeClaim.ClaimName
			replicated, err := blockClaim(ctx, v.Client, ns, claim)
			if err != nil {
				return admission.Errored(http.StatusInternalServerError, err)
			}
			if !replicated {
				continue
			}
			msg := fmt.Sprintf("the claim %s is replicated for the pod %s: it is used by one pod at a time while it is replicated", claim, p.Name)
			if asks {
				msg = fmt.Sprintf("the pod asks for the replication of the claim %s, which the pod %s uses: a replicated claim is used by one pod at a time", claim, p.Name)
			}
			return admission.Denied(msg)
		}
	}
	return admission.Allowed("")
}

func (v *ClaimValidator) Handle(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation != admissionv1.Update {
		return admission.Allowed("")
	}
	pvc, prev := &corev1.PersistentVolumeClaim{}, &corev1.PersistentVolumeClaim{}
	if err := json.Unmarshal(req.Object.Raw, pvc); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the claim: %w", err))
	}
	if err := json.Unmarshal(req.OldObject.Raw, prev); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the old claim: %w", err))
	}
	now, before := pvc.Spec.Resources.Requests[corev1.ResourceStorage], prev.Spec.Resources.Requests[corev1.ResourceStorage]
	if now.Cmp(before) <= 0 {
		return admission.Allowed("")
	}
	if holder.IsReplica(pvc) {
		if fromPeer(req.UserInfo.Groups) {
			return admission.Allowed("")
		}
		return admission.Denied("the claim is a replica: it can not be resized until it is taken over")
	}
	meta := &corev1.PersistentVolumeClaim{}
	err := v.Client.Get(ctx, types.NamespacedName{Namespace: pvc.Namespace, Name: holder.MetadataClaimName(pvc.UID)}, meta)
	switch {
	case apierrors.IsNotFound(err):
		return admission.Allowed("")
	case err != nil:
		return admission.Errored(http.StatusInternalServerError, fmt.Errorf("getting the metadata of the claim: %w", err))
	}
	return admission.Denied("the claim is replicated to a project peer: it can not be resized")
}

func fromPeer(groups []string) bool {
	return slices.ContainsFunc(groups, peerGroup.MatchString)
}

// blockClaim tells whether the claim is a block one: only those are replicated.
func blockClaim(ctx context.Context, c client.Reader, ns, name string) (bool, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, pvc); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("getting the claim %s: %w", name, err)
	}
	return pvc.Spec.VolumeMode != nil && *pvc.Spec.VolumeMode == corev1.PersistentVolumeBlock, nil
}
