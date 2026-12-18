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
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
)

const testPodName = "test-pod"

var _ = Describe("StrictClient", func() {
	var (
		strictClient *interceptor.StrictClient
		logger       logr.Logger
		scheme       *runtime.Scheme
	)

	BeforeEach(func() {
		logger = GinkgoLogr
		scheme = runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())

		strictClient = interceptor.NewStrictClientBuilder(logger, scheme).
			HandlingWithStatusSubresource(&corev1.Pod{}).
			Build()
	})

	When("setting up with no operations", func() {
		It("should verify no operations occur", func() {
			strictClient.SettingUp(func() {
				// This should not trigger any operations
				// Just some local variable assignment
				x := 1 + 1
				_ = x
			})
		})
	})

	When("updating a resource", func() {
		It("should verify exactly one update operation", func(ctx SpecContext) {
			// Create a pod first
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testPodName,
					Namespace: "default",
				},
			}
			Expect(strictClient.Create(ctx, pod)).To(Succeed())

			strictClient.Updating(func() {
				// Update the pod
				pod.Labels = map[string]string{"updated": "true"}
				Expect(strictClient.Update(ctx, pod)).To(Succeed())
			})
		})
	})

	When("reconciling without changing resources", func() {
		It("should verify no update operations occur", func(ctx SpecContext) {
			strictClient.ReconcilingNotChanging(func() {
				// This should not trigger any update operations
				// Just some read operations
				podList := &corev1.PodList{}
				Expect(strictClient.List(ctx, podList)).To(Succeed())
			})
		})
	})

	When("handling watch events", func() {
		It("should verify only create operations occur", func(ctx SpecContext) {
			strictClient.HandlingWatch(func() {
				// This should only trigger create operations
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      testPodName,
						Namespace: "default",
					},
				}
				Expect(strictClient.Create(ctx, pod)).To(Succeed())
			})
		})
	})

	When("performing multiple operations", func() {
		It("should work with multiple operations", func(ctx SpecContext) {
			// Test SettingUp
			strictClient.SettingUp(func() {
				// No operations
			})

			// Test NotUpdating
			strictClient.ReconcilingNotChanging(func() {
				podList := &corev1.PodList{}
				_ = strictClient.List(ctx, podList)
			})

			// Test HandlingWatch (only creates)
			strictClient.HandlingWatch(func() {
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "handling-pod",
						Namespace: "default",
					},
				}
				Expect(strictClient.Create(ctx, pod)).To(Succeed())
			})

			// Test Updating
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testPodName,
					Namespace: "default",
				},
			}
			Expect(strictClient.Create(ctx, pod)).To(Succeed())

			strictClient.Updating(func() {
				pod.Labels = map[string]string{"test": "value"}
				Expect(strictClient.Update(ctx, pod)).To(Succeed())
			})
		})

		It("should implement client.Client interface directly", func(ctx SpecContext) {
			// Test that StrictClient can be used as client.Client
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testPodName,
					Namespace: "default",
				},
			}

			// Test Create
			Expect(strictClient.Create(ctx, pod)).To(Succeed())

			// Test Get
			var retrievedPod corev1.Pod
			Expect(strictClient.Get(ctx,
				client.ObjectKey{Name: testPodName, Namespace: "default"},
				&retrievedPod)).To(Succeed())
			Expect(retrievedPod.Name).To(Equal(testPodName))

			// Test Update
			pod.Labels = map[string]string{"test": "value"}
			Expect(strictClient.Update(ctx, pod)).To(Succeed())

			// Test List
			podList := &corev1.PodList{}
			Expect(strictClient.List(ctx, podList)).To(Succeed())
			Expect(len(podList.Items)).To(Equal(1))

			// Test Delete
			Expect(strictClient.Delete(ctx, pod)).To(Succeed())
		})
	})
})
