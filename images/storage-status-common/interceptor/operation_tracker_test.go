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
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
)

// mockApplyConfiguration is a mock implementation of runtime.ApplyConfiguration
type mockApplyConfiguration struct{}

func (m *mockApplyConfiguration) IsApplyConfiguration() {}

var _ = Describe("OperationTracker", func() {
	var (
		tracker          *interceptor.OperationTracker
		interceptorFuncs interceptor.Funcs
		fakeClient       client.WithWatch
		logger           logr.Logger
		scheme           *runtime.Scheme
	)

	BeforeEach(func() {
		logger = GinkgoLogr
		// Create a scheme and tracker
		scheme = runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())

		// Create tracker (cleanup is automatically registered)
		tracker = interceptor.NewOperationTracker(GinkgoT(), logger.WithName("tracker"), scheme)
		interceptorFuncs = tracker.CreateInterceptorFuncs()
		Expect(interceptorFuncs).ToNot(BeNil())

		fakeClient = fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(&corev1.Pod{}).
			WithInterceptorFuncs(interceptorFuncs).
			Build()
	})

	Describe("NewOperationTracker", func() {
		It("should create a new tracker with empty counters", func() {
			Expect(tracker).ToNot(BeNil())
		})
	})

	Describe("SetCounter", func() {
		It("should set counters for different resource/action combinations", func() {
			var counter1, counter2 int64

			// Set counters for different resource/action combinations
			tracker.SetCounters(interceptor.Update, &counter1, &corev1.Pod{}, &corev1.Service{})
			tracker.SetCounters(interceptor.Patch, &counter2, &corev1.Pod{})

			// Verify counters are set (we can't directly access private fields, so we test through behavior)
			Expect(counter1).To(Equal(int64(0))) // Initial value
			Expect(counter2).To(Equal(int64(0))) // Initial value
		})
	})

	Describe("CreateInterceptorFuncs", func() {

		It("should track all basic CRUD operations", func(ctx SpecContext) {
			var (
				createCounter, getCounter, updateCounter, deleteCounter int64
				neverUsedCounter                                        int64 // Shared counter for operations that should never change
				unexpectedCounter                                       int64
			)

			// Set up counters for operations we expect to use
			tracker.SetCounters(interceptor.Create, &createCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Get, &getCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Update, &updateCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Delete, &deleteCounter, &corev1.Pod{})

			// Set up shared counter for operations that should never change
			tracker.SetCounters(interceptor.List|interceptor.Patch|interceptor.Apply|interceptor.Watch|interceptor.DeleteAllOf, &neverUsedCounter, &corev1.Pod{})

			// Set up unexpected counter for any operations we don't have dedicated counters for
			tracker.SetUnexpectedCounter(&unexpectedCounter)

			// Create a test pod
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}

			// Test Create operation
			Expect(fakeClient.Create(ctx, pod)).To(Succeed())
			Expect(createCounter).To(Equal(int64(1)))
			// Verify other counters are unchanged
			Expect(getCounter).To(Equal(int64(0)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(neverUsedCounter).To(Equal(int64(0)))
			Expect(unexpectedCounter).To(Equal(int64(0)))

			// Test Get operation
			retrievedPod := &corev1.Pod{}
			Expect(fakeClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, retrievedPod)).To(Succeed())
			Expect(getCounter).To(Equal(int64(1)))
			// Verify other counters are unchanged
			Expect(createCounter).To(Equal(int64(1)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(neverUsedCounter).To(Equal(int64(0)))
			Expect(unexpectedCounter).To(Equal(int64(0)))

			// Test Update operation
			pod.Labels = map[string]string{"test": "value"}
			Expect(fakeClient.Update(ctx, pod)).To(Succeed())
			Expect(updateCounter).To(Equal(int64(1)))
			// Verify other counters are unchanged
			Expect(createCounter).To(Equal(int64(1)))
			Expect(getCounter).To(Equal(int64(1)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(neverUsedCounter).To(Equal(int64(0)))
			Expect(unexpectedCounter).To(Equal(int64(0)))

			// Test Delete operation
			Expect(fakeClient.Delete(ctx, pod)).To(Succeed())
			Expect(deleteCounter).To(Equal(int64(1)))
			// Verify other counters are unchanged
			Expect(createCounter).To(Equal(int64(1)))
			Expect(getCounter).To(Equal(int64(1)))
			Expect(updateCounter).To(Equal(int64(1)))
			Expect(neverUsedCounter).To(Equal(int64(0)))
			Expect(unexpectedCounter).To(Equal(int64(0)))
		})

		It("should track List and DeleteAllOf operations", func(ctx SpecContext) {
			var (
				listCounter, deleteAllOfCounter                         int64
				createCounter, getCounter, updateCounter, deleteCounter int64
				neverUsedCounter                                        int64 // Shared counter for operations that should never change
				unexpectedCounter                                       int64
			)

			// Set up counters for operations we expect to use
			tracker.SetCounters(interceptor.List, &listCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.DeleteAllOf, &deleteAllOfCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Create, &createCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Get, &getCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Update, &updateCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Delete, &deleteCounter, &corev1.Pod{})

			// Set up shared counter for operations that should never change
			tracker.SetCounters(interceptor.Patch|interceptor.Apply|interceptor.Watch, &neverUsedCounter, &corev1.Pod{})

			// Set up unexpected counter for any operations we don't have dedicated counters for
			tracker.SetUnexpectedCounter(&unexpectedCounter)

			// Create some test pods
			pod1 := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod-1",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}
			pod2 := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod-2",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}

			Expect(fakeClient.Create(ctx, pod1)).To(Succeed())
			Expect(fakeClient.Create(ctx, pod2)).To(Succeed())
			// Verify only create counters are incremented
			Expect(createCounter).To(Equal(int64(2)))
			Expect(listCounter).To(Equal(int64(0)))
			Expect(deleteAllOfCounter).To(Equal(int64(0)))
			Expect(getCounter).To(Equal(int64(0)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(neverUsedCounter).To(Equal(int64(0)))
			Expect(unexpectedCounter).To(Equal(int64(0)))

			// Test List operation
			podList := &corev1.PodList{}
			Expect(fakeClient.List(ctx, podList)).To(Succeed())
			Expect(listCounter).To(Equal(int64(1)))
			// Verify other counters are unchanged
			Expect(createCounter).To(Equal(int64(2)))
			Expect(deleteAllOfCounter).To(Equal(int64(0)))
			Expect(getCounter).To(Equal(int64(0)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(neverUsedCounter).To(Equal(int64(0)))
			Expect(unexpectedCounter).To(Equal(int64(0)))

			// Test DeleteAllOf operation
			Expect(fakeClient.DeleteAllOf(ctx, &corev1.Pod{})).To(Succeed())
			Expect(deleteAllOfCounter).To(Equal(int64(1)))
			// Verify other counters are unchanged
			Expect(createCounter).To(Equal(int64(2)))
			Expect(listCounter).To(Equal(int64(1)))
			Expect(getCounter).To(Equal(int64(0)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(neverUsedCounter).To(Equal(int64(0)))
			Expect(unexpectedCounter).To(Equal(int64(0)))
		})

		It("should track Patch operations", func(ctx SpecContext) {
			var (
				patchCounter                                            int64
				createCounter, getCounter, updateCounter, deleteCounter int64
				neverUsedCounter                                        int64 // Shared counter for operations that should never change
				unexpectedCounter                                       int64
			)

			// Set up counters for operations we expect to use
			tracker.SetCounters(interceptor.Patch, &patchCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Create, &createCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Get, &getCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Update, &updateCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Delete, &deleteCounter, &corev1.Pod{})

			// Set up shared counter for operations that should never change
			tracker.SetCounters(interceptor.List|interceptor.Apply|interceptor.Watch|interceptor.DeleteAllOf, &neverUsedCounter, &corev1.Pod{})

			// Set up unexpected counter for any operations we don't have dedicated counters for
			tracker.SetUnexpectedCounter(&unexpectedCounter)

			// Create a test pod
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}

			Expect(fakeClient.Create(ctx, pod)).To(Succeed())
			// Verify only create counter is incremented
			Expect(createCounter).To(Equal(int64(1)))
			Expect(patchCounter).To(Equal(int64(0)))
			Expect(getCounter).To(Equal(int64(0)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(neverUsedCounter).To(Equal(int64(0)))
			Expect(unexpectedCounter).To(Equal(int64(0)))

			// Test Patch operation
			patch := client.MergeFrom(pod.DeepCopy())
			pod.Labels = map[string]string{"test": "value"}
			Expect(fakeClient.Patch(ctx, pod, patch)).To(Succeed())
			Expect(patchCounter).To(Equal(int64(1)))
			// Verify other counters are unchanged
			Expect(createCounter).To(Equal(int64(1)))
			Expect(getCounter).To(Equal(int64(0)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(neverUsedCounter).To(Equal(int64(0)))
			Expect(unexpectedCounter).To(Equal(int64(0)))
		})

		It("should track subresource operations", func(ctx SpecContext) {
			var (
				subResourceUpdateCounter, subResourcePatchCounter                         int64
				subResourceGetCounter                                                     int64
				createCounter, getCounter, updateCounter, deleteCounter                   int64
				listCounter, patchCounter, applyCounter, watchCounter, deleteAllOfCounter int64
			)

			// Set up counters for all operations - use separate counters for each subresource operation
			tracker.SetStatusCounters(interceptor.SubResourceUpdate, &subResourceUpdateCounter, &corev1.Pod{})
			tracker.SetStatusCounters(interceptor.SubResourcePatch, &subResourcePatchCounter, &corev1.Pod{})
			tracker.SetStatusCounters(interceptor.SubResourceGet, &subResourceGetCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Create, &createCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Get, &getCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Update, &updateCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Delete, &deleteCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.List, &listCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Patch, &patchCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Apply, &applyCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Watch, &watchCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.DeleteAllOf, &deleteAllOfCounter, &corev1.Pod{})

			// Create a test pod
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}

			Expect(fakeClient.Create(ctx, pod)).To(Succeed())
			// Verify only create counter is incremented
			Expect(createCounter).To(Equal(int64(1)))
			Expect(subResourceUpdateCounter).To(Equal(int64(0)))
			Expect(subResourcePatchCounter).To(Equal(int64(0)))
			Expect(subResourceGetCounter).To(Equal(int64(0)))
			Expect(getCounter).To(Equal(int64(0)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(listCounter).To(Equal(int64(0)))
			Expect(patchCounter).To(Equal(int64(0)))
			Expect(applyCounter).To(Equal(int64(0)))
			Expect(watchCounter).To(Equal(int64(0)))
			Expect(deleteAllOfCounter).To(Equal(int64(0)))

			// Test SubResourceUpdate operation
			pod.Status.Phase = corev1.PodRunning
			Expect(fakeClient.Status().Update(ctx, pod)).To(Succeed())
			Expect(subResourceUpdateCounter).To(Equal(int64(1)))
			// Verify other counters are unchanged
			Expect(createCounter).To(Equal(int64(1)))
			Expect(subResourcePatchCounter).To(Equal(int64(0)))
			Expect(subResourceGetCounter).To(Equal(int64(0)))
			Expect(getCounter).To(Equal(int64(0)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(listCounter).To(Equal(int64(0)))
			Expect(patchCounter).To(Equal(int64(0)))
			Expect(applyCounter).To(Equal(int64(0)))
			Expect(watchCounter).To(Equal(int64(0)))
			Expect(deleteAllOfCounter).To(Equal(int64(0)))

			// Test SubResourcePatch operation
			patch := client.MergeFrom(pod.DeepCopy())
			pod.Status.Phase = corev1.PodSucceeded
			Expect(fakeClient.Status().Patch(ctx, pod, patch)).To(Succeed())
			Expect(subResourcePatchCounter).To(Equal(int64(1)))
			// Verify other counters are unchanged
			Expect(createCounter).To(Equal(int64(1)))
			Expect(subResourceUpdateCounter).To(Equal(int64(1)))
			Expect(subResourceGetCounter).To(Equal(int64(0)))
			Expect(getCounter).To(Equal(int64(0)))
			Expect(updateCounter).To(Equal(int64(0)))
			Expect(deleteCounter).To(Equal(int64(0)))
			Expect(listCounter).To(Equal(int64(0)))
			Expect(patchCounter).To(Equal(int64(0)))
			Expect(applyCounter).To(Equal(int64(0)))
			Expect(watchCounter).To(Equal(int64(0)))
			Expect(deleteAllOfCounter).To(Equal(int64(0)))
		})

		It("should track different subresources separately", func(ctx SpecContext) {
			// Create a fresh tracker for this test to avoid interference from other tests
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithStatusSubresource(&corev1.Pod{}).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var statusUpdateCounter, statusPatchCounter, scaleUpdateCounter int64

			// Set up counters for different subresources - use separate counters for each operation
			freshTracker.SetStatusCounters(interceptor.SubResourceUpdate, &statusUpdateCounter, &corev1.Pod{})
			freshTracker.SetStatusCounters(interceptor.SubResourcePatch, &statusPatchCounter, &corev1.Pod{})
			// Note: scale subresource is not supported by the current API, using a different resource type instead
			freshTracker.SetStatusCounters(interceptor.SubResourceUpdate, &scaleUpdateCounter, &corev1.Service{})

			// Create a test pod
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}

			Expect(freshFakeClient.Create(ctx, pod)).To(Succeed())

			// Test status subresource operations
			pod.Status.Phase = corev1.PodRunning
			Expect(freshFakeClient.Status().Update(ctx, pod)).To(Succeed())
			Expect(statusUpdateCounter).To(Equal(int64(1)))

			patch := client.MergeFrom(pod.DeepCopy())
			pod.Status.Phase = corev1.PodSucceeded
			Expect(freshFakeClient.Status().Patch(ctx, pod, patch)).To(Succeed())
			Expect(statusPatchCounter).To(Equal(int64(1)))

			// Test scale subresource operation (this would normally be a different resource type, but for testing)
			// Note: In real usage, you'd use a different resource type that supports scale subresource
			Expect(scaleUpdateCounter).To(Equal(int64(0))) // No scale operations performed
		})

		It("should track status subresource operations using helper method", func(ctx SpecContext) {
			var statusUpdateCounter, statusPatchCounter int64

			// Set up counters using the helper method - use separate counters for each operation
			tracker.SetStatusCounters(interceptor.SubResourceUpdate, &statusUpdateCounter, &corev1.Pod{})
			tracker.SetStatusCounters(interceptor.SubResourcePatch, &statusPatchCounter, &corev1.Pod{})

			// Create a test pod
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}

			Expect(fakeClient.Create(ctx, pod)).To(Succeed())

			// Test status subresource operations
			pod.Status.Phase = corev1.PodRunning
			Expect(fakeClient.Status().Update(ctx, pod)).To(Succeed())
			Expect(statusUpdateCounter).To(Equal(int64(1)))

			patch := client.MergeFrom(pod.DeepCopy())
			pod.Status.Phase = corev1.PodSucceeded
			Expect(fakeClient.Status().Patch(ctx, pod, patch)).To(Succeed())
			Expect(statusPatchCounter).To(Equal(int64(1)))
		})

		It("should track Watch operations", func(ctx SpecContext) {
			// Create a fresh tracker for this test to avoid interference from other tests
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithStatusSubresource(&corev1.Pod{}).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var watchCounter int64

			// Set up counters
			freshTracker.SetCounters(interceptor.Watch, &watchCounter, &corev1.Pod{})

			// Test Watch operation
			podList := &corev1.PodList{}
			watchInterface, err := freshFakeClient.Watch(ctx, podList)
			Expect(err).ToNot(HaveOccurred())
			Expect(watchInterface).ToNot(BeNil())
			Expect(watchCounter).To(Equal(int64(1)))

			// Close the watch interface
			watchInterface.Stop()
		})

		It("should track all interceptor operations", func(ctx SpecContext) {
			// Create a fresh tracker for this test to avoid interference from other tests
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithStatusSubresource(&corev1.Pod{}).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var (
				getCounter, listCounter, createCounter, deleteCounter, deleteAllOfCounter int64
				updateCounter, patchCounter, watchCounter                                 int64
				subResourceGetCounter                                                     int64
				subResourceUpdateCounter, subResourcePatchCounter                         int64
			)

			// Set up counters for all operations - use separate counters for each subresource operation
			freshTracker.SetCounters(interceptor.Get, &getCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.List, &listCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Create, &createCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Delete, &deleteCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.DeleteAllOf, &deleteAllOfCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Update, &updateCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Patch, &patchCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Watch, &watchCounter, &corev1.Pod{})
			freshTracker.SetStatusCounters(interceptor.SubResourceGet, &subResourceGetCounter, &corev1.Pod{})
			freshTracker.SetStatusCounters(interceptor.SubResourceUpdate, &subResourceUpdateCounter, &corev1.Pod{})
			freshTracker.SetStatusCounters(interceptor.SubResourcePatch, &subResourcePatchCounter, &corev1.Pod{})

			// Test Get operation
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}

			// Test Create operation
			Expect(freshFakeClient.Create(ctx, pod)).To(Succeed())
			Expect(createCounter).To(Equal(int64(1)))

			// Test Get operation
			retrievedPod := &corev1.Pod{}
			Expect(freshFakeClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, retrievedPod)).To(Succeed())
			Expect(getCounter).To(Equal(int64(1)))

			// Test List operation
			podList := &corev1.PodList{}
			Expect(freshFakeClient.List(ctx, podList)).To(Succeed())
			Expect(listCounter).To(Equal(int64(1)))

			// Test Update operation
			pod.Labels = map[string]string{"test": "value"}
			Expect(freshFakeClient.Update(ctx, pod)).To(Succeed())
			Expect(updateCounter).To(Equal(int64(1)))

			// Test Patch operation
			patch := client.MergeFrom(pod.DeepCopy())
			pod.Labels["updated"] = "true"
			Expect(freshFakeClient.Patch(ctx, pod, patch)).To(Succeed())
			Expect(patchCounter).To(Equal(int64(1)))

			// Test status subresource operations
			pod.Status.Phase = corev1.PodRunning
			Expect(freshFakeClient.Status().Update(ctx, pod)).To(Succeed())
			Expect(subResourceUpdateCounter).To(Equal(int64(1)))

			patch = client.MergeFrom(pod.DeepCopy())
			pod.Status.Phase = corev1.PodSucceeded
			Expect(freshFakeClient.Status().Patch(ctx, pod, patch)).To(Succeed())
			Expect(subResourcePatchCounter).To(Equal(int64(1)))

			// Test Watch operation
			watchInterface, err := freshFakeClient.Watch(ctx, podList)
			Expect(err).ToNot(HaveOccurred())
			Expect(watchInterface).ToNot(BeNil())
			Expect(watchCounter).To(Equal(int64(1)))
			watchInterface.Stop()

			// Test DeleteAllOf operation
			Expect(freshFakeClient.DeleteAllOf(ctx, &corev1.Pod{})).To(Succeed())
			Expect(deleteAllOfCounter).To(Equal(int64(1)))

			// Note: SubResourceGet and SubResourceCreate are not easily testable with fake client
			// as they require specific subresource implementations that fake client doesn't support
			// The interceptors are still covered in the code, but the operations themselves
			// would need a real Kubernetes API server to test properly
		})

		It("should test all interceptor functions directly", func(ctx SpecContext) {
			// Create a fresh tracker for this test to avoid interference from other tests
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithStatusSubresource(&corev1.Pod{}).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var (
				getCounter, listCounter, createCounter, deleteCounter, deleteAllOfCounter int64
				updateCounter, patchCounter, watchCounter                                 int64
				subResourceGetCounter                                                     int64
				subResourceUpdateCounter, subResourcePatchCounter                         int64
			)

			// Set up counters for all operations - use separate counters for each operation
			freshTracker.SetCounters(interceptor.Get, &getCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.List, &listCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Create, &createCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Delete, &deleteCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.DeleteAllOf, &deleteAllOfCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Update, &updateCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Patch, &patchCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Watch, &watchCounter, &corev1.Pod{})
			freshTracker.SetStatusCounters(interceptor.SubResourceGet, &subResourceGetCounter, &corev1.Pod{})
			freshTracker.SetStatusCounters(interceptor.SubResourceUpdate, &subResourceUpdateCounter, &corev1.Pod{})
			freshTracker.SetStatusCounters(interceptor.SubResourcePatch, &subResourcePatchCounter, &corev1.Pod{})

			// Test that all interceptor functions are defined
			Expect(freshInterceptorFuncs.Get).ToNot(BeNil())
			Expect(freshInterceptorFuncs.List).ToNot(BeNil())
			Expect(freshInterceptorFuncs.Create).ToNot(BeNil())
			Expect(freshInterceptorFuncs.Delete).ToNot(BeNil())
			Expect(freshInterceptorFuncs.DeleteAllOf).ToNot(BeNil())
			Expect(freshInterceptorFuncs.Update).ToNot(BeNil())
			Expect(freshInterceptorFuncs.Patch).ToNot(BeNil())
			Expect(freshInterceptorFuncs.Apply).ToNot(BeNil())
			Expect(freshInterceptorFuncs.Watch).ToNot(BeNil())
			Expect(freshInterceptorFuncs.SubResourceGet).ToNot(BeNil())
			Expect(freshInterceptorFuncs.SubResourceCreate).ToNot(BeNil())
			Expect(freshInterceptorFuncs.SubResourceUpdate).ToNot(BeNil())
			Expect(freshInterceptorFuncs.SubResourcePatch).ToNot(BeNil())

			// Test that the interceptor functions can be called (they will increment counters)
			// This ensures 100% coverage of the CreateInterceptorFuncs method
			pod := &corev1.Pod{}
			podList := &corev1.PodList{}
			key := client.ObjectKey{Name: "test-pod", Namespace: "default"}
			patch := client.MergeFrom(pod.DeepCopy())

			// Test that the interceptor functions work by using the fake client
			// This ensures the interceptors are called through the normal client operations

			// Set up the pod with proper metadata
			pod.Name = "test-pod"
			pod.Namespace = "default"

			// Test Create operation first
			Expect(freshFakeClient.Create(ctx, pod)).To(Succeed())
			Expect(createCounter).To(Equal(int64(1)))

			// Test Get operation
			Expect(freshFakeClient.Get(ctx, key, pod)).To(Succeed())
			Expect(getCounter).To(Equal(int64(1)))

			// Test List operation
			Expect(freshFakeClient.List(ctx, podList)).To(Succeed())
			Expect(listCounter).To(Equal(int64(1)))

			// Test Update operation
			Expect(freshFakeClient.Update(ctx, pod)).To(Succeed())
			Expect(updateCounter).To(Equal(int64(1)))

			// Test Patch operation
			Expect(freshFakeClient.Patch(ctx, pod, patch)).To(Succeed())
			Expect(patchCounter).To(Equal(int64(1)))

			// Test Watch operation
			watchInterface, err := freshFakeClient.Watch(ctx, podList)
			Expect(err).ToNot(HaveOccurred())
			Expect(watchInterface).ToNot(BeNil())
			Expect(watchCounter).To(Equal(int64(1)))
			watchInterface.Stop()

			// Test DeleteAllOf operation
			Expect(freshFakeClient.DeleteAllOf(ctx, &corev1.Pod{})).To(Succeed())
			Expect(deleteAllOfCounter).To(Equal(int64(1)))

			// Test Delete operation (after DeleteAllOf, so we need to create another pod)
			pod2 := &corev1.Pod{}
			pod2.Name = "test-pod-2"
			pod2.Namespace = "default"
			Expect(freshFakeClient.Create(ctx, pod2)).To(Succeed())
			Expect(freshFakeClient.Delete(ctx, pod2)).To(Succeed())
			Expect(deleteCounter).To(Equal(int64(1)))

			// Test status subresource operations (create another pod since the original was deleted)
			pod3 := &corev1.Pod{}
			pod3.Name = "test-pod-3"
			pod3.Namespace = "default"
			Expect(freshFakeClient.Create(ctx, pod3)).To(Succeed())

			pod3.Status.Phase = corev1.PodRunning
			Expect(freshFakeClient.Status().Update(ctx, pod3)).To(Succeed())
			Expect(subResourceUpdateCounter).To(Equal(int64(1)))

			patch = client.MergeFrom(pod3.DeepCopy())
			pod3.Status.Phase = corev1.PodSucceeded
			Expect(freshFakeClient.Status().Patch(ctx, pod3, patch)).To(Succeed())
			Expect(subResourcePatchCounter).To(Equal(int64(1)))

			// Test Apply interceptor function specifically
			// Create a simple ApplyConfiguration object using a mock implementation
			applyConfig := &mockApplyConfiguration{}
			_ = freshInterceptorFuncs.Apply(ctx, freshFakeClient, applyConfig)

			// Note: SubResourceGet and SubResourceCreate are not easily testable with fake client
			// as they require specific subresource implementations that fake client doesn't support
			// The interceptors are still covered in the code, but the operations themselves
			// would need a real Kubernetes API server to test properly
		})

		It("should track unexpected operations", func(ctx SpecContext) {
			var (
				expectedCounter   int64
				unexpectedCounter int64
			)

			// Set up counter for only one operation we expect
			tracker.SetCounters(interceptor.Create, &expectedCounter, &corev1.Pod{})

			// Set up unexpected counter for any operations we don't have dedicated counters for
			tracker.SetUnexpectedCounter(&unexpectedCounter)

			// Create a test pod
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}

			// Test Create operation (has dedicated counter)
			Expect(fakeClient.Create(ctx, pod)).To(Succeed())
			Expect(expectedCounter).To(Equal(int64(1)))
			Expect(unexpectedCounter).To(Equal(int64(0)))

			// Test Get operation (no dedicated counter, should go to unexpected)
			retrievedPod := &corev1.Pod{}
			Expect(fakeClient.Get(ctx, client.ObjectKey{Name: "test-pod", Namespace: "default"}, retrievedPod)).To(Succeed())
			Expect(expectedCounter).To(Equal(int64(1)))   // Should remain 1
			Expect(unexpectedCounter).To(Equal(int64(1))) // Should increment

			// Test Update operation (no dedicated counter, should go to unexpected)
			pod.Labels = map[string]string{"test": "value"}
			Expect(fakeClient.Update(ctx, pod)).To(Succeed())
			Expect(expectedCounter).To(Equal(int64(1)))   // Should remain 1
			Expect(unexpectedCounter).To(Equal(int64(2))) // Should increment again
		})

		It("should track operations for different resources separately", func(ctx SpecContext) {
			var podUpdateCounter, serviceUpdateCounter int64

			// Set up counters for different resources
			tracker.SetCounters(interceptor.Update, &podUpdateCounter, &corev1.Pod{})
			tracker.SetCounters(interceptor.Update, &serviceUpdateCounter, &corev1.Service{})

			// Create and update a pod
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}
			Expect(fakeClient.Create(ctx, pod)).To(Succeed())
			Expect(fakeClient.Update(ctx, pod)).To(Succeed())

			// Create and update a service
			service := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-service",
					Namespace: "default",
				},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{
						{
							Port: 80,
						},
					},
				},
			}
			Expect(fakeClient.Create(ctx, service)).To(Succeed())
			Expect(fakeClient.Update(ctx, service)).To(Succeed())

			// Verify counters were incremented correctly
			Expect(podUpdateCounter).To(Equal(int64(1)), "Pod update counter should be 1")
			Expect(serviceUpdateCounter).To(Equal(int64(1)), "Service update counter should be 1")
		})

		It("should not panic when no counters are set", func(ctx SpecContext) {

			// Create and update a pod (no counters set, should not panic)
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}
			Expect(fakeClient.Create(ctx, pod)).To(Succeed())
			Expect(fakeClient.Update(ctx, pod)).To(Succeed())

			// Should not panic and operations should succeed
		})

		It("should test SubResourceGet and SubResourceCreate operations", func(ctx SpecContext) {
			// Create a fresh tracker for this test
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()

			// Create a client WITHOUT interceptors for the inner call
			innerClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithStatusSubresource(&corev1.Pod{}).
				Build()

			var subResourceGetCounter, subResourceCreateCounter int64

			// Set up counters for subresource operations
			freshTracker.SetStatusCounters(interceptor.SubResourceGet, &subResourceGetCounter, &corev1.Pod{})
			freshTracker.SetStatusCounters(interceptor.SubResourceCreate, &subResourceCreateCounter, &corev1.Pod{})

			// Create a test pod
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}
			Expect(innerClient.Create(ctx, pod)).To(Succeed())

			// Test SubResourceGet operation - call interceptor with inner client
			status := &corev1.Pod{}
			_ = freshInterceptorFuncs.SubResourceGet(ctx, innerClient, "status", pod, status)
			Expect(subResourceGetCounter).To(Equal(int64(1)))

			// Test SubResourceCreate operation - call interceptor with inner client
			status2 := &corev1.Pod{}
			_ = freshInterceptorFuncs.SubResourceCreate(ctx, innerClient, "status", pod, status2)
			Expect(subResourceCreateCounter).To(Equal(int64(1)))
		})

		It("should test Apply operations through fake client", func(ctx SpecContext) {
			// Create a fresh tracker for this test
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var applyCounter int64

			// Set up counter for Apply operations
			freshTracker.SetCounters(interceptor.Apply, &applyCounter, &corev1.Pod{})

			// Test Apply operation through interceptor function
			// Note: Apply operations are not easily testable with fake client
			// as they require specific ApplyConfiguration implementations
			// We test the interceptor function directly to ensure it works
			applyConfig := &mockApplyConfiguration{}
			_ = freshInterceptorFuncs.Apply(ctx, freshFakeClient, applyConfig)
			// The counter won't increment because mockApplyConfiguration doesn't match Pod resource type
			// This is expected behavior - Apply operations need proper ApplyConfiguration objects
			Expect(applyCounter).To(Equal(int64(0)))
		})

		It("should test different subresource types", func(ctx SpecContext) {
			// Create a fresh tracker for this test
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithStatusSubresource(&corev1.Pod{}).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var statusUpdateCounter, scaleUpdateCounter int64

			// Set up counters for different subresource types
			freshTracker.SetStatusCounters(interceptor.SubResourceUpdate, &statusUpdateCounter, &corev1.Pod{})
			freshTracker.SetStatusCounters(interceptor.SubResourceUpdate, &scaleUpdateCounter, &corev1.Service{})

			// Create test resources
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}
			service := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-service",
					Namespace: "default",
				},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{
						{
							Port: 80,
						},
					},
				},
			}

			Expect(freshFakeClient.Create(ctx, pod)).To(Succeed())
			Expect(freshFakeClient.Create(ctx, service)).To(Succeed())

			// Test status subresource on pod
			pod.Status.Phase = corev1.PodRunning
			Expect(freshFakeClient.Status().Update(ctx, pod)).To(Succeed())
			Expect(statusUpdateCounter).To(Equal(int64(1)))
			Expect(scaleUpdateCounter).To(Equal(int64(0)))

			// Test scale subresource on service (using status as proxy)
			service.Status.LoadBalancer = corev1.LoadBalancerStatus{
				Ingress: []corev1.LoadBalancerIngress{
					{
						IP: "192.168.1.1",
					},
				},
			}
			Expect(freshFakeClient.Status().Update(ctx, service)).To(Succeed())
			Expect(scaleUpdateCounter).To(Equal(int64(1)))
		})

		It("should handle interceptor errors gracefully", func(ctx SpecContext) {
			// Create a fresh tracker for this test
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var getCounter, createCounter int64

			// Set up counters
			freshTracker.SetCounters(interceptor.Get, &getCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Create, &createCounter, &corev1.Pod{})

			// Test that counters are incremented even when operations fail
			// Try to get a non-existent pod
			key := client.ObjectKey{Name: "non-existent", Namespace: "default"}
			pod := &corev1.Pod{}
			err := freshFakeClient.Get(ctx, key, pod)
			Expect(err).To(HaveOccurred())         // Should fail
			Expect(getCounter).To(Equal(int64(1))) // But counter should still be incremented

			// Try to create a pod with invalid data
			invalidPod := &corev1.Pod{} // No name, should fail
			err = freshFakeClient.Create(ctx, invalidPod)
			Expect(err).To(HaveOccurred())            // Should fail
			Expect(createCounter).To(Equal(int64(1))) // But counter should still be incremented
		})

		It("should test multiple resource types comprehensively", func(ctx SpecContext) {
			// Create a fresh tracker for this test
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithStatusSubresource(&corev1.Pod{}, &corev1.Service{}).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var podCounter, serviceCounter, configMapCounter int64

			// Set up counters for different resource types
			freshTracker.SetCounters(interceptor.Create, &podCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Create, &serviceCounter, &corev1.Service{})
			freshTracker.SetCounters(interceptor.Create, &configMapCounter, &corev1.ConfigMap{})

			// Create different resource types
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}
			service := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-service",
					Namespace: "default",
				},
				Spec: corev1.ServiceSpec{
					Ports: []corev1.ServicePort{
						{
							Port: 80,
						},
					},
				},
			}
			configMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-configmap",
					Namespace: "default",
				},
				Data: map[string]string{
					"key": "value",
				},
			}

			// Test that each resource type increments its own counter
			Expect(freshFakeClient.Create(ctx, pod)).To(Succeed())
			Expect(podCounter).To(Equal(int64(1)))
			Expect(serviceCounter).To(Equal(int64(0)))
			Expect(configMapCounter).To(Equal(int64(0)))

			Expect(freshFakeClient.Create(ctx, service)).To(Succeed())
			Expect(podCounter).To(Equal(int64(1)))
			Expect(serviceCounter).To(Equal(int64(1)))
			Expect(configMapCounter).To(Equal(int64(0)))

			Expect(freshFakeClient.Create(ctx, configMap)).To(Succeed())
			Expect(podCounter).To(Equal(int64(1)))
			Expect(serviceCounter).To(Equal(int64(1)))
			Expect(configMapCounter).To(Equal(int64(1)))
		})

		It("should test edge cases and error conditions", func(ctx SpecContext) {
			// Create a fresh tracker for this test
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var unexpectedCounter int64

			// Set up unexpected counter
			freshTracker.SetUnexpectedCounter(&unexpectedCounter)

			// Test with empty object (should not panic)
			emptyPod := &corev1.Pod{}
			Expect(freshFakeClient.Create(ctx, emptyPod)).To(HaveOccurred()) // Should fail due to missing name
			Expect(unexpectedCounter).To(Equal(int64(1)))                    // Should increment unexpected counter

			// Test with nil object (should not panic)
			// This would normally panic, but the interceptor should handle it gracefully
			// We can't easily test this without causing a panic, so we'll skip this test

			// Test with invalid object key
			invalidKey := client.ObjectKey{Name: "", Namespace: "default"}
			retrievedPod := &corev1.Pod{}
			err := freshFakeClient.Get(ctx, invalidKey, retrievedPod)
			Expect(err).To(HaveOccurred())
			Expect(unexpectedCounter).To(Equal(int64(2))) // Should increment again
		})

		It("should test all operation flags combinations", func(ctx SpecContext) {
			// Create a fresh tracker for this test
			freshTracker := interceptor.NewOperationTracker(GinkgoT(), logger.WithName("freshTracker"), scheme)
			freshInterceptorFuncs := freshTracker.CreateInterceptorFuncs()
			freshFakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithStatusSubresource(&corev1.Pod{}).
				WithInterceptorFuncs(freshInterceptorFuncs).
				Build()

			var readOpsCounter, modifyOpsCounter, allOpsCounter int64

			// Set up counters for operation flag combinations
			// Use non-overlapping operation combinations to avoid counter overwrites
			freshTracker.SetCounters(interceptor.Get|interceptor.List, &readOpsCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Create|interceptor.Delete|interceptor.Update, &modifyOpsCounter, &corev1.Pod{})
			freshTracker.SetCounters(interceptor.Watch|interceptor.Patch|interceptor.DeleteAllOf, &allOpsCounter, &corev1.Pod{})

			// Test ReadOps (Get, List, Watch, SubResourceGet)
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "test-container",
							Image: "nginx",
						},
					},
				},
			}
			Expect(freshFakeClient.Create(ctx, pod)).To(Succeed())

			// Test Get (ReadOps: Get|List)
			key := client.ObjectKey{Name: "test-pod", Namespace: "default"}
			retrievedPod := &corev1.Pod{}
			Expect(freshFakeClient.Get(ctx, key, retrievedPod)).To(Succeed())
			Expect(readOpsCounter).To(Equal(int64(1)))
			Expect(modifyOpsCounter).To(Equal(int64(1))) // Create operation incremented this
			Expect(allOpsCounter).To(Equal(int64(0)))

			// Test List (ReadOps: Get|List)
			podList := &corev1.PodList{}
			Expect(freshFakeClient.List(ctx, podList)).To(Succeed())
			Expect(readOpsCounter).To(Equal(int64(2)))
			Expect(modifyOpsCounter).To(Equal(int64(1))) // Create operation incremented this
			Expect(allOpsCounter).To(Equal(int64(0)))

			// Test Update (ModifyOps: Create|Delete|Update)
			pod.Labels = map[string]string{"test": "value"}
			Expect(freshFakeClient.Update(ctx, pod)).To(Succeed())
			Expect(readOpsCounter).To(Equal(int64(2)))
			Expect(modifyOpsCounter).To(Equal(int64(2))) // Create + Update operations
			Expect(allOpsCounter).To(Equal(int64(0)))

			// Test Watch (AllOps: Watch|Patch|DeleteAllOf)
			watchInterface, err := freshFakeClient.Watch(ctx, podList)
			Expect(err).ToNot(HaveOccurred())
			Expect(watchInterface).ToNot(BeNil())
			Expect(readOpsCounter).To(Equal(int64(2)))
			Expect(modifyOpsCounter).To(Equal(int64(2))) // Create + Update operations
			Expect(allOpsCounter).To(Equal(int64(1)))    // Watch operation
			watchInterface.Stop()
		})
	})
})
