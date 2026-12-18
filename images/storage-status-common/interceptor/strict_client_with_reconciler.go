/*
Copyright 2025 Flant JSC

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

package interceptor

import (
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// StrictClientWithReconciler wraps a StrictClient with a reconciler to ensure all calls are properly wrapped
type StrictClientWithReconciler[TReconciler any] struct {
	*StrictClient
	reconciler TReconciler
}

// ReconcilingUpdates executes a function with the reconciler and verifies exactly one update operation (status or resource)
func (sc *StrictClientWithReconciler[TReconciler]) ReconcilingUpdates(fn func(TReconciler)) {
	sc.StrictClient.Updating(func() {
		fn(sc.reconciler)
	})
}

// ReconcilingStatusUpdating executes a function with the reconciler and verifies exactly one status update operation
func (sc *StrictClientWithReconciler[TReconciler]) ReconcilingStatusUpdating(fn func(TReconciler)) {
	sc.StrictClient.ReconcilingStatusUpdating(func() {
		fn(sc.reconciler)
	})
}

// ReconcilingResourceUpdating executes a function with the reconciler and verifies exactly one resource update operation
func (sc *StrictClientWithReconciler[TReconciler]) ReconcilingResourceUpdating(fn func(TReconciler)) {
	sc.ReconcilingUpdating(func() {
		fn(sc.reconciler)
	})
}

// ReconcilingCreating executes a function with the reconciler and verifies exactly one create operation
func (sc *StrictClientWithReconciler[TReconciler]) ReconcilingCreating(fn func(TReconciler)) {
	sc.StrictClient.ReconcilingCreating(func() {
		fn(sc.reconciler)
	})
}

// HandlingWatch executes a function with the reconciler and verifies only create operations
func (sc *StrictClientWithReconciler[TReconciler]) HandlingWatch(fn func(TReconciler)) {
	sc.StrictClient.HandlingWatch(func() {
		fn(sc.reconciler)
	})
}

// NotUpdating executes a function with the reconciler and verifies no update operations
func (sc *StrictClientWithReconciler[TReconciler]) NotUpdating(fn func(TReconciler)) {
	sc.ReconcilingNotChanging(func() {
		fn(sc.reconciler)
	})
}

// SettingUp executes a function with the reconciler and verifies no operations occurred
func (sc *StrictClientWithReconciler[TReconciler]) SettingUp(fn func()) {
	sc.StrictClient.SettingUp(fn)
}

// Updating executes a function with the reconciler and verifies exactly one update operation
func (sc *StrictClientWithReconciler[TReconciler]) Updating(fn func(TReconciler)) {
	sc.StrictClient.Updating(func() {
		fn(sc.reconciler)
	})
}

// ReconcilingDeleting executes a function with the reconciler and verifies at least one delete operation
func (sc *StrictClientWithReconciler[TReconciler]) ReconcilingDeleting(fn func(TReconciler)) {
	sc.StrictClient.ReconcilingDeleting(func() {
		fn(sc.reconciler)
	})
}

// StrictClientWithReconcilerBuilder is a fluent builder for creating StrictClientWithReconciler instances
type StrictClientWithReconcilerBuilder[TReconciler any] struct {
	strictClientBuilder *StrictClientBuilder
	reconcilerFactory   func(Client) TReconciler
}

// NewStrictClientWithReconcilerBuilder creates a new builder for StrictClientWithReconciler
func NewStrictClientWithReconcilerBuilder[TReconciler any](
	logger logr.Logger,
	scheme *runtime.Scheme,
	reconcilerFactory func(Client) TReconciler,
) *StrictClientWithReconcilerBuilder[TReconciler] {
	return &StrictClientWithReconcilerBuilder[TReconciler]{
		strictClientBuilder: NewStrictClientBuilder(logger, scheme),
		reconcilerFactory:   reconcilerFactory,
	}
}

// WithStatusSubresource adds status subresources to the builder
func (b *StrictClientWithReconcilerBuilder[TReconciler]) WithStatusSubresource(objects ...client.Object) *StrictClientWithReconcilerBuilder[TReconciler] {
	b.strictClientBuilder.WithStatusSubresource(objects...)
	return b
}

// HandlingWithStatusSubresource adds resources that will be handled with status subresources
func (b *StrictClientWithReconcilerBuilder[TReconciler]) HandlingWithStatusSubresource(objects ...client.Object) *StrictClientWithReconcilerBuilder[TReconciler] {
	b.strictClientBuilder.HandlingWithStatusSubresource(objects...)
	return b
}

// Build creates the StrictClientWithReconciler instance
func (b *StrictClientWithReconcilerBuilder[TReconciler]) Build() *StrictClientWithReconciler[TReconciler] {
	strictClient := b.strictClientBuilder.Build()
	reconciler := b.reconcilerFactory(strictClient)

	return &StrictClientWithReconciler[TReconciler]{
		StrictClient: strictClient,
		reconciler:   reconciler,
	}
}
