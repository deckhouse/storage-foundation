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

	virtapi "github.com/deckhouse/virtualization/api/core/v1alpha2" // cspell:ignore virtapi
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	resourcev1 "k8s.io/apimachinery/pkg/api/resource" // cspell:ignore resourcev
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

const (
	testProbeImage             = "registry.example.com/storage-status/probe:test"
	testProbeInterval          = 10 * time.Minute
	testMaxProbeDuration       = 2 * time.Minute
	testProbePVCPendingTimeout = time.Hour
	testStorageClassName       = "test-sc"
	testProbeNamespace         = "test-probe-namespace"
)

var _ = Describe("StorageClassNodeAvailabilityReconciler", func() {
	var (
		client *interceptor.StrictClientWithReconciler[controller.StorageClassNodeAvailabilityReconciler]
		logger logr.Logger
		scheme *runtime.Scheme
	)

	BeforeEach(func(_ SpecContext) {
		logger = GinkgoLogr
		scheme = runtime.NewScheme()

		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(storagev1.AddToScheme(scheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(virtapi.AddToScheme(scheme)).To(Succeed())

		reconcilerFactory := func(c interceptor.Client) controller.StorageClassNodeAvailabilityReconciler {
			return controller.NewStorageClassNodeAvailabilityReconciler(c, logger, testProbeInterval, testMaxProbeDuration, testProbeImage, testProbeNamespace, testProbePVCPendingTimeout)
		}

		client = interceptor.NewStrictClientWithReconcilerBuilder(
			logger,
			scheme,
			reconcilerFactory,
		).
			WithStatusSubresource(
				&corev1.Node{},
				&storagev1.StorageClass{},
				&corev1.PersistentVolume{},
			).
			HandlingWithStatusSubresource(
				&v1alpha1.StorageClassNodeAvailability{},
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
			ObjectMeta:  metav1.ObjectMeta{Name: name, Labels: labels, UID: types.UID(name + "-uid")},
			Provisioner: "test.csi.deckhouse.io",
		}
	}

	node := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid")}}
	}

	Context("HandleStorageClassWatch", func() {
		It("creates a StorageClassNodeAvailability for every node", func(ctx SpecContext) {
			Expect(client.Create(ctx, node("worker-1"))).To(Succeed())
			Expect(client.Create(ctx, node("worker-2"))).To(Succeed())
			sc := storageClass(testStorageClassName, false)
			Expect(client.Create(ctx, sc)).To(Succeed())

			var requests []reconcile.Request
			client.HandlingWatch(func(r controller.StorageClassNodeAvailabilityReconciler) {
				requests = r.HandleStorageClassWatch(ctx, &metav1.PartialObjectMetadata{ObjectMeta: sc.ObjectMeta})
			})

			Expect(requests).To(HaveLen(2))

			var scnaList v1alpha1.StorageClassNodeAvailabilityList
			Expect(client.List(ctx, &scnaList)).To(Succeed())
			Expect(scnaList.Items).To(HaveLen(2))
		})

		It("owns the StorageClassNodeAvailability by the Node alone, not also by the StorageClass", func(ctx SpecContext) {
			n := node("worker-1")
			Expect(client.Create(ctx, n)).To(Succeed())
			sc := storageClass(testStorageClassName, false)
			Expect(client.Create(ctx, sc)).To(Succeed())

			client.HandlingWatch(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_ = r.HandleStorageClassWatch(ctx, &metav1.PartialObjectMetadata{ObjectMeta: sc.ObjectMeta})
			})

			var scnaList v1alpha1.StorageClassNodeAvailabilityList
			Expect(client.List(ctx, &scnaList)).To(Succeed())
			Expect(scnaList.Items).To(HaveLen(1))

			// A StorageClass owner here would be actively harmful: the
			// garbage collector deletes a dependent only once *every* owner
			// is gone, so a second owner would make deleting the class do
			// nothing at all while the node lives on.
			owners := scnaList.Items[0].OwnerReferences
			Expect(owners).To(HaveLen(1))
			Expect(owners[0].Kind).To(Equal("Node"))
			Expect(owners[0].Name).To(Equal(n.Name))
		})

		It("does nothing for a StorageClass with the skipProbe label", func(ctx SpecContext) {
			Expect(client.Create(ctx, node("worker-1"))).To(Succeed())
			sc := storageClass(testStorageClassName, true)
			Expect(client.Create(ctx, sc)).To(Succeed())

			var requests []reconcile.Request
			client.NotUpdating(func(r controller.StorageClassNodeAvailabilityReconciler) {
				requests = r.HandleStorageClassWatch(ctx, &metav1.PartialObjectMetadata{ObjectMeta: sc.ObjectMeta})
			})

			Expect(requests).To(BeEmpty())
		})

		It("is idempotent when the StorageClassNodeAvailability already exists", func(ctx SpecContext) {
			n := node("worker-1")
			Expect(client.Create(ctx, n)).To(Succeed())
			sc := storageClass(testStorageClassName, false)
			Expect(client.Create(ctx, sc)).To(Succeed())

			spec := v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: n.Name, StorageClassName: sc.Name}
			existing := &v1alpha1.StorageClassNodeAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: spec.GenerateName()},
				Spec:       spec,
			}
			Expect(client.Create(ctx, existing)).To(Succeed())

			var requests []reconcile.Request
			client.NotUpdating(func(r controller.StorageClassNodeAvailabilityReconciler) {
				requests = r.HandleStorageClassWatch(ctx, &metav1.PartialObjectMetadata{ObjectMeta: sc.ObjectMeta})
			})

			Expect(requests).To(HaveLen(1))
		})

		// This handler runs on delete events too, and the object it gets then
		// is the StorageClass as it looked before deletion -- indistinguishable
		// from a create unless the handler goes and looks.
		It("creates nothing for a StorageClass that is already gone", func(ctx SpecContext) {
			Expect(client.Create(ctx, node("worker-1"))).To(Succeed())
			sc := storageClass(testStorageClassName, false)

			var requests []reconcile.Request
			client.NotUpdating(func(r controller.StorageClassNodeAvailabilityReconciler) {
				requests = r.HandleStorageClassWatch(ctx, &metav1.PartialObjectMetadata{ObjectMeta: sc.ObjectMeta})
			})

			Expect(requests).To(BeEmpty())

			var scnaList v1alpha1.StorageClassNodeAvailabilityList
			Expect(client.List(ctx, &scnaList)).To(Succeed())
			Expect(scnaList.Items).To(BeEmpty())
		})

		It("enqueues the objects left over from a deleted StorageClass", func(ctx SpecContext) {
			n := node("worker-1")
			Expect(client.Create(ctx, n)).To(Succeed())
			sc := storageClass(testStorageClassName, false)

			spec := v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: n.Name, StorageClassName: sc.Name}
			leftover := &v1alpha1.StorageClassNodeAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name:   spec.GenerateName(),
					Labels: map[string]string{v1alpha1.StorageClassNameLabel: sc.Name},
				},
				Spec: spec,
			}
			Expect(client.Create(ctx, leftover)).To(Succeed())

			var requests []reconcile.Request
			client.NotUpdating(func(r controller.StorageClassNodeAvailabilityReconciler) {
				requests = r.HandleStorageClassWatch(ctx, &metav1.PartialObjectMetadata{ObjectMeta: sc.ObjectMeta})
			})

			Expect(requests).To(ConsistOf(reconcile.Request{NamespacedName: types.NamespacedName{Name: leftover.Name}}))
		})
	})

	Context("HandleNodeWatch", func() {
		It("creates a StorageClassNodeAvailability for every non-skipped StorageClass", func(ctx SpecContext) {
			Expect(client.Create(ctx, storageClass("sc-1", false))).To(Succeed())
			Expect(client.Create(ctx, storageClass("sc-2", true))).To(Succeed())
			n := node(testNodeName)

			var requests []reconcile.Request
			client.HandlingWatch(func(r controller.StorageClassNodeAvailabilityReconciler) {
				requests = r.HandleNodeWatch(ctx, n)
			})

			Expect(requests).To(HaveLen(1))

			var scnaList v1alpha1.StorageClassNodeAvailabilityList
			Expect(client.List(ctx, &scnaList)).To(Succeed())
			Expect(scnaList.Items).To(HaveLen(1))
			Expect(scnaList.Items[0].Spec.StorageClassName).To(Equal("sc-1"))
		})
	})

	Context("Reconcile", func() {
		var (
			sc   *storagev1.StorageClass
			n    *corev1.Node
			scna *v1alpha1.StorageClassNodeAvailability
			req  reconcile.Request
		)

		BeforeEach(func(ctx SpecContext) {
			sc = storageClass(testStorageClassName, false)
			n = node(testNodeName)
			Expect(client.Create(ctx, sc)).To(Succeed())
			Expect(client.Create(ctx, n)).To(Succeed())

			spec := v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: n.Name, StorageClassName: sc.Name}
			scna = &v1alpha1.StorageClassNodeAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: spec.GenerateName()},
				Spec:       spec,
			}
			Expect(client.Create(ctx, scna)).To(Succeed())

			req = reconcile.Request{NamespacedName: types.NamespacedName{Name: scna.Name}}
		})

		It("starts a probe (PVC + Pod) when none has ever run", func(ctx SpecContext) {
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			Expect(result.RequeueAfter).To(BeNumerically("<=", testMaxProbeDuration))

			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
			Expect(*pvc.Spec.StorageClassName).To(Equal(testStorageClassName))

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			// A nodeSelector (not spec.nodeName) is required here: setting
			// spec.nodeName directly bypasses the scheduler entirely, which
			// never then stamps volume.kubernetes.io/selected-node onto a
			// WaitForFirstConsumer PVC -- the CSI provisioner would wait on
			// it forever regardless of backend health.
			Expect(pod.Spec.NodeName).To(BeEmpty())
			Expect(pod.Spec.NodeSelector).To(Equal(map[string]string{corev1.LabelHostname: testNodeName}))
			// A catch-all toleration is required so a tainted node (e.g.
			// control-plane) still gets probed -- spec.nodeName used to
			// place the pod unconditionally, and the nodeSelector above
			// must not silently lose that guarantee now that scheduling
			// (and therefore taints) applies.
			Expect(pod.Spec.Tolerations).To(ContainElement(corev1.Toleration{Operator: corev1.TolerationOpExists}))
			Expect(pod.Spec.Containers).To(HaveLen(1))
			Expect(pod.Spec.Containers[0].Image).To(Equal(testProbeImage))
			Expect(pod.Spec.Containers[0].TerminationMessagePolicy).To(Equal(corev1.TerminationMessageFallbackToLogsOnError))
			Expect(pod.Spec.RestartPolicy).To(Equal(corev1.RestartPolicyNever))
			// Without FSGroup, the probe's own non-root RunAsUser/RunAsGroup
			// can be left unable to write to a freshly-mounted volume most
			// CSI drivers leave root-owned -- this was a real, previously
			// silent "permission denied" failure on a live cluster.
			Expect(pod.Spec.SecurityContext.FSGroup).ToNot(BeNil())
			Expect(*pod.Spec.SecurityContext.FSGroup).To(Equal(*pod.Spec.SecurityContext.RunAsGroup))
			// The probe PVC is reused indefinitely across cycles (never
			// recreated) -- OnRootMismatch skips the ownership fixup once
			// it's already correct, instead of redoing it every cycle.
			Expect(pod.Spec.SecurityContext.FSGroupChangePolicy).ToNot(BeNil())
			Expect(*pod.Spec.SecurityContext.FSGroupChangePolicy).To(Equal(corev1.FSGroupChangeOnRootMismatch))

			var updated v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(updated.Status.LastProbeTime).ToNot(BeNil())
		})

		It("records the bound PV's volumeHandle once the probe PVC binds", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
			pvc.Spec.VolumeName = "pv-test"
			Expect(client.Update(ctx, &pvc)).To(Succeed())
			pvc.Status.Phase = corev1.ClaimBound
			Expect(client.Status().Update(ctx, &pvc)).To(Succeed())

			pv := &corev1.PersistentVolume{
				ObjectMeta: metav1.ObjectMeta{Name: "pv-test"},
				Spec: corev1.PersistentVolumeSpec{
					PersistentVolumeSource: corev1.PersistentVolumeSource{
						CSI: &corev1.CSIPersistentVolumeSource{
							Driver:       "test.csi.deckhouse.io",
							VolumeHandle: "test-volume-handle",
						},
					},
				},
			}
			Expect(client.Create(ctx, pv)).To(Succeed())

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			pod.Status.Phase = corev1.PodSucceeded
			Expect(client.Status().Update(ctx, &pod)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updated v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(updated.Status.VolumeHandle).To(Equal("test-volume-handle"))
		})

		It("recreates a probe PVC stuck Pending past probePVCPendingTimeout", func(ctx SpecContext) {
			scName := testStorageClassName
			stalePVC := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:              scna.Name,
					Namespace:         testProbeNamespace,
					UID:               "stale-pvc-uid",
					CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * testProbePVCPendingTimeout)),
				},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					StorageClassName: &scName,
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resourcev1.MustParse("1Gi")},
					},
				},
			}
			Expect(client.Create(ctx, stalePVC)).To(Succeed())
			stalePVC.Status.Phase = corev1.ClaimPending
			Expect(client.Status().Update(ctx, stalePVC)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
			Expect(pvc.UID).ToNot(Equal(types.UID("stale-pvc-uid")))
		})

		It("leaves a probe PVC Pending within probePVCPendingTimeout untouched", func(ctx SpecContext) {
			scName := testStorageClassName
			freshPVC := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:              scna.Name,
					Namespace:         testProbeNamespace,
					UID:               "fresh-pvc-uid",
					CreationTimestamp: metav1.NewTime(time.Now().Add(-testProbePVCPendingTimeout / 2)),
				},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					StorageClassName: &scName,
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resourcev1.MustParse("1Gi")},
					},
				},
			}
			Expect(client.Create(ctx, freshPVC)).To(Succeed())
			freshPVC.Status.Phase = corev1.ClaimPending
			Expect(client.Status().Update(ctx, freshPVC)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
			Expect(pvc.UID).To(Equal(types.UID("fresh-pvc-uid")))
		})

		It("does not start a new probe when one is already running", func(ctx SpecContext) {
			// First call starts the probe.
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			// Second call: pod exists and is still Pending -- nothing should change.
			var result reconcile.Result
			var err error
			client.NotUpdating(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		})

		It("marks Ready=True and deletes the pod when the probe succeeds", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			pod.Status.Phase = corev1.PodSucceeded
			Expect(client.Status().Update(ctx, &pod)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(testProbeInterval))

			var updated v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(conditions.IsTrue(&updated.Status, v1alpha1.ReadyCondition)).To(BeTrue())

			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &corev1.Pod{})).ToNot(Succeed())
		})

		It("marks Ready=False and deletes the pod when the probe fails", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			pod.Status.Phase = corev1.PodFailed
			pod.Status.Message = "write failed: no space left on device"
			Expect(client.Status().Update(ctx, &pod)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(testProbeInterval))

			var updated v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			Expect(conditions.IsFalse(&updated.Status, v1alpha1.ReadyCondition)).To(BeTrue())
			cond := conditions.Get(&updated.Status, v1alpha1.ReadyCondition)
			Expect(cond.Message).To(Equal("write failed: no space left on device"))
		})

		It("falls back to the container's terminated message when the Pod itself has none", func(ctx SpecContext) {
			// images/probe reports its actual failure on stderr, which the
			// kubelet only surfaces as ContainerStatus.State.Terminated.Message
			// (never Pod.Status.Message) -- this is the realistic shape of a
			// real probe failure, unlike the sibling test above.
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			pod.Status.Phase = corev1.PodFailed
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{
				{
					Name: pod.Spec.Containers[0].Name,
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode: 1,
							Reason:   "Error",
							Message:  "writing probe file \"/probe-volume/.storage-status-probe-1\": no space left on device",
						},
					},
				},
			}
			Expect(client.Status().Update(ctx, &pod)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updated v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			cond := conditions.Get(&updated.Status, v1alpha1.ReadyCondition)
			Expect(cond.Message).To(Equal("writing probe file \"/probe-volume/.storage-status-probe-1\": no space left on device"))
		})

		It("times out a probe stuck Pending past maxProbeDuration", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updated v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			pastDeadline := metav1.NewTime(time.Now().Add(-testMaxProbeDuration - time.Minute))
			updated.Status.LastProbeTime = &pastDeadline
			Expect(client.Status().Update(ctx, &updated)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(testProbeInterval))

			var final v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &final)).To(Succeed())
			Expect(conditions.IsFalse(&final.Status, v1alpha1.ReadyCondition)).To(BeTrue())
			cond := conditions.Get(&final.Status, v1alpha1.ReadyCondition)
			Expect(cond.Reason).To(Equal(v1alpha1.UnreachableReason))
		})

		It("fails a probe whose pod never got scheduled even when LastProbeTime was lost", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updated v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			updated.Status.LastProbeTime = nil
			Expect(client.Status().Update(ctx, &updated)).To(Succeed())

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-testMaxProbeDuration - time.Minute))
			Expect(client.Update(ctx, &pod)).To(Succeed())
			pod.Status.Phase = corev1.PodPending
			pod.Status.Conditions = []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "persistentvolumeclaim not found",
			}}
			Expect(client.Status().Update(ctx, &pod)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			var final v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &final)).To(Succeed())
			cond := conditions.Get(&final.Status, v1alpha1.ReadyCondition)
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Message).To(ContainSubstring("was not scheduled within"))
			Expect(cond.Message).To(ContainSubstring("persistentvolumeclaim not found"))
			// The probe PVC is reused between cycles and must survive a failed one.
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &corev1.PersistentVolumeClaim{})).To(Succeed())
		})

		It("does not start a probe pod while the probe PVC is being deleted", func(ctx SpecContext) {
			Expect(client.Create(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
				Name: scna.Name, Namespace: testProbeNamespace, Finalizers: []string{"test/hold"},
			}})).To(Succeed())
			Expect(client.Delete(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: scna.Name, Namespace: testProbeNamespace}})).To(Succeed())
			client.ClearCounters()

			client.NotUpdating(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(10 * time.Second))
			})
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &corev1.Pod{})).ToNot(Succeed())
			var final v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &final)).To(Succeed())
			Expect(conditions.IsFalse(&final.Status, v1alpha1.ReadyCondition)).To(BeFalse())
		})

		It("does not start a new probe before probeInterval has elapsed since the last one", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pod corev1.Pod
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pod)).To(Succeed())
			pod.Status.Phase = corev1.PodSucceeded
			Expect(client.Status().Update(ctx, &pod)).To(Succeed())
			client.ClearCounters()
			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.NotUpdating(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			Expect(result.RequeueAfter).To(BeNumerically("<=", testProbeInterval))
		})

		It("honors a maxProbeDuration label override on the StorageClass", func(ctx SpecContext) {
			sc.Labels[v1alpha1.MaxProbeDurationLabel] = "1s"
			Expect(client.Update(ctx, sc)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updated v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
			pastDeadline := metav1.NewTime(time.Now().Add(-2 * time.Second))
			updated.Status.LastProbeTime = &pastDeadline
			Expect(client.Status().Update(ctx, &updated)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(testProbeInterval))

			var final v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, req.NamespacedName, &final)).To(Succeed())
			cond := conditions.Get(&final.Status, v1alpha1.ReadyCondition)
			Expect(cond.Reason).To(Equal(v1alpha1.UnreachableReason))
		})

		// Nothing else would: the sole owner reference is the Node, and the
		// node is still here. Left alone the object sits on its last probe
		// result forever, reporting on a StorageClass that no longer exists,
		// and its probe PVC keeps a real backend volume alive with it.
		It("deletes itself when the StorageClass no longer exists", func(ctx SpecContext) {
			Expect(client.Delete(ctx, sc)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingDeleting(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(reconcile.Result{}))

			var remaining v1alpha1.StorageClassNodeAvailability
			err = client.Get(ctx, types.NamespacedName{Name: scna.Name}, &remaining)
			Expect(k8errors.IsNotFound(err)).To(BeTrue())
		})

		// The mirror of the StorageClass case: with a StorageClass owner still
		// attached, the collector waits for both owners, so deleting the node
		// under this object would not collect it either.
		It("prunes a StorageClass owner reference left by an older controller", func(ctx SpecContext) {
			scna.OwnerReferences = []metav1.OwnerReference{
				{
					APIVersion: corev1.SchemeGroupVersion.String(),
					Kind:       "Node",
					Name:       n.Name,
					UID:        n.UID,
				},
				{
					APIVersion: storagev1.SchemeGroupVersion.String(),
					Kind:       "StorageClass",
					Name:       sc.Name,
					UID:        sc.UID,
				},
			}
			Expect(client.Update(ctx, scna)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updated v1alpha1.StorageClassNodeAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name}, &updated)).To(Succeed())
			Expect(updated.OwnerReferences).To(HaveLen(1))
			Expect(updated.OwnerReferences[0].Kind).To(Equal("Node"))
		})

		It("owns the probe PVC so it cannot outlive this object", func(ctx SpecContext) {
			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
			Expect(pvc.OwnerReferences).To(HaveLen(1))
			Expect(pvc.OwnerReferences[0].Kind).To(Equal("StorageClassNodeAvailability"))
			Expect(pvc.OwnerReferences[0].Name).To(Equal(scna.Name))
		})

		// Probe PVCs are reused across cycles indefinitely, so the ones a
		// previous version of this controller created would leak forever
		// without a backfill.
		It("adopts a probe PVC that predates the owner reference", func(ctx SpecContext) {
			scName := testStorageClassName
			orphan := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      scna.Name,
					Namespace: testProbeNamespace,
					UID:       "orphan-pvc-uid",
				},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					StorageClassName: &scName,
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resourcev1.MustParse("1Gi")},
					},
				},
			}
			Expect(client.Create(ctx, orphan)).To(Succeed())
			orphan.Status.Phase = corev1.ClaimBound
			Expect(client.Status().Update(ctx, orphan)).To(Succeed())
			client.ClearCounters()

			client.ReconcilingUpdates(func(r controller.StorageClassNodeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var pvc corev1.PersistentVolumeClaim
			Expect(client.Get(ctx, types.NamespacedName{Name: scna.Name, Namespace: testProbeNamespace}, &pvc)).To(Succeed())
			Expect(pvc.UID).To(Equal(types.UID("orphan-pvc-uid")))
			Expect(pvc.OwnerReferences).To(HaveLen(1))
			Expect(pvc.OwnerReferences[0].Name).To(Equal(scna.Name))
		})

		It("stops probing once the StorageClass gains the skipProbe label", func(ctx SpecContext) {
			sc.Labels = map[string]string{v1alpha1.SkipProbeLabel: "true"}
			Expect(client.Update(ctx, sc)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.NotUpdating(func(r controller.StorageClassNodeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(reconcile.Result{}))
		})
	})
})
