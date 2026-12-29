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

package proxyservice

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/agentapi"
)

func (s *Service) SetupWithManager(ctx context.Context, mgr ctrl.Manager, socket string) error {
	if err := mgr.GetFieldIndexer().IndexField(ctx, &corev1.Pod{}, PodUIDIndex, PodUID); err != nil {
		return err
	}
	if err := s.WatchHolders(ctx, mgr.GetCache()); err != nil {
		return err
	}
	if err := mgr.Add(s); err != nil {
		return err
	}
	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error { return agentapi.Serve(ctx, socket, s) }))
}
