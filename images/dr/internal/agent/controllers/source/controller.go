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

package source

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	crsource "sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

type Kicks chan event.TypedGenericEvent[*corev1.Pod]

func NewKicks() Kicks { return make(Kicks, 16) }

func (k Kicks) Kick(key types.NamespacedName) {
	h := &corev1.Pod{}
	h.Namespace, h.Name = key.Namespace, key.Name
	select {
	case k <- event.TypedGenericEvent[*corev1.Pod]{Object: h}:
	default:
	}
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		Named("replication-source").
		For(&corev1.Pod{}, builder.WithPredicates(holder.WithRole(holder.RoleSource)))
	if r.Kicks != nil {
		b = b.WatchesRawSource(crsource.Channel(r.Kicks, &handler.TypedEnqueueRequestForObject[*corev1.Pod]{}))
	}
	return b.Complete(r)
}
