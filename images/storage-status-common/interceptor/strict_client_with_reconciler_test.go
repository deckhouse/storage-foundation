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

package interceptor_test

import (
	"context"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
)

// MockReconciler is a simple reconciler interface for testing
type MockReconciler interface {
	Reconcile(ctx context.Context, req client.Object) error
	CreateResource(ctx context.Context, obj client.Object) error
	UpdateResource(ctx context.Context, obj client.Object) error
	DeleteResource(ctx context.Context, obj client.Object) error
}

// mockReconciler implements MockReconciler
type mockReconciler struct {
	client interceptor.Client
}

func (m *mockReconciler) Reconcile(ctx context.Context, _ client.Object) error {
	// Simulate a reconcile operation that reads resources
	podList := &corev1.PodList{}
	return m.client.List(ctx, podList)
}

func (m *mockReconciler) CreateResource(ctx context.Context, obj client.Object) error {
	return m.client.Create(ctx, obj)
}

func (m *mockReconciler) UpdateResource(ctx context.Context, obj client.Object) error {
	return m.client.Update(ctx, obj)
}

func (m *mockReconciler) DeleteResource(ctx context.Context, obj client.Object) error {
	return m.client.Delete(ctx, obj)
}

var _ = Describe("StrictClientWithReconciler", func() {
	var (
		client *interceptor.StrictClientWithReconciler[MockReconciler]
		logger logr.Logger
		scheme *runtime.Scheme
	)

	BeforeEach(func() {
		logger = GinkgoLogr
		scheme = runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())

		reconcilerFactory := func(client interceptor.Client) MockReconciler {
			return &mockReconciler{client: client}
		}

		client = interceptor.NewStrictClientWithReconcilerBuilder(
			logger,
			scheme,
			reconcilerFactory,
		).
			HandlingWithStatusSubresource(&corev1.Pod{}).
			Build()
	})

	When("reconciling without updating", func() {
		It("should verify reconciling operations", func(ctx SpecContext) {
			client.NotUpdating(func(r MockReconciler) {
				// This should trigger read operations (which are expected)
				Expect(r.Reconcile(ctx, &corev1.Pod{})).To(Succeed())
			})
		})
	})

	When("handling watch events", func() {
		It("should verify only create operations occur", func(ctx SpecContext) {
			client.HandlingWatch(func(r MockReconciler) {
				// This should only trigger create operations
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      testPodName,
						Namespace: "default",
					},
				}
				Expect(r.CreateResource(ctx, pod)).To(Succeed())
			})
		})
	})

	When("reconciling without updating resources", func() {
		It("should verify no update operations occur", func(ctx SpecContext) {
			client.NotUpdating(func(r MockReconciler) {
				// This should only trigger read operations
				Expect(r.Reconcile(ctx, &corev1.Pod{})).To(Succeed())
			})
		})
	})

	When("setting up with no operations", func() {
		It("should verify no operations occur", func() {
			client.SettingUp(func() {
				// No operations should occur
			})
		})
	})

	When("updating a resource", func() {
		It("should verify exactly one update operation", func(ctx SpecContext) {
			// First create a resource
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testPodName,
					Namespace: "default",
				},
			}
			Expect(client.Create(ctx, pod)).To(Succeed())

			client.Updating(func(r MockReconciler) {
				// This should trigger exactly one update operation
				pod.Labels = map[string]string{"test": "value"}
				Expect(r.UpdateResource(ctx, pod)).To(Succeed())
			})
		})
	})

	When("reconciling and deleting resources", func() {
		It("should verify at least one delete operation", func(ctx SpecContext) {
			// First create a resource
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testPodName,
					Namespace: "default",
				},
			}
			Expect(client.Create(ctx, pod)).To(Succeed())

			client.ReconcilingDeleting(func(r MockReconciler) {
				// This should trigger at least one delete operation
				Expect(r.DeleteResource(ctx, pod)).To(Succeed())
			})
		})
	})

	When("performing multiple operations", func() {
		It("should work with multiple operations", func(ctx SpecContext) {
			// Test SettingUp
			client.SettingUp(func() {
				// No operations
			})

			// Test NotUpdating
			client.NotUpdating(func(r MockReconciler) {
				Expect(r.Reconcile(ctx, &corev1.Pod{})).To(Succeed())
			})

			// Test HandlingWatch (only creates)
			client.HandlingWatch(func(r MockReconciler) {
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "handling-pod",
						Namespace: "default",
					},
				}
				Expect(r.CreateResource(ctx, pod)).To(Succeed())
			})

			// Test Updating
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testPodName,
					Namespace: "default",
				},
			}
			Expect(client.Create(ctx, pod)).To(Succeed())

			client.Updating(func(r MockReconciler) {
				pod.Labels = map[string]string{"test": "value"}
				Expect(r.UpdateResource(ctx, pod)).To(Succeed())
			})

			// Test ReconcilingDeleting
			client.ReconcilingDeleting(func(r MockReconciler) {
				Expect(r.DeleteResource(ctx, pod)).To(Succeed())
			})
		})
	})
})
