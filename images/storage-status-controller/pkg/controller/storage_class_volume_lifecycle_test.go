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

package controller_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

var _ = Describe("StorageClassVolumeLifecycleReconciler", func() {
	var (
		client *interceptor.StrictClientWithReconciler[controller.StorageClassVolumeLifecycleReconciler]
	)

	BeforeEach(func(_ SpecContext) {
		logger := GinkgoLogr
		scheme := runtime.NewScheme()

		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(storagev1.AddToScheme(scheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())

		reconcilerFactory := func(c interceptor.Client) controller.StorageClassVolumeLifecycleReconciler {
			return controller.NewStorageClassVolumeLifecycleReconciler(c, c, logger, testProbeInterval, testMaxProbeDuration, testProbeImage, testProbeNamespace)
		}

		client = interceptor.NewStrictClientWithReconcilerBuilder(
			logger,
			scheme,
			reconcilerFactory,
		).
			WithStatusSubresource(
				&storagev1.StorageClass{},
				&storagev1.CSINode{},
				&storagev1.CSIDriver{},
				&corev1.PersistentVolume{},
				&v1alpha1.StorageModuleAvailability{},
			).
			HandlingWithStatusSubresource(
				&v1alpha1.StorageClassAvailability{},
				&corev1.Pod{},
				&corev1.PersistentVolumeClaim{},
			).
			Build()
	})

	storageClass := func(name string, skip bool) *storagev1.StorageClass {
		labels := map[string]string{}
		if skip {
			labels[v1alpha1.SkipProbeLabel] = "true"
		}
		return &storagev1.StorageClass{
			ObjectMeta:  metav1.ObjectMeta{Name: name, Labels: labels},
			Provisioner: "nfs.csi.k8s.io",
		}
	}

	Context("Reconcile", func() {
		var (
			sc  *storagev1.StorageClass
			sca *v1alpha1.StorageClassAvailability
			req reconcile.Request
		)

		BeforeEach(func(ctx SpecContext) {
			sc = storageClass(testStorageClassName, false)
			Expect(client.Create(ctx, sc)).To(Succeed())

			sca = &v1alpha1.StorageClassAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: testStorageClassName},
				Spec:       v1alpha1.StorageClassAvailabilitySpec{StorageClassName: testStorageClassName},
			}
			Expect(client.Create(ctx, sca)).To(Succeed())

			req = reconcile.Request{NamespacedName: types.NamespacedName{Name: sca.Name}}
		})

		It("starts a cycle (PVC + Pod) when none has ever run", func(ctx SpecContext) {
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			Expect(result.RequeueAfter).To(BeNumerically("<=", testMaxProbeDuration))

			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
			Expect(*pvc.Spec.StorageClassName).To(Equal(testStorageClassName))
			// A cycle cut short mid-flight must not strand the PVC, and the
			// backend volume behind it, with nothing left to clean it up.
			Expect(pvc.OwnerReferences).To(HaveLen(1))
			Expect(pvc.OwnerReferences[0].Kind).To(Equal("StorageClassAvailability"))

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			Expect(pod.Spec.NodeName).To(BeEmpty(), "the lifecycle probe pod must not be pinned to a node")
			Expect(pod.Spec.Containers[0].Image).To(Equal(testProbeImage))

			var updated v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(updated.Status.LastProbeTime).ToNot(BeNil())
		})

		It("does not start a new cycle when one is already running", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.NotUpdating(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		})

		It("marks CreateVolumeAvailable=True on success, remembers the volume, and deletes the pod+PVC", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
			pvc.Spec.VolumeName = "pv-test-123"
			Expect(client.Update(ctx, &pvc)).To(Succeed())
			Expect(client.Create(ctx, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-test-123"}})).To(Succeed())

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			pod.Status.Phase = corev1.PodSucceeded
			Expect(client.Status().Update(ctx, &pod)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingDeleting(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			// The claim was just deleted: the next look at the PV is soon, not a probe interval away.
			Expect(result.RequeueAfter).To(BeNumerically("<=", 10*time.Second))

			var updated v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(conditions.IsTrue(&updated.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
			Expect(conditions.IsUnknown(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			Expect(updated.Status.LastProvisionedVolumeName).To(Equal("pv-test-123"))

			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.Pod{})).ToNot(Succeed())
			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.PersistentVolumeClaim{})).ToNot(Succeed())
		})

		It("keeps an existing DeleteVolumeAvailable=True when a cycle succeeds", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})
			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
			pvc.Spec.VolumeName = "pv-keep"
			Expect(client.Update(ctx, &pvc)).To(Succeed())
			Expect(client.Create(ctx, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-keep"}})).To(Succeed())
			var cur v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &cur)).To(Succeed())
			cur.Status.Conditions = append(cur.Status.Conditions, metav1.Condition{
				Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionTrue, Reason: v1alpha1.ReadyReason,
			})
			Expect(client.Status().Update(ctx, &cur)).To(Succeed())
			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			pod.Status.Phase = corev1.PodSucceeded
			Expect(client.Status().Update(ctx, &pod)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingDeleting(func(r controller.StorageClassVolumeLifecycleReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})
			var updated v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(conditions.IsTrue(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			Expect(updated.Status.LastProvisionedVolumeName).To(Equal("pv-keep"))
		})

		It("marks CreateVolumeAvailable=False and deletes the pod+PVC when the probe fails", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			pod.Status.Phase = corev1.PodFailed
			pod.Status.Message = "write failed: no space left on device"
			Expect(client.Status().Update(ctx, &pod)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingDeleting(func(r controller.StorageClassVolumeLifecycleReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updated v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(conditions.IsFalse(&updated.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
			cond := conditions.Get(&updated.Status, v1alpha1.CreateVolumeAvailableCondition)
			Expect(cond.Message).To(Equal("write failed: no space left on device"))
		})

		It("times out a cycle stuck Pending past maxProbeDuration", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updated v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			pastDeadline := metav1.NewTime(time.Now().Add(-testMaxProbeDuration - time.Minute))
			updated.Status.LastProbeTime = &pastDeadline
			Expect(client.Status().Update(ctx, &updated)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingDeleting(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			// The pod was there when the call started: come back soon to see it gone.
			Expect(result.RequeueAfter).To(Equal(10 * time.Second))

			var final v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &final)).To(Succeed())
			cond := conditions.Get(&final.Status, v1alpha1.CreateVolumeAvailableCondition)
			Expect(cond.Reason).To(Equal(v1alpha1.UnreachableReason))
		})

		Context("probe pod that never runs", func() {
			stall := func(ctx SpecContext, mutate func(pod *corev1.Pod)) {
				client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
					_, _ = r.Reconcile(ctx, req)
				})
				var updated v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
				// LastProbeTime lost (a second controller instance won the status update).
				updated.Status.LastProbeTime = nil
				Expect(client.Status().Update(ctx, &updated)).To(Succeed())

				var pod corev1.Pod
				Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pod)).To(Succeed())
				pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-testMaxProbeDuration - time.Minute))
				Expect(client.Update(ctx, &pod)).To(Succeed())
				mutate(&pod)
				Expect(client.Status().Update(ctx, &pod)).To(Succeed())
				client.ClearCounters()
			}
			reconcileStalled := func(ctx SpecContext) *metav1.Condition {
				client.ReconcilingDeleting(func(r controller.StorageClassVolumeLifecycleReconciler) {
					result, err := r.Reconcile(ctx, req)
					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(10 * time.Second))
				})
				var final v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, req.NamespacedName, &final)).To(Succeed())
				Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.Pod{})).ToNot(Succeed())
				Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.PersistentVolumeClaim{})).ToNot(Succeed())
				return conditions.Get(&final.Status, v1alpha1.CreateVolumeAvailableCondition)
			}

			It("fails the cycle and names the missing PVC", func(ctx SpecContext) {
				stall(ctx, func(*corev1.Pod) {})
				Expect(client.Delete(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}})).To(Succeed())
				client.ClearCounters()

				cond := reconcileStalled(ctx)
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Message).To(ContainSubstring("probe PVC"))
				Expect(cond.Message).To(ContainSubstring("missing"))
			})

			It("fails the cycle and names why an unschedulable pod was not scheduled", func(ctx SpecContext) {
				stall(ctx, func(pod *corev1.Pod) {
					pod.Status.Phase = corev1.PodPending
					pod.Status.Conditions = []corev1.PodCondition{{
						Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
						Reason: "Unschedulable", Message: "0/3 nodes are available: persistentvolumeclaim not found",
					}}
				})

				cond := reconcileStalled(ctx)
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Message).To(ContainSubstring("was not scheduled within"))
				Expect(cond.Message).To(ContainSubstring("persistentvolumeclaim not found"))
			})

			freshPod := func(ctx SpecContext, lastProbe *metav1.Time) {
				client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
					_, _ = r.Reconcile(ctx, req)
				})
				var updated v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
				updated.Status.LastProbeTime = lastProbe
				Expect(client.Status().Update(ctx, &updated)).To(Succeed())

				var pod corev1.Pod
				Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pod)).To(Succeed())
				pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-5 * time.Second))
				Expect(client.Update(ctx, &pod)).To(Succeed())
				client.ClearCounters()

				client.NotUpdating(func(r controller.StorageClassVolumeLifecycleReconciler) {
					result, err := r.Reconcile(ctx, req)
					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(BeNumerically("<=", 10*time.Second))
				})
				Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.Pod{})).To(Succeed())
				Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.PersistentVolumeClaim{})).To(Succeed())
			}

			It("leaves a young pod alone even though LastProbeTime is unset", func(ctx SpecContext) {
				freshPod(ctx, nil)
			})

			It("leaves a young pod alone when LastProbeTime is stale from the previous cycle", func(ctx SpecContext) {
				stale := metav1.NewTime(time.Now().Add(-time.Hour))
				freshPod(ctx, &stale)
			})

			It("does not create a pod while the PVC of the previous cycle is being deleted", func(ctx SpecContext) {
				Expect(client.Create(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
					Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace, Finalizers: []string{"test/hold"},
				}})).To(Succeed())
				Expect(client.Delete(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
					Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace,
				}})).To(Succeed())
				client.ClearCounters()

				client.NotUpdating(func(r controller.StorageClassVolumeLifecycleReconciler) {
					result, err := r.Reconcile(ctx, req)
					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(10 * time.Second))
				})
				Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.Pod{})).ToNot(Succeed())
				var final v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, req.NamespacedName, &final)).To(Succeed())
				Expect(conditions.IsFalse(&final.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeFalse())
			})
		})

		It("does nothing when the StorageClass has the skipProbe label", func(ctx SpecContext) {
			sc.Labels = map[string]string{v1alpha1.SkipProbeLabel: "true"}
			Expect(client.Update(ctx, sc)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.NotUpdating(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(reconcile.Result{}))
		})

		It("does nothing when the StorageClass no longer exists", func(ctx SpecContext) {
			Expect(client.Delete(ctx, sc)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.NotUpdating(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(reconcile.Result{}))
		})

		It("sets both conditions Unknown and does not provision when reclaimPolicy is Retain", func(ctx SpecContext) {
			sc.ReclaimPolicy = ptr.To(corev1.PersistentVolumeReclaimRetain)
			Expect(client.Update(ctx, sc)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(testProbeInterval))

			var updated v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(conditions.IsUnknown(&updated.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
			Expect(conditions.IsUnknown(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())

			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.Pod{})).ToNot(Succeed())
		})

		It("gates on StorageModuleAvailability: does not provision while the module's components are not ready", func(ctx SpecContext) {
			Expect(client.Create(ctx, &storagev1.CSIDriver{
				ObjectMeta: metav1.ObjectMeta{
					Name:   "nfs.csi.k8s.io",
					Labels: map[string]string{"heritage": "deckhouse", "module": "csi-nfs"},
				},
			})).To(Succeed())
			sma := &v1alpha1.StorageModuleAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: "csi-nfs"},
				Spec:       v1alpha1.StorageModuleAvailabilitySpec{ModuleName: "csi-nfs"},
				Status: v1alpha1.StorageModuleAvailabilityStatus{
					CommonProbeStatus: v1alpha1.CommonProbeStatus{
						Conditions: []metav1.Condition{
							{Type: "csi-controller", Status: metav1.ConditionFalse, Reason: v1alpha1.FailureReason, LastTransitionTime: metav1.Now()},
						},
					},
				},
			}
			Expect(client.Create(ctx, sma)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))

			var updated v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(conditions.IsUnknown(&updated.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())

			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.Pod{})).ToNot(Succeed())
		})

		It("does not gate on a StorageModuleAvailability when no Deckhouse module owns the CSI driver", func(ctx SpecContext) {
			Expect(client.Create(ctx, &storagev1.CSIDriver{
				ObjectMeta: metav1.ObjectMeta{Name: "nfs.csi.k8s.io"},
			})).To(Succeed())
			Expect(client.Create(ctx, &v1alpha1.StorageModuleAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: "csi-nfs"},
				Spec:       v1alpha1.StorageModuleAvailabilitySpec{ModuleName: "csi-nfs"},
				Status: v1alpha1.StorageModuleAvailabilityStatus{
					CommonProbeStatus: v1alpha1.CommonProbeStatus{
						Conditions: []metav1.Condition{
							{Type: "csi-controller", Status: metav1.ConditionFalse, Reason: v1alpha1.FailureReason, LastTransitionTime: metav1.Now()},
						},
					},
				},
			})).To(Succeed())
			client.ClearCounters()

			var err error
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				_, err = r.Reconcile(ctx, req)
			})
			Expect(err).ToNot(HaveOccurred())

			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
		})

		It("verifies the previous volume was reclaimed before starting a new cycle", func(ctx SpecContext) {
			sca.Status.LastProvisionedVolumeName = "pv-leftover"
			Expect(client.Status().Update(ctx, sca)).To(Succeed())

			pv := &corev1.PersistentVolume{
				ObjectMeta: metav1.ObjectMeta{Name: "pv-leftover"},
				Status:     corev1.PersistentVolumeStatus{Phase: corev1.VolumeReleased},
			}
			Expect(client.Create(ctx, pv)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(testProbeInterval))

			var updated v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(conditions.IsFalse(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			Expect(updated.Status.LastProvisionedVolumeName).To(Equal("pv-leftover"))

			Expect(client.Get(ctx, types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}, &corev1.Pod{})).ToNot(Succeed())
		})

		Context("reclaim grace period", func() {
			seed := func(ctx SpecContext, probeAgo time.Duration, phase corev1.PersistentVolumePhase, released *time.Duration, deleteCondition *metav1.Condition) {
				sca.Status.LastProvisionedVolumeName = "pv-grace"
				probe := metav1.NewTime(time.Now().Add(-probeAgo))
				sca.Status.LastProbeTime = &probe
				if deleteCondition != nil {
					sca.Status.Conditions = append(sca.Status.Conditions, *deleteCondition)
				}
				Expect(client.Status().Update(ctx, sca)).To(Succeed())

				pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-grace"}}
				Expect(client.Create(ctx, pv)).To(Succeed())
				pv.Status.Phase = phase
				if released != nil {
					t := metav1.NewTime(time.Now().Add(-*released))
					pv.Status.LastPhaseTransitionTime = &t
				}
				Expect(client.Status().Update(ctx, pv)).To(Succeed())
				client.ClearCounters()
			}
			reconcileWith := func(ctx SpecContext, run func(func(controller.StorageClassVolumeLifecycleReconciler))) (reconcile.Result, v1alpha1.StorageClassAvailability) {
				var result reconcile.Result
				run(func(r controller.StorageClassVolumeLifecycleReconciler) {
					var err error
					result, err = r.Reconcile(ctx, req)
					Expect(err).ToNot(HaveOccurred())
				})
				var updated v1alpha1.StorageClassAvailability
				Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
				return result, updated
			}

			reconcileOnce := func(ctx SpecContext) (reconcile.Result, v1alpha1.StorageClassAvailability) {
				return reconcileWith(ctx, client.ReconcilingUpdates)
			}
			It("does not report a leak while a Released PV is within the grace period", func(ctx SpecContext) {
				released := 2 * time.Second
				seed(ctx, time.Minute, corev1.VolumeReleased, &released, nil)
				result, updated := reconcileOnce(ctx)

				Expect(result.RequeueAfter).To(BeNumerically("<=", 10*time.Second))
				Expect(conditions.IsFalse(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeFalse())
				c := conditions.Get(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)
				Expect(c).ToNot(BeNil())
				Expect(c.Status).To(Equal(metav1.ConditionUnknown))
				Expect(c.Message).To(ContainSubstring("waiting for the volume"))
				Expect(updated.Status.LastProvisionedVolumeName).To(Equal("pv-grace"))
			})

			It("keeps an already True condition untouched during the grace window", func(ctx SpecContext) {
				released := time.Second
				seed(ctx, time.Minute, corev1.VolumeReleased, &released, &metav1.Condition{
					Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionTrue,
					Reason: v1alpha1.ReadyReason, Message: "the volume of the previous cycle was reclaimed",
				})
				_, updated := reconcileWith(ctx, client.NotUpdating)
				Expect(conditions.IsTrue(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			})

			It("waits for a still Bound PV until the probe time bound has passed", func(ctx SpecContext) {
				seed(ctx, time.Minute, corev1.VolumeBound, nil, nil)
				result, updated := reconcileOnce(ctx)
				Expect(result.RequeueAfter).To(BeNumerically("<=", 10*time.Second))
				Expect(conditions.IsFalse(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeFalse())
			})

			It("reports False once the grace period after the release is over", func(ctx SpecContext) {
				released := testMaxProbeDuration + time.Minute
				seed(ctx, 2*testMaxProbeDuration+time.Hour, corev1.VolumeReleased, &released, nil)
				result, updated := reconcileOnce(ctx)

				Expect(result.RequeueAfter).To(Equal(testProbeInterval))
				Expect(conditions.IsFalse(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			})

			It("reports False for a Bound PV once the probe time bound is over", func(ctx SpecContext) {
				seed(ctx, 3*testMaxProbeDuration, corev1.VolumeBound, nil, nil)
				_, updated := reconcileOnce(ctx)
				Expect(conditions.IsFalse(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			})

			It("requeues no later than the end of the grace period, but not faster than a second", func(ctx SpecContext) {
				released := testMaxProbeDuration - 3*time.Second
				seed(ctx, time.Minute, corev1.VolumeReleased, &released, nil)
				result, _ := reconcileOnce(ctx)
				Expect(result.RequeueAfter).To(BeNumerically(">=", time.Second))
				Expect(result.RequeueAfter).To(BeNumerically("<=", 4*time.Second))
			})

			It("rewrites a leftover Retain-time Unreachable marker to Pending", func(ctx SpecContext) {
				released := time.Second
				seed(ctx, time.Minute, corev1.VolumeReleased, &released, &metav1.Condition{
					Type: v1alpha1.DeleteVolumeAvailableCondition, Status: metav1.ConditionUnknown,
					Reason: v1alpha1.UnreachableReason, Message: "StorageClass has reclaimPolicy=Retain",
				})
				_, updated := reconcileOnce(ctx)
				c := conditions.Get(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)
				Expect(c.Reason).To(Equal(v1alpha1.PendingReason))
				Expect(c.Message).To(ContainSubstring("waiting for the volume"))
			})

			It("moves from the Bound upper bound to the Released transition time", func(ctx SpecContext) {
				// Bound, and the upper bound (2*max after LastProbeTime) has passed: a leak.
				seed(ctx, 3*testMaxProbeDuration, corev1.VolumeBound, nil, nil)
				_, updated := reconcileOnce(ctx)
				Expect(conditions.IsFalse(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())

				// The same PV is now Released a moment ago: the fresh transition time restarts the grace.
				var pv corev1.PersistentVolume
				Expect(client.Get(ctx, types.NamespacedName{Name: "pv-grace"}, &pv)).To(Succeed())
				now := metav1.NewTime(time.Now().Add(-time.Second))
				pv.Status.Phase = corev1.VolumeReleased
				pv.Status.LastPhaseTransitionTime = &now
				Expect(client.Status().Update(ctx, &pv)).To(Succeed())
				client.ClearCounters()

				result, after := reconcileWith(ctx, client.NotUpdating)
				Expect(result.RequeueAfter).To(BeNumerically("<=", 10*time.Second))
				// The earlier False is kept (not flapped to Unknown) while the volume is reclaimed.
				Expect(conditions.IsFalse(&after.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			})

			It("flips to True when the PV is gone", func(ctx SpecContext) {
				sca.Status.LastProvisionedVolumeName = "pv-grace"
				Expect(client.Status().Update(ctx, sca)).To(Succeed())
				_, updated := reconcileOnce(ctx)
				Expect(conditions.IsTrue(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			})
		})

		It("clears LastProvisionedVolumeName and marks DeleteVolumeAvailable=True once the PersistentVolume is gone", func(ctx SpecContext) {
			sca.Status.LastProvisionedVolumeName = "pv-reclaimed"
			Expect(client.Status().Update(ctx, sca)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.StorageClassVolumeLifecycleReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))

			var updated v1alpha1.StorageClassAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(updated.Status.LastProvisionedVolumeName).To(BeEmpty())
			Expect(conditions.IsTrue(&updated.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
		})
	})

	Context("HandleStorageClassWatch", func() {
		It("enqueues a request for the StorageClass name", func(ctx SpecContext) {
			sc := storageClass(testStorageClassName, false)

			var requests []reconcile.Request
			client.NotUpdating(func(r controller.StorageClassVolumeLifecycleReconciler) {
				requests = r.HandleStorageClassWatch(ctx, &metav1.PartialObjectMetadata{ObjectMeta: sc.ObjectMeta})
			})

			Expect(requests).To(Equal([]reconcile.Request{{NamespacedName: types.NamespacedName{Name: testStorageClassName}}}))
		})
	})
})
