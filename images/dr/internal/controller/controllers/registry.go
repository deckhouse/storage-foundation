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

// Package controllers replicates the block claims of the pods that ask for it to a project peer: in the source
// cluster it keeps the metadata of the claims, their holder on the node of the pod and the target claims in the
// peer; in the target cluster it groups the target claims into the DRBD resources of their holders. Both tell how
// the replication goes in the annotations of the claims.
package controllers

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/sourceclaim"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/sourcepod"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers/target"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/eligibility"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/provision"
)

func BuildAll(ctx context.Context, mgr ctrl.Manager, cfg provision.Config, peer sourceclaim.Peer) error {
	if err := mgr.GetFieldIndexer().IndexField(ctx, &corev1.Pod{}, eligibility.PodClaimsIndex, eligibility.PodClaims); err != nil {
		return err
	}
	c := mgr.GetClient()
	if err := (&sourcepod.Reconciler{Client: c, Config: cfg}).SetupWithManager(mgr); err != nil {
		return err
	}
	if err := (&sourceclaim.Reconciler{Client: c, Config: cfg, Peer: peer}).SetupWithManager(mgr); err != nil {
		return err
	}
	return (&target.Reconciler{Client: c, Config: cfg}).SetupWithManager(mgr)
}
