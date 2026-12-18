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

package controller_test

import (
	"context"
	"fmt"
	"time"

	virtapi "github.com/deckhouse/virtualization/api/core/v1alpha2" // cspell:ignore virtapi
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

// Helper function to create SCNA with status
func createStorageClassNodeAvailabilityWithStatus(ctx context.Context, client client.Client, name, nodeName string, readyStatus metav1.ConditionStatus, reason string) {
	scna := &v1alpha1.StorageClassNodeAvailability{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				v1alpha1.StorageClassNameLabel: "test-sc",
			},
		},
		Spec: v1alpha1.StorageClassNodeAvailabilitySpec{
			StorageClassName: "test-sc",
			NodeName:         nodeName,
		},
	}
	Expect(client.Create(ctx, scna)).To(Succeed())

	// Set the status separately
	scna.Status = v1alpha1.StorageClassNodeAvailabilityStatus{
		CommonProbeStatus: v1alpha1.CommonProbeStatus{
			Conditions: []metav1.Condition{
				{
					Type:   v1alpha1.ReadyCondition,
					Status: readyStatus,
					Reason: reason,
				},
			},
		},
	}
	Expect(client.Status().Update(ctx, scna)).To(Succeed())
}

var _ = Describe("StorageClassAvailabilityReconciler", func() {
	var (
		client *interceptor.StrictClientWithReconciler[controller.StorageClassAvailabilityReconciler]
		logger logr.Logger
		scheme *runtime.Scheme
	)

	BeforeEach(func(_ SpecContext) {
		logger = GinkgoLogr
		scheme = runtime.NewScheme()

		// Register required schemes
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(storagev1.AddToScheme(scheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(virtapi.AddToScheme(scheme)).To(Succeed())

		// Create reconciler factory
		reconcilerFactory := func(c interceptor.Client) controller.StorageClassAvailabilityReconciler {
			return controller.NewStorageClassAvailabilityReconciler(c, logger)
		}

		// Create StrictClientWithReconciler for operation validation
		client = interceptor.NewStrictClientWithReconcilerBuilder(
			logger,
			scheme,
			reconcilerFactory,
		).
			WithStatusSubresource(
				&corev1.Node{},
				&storagev1.StorageClass{},
				&v1alpha1.StorageClassNodeAvailability{},
			).
			HandlingWithStatusSubresource(
				&v1alpha1.StorageClassAvailability{},
			).
			Build()
	})

	AfterEach(func() {
		// StrictClient handles operation validation internally
		// No manual counter verification needed
	})

	Context("Reconcile", func() {
		// Every case below reconciles testStorageClassName, and the reconciler
		// now treats a missing StorageClass as "this summary has outlived what
		// it summarized" and deletes the StorageClassAvailability. So the class
		// has to actually exist for the cases that are about summarizing it.
		BeforeEach(func(ctx SpecContext) {
			Expect(client.Create(ctx, &storagev1.StorageClass{
				ObjectMeta:  metav1.ObjectMeta{Name: testStorageClassName, UID: types.UID(testStorageClassName + "-uid")},
				Provisioner: "test.csi.deckhouse.io",
			})).To(Succeed())
		})

		When("StorageClassAvailability does not exist", func() {
			It("should create StorageClassAvailability when StorageClassNodeAvailability exists", func(ctx SpecContext) {
				// Create nodes
				node1 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}
				node2 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-2",
					},
				}
				Expect(client.Create(ctx, node1)).To(Succeed())
				Expect(client.Create(ctx, node2)).To(Succeed())

				// Create StorageClassNodeAvailability for worker-1 (ready)
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-1", "worker-1", metav1.ConditionTrue, v1alpha1.ReadyReason)

				// Create StorageClassNodeAvailability for worker-2 (not ready)
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-2", "worker-2", metav1.ConditionFalse, v1alpha1.FailureReason)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.StorageClassAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify StorageClassAvailability was created
				var sca v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: "test-sc"}, &sca)).To(Succeed())

				Expect(sca.Spec.StorageClassName).To(Equal("test-sc"))

				// Check conditions
				Expect(conditions.IsTrue(&sca.Status, v1alpha1.StorageClassAvailableOnSomeNodesCondition)).To(BeTrue())
				Expect(conditions.IsFalse(&sca.Status, v1alpha1.StorageClassAvailableOnAllNodesCondition)).To(BeTrue())
			})

			It("should create StorageClassAvailability with all nodes ready", func(ctx SpecContext) {
				// Create nodes
				node1 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}
				node2 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-2",
					},
				}
				Expect(client.Create(ctx, node1)).To(Succeed())
				Expect(client.Create(ctx, node2)).To(Succeed())

				// Create StorageClassNodeAvailability for both nodes (both ready)
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-1", "worker-1", metav1.ConditionTrue, v1alpha1.ReadyReason)
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-2", "worker-2", metav1.ConditionTrue, v1alpha1.ReadyReason)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.StorageClassAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify StorageClassAvailability was created
				var sca v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: "test-sc"}, &sca)).To(Succeed())

				// Check conditions
				Expect(conditions.IsTrue(&sca.Status, v1alpha1.StorageClassAvailableOnSomeNodesCondition)).To(BeTrue())
				Expect(conditions.IsTrue(&sca.Status, v1alpha1.StorageClassAvailableOnAllNodesCondition)).To(BeTrue())
			})

			It("should create StorageClassAvailability with unknown nodes", func(ctx SpecContext) {
				// Create nodes
				node1 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}
				node2 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-2",
					},
				}
				Expect(client.Create(ctx, node1)).To(Succeed())
				Expect(client.Create(ctx, node2)).To(Succeed())

				// Create StorageClassNodeAvailability for only one node
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-1", "worker-1", metav1.ConditionTrue, v1alpha1.ReadyReason)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.StorageClassAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify StorageClassAvailability was created
				var sca v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: "test-sc"}, &sca)).To(Succeed())

				// Check conditions
				Expect(conditions.IsTrue(&sca.Status, v1alpha1.StorageClassAvailableOnSomeNodesCondition)).To(BeTrue())
				Expect(conditions.IsUnknown(&sca.Status, v1alpha1.StorageClassAvailableOnAllNodesCondition)).To(BeTrue())
			})

			It("should create StorageClassAvailability with no available nodes", func(ctx SpecContext) {
				// Create nodes
				node1 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}
				node2 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-2",
					},
				}
				Expect(client.Create(ctx, node1)).To(Succeed())
				Expect(client.Create(ctx, node2)).To(Succeed())

				// Create StorageClassNodeAvailability for both nodes (both not ready)
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-1", "worker-1", metav1.ConditionFalse, v1alpha1.FailureReason)
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-2", "worker-2", metav1.ConditionFalse, v1alpha1.FailureReason)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.StorageClassAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify StorageClassAvailability was created
				var sca v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: "test-sc"}, &sca)).To(Succeed())

				// Check conditions
				Expect(conditions.IsFalse(&sca.Status, v1alpha1.StorageClassAvailableOnSomeNodesCondition)).To(BeTrue())
				Expect(conditions.IsFalse(&sca.Status, v1alpha1.StorageClassAvailableOnAllNodesCondition)).To(BeTrue())
			})
		})

		When("StorageClassAvailability exists", func() {
			It("should update existing StorageClassAvailability", func(ctx SpecContext) {
				// Create existing StorageClassAvailability
				existingSCA := &v1alpha1.StorageClassAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-sc",
					},
					Spec: v1alpha1.StorageClassAvailabilitySpec{
						StorageClassName: "test-sc",
					},
				}
				Expect(client.Create(ctx, existingSCA)).To(Succeed())

				// Set the status separately
				existingSCA.Status = v1alpha1.StorageClassAvailabilityStatus{
					CommonProbeStatus: v1alpha1.CommonProbeStatus{
						Conditions: []metav1.Condition{
							{
								Type:   v1alpha1.StorageClassAvailableOnSomeNodesCondition,
								Status: metav1.ConditionFalse,
								Reason: v1alpha1.FailureReason,
							},
							{
								Type:   v1alpha1.StorageClassAvailableOnAllNodesCondition,
								Status: metav1.ConditionFalse,
								Reason: v1alpha1.FailureReason,
							},
						},
					},
				}
				Expect(client.Status().Update(ctx, existingSCA)).To(Succeed())

				// Create nodes
				node1 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}
				Expect(client.Create(ctx, node1)).To(Succeed())

				// Create StorageClassNodeAvailability (ready)
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-1", "worker-1", metav1.ConditionTrue, v1alpha1.ReadyReason)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.StorageClassAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify StorageClassAvailability was updated
				var updatedSCA v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: "test-sc"}, &updatedSCA)).To(Succeed())

				// Check conditions were updated
				Expect(conditions.IsTrue(&updatedSCA.Status, v1alpha1.StorageClassAvailableOnSomeNodesCondition)).To(BeTrue())
				Expect(conditions.IsTrue(&updatedSCA.Status, v1alpha1.StorageClassAvailableOnAllNodesCondition)).To(BeTrue())
			})

			It("should handle StorageClassNodeAvailability with no Ready condition", func(ctx SpecContext) {
				// Create nodes
				node1 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}
				Expect(client.Create(ctx, node1)).To(Succeed())

				// Create StorageClassNodeAvailability without Ready condition
				scna1 := &v1alpha1.StorageClassNodeAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: "scna-1",
						Labels: map[string]string{
							v1alpha1.StorageClassNameLabel: "test-sc",
						},
					},
					Spec: v1alpha1.StorageClassNodeAvailabilitySpec{
						StorageClassName: "test-sc",
						NodeName:         "worker-1",
					},
				}
				Expect(client.Create(ctx, scna1)).To(Succeed())

				// Set empty status (no conditions)
				scna1.Status = v1alpha1.StorageClassNodeAvailabilityStatus{
					CommonProbeStatus: v1alpha1.CommonProbeStatus{
						Conditions: []metav1.Condition{},
					},
				}
				Expect(client.Status().Update(ctx, scna1)).To(Succeed())

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.StorageClassAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify StorageClassAvailability was created
				var sca v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: "test-sc"}, &sca)).To(Succeed())

				// Check conditions - should be unknown since no Ready condition
				Expect(conditions.IsUnknown(&sca.Status, v1alpha1.StorageClassAvailableOnSomeNodesCondition)).To(BeTrue())
				Expect(conditions.IsUnknown(&sca.Status, v1alpha1.StorageClassAvailableOnAllNodesCondition)).To(BeTrue())
			})

			It("should handle StorageClassNodeAvailability with mismatched storage class name", func(ctx SpecContext) {
				// Create nodes
				node1 := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}
				Expect(client.Create(ctx, node1)).To(Succeed())

				// Create StorageClassNodeAvailability with mismatched storage class name
				scna1 := &v1alpha1.StorageClassNodeAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: "scna-1",
						Labels: map[string]string{
							v1alpha1.StorageClassNameLabel: "test-sc",
						},
					},
					Spec: v1alpha1.StorageClassNodeAvailabilitySpec{
						StorageClassName: "different-sc", // Different from label
						NodeName:         "worker-1",
					},
				}
				Expect(client.Create(ctx, scna1)).To(Succeed())

				// Set the status separately
				scna1.Status = v1alpha1.StorageClassNodeAvailabilityStatus{
					CommonProbeStatus: v1alpha1.CommonProbeStatus{
						Conditions: []metav1.Condition{
							{
								Type:   v1alpha1.ReadyCondition,
								Status: metav1.ConditionTrue,
								Reason: v1alpha1.ReadyReason,
							},
						},
					},
				}
				Expect(client.Status().Update(ctx, scna1)).To(Succeed())

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.StorageClassAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify StorageClassAvailability was created
				var sca v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: "test-sc"}, &sca)).To(Succeed())

				// Check conditions - should be unknown since no valid StorageClassNodeAvailability
				Expect(conditions.IsUnknown(&sca.Status, v1alpha1.StorageClassAvailableOnSomeNodesCondition)).To(BeTrue())
				Expect(conditions.IsUnknown(&sca.Status, v1alpha1.StorageClassAvailableOnAllNodesCondition)).To(BeTrue())
			})
		})

		When("error occurs", func() {
			It("should handle error when listing StorageClassNodeAvailability", func(ctx SpecContext) {
				// Create a client that will return an error by using a broken scheme
				brokenScheme := runtime.NewScheme()
				// Don't register any schemes to cause errors

				errorClient := fake.NewClientBuilder().
					WithScheme(brokenScheme).
					Build()

				// Create reconciler for error testing
				reconciler := controller.NewStorageClassAvailabilityReconciler(errorClient, logger)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				result, err := reconciler.Reconcile(ctx, req)

				Expect(err).To(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))
			})

			It("should handle error when listing nodes", func(ctx SpecContext) {
				// Create StorageClassNodeAvailability
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-1", "worker-1", metav1.ConditionTrue, v1alpha1.ReadyReason)

				// Create a client that will return an error by using a broken scheme
				brokenScheme := runtime.NewScheme()
				// Don't register any schemes to cause errors

				errorClient := fake.NewClientBuilder().
					WithScheme(brokenScheme).
					Build()

				// Create reconciler for error testing
				reconciler := controller.NewStorageClassAvailabilityReconciler(errorClient, logger)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				result, err := reconciler.Reconcile(ctx, req)

				Expect(err).To(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))
			})
		})

		When("StorageClassAvailability creation scenarios", func() {
			It("should create StorageClassAvailability when not found", func(ctx SpecContext) {
				// Create StorageClassNodeAvailability
				createStorageClassNodeAvailabilityWithStatus(ctx, client, "scna-1", "worker-1", metav1.ConditionTrue, v1alpha1.ReadyReason)

				// Create Node
				node := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}
				Expect(client.Create(ctx, node)).To(Succeed())

				// Reconcile - StorageClassAvailability doesn't exist yet
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.StorageClassAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify StorageClassAvailability was created
				var sca v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: "test-sc"}, &sca)).To(Succeed())
				Expect(sca.Spec.StorageClassName).To(Equal("test-sc"))

				// One owner, so the garbage collector's "delete once every
				// owner is gone" rule reduces to "delete with the class".
				Expect(sca.OwnerReferences).To(HaveLen(1))
				Expect(sca.OwnerReferences[0].Kind).To(Equal("StorageClass"))
				Expect(sca.OwnerReferences[0].Name).To(Equal(testStorageClassName))
			})
		})

		When("the StorageClass is gone", func() {
			// Objects created before this controller stamped an owner
			// reference have nothing to collect them, so Reconcile has to.
			It("should delete a StorageClassAvailability left over from a deleted StorageClass", func(ctx SpecContext) {
				leftover := &v1alpha1.StorageClassAvailability{
					ObjectMeta: metav1.ObjectMeta{Name: testStorageClassName},
					Spec:       v1alpha1.StorageClassAvailabilitySpec{StorageClassName: testStorageClassName},
				}
				Expect(client.Create(ctx, leftover)).To(Succeed())

				var storageClass storagev1.StorageClass
				Expect(client.Get(ctx, types.NamespacedName{Name: testStorageClassName}, &storageClass)).To(Succeed())
				Expect(client.Delete(ctx, &storageClass)).To(Succeed())
				client.ClearCounters()

				req := reconcile.Request{NamespacedName: types.NamespacedName{Name: testStorageClassName}}
				var err error
				client.ReconcilingDeleting(func(r controller.StorageClassAvailabilityReconciler) {
					_, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())

				var remaining v1alpha1.StorageClassAvailability
				Expect(k8errors.IsNotFound(
					client.Get(ctx, types.NamespacedName{Name: testStorageClassName}, &remaining),
				)).To(BeTrue())
			})
		})
	})

	Context("Ready condition", func() {
		BeforeEach(func(ctx SpecContext) {
			Expect(client.Create(ctx, &storagev1.StorageClass{
				ObjectMeta:  metav1.ObjectMeta{Name: testStorageClassName, UID: types.UID(testStorageClassName + "-uid")},
				Provisioner: "test.csi.deckhouse.io",
			})).To(Succeed())
		})

		// scenario creates the given nodes with their per-node availability
		// (nil = no report yet), optionally seeds lifecycle conditions on an
		// existing StorageClassAvailability, reconciles, and returns Ready.
		reconcileReady := func(ctx SpecContext, nodes map[string]*metav1.ConditionStatus, lifecycle []metav1.Condition) *metav1.Condition {
			i := 0
			for name, st := range nodes {
				i++
				Expect(client.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}})).To(Succeed())
				if st != nil {
					reason := v1alpha1.ReadyReason
					if *st == metav1.ConditionFalse {
						reason = v1alpha1.FailureReason
					}
					createStorageClassNodeAvailabilityWithStatus(ctx, client, fmt.Sprintf("scna-%d", i), name, *st, reason)
				}
			}
			if lifecycle != nil {
				sca := &v1alpha1.StorageClassAvailability{
					ObjectMeta: metav1.ObjectMeta{Name: testStorageClassName},
					Spec:       v1alpha1.StorageClassAvailabilitySpec{StorageClassName: testStorageClassName},
				}
				Expect(client.Create(ctx, sca)).To(Succeed())
				sca.Status.Conditions = lifecycle
				Expect(client.Status().Update(ctx, sca)).To(Succeed())
			}
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: testStorageClassName}}
			client.ReconcilingUpdates(func(r controller.StorageClassAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})
			var sca v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testStorageClassName}, &sca)).To(Succeed())
			return conditions.Get(&sca.Status, v1alpha1.ReadyCondition)
		}

		yes, no := metav1.ConditionTrue, metav1.ConditionFalse

		It("is True when the class is available on every node and no lifecycle check runs", func(ctx SpecContext) {
			ready := reconcileReady(ctx, map[string]*metav1.ConditionStatus{"w1": &yes, "w2": &yes}, nil)
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionTrue))
			Expect(ready.Reason).To(Equal(v1alpha1.ReadyReason))
		})

		It("stays True and lists the unavailable nodes when available on some nodes only", func(ctx SpecContext) {
			ready := reconcileReady(ctx, map[string]*metav1.ConditionStatus{"w1": &yes, "w2": &no}, nil)
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionTrue))
			Expect(ready.Reason).To(Equal(v1alpha1.ReadyReason))
			Expect(ready.Message).To(ContainSubstring("1 of 2 nodes"))
			Expect(ready.Message).To(ContainSubstring("not available on: w2"))
		})

		It("is False when the class is available on no node", func(ctx SpecContext) {
			ready := reconcileReady(ctx, map[string]*metav1.ConditionStatus{"w1": &no, "w2": &no}, nil)
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionFalse))
			Expect(ready.Message).To(ContainSubstring("not available on any node"))
		})

		It("is True while another node has not reported yet", func(ctx SpecContext) {
			ready := reconcileReady(ctx, map[string]*metav1.ConditionStatus{"w1": &yes, "w2": nil}, nil)
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionTrue))
			Expect(ready.Message).To(ContainSubstring("not yet determined on: w2"))
		})

		It("is Unknown while no node has reported yet", func(ctx SpecContext) {
			ready := reconcileReady(ctx, map[string]*metav1.ConditionStatus{"w1": nil, "w2": nil}, nil)
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionUnknown))
			Expect(ready.Reason).To(Equal(v1alpha1.PendingReason))
			Expect(ready.Message).To(ContainSubstring("w2"))
		})

		It("is False when volume creation is failing although every node is fine", func(ctx SpecContext) {
			ready := reconcileReady(ctx, map[string]*metav1.ConditionStatus{"w1": &yes}, []metav1.Condition{
				{Type: v1alpha1.CreateVolumeAvailableCondition, Status: metav1.ConditionFalse, Reason: v1alpha1.FailureReason, Message: "provisioning timed out"},
			})
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionFalse))
			Expect(ready.Message).To(ContainSubstring("volume creation"))
			Expect(ready.Message).To(ContainSubstring("provisioning timed out"))
		})

		It("is False when volume deletion is failing although every node is fine", func(ctx SpecContext) {
			ready := reconcileReady(ctx, map[string]*metav1.ConditionStatus{"w1": &yes}, []metav1.Condition{
				{Type: v1alpha1.CreateVolumeAvailableCondition, Status: metav1.ConditionTrue, Reason: v1alpha1.ReadyReason},
				{Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionFalse, Reason: v1alpha1.FailureReason},
			})
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionFalse))
			Expect(ready.Message).To(ContainSubstring("volume deletion"))
		})

		It("is True when lifecycle conditions are True or still Unknown", func(ctx SpecContext) {
			ready := reconcileReady(ctx, map[string]*metav1.ConditionStatus{"w1": &yes}, []metav1.Condition{
				{Type: v1alpha1.CreateVolumeAvailableCondition, Status: metav1.ConditionTrue, Reason: v1alpha1.ReadyReason},
				{Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionUnknown, Reason: v1alpha1.PendingReason},
			})
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionTrue))
		})

		It("builds a stable message regardless of node order and caps the list", func() {
			var failed []string
			for i := 0; i < 15; i++ {
				failed = append(failed, fmt.Sprintf("node-%02d", i))
			}
			reversed := make([]string, len(failed))
			for i, n := range failed {
				reversed[len(failed)-1-i] = n
			}
			status := &v1alpha1.StorageClassAvailabilityStatus{}
			a := controller.BuildStorageClassReadyCondition(status, 1, failed, nil)
			b := controller.BuildStorageClassReadyCondition(status, 1, reversed, nil)
			Expect(a.Message).To(Equal(b.Message))
			Expect(a.Status).To(Equal(metav1.ConditionTrue))
			Expect(a.Message).To(ContainSubstring("node-00, node-01"))
			Expect(a.Message).To(ContainSubstring("node-09 and 5 more"))
			Expect(a.Message).ToNot(ContainSubstring("node-10"))
			Expect(failed[0]).To(Equal("node-00"), "input must not be reordered")
			Expect(reversed[0]).To(Equal("node-14"), "input must not be reordered")
		})

		It("keeps the existing node conditions unchanged", func(ctx SpecContext) {
			reconcileReady(ctx, map[string]*metav1.ConditionStatus{"w1": &yes, "w2": &no}, nil)
			var sca v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testStorageClassName}, &sca)).To(Succeed())
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.StorageClassAvailableOnSomeNodesCondition)).To(BeTrue())
			Expect(conditions.IsFalse(&sca.Status, v1alpha1.StorageClassAvailableOnAllNodesCondition)).To(BeTrue())
		})
	})

	Context("skipProbe label", func() {
		reconcileSC := func(ctx SpecContext, updating bool) {
			run := client.ReconcilingDeleting
			if updating {
				run = client.ReconcilingUpdates
			}
			run(func(r controller.StorageClassAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: testStorageClassName}})
				Expect(err).ToNot(HaveOccurred())
			})
		}

		It("does not create StorageClassAvailability and deletes an existing one", func(ctx SpecContext) {
			Expect(client.Create(ctx, &storagev1.StorageClass{
				ObjectMeta:  metav1.ObjectMeta{Name: testStorageClassName, UID: types.UID("uid")},
				Provisioner: "test.csi.deckhouse.io",
			})).To(Succeed())
			Expect(client.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w1"}})).To(Succeed())
			reconcileSC(ctx, true)
			var sca v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testStorageClassName}, &sca)).To(Succeed())

			var sc storagev1.StorageClass
			Expect(client.Get(ctx, types.NamespacedName{Name: testStorageClassName}, &sc)).To(Succeed())
			sc.Labels = map[string]string{v1alpha1.SkipProbeLabel: "true"}
			Expect(client.Update(ctx, &sc)).To(Succeed())
			reconcileSC(ctx, false)
			Expect(k8errors.IsNotFound(client.Get(ctx, types.NamespacedName{Name: testStorageClassName}, &sca))).To(BeTrue())

			reconcileSC(ctx, false)
			Expect(k8errors.IsNotFound(client.Get(ctx, types.NamespacedName{Name: testStorageClassName}, &sca))).To(BeTrue())
		})
	})

	Context("lifecycleConditionsChanged predicate", func() {
		scaWith := func(c ...metav1.Condition) *v1alpha1.StorageClassAvailability {
			sca := &v1alpha1.StorageClassAvailability{}
			sca.Status.Conditions = c
			return sca
		}
		cond := func(status metav1.ConditionStatus, reason, message string) metav1.Condition {
			return metav1.Condition{Type: v1alpha1.CreateVolumeAvailableCondition, Status: status, Reason: reason, Message: message}
		}
		changed := func(o, n *v1alpha1.StorageClassAvailability) bool {
			return controller.LifecycleConditionsChanged(event.UpdateEvent{ObjectOld: o, ObjectNew: n})
		}

		It("reacts to status, reason and message changes of lifecycle conditions", func() {
			base := scaWith(cond(metav1.ConditionFalse, "Failure", "a"))
			Expect(changed(base, scaWith(cond(metav1.ConditionTrue, "Failure", "a")))).To(BeTrue())
			Expect(changed(base, scaWith(cond(metav1.ConditionFalse, "Other", "a")))).To(BeTrue())
			Expect(changed(base, scaWith(cond(metav1.ConditionFalse, "Failure", "b")))).To(BeTrue())
			Expect(changed(base, scaWith())).To(BeTrue())
		})

		It("ignores identical lifecycle conditions and other conditions", func() {
			base := scaWith(cond(metav1.ConditionFalse, "Failure", "a"))
			Expect(changed(base, scaWith(cond(metav1.ConditionFalse, "Failure", "a")))).To(BeFalse())
			other := metav1.Condition{Type: v1alpha1.ReadyCondition, Status: metav1.ConditionTrue, Reason: "Ready", Message: "x"}
			Expect(changed(base, scaWith(cond(metav1.ConditionFalse, "Failure", "a"), other))).To(BeFalse())
		})
	})

	Context("Handle Functions", func() {

		Context("HandleStorageClassWatch", func() {
			It("should return reconcile request for valid StorageClass", func(ctx SpecContext) {
				// Create StorageClass metadata
				sc := &metav1.PartialObjectMetadata{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-sc",
					},
				}

				// Call the handler
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleStorageClassWatch(ctx, sc)
				})

				// Verify reconcile request was generated
				Expect(requests).To(ContainElement(reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name: "test-sc",
					},
				}))
			})

			It("should return a reconcile request when only an annotation is changed", func(ctx SpecContext) {
				sc := &metav1.PartialObjectMetadata{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "test-sc",
						Annotations: map[string]string{v1alpha1.SkipProbeAnnotation: "true"},
					},
				}

				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleStorageClassWatch(ctx, sc)
				})

				Expect(requests).To(ConsistOf(reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-sc"},
				}))
			})

			It("should return empty requests for StorageClass with empty name", func(ctx SpecContext) {
				// Create StorageClass metadata with empty name
				sc := &metav1.PartialObjectMetadata{
					ObjectMeta: metav1.ObjectMeta{
						Name: "",
					},
				}

				// Call the handler
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleStorageClassWatch(ctx, sc)
				})

				// Should return empty requests
				Expect(requests).To(BeEmpty())
			})

			It("should handle nil object gracefully", func(ctx SpecContext) {
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleStorageClassWatch(ctx, nil)
				})
				Expect(requests).To(BeEmpty())
			})

			It("should handle wrong object type gracefully", func(ctx SpecContext) {
				// Pass a wrong object type
				wrongObj := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-node",
					},
				}

				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleStorageClassWatch(ctx, wrongObj)
				})
				Expect(requests).To(BeEmpty())
			})
		})

		Context("HandleNodeWatch", func() {
			It("should return reconcile requests for all StorageClasses", func(ctx SpecContext) {
				// Create StorageClasses
				sc1 := &storagev1.StorageClass{
					ObjectMeta: metav1.ObjectMeta{
						Name: "sc-1",
					},
					Provisioner: "test-provisioner",
				}
				sc2 := &storagev1.StorageClass{
					ObjectMeta: metav1.ObjectMeta{
						Name: "sc-2",
					},
					Provisioner: "test-provisioner",
				}
				Expect(client.Create(ctx, sc1)).To(Succeed())
				Expect(client.Create(ctx, sc2)).To(Succeed())

				// Create Node
				node := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}

				// Call the handler
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleNodeWatch(ctx, node)
				})

				// Verify reconcile requests were generated for all StorageClasses
				Expect(requests).To(ContainElement(reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name: "sc-1",
					},
				}))
				Expect(requests).To(ContainElement(reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name: "sc-2",
					},
				}))
			})

			It("should return empty requests when no StorageClasses exist", func(ctx SpecContext) {
				// Create Node
				node := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}

				// Call the handler
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleNodeWatch(ctx, node)
				})

				// Should return empty requests when no StorageClasses exist
				Expect(requests).To(BeEmpty())
			})

			It("should handle error when listing StorageClasses", func(ctx SpecContext) {
				// Create a client that will return an error by using a broken scheme
				brokenScheme := runtime.NewScheme()
				// Don't register any schemes to cause errors
				errorClient := fake.NewClientBuilder().
					WithScheme(brokenScheme).
					Build()

				errorReconciler := controller.NewStorageClassAvailabilityReconciler(errorClient, logger)

				// Create Node
				node := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker-1",
					},
				}

				// Call the handler
				requests := errorReconciler.HandleNodeWatch(ctx, node)

				// Should return empty requests when error occurs
				Expect(requests).To(BeEmpty())
			})

			It("should handle nil object gracefully", func(ctx SpecContext) {
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleNodeWatch(ctx, nil)
				})
				Expect(requests).To(BeEmpty())
			})
		})

		Context("HandleStorageClassNodeAvailabilityWatch", func() {
			It("should return reconcile request for valid StorageClassNodeAvailability", func(ctx SpecContext) {
				// Create StorageClassNodeAvailability
				scna := &v1alpha1.StorageClassNodeAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: "scna-1",
					},
					Spec: v1alpha1.StorageClassNodeAvailabilitySpec{
						StorageClassName: "test-sc",
						NodeName:         "worker-1",
					},
				}

				// Call the handler
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleStorageClassNodeAvailabilityWatch(ctx, scna)
				})

				// Verify reconcile request was generated
				Expect(requests).To(ContainElement(reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name: "test-sc",
					},
				}))
			})

			It("should return empty requests for StorageClassNodeAvailability with empty StorageClassName", func(ctx SpecContext) {
				// Create StorageClassNodeAvailability with empty StorageClassName
				scna := &v1alpha1.StorageClassNodeAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: "scna-1",
					},
					Spec: v1alpha1.StorageClassNodeAvailabilitySpec{
						StorageClassName: "",
						NodeName:         "worker-1",
					},
				}

				// Call the handler
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleStorageClassNodeAvailabilityWatch(ctx, scna)
				})

				// Should return empty requests
				Expect(requests).To(BeEmpty())
			})

			It("should handle nil object gracefully", func(ctx SpecContext) {
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleStorageClassNodeAvailabilityWatch(ctx, nil)
				})
				Expect(requests).To(BeEmpty())
			})

			It("should handle wrong object type gracefully", func(ctx SpecContext) {
				// Pass a wrong object type
				wrongObj := &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-node",
					},
				}

				var requests []reconcile.Request
				client.NotUpdating(func(r controller.StorageClassAvailabilityReconciler) {
					requests = r.HandleStorageClassNodeAvailabilityWatch(ctx, wrongObj)
				})
				Expect(requests).To(BeEmpty())
			})
		})
	})
})
