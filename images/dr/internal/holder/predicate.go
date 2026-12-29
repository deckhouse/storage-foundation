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
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/deckhouse/storage-foundation/api/drapi"
)

func WithRole(role string) predicate.Predicate {
	return predicate.NewPredicateFuncs(func(o client.Object) bool {
		p, ok := o.(*corev1.Pod)
		return ok && Role(p) == role
	})
}

func PodChanges(keys ...string) predicate.Predicate {
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		a, ok := e.ObjectOld.(*corev1.Pod)
		b, valid := e.ObjectNew.(*corev1.Pod)
		return ok && valid && (a.UID != b.UID || a.Spec.NodeName != b.Spec.NodeName || a.Status.Phase != b.Status.Phase ||
			a.DeletionTimestamp.IsZero() != b.DeletionTimestamp.IsZero() || Role(a) != Role(b) || annotationsChanged(a, b, keys))
	}}
}

func ClaimChanges(keys ...string) predicate.Predicate {
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		a, ok := e.ObjectOld.(*corev1.PersistentVolumeClaim)
		b, valid := e.ObjectNew.(*corev1.PersistentVolumeClaim)
		return ok && valid && (a.UID != b.UID || a.DeletionTimestamp.IsZero() != b.DeletionTimestamp.IsZero() ||
			a.Labels[drapi.SourceClaimUIDLabelKey] != b.Labels[drapi.SourceClaimUIDLabelKey] ||
			a.Spec.VolumeName != b.Spec.VolumeName || !a.Spec.Resources.Requests.Storage().Equal(*b.Spec.Resources.Requests.Storage()) ||
			!a.Status.Capacity.Storage().Equal(*b.Status.Capacity.Storage()) || annotationsChanged(a, b, keys))
	}}
}

func annotationsChanged(a, b client.Object, keys []string) bool {
	for _, key := range keys {
		if a.GetAnnotations()[key] != b.GetAnnotations()[key] {
			return true
		}
	}
	return false
}
