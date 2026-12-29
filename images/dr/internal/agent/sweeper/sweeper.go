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

package sweeper

import (
	"context"
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/replica"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

const sweepInterval = time.Minute

// Sweeper takes down the DRBD resources of this module whose holder is gone.
type Sweeper struct {
	Client   client.Client
	Replicas *replica.Node
	DRBD     *drbdconverge.DRBD
}

func (s *Sweeper) Start(ctx context.Context) error {
	wait.UntilWithContext(ctx, func(ctx context.Context) {
		if err := s.sweep(ctx); err != nil {
			log.FromContext(ctx).Error(err, "sweeping orphaned DRBD resources")
		}
	}, sweepInterval)
	return nil
}

func (s *Sweeper) sweep(ctx context.Context) error {
	local, err := s.DRBD.Resources(ctx)
	if err != nil || len(local) == 0 {
		return err
	}
	known := map[string]bool{}
	pods := &corev1.PodList{}
	if err := s.Client.List(ctx, pods); err != nil {
		return err
	}
	for i := range pods.Items {
		if holder.IsHolder(&pods.Items[i]) {
			known[holder.ResourceName(&pods.Items[i])] = true
		}
	}
	for _, name := range local {
		if known[name] {
			continue
		}
		log.FromContext(ctx).Info("taking down an orphaned DRBD resource", "resource", name)
		if err := s.Replicas.Teardown(ctx, name, false); err != nil && !errors.Is(err, replica.ErrInUse) {
			log.FromContext(ctx).Error(err, "taking down an orphaned DRBD resource", "resource", name)
		}
	}
	return nil
}
