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

package eligibility

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

const PodClaimsIndex = "dr.spec.volumes.claimName"

// Refusal is why a claim of a pod is not replicated.
type Refusal struct {
	Reason  drapi.Reason
	Message string
}

func SourceClaims(ctx context.Context, c client.Reader, pod *corev1.Pod) ([]*corev1.PersistentVolumeClaim, map[string]Refusal, error) {
	refused := map[string]Refusal{}
	var claims []*corev1.PersistentVolumeClaim
	drivers := map[string][]string{}
	for _, name := range PodClaims(pod) {
		pvc := &corev1.PersistentVolumeClaim{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: name}, pvc); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, nil, err
		}
		driver, why, err := checkClaim(ctx, c, pvc)
		if err != nil {
			return nil, nil, err
		}
		if why != nil {
			refused[name] = *why
			continue
		}
		drivers[driver] = append(drivers[driver], name)
		claims = append(claims, pvc)
	}
	if err := refuseUnproxied(ctx, c, drivers, refused); err != nil {
		return nil, nil, err
	}
	claims = slices.DeleteFunc(claims, func(pvc *corev1.PersistentVolumeClaim) bool { _, ok := refused[pvc.Name]; return ok })
	slices.SortFunc(claims, func(a, b *corev1.PersistentVolumeClaim) int { return strings.Compare(string(a.UID), string(b.UID)) })
	return claims, refused, nil
}

func ClaimRefusal(ctx context.Context, c client.Reader, pvc *corev1.PersistentVolumeClaim) (*Refusal, error) {
	driver, why, err := checkClaim(ctx, c, pvc)
	if err != nil || why != nil {
		return why, err
	}
	refused := map[string]Refusal{}
	if err := refuseUnproxied(ctx, c, map[string][]string{driver: {pvc.Name}}, refused); err != nil {
		return nil, err
	}
	if r, ok := refused[pvc.Name]; ok {
		return &r, nil
	}
	return nil, nil
}

func checkClaim(ctx context.Context, c client.Reader, pvc *corev1.PersistentVolumeClaim) (string, *Refusal, error) {
	if pvc.Spec.VolumeMode == nil || *pvc.Spec.VolumeMode != corev1.PersistentVolumeBlock {
		return "", &Refusal{drapi.ReasonUnsupportedVolume, "Only block volumes are replicated."}, nil
	}
	if pvc.Spec.VolumeName == "" || pvc.Status.Capacity.Storage().IsZero() {
		return "", &Refusal{drapi.ReasonStarting, "Waiting for the claim to be bound."}, nil
	}
	pv := &corev1.PersistentVolume{}
	if err := c.Get(ctx, types.NamespacedName{Name: pvc.Spec.VolumeName}, pv); err != nil {
		return "", nil, err
	}
	if pv.Spec.CSI == nil {
		return "", &Refusal{drapi.ReasonUnsupportedVolume, "Only the volumes of CSI drivers are replicated."}, nil
	}
	return pv.Spec.CSI.Driver, nil, nil
}

func refuseUnproxied(ctx context.Context, c client.Reader, drivers map[string][]string, refused map[string]Refusal) error {
	if len(drivers) == 0 {
		return nil
	}
	unsupported, missing, err := proxyState(ctx, c, slices.Sorted(maps.Keys(drivers)))
	if err != nil {
		return err
	}
	for _, d := range unsupported {
		for _, name := range drivers[d] {
			refused[name] = Refusal{drapi.ReasonUnsupportedVolume, fmt.Sprintf("The node plugin of the CSI driver %s does not run the DR proxy.", d)}
		}
	}
	for _, d := range missing {
		for _, name := range drivers[d] {
			refused[name] = Refusal{drapi.ReasonStarting, fmt.Sprintf("Waiting for the DR proxy to run in the node plugin of the CSI driver %s on all the nodes.", d)}
		}
	}
	return nil
}

// UsedByOthers tells whether another live pod has one of the claims.
func UsedByOthers(ctx context.Context, c client.Reader, pod *corev1.Pod, claims []*corev1.PersistentVolumeClaim) (bool, error) {
	for _, pvc := range claims {
		pods, err := PodsWithClaim(ctx, c, pod.Namespace, pvc.Name)
		if err != nil {
			return false, err
		}
		for i := range pods {
			p := &pods[i]
			if p.UID != pod.UID && !holder.IsHolder(p) && kube.Live(p) {
				return true, nil
			}
		}
	}
	return false, nil
}

func PodsWithClaim(ctx context.Context, c client.Reader, namespace, claim string) ([]corev1.Pod, error) {
	pods := &corev1.PodList{}
	if err := c.List(ctx, pods, client.InNamespace(namespace), client.MatchingFields{PodClaimsIndex: claim}); err != nil {
		return nil, err
	}
	return pods.Items, nil
}

func PodClaims(o client.Object) []string {
	pod, ok := o.(*corev1.Pod)
	if !ok {
		return nil
	}
	var names []string
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			names = append(names, v.PersistentVolumeClaim.ClaimName)
		}
	}
	return names
}
