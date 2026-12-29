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
	"errors"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/provision"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

const regroupDelay = 10 * time.Second

// group is the target claims of one DRBD resource.
type group []*corev1.PersistentVolumeClaim

// ensureGroups keeps a holder for every group of the claims.
func (r *Reconciler) ensureGroups(ctx context.Context, claims []corev1.PersistentVolumeClaim, kept []*corev1.Pod, pending map[string]bool) (map[string]*corev1.Pod, time.Duration, error) {
	holderOf := map[string]*corev1.Pod{}
	for _, h := range kept {
		for _, name := range holder.Claims(h, holder.Data) {
			holderOf[name] = h
		}
	}
	var requeue time.Duration
	for _, g := range groups(claims, holderOf) {
		if slices.ContainsFunc(g, func(c *corev1.PersistentVolumeClaim) bool { return pending[c.Name] }) {
			continue
		}
		h, wait, err := r.ensureGroup(ctx, g, kept)
		if errors.Is(err, provision.ErrClaimDeleting) {
			wait = 2 * time.Second
		} else if err != nil {
			return nil, 0, err
		}
		if wait > 0 && (requeue == 0 || wait < requeue) {
			requeue = wait
		}
		if h != nil {
			holderOf = withHolder(holderOf, g, h)
		}
	}
	return holderOf, requeue, nil
}

// ensureGroup keeps the holder of a group and hands it its address and secret.
func (r *Reconciler) ensureGroup(ctx context.Context, g group, holders []*corev1.Pod) (*corev1.Pod, time.Duration, error) {
	key := g[0].Namespace + "/" + strings.Join(g.names(), ",")
	var own *corev1.Pod
	var overlapping []*corev1.Pod
	for _, h := range holders {
		names := holder.Claims(h, holder.Data)
		if slices.Equal(names, g.names()) {
			own = h
			continue
		}
		if slices.ContainsFunc(names, func(n string) bool { return slices.Contains(g.names(), n) }) {
			overlapping = append(overlapping, h)
		}
	}
	if own == nil && len(overlapping) > 0 {
		since := r.regroupWaiting(key)
		if wait := regroupDelay - kube.Now(r.Clock).Sub(since); wait > 0 {
			return nil, wait, nil
		}
		for _, h := range overlapping {
			log.FromContext(ctx).Info("the target claims form a new group", "holder", h.Name, "claims", g.names())
			if err := provision.DeleteHolder(ctx, r.Client, h); err != nil {
				return nil, 0, err
			}
		}
		return nil, 2 * time.Second, nil
	}
	r.regroupDone(key)
	if own == nil {
		h, err := r.createHolder(ctx, g)
		return h, 2 * time.Second, err
	}
	if err := r.ensureServiceClaims(ctx, g); err != nil {
		return nil, 0, err
	}
	if own.Spec.NodeName != "" && own.Annotations[drapi.TargetAddressAnnotationKey] == "" {
		addr, err := r.Config.Ports.Address(ctx, r.Client, own.Spec.NodeName)
		if err != nil {
			return nil, 0, err
		}
		if err := kube.PatchAnnotations(ctx, r.Client, own, map[string]string{drapi.TargetAddressAnnotationKey: addr}); err != nil {
			return nil, 0, err
		}
	}
	if err := r.ensureSecret(ctx, g, own); err != nil {
		return nil, 0, err
	}
	// A holder that does not run keeps the last address on the claims: the source keeps its peer, and its bitmap, for it.
	if !holder.Running(own) {
		return own, 0, nil
	}
	for _, c := range g {
		if err := kube.PatchAnnotations(ctx, r.Client, c, map[string]string{drapi.TargetAddressAnnotationKey: own.Annotations[drapi.TargetAddressAnnotationKey]}); err != nil {
			return nil, 0, err
		}
	}
	return own, 0, nil
}

// regroupWaiting tells since when a group waits for its holder.
func (r *Reconciler) regroupWaiting(key string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.regroupSince == nil {
		r.regroupSince = map[string]time.Time{}
	}
	since, ok := r.regroupSince[key]
	if !ok {
		since = kube.Now(r.Clock)
		r.regroupSince[key] = since
	}
	return since
}

// regroupDone forgets that a group waited for its holder.
func (r *Reconciler) regroupDone(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.regroupSince, key)
}

func (g group) names() []string {
	var res []string
	for _, c := range g {
		res = append(res, c.Name)
	}
	return res
}

func withHolder(m map[string]*corev1.Pod, g group, h *corev1.Pod) map[string]*corev1.Pod {
	for _, c := range g {
		m[c.Name] = h
	}
	return m
}

func groups(claims []corev1.PersistentVolumeClaim, holderOf map[string]*corev1.Pod) []group {
	byKey := map[string]group{}
	var keys []string
	for i := range claims {
		c := &claims[i]
		if c.DeletionTimestamp != nil || !drapi.ReplicationEnabled(c) {
			continue
		}
		var key string
		if a := c.Annotations[drapi.SourceAddressAnnotationKey]; a != "" {
			key = "address/" + a
		} else if h := holderOf[c.Name]; h != nil {
			key = "holder/" + h.Name
		} else {
			continue
		}
		if _, ok := byKey[key]; !ok {
			keys = append(keys, key)
		}
		byKey[key] = append(byKey[key], c)
	}
	// The claims of a stopped source join the claims of their holder that got an address back.
	for _, key := range keys {
		hk, ok := strings.CutPrefix(key, "holder/")
		if !ok {
			continue
		}
		for _, other := range keys {
			if !strings.HasPrefix(other, "address/") {
				continue
			}
			if slices.ContainsFunc(byKey[other], func(c *corev1.PersistentVolumeClaim) bool { h := holderOf[c.Name]; return h != nil && h.Name == hk }) {
				byKey[other] = append(byKey[other], byKey[key]...)
				delete(byKey, key)
				break
			}
		}
	}
	var res []group
	for _, key := range keys {
		g, ok := byKey[key]
		if !ok {
			continue
		}
		slices.SortFunc(g, func(a, b *corev1.PersistentVolumeClaim) int {
			return strings.Compare(a.Labels[drapi.SourceClaimUIDLabelKey], b.Labels[drapi.SourceClaimUIDLabelKey])
		})
		res = append(res, g)
	}
	return res
}
