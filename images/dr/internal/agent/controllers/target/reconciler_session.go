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

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

func (r *Reconciler) joinSession(ctx context.Context, resource string, claims []*corev1.PersistentVolumeClaim, res *drbdutils.Resource, layouts []resyncsnap.Layout) (bool, error) {
	if !sessionNamed(claims) || sourceAddress(claims) == "" || inSession(claims) {
		return false, nil
	}
	reset, err := r.resetReplica(ctx, resource, res, layouts)
	if err != nil || !reset {
		return false, err
	}
	log.FromContext(ctx).Info("the replica gets all the data of a new session of the source", "resource", resource)
	for _, pvc := range claims {
		if err := kube.PatchAnnotations(ctx, r.Client, pvc, map[string]string{drapi.ReplicaSessionAnnotationKey: pvc.Annotations[drapi.SourceSessionAnnotationKey]}); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (r *Reconciler) resetReplica(ctx context.Context, resource string, res *drbdutils.Resource, layouts []resyncsnap.Layout) (bool, error) {
	minors := make([]uint, len(layouts))
	for vol := range layouts {
		d := res.Device(vol)
		if d == nil {
			return false, nil
		}
		minors[vol] = uint(d.Minor)
	}
	unlock := r.Replicas.Lock(resource)
	defer unlock()
	if err := r.Replicas.ArmAll(ctx, resource); err != nil {
		return false, fmt.Errorf("snapshotting the replica: %w", err)
	}
	defer r.Replicas.RequestDisconnect(resource)()
	if err := r.DRBD.ForceDown(ctx, resource); err != nil {
		return false, fmt.Errorf("taking DRBD down: %w", err)
	}
	for vol, l := range layouts {
		if err := r.DRBD.ExecuteCreateMD(ctx, minors[vol], l.MetaLayer()); err != nil {
			return false, fmt.Errorf("making the metadata of volume %d anew: %w", vol, err)
		}
	}
	return true, nil
}

func sessionNamed(claims []*corev1.PersistentVolumeClaim) bool {
	for _, c := range claims {
		if c.Annotations[drapi.SourceSessionAnnotationKey] == "" {
			return false
		}
	}
	return true
}

func inSession(claims []*corev1.PersistentVolumeClaim) bool {
	for _, c := range claims {
		if c.Annotations[drapi.ReplicaSessionAnnotationKey] != c.Annotations[drapi.SourceSessionAnnotationKey] {
			return false
		}
	}
	return true
}
