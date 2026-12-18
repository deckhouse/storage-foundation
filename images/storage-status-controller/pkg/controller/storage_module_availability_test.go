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
	appsv1 "k8s.io/api/apps/v1" // cspell:ignore appsv1
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/deckhouse"
)

const testComponentPollInterval = 10 * time.Second

var _ = Describe("StorageModuleAvailabilityReconciler", func() {
	var (
		client *interceptor.StrictClientWithReconciler[controller.StorageModuleAvailabilityReconciler]
		scheme *runtime.Scheme
	)

	BeforeEach(func(_ SpecContext) {
		logger := GinkgoLogr
		scheme = runtime.NewScheme()

		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(appsv1.AddToScheme(scheme)).To(Succeed())
		Expect(storagev1.AddToScheme(scheme)).To(Succeed())
		Expect(deckhouse.AddToScheme(scheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())

		reconcilerFactory := func(c interceptor.Client) controller.StorageModuleAvailabilityReconciler {
			return controller.NewStorageModuleAvailabilityReconciler(c, logger, testComponentPollInterval)
		}

		client = interceptor.NewStrictClientWithReconcilerBuilder(
			logger,
			scheme,
			reconcilerFactory,
		).
			WithStatusSubresource(
				&corev1.Pod{},
				&appsv1.Deployment{},
				&appsv1.DaemonSet{},
				&storagev1.CSIDriver{},
				&deckhouse.Module{},
			).
			HandlingWithStatusSubresource(
				&v1alpha1.StorageModuleAvailability{},
			).
			Build()
	})

	deckhouseLabels := func(module string, extra map[string]string) map[string]string {
		result := map[string]string{"heritage": "deckhouse", "module": module}
		for k, v := range extra {
			result[k] = v
		}
		return result
	}

	module := func(ctx SpecContext, name string, subsystems ...string) {
		GinkgoHelper()
		Expect(client.Create(ctx, &deckhouse.Module{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Properties: deckhouse.ModuleProperties{Namespace: "d8-" + name, Subsystems: subsystems},
		})).To(Succeed())
	}

	csiDriver := func(ctx SpecContext, name, module string) {
		GinkgoHelper()
		Expect(client.Create(ctx, &storagev1.CSIDriver{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: deckhouseLabels(module, nil)},
		})).To(Succeed())
	}

	// deployment and daemonSet render what lib-helm's templates do: the role
	// (or any app label) on the workload, the fullname on its pods.
	deployment := func(ctx SpecContext, module, app, fullname string, replicas int32, extra map[string]string) {
		GinkgoHelper()
		Expect(client.Create(ctx, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fullname,
				Namespace: "d8-" + module,
				Labels:    deckhouseLabels(module, mergeLabels(map[string]string{"app": app}, extra)),
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: ptr.To(replicas),
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": fullname}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": fullname}},
				},
			},
		})).To(Succeed())
	}

	daemonSet := func(ctx SpecContext, module, fullname string, desired int32) {
		GinkgoHelper()
		ds := &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fullname,
				Namespace: "d8-" + module,
				Labels:    deckhouseLabels(module, map[string]string{"app": "csi-node"}),
			},
			Spec: appsv1.DaemonSetSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": fullname}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": fullname}},
				},
			},
		}
		Expect(client.Create(ctx, ds)).To(Succeed())
		ds.Status.DesiredNumberScheduled = desired
		Expect(client.Status().Update(ctx, ds)).To(Succeed())
	}

	csiModule := func(ctx SpecContext, name, provisioner, nodeFullname string) {
		GinkgoHelper()
		module(ctx, name, "storage")
		csiDriver(ctx, provisioner, name)
		deployment(ctx, name, "csi-controller", "csi-controller", 1, nil)
		daemonSet(ctx, name, nodeFullname, 1)
	}

	readyPod := func(name, namespace string, labels map[string]string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels},
			Status: corev1.PodStatus{
				Conditions: []corev1.PodCondition{
					{Type: corev1.PodReady, Status: corev1.ConditionTrue},
				},
			},
		}
	}

	notReadyPod := func(name, namespace string, labels map[string]string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels},
			Status: corev1.PodStatus{
				Conditions: []corev1.PodCondition{
					{Type: corev1.PodReady, Status: corev1.ConditionFalse},
				},
			},
		}
	}

	smaNames := func(ctx SpecContext) []string {
		GinkgoHelper()
		var list v1alpha1.StorageModuleAvailabilityList
		Expect(client.List(ctx, &list)).To(Succeed())
		names := make([]string, 0, len(list.Items))
		for _, item := range list.Items {
			names = append(names, item.Name)
		}
		return names
	}

	reconcileModule := func(ctx SpecContext, name string) v1alpha1.StorageModuleAvailability {
		GinkgoHelper()
		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}
		client.ReconcilingUpdates(func(r controller.StorageModuleAvailabilityReconciler) {
			_, err := r.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
		})
		var updated v1alpha1.StorageModuleAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		return updated
	}

	Context("EnsureModuleAvailabilities", func() {
		It("creates one object per storage module deployed in the cluster, csi-ceph with two CSI drivers included", func(ctx SpecContext) {
			module(ctx, "csi-ceph", "storage")
			csiDriver(ctx, "rbd.csi.ceph.com", "csi-ceph")
			csiDriver(ctx, "cephfs.csi.ceph.com", "csi-ceph")
			deployment(ctx, "csi-ceph", "csi-controller", "csi-controller-rbd", 1, nil)
			deployment(ctx, "csi-ceph", "csi-controller", "csi-controller-cephfs", 1, nil)
			csiModule(ctx, "csi-hitachi", "hspc.csi.hitachi.com", "csi-node")
			csiModule(ctx, "csi-mind-ustor", "ustor-nbd.csi.mindsw.io", "csi-node")
			module(ctx, "sds-nfs", "storage")
			deployment(ctx, "sds-nfs", "controller", "controller", 1, map[string]string{v1alpha1.AvailabilityCheckLabel: "controller"})
			client.ClearCounters()

			client.HandlingWatch(func(r controller.StorageModuleAvailabilityReconciler) {
				Expect(r.EnsureModuleAvailabilities(ctx)).To(Succeed())
			})

			Expect(smaNames(ctx)).To(ConsistOf("csi-ceph", "csi-hitachi", "csi-mind-ustor", "sds-nfs"))
		})

		It("skips modules that are not storage modules, are not deployed or carry no Deckhouse labels", func(ctx SpecContext) {
			module(ctx, "cloud-provider-example", "infrastructure")
			csiDriver(ctx, "csi.cloud.example.com", "cloud-provider-example")
			deployment(ctx, "cloud-provider-example", "csi-controller", "csi-controller", 1, nil)
			module(ctx, "csi-hpe", "storage")
			module(ctx, "sds-node-configurator", "storage")
			deployment(ctx, "sds-node-configurator", "sds-node-configurator", "sds-node-configurator", 1, nil)
			Expect(client.Create(ctx, &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: "csi.example.com"}})).To(Succeed())
			client.ClearCounters()

			client.NotUpdating(func(r controller.StorageModuleAvailabilityReconciler) {
				Expect(r.EnsureModuleAvailabilities(ctx)).To(Succeed())
			})

			Expect(smaNames(ctx)).To(BeEmpty())
		})

		It("creates the object of a module deployed after the previous pass", func(ctx SpecContext) {
			csiModule(ctx, "csi-nfs", "nfs.csi.k8s.io", "csi-node")
			client.HandlingWatch(func(r controller.StorageModuleAvailabilityReconciler) {
				Expect(r.EnsureModuleAvailabilities(ctx)).To(Succeed())
			})
			Expect(smaNames(ctx)).To(ConsistOf("csi-nfs"))

			csiModule(ctx, "csi-hitachi", "hspc.csi.hitachi.com", "csi-node")
			client.ClearCounters()
			client.HandlingWatch(func(r controller.StorageModuleAvailabilityReconciler) {
				Expect(r.EnsureModuleAvailabilities(ctx)).To(Succeed())
			})
			Expect(smaNames(ctx)).To(ConsistOf("csi-nfs", "csi-hitachi"))
		})

		It("is idempotent when the objects already exist", func(ctx SpecContext) {
			csiModule(ctx, "csi-nfs", "nfs.csi.k8s.io", "csi-node")
			client.HandlingWatch(func(r controller.StorageModuleAvailabilityReconciler) {
				Expect(r.EnsureModuleAvailabilities(ctx)).To(Succeed())
			})
			client.ClearCounters()

			client.NotUpdating(func(r controller.StorageModuleAvailabilityReconciler) {
				Expect(r.EnsureModuleAvailabilities(ctx)).To(Succeed())
			})
		})
	})

	Context("Reconcile", func() {
		BeforeEach(func(ctx SpecContext) {
			module(ctx, "csi-nfs", "storage")
			csiDriver(ctx, "nfs.csi.k8s.io", "csi-nfs")
			Expect(client.Create(ctx, &v1alpha1.StorageModuleAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: "csi-nfs"},
				Spec:       v1alpha1.StorageModuleAvailabilitySpec{ModuleName: "csi-nfs"},
			})).To(Succeed())
		})

		It("marks a component Ready when it has a ready pod", func(ctx SpecContext) {
			deployment(ctx, "csi-nfs", "csi-controller", "csi-controller", 1, nil)
			daemonSet(ctx, "csi-nfs", "csi-node", 1)
			Expect(client.Create(ctx, readyPod("csi-controller-0", "d8-csi-nfs", map[string]string{"app": "csi-controller"}))).To(Succeed())
			Expect(client.Create(ctx, readyPod("csi-node-0", "d8-csi-nfs", map[string]string{"app": "csi-node"}))).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.StorageModuleAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "csi-nfs"}})
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(testComponentPollInterval))

			var updated v1alpha1.StorageModuleAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: "csi-nfs"}, &updated)).To(Succeed())
			Expect(updated.Status.Conditions).To(HaveLen(2))
			Expect(conditions.IsTrue(&updated.Status, "csi-controller")).To(BeTrue())
			Expect(conditions.IsTrue(&updated.Status, "csi-node")).To(BeTrue())
			Expect(updated.Status.LastProbeTime).ToNot(BeNil())
		})

		It("marks a component Failure when pods exist but none are ready", func(ctx SpecContext) {
			deployment(ctx, "csi-nfs", "csi-controller", "csi-controller", 1, nil)
			daemonSet(ctx, "csi-nfs", "csi-node", 1)
			Expect(client.Create(ctx, notReadyPod("csi-controller-0", "d8-csi-nfs", map[string]string{"app": "csi-controller"}))).To(Succeed())
			Expect(client.Create(ctx, readyPod("csi-node-0", "d8-csi-nfs", map[string]string{"app": "csi-node"}))).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "csi-nfs")
			Expect(conditions.IsFalse(&updated.Status, "csi-controller")).To(BeTrue())
			Expect(conditions.Get(&updated.Status, "csi-controller").Reason).To(Equal(v1alpha1.FailureReason))
		})

		It("marks a component Unreachable when the module owns a CSI driver but runs no workload in that role", func(ctx SpecContext) {
			daemonSet(ctx, "csi-nfs", "csi-node", 1)
			Expect(client.Create(ctx, readyPod("csi-node-0", "d8-csi-nfs", map[string]string{"app": "csi-node"}))).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "csi-nfs")
			Expect(conditions.IsUnknown(&updated.Status, "csi-controller")).To(BeTrue())
			Expect(conditions.Get(&updated.Status, "csi-controller").Reason).To(Equal(v1alpha1.UnreachableReason))
		})

		It("marks a component Unknown/Pending when its Deployment is scaled to zero", func(ctx SpecContext) {
			deployment(ctx, "csi-nfs", "csi-controller", "csi-controller", 0, nil)
			daemonSet(ctx, "csi-nfs", "csi-node", 1)
			Expect(client.Create(ctx, readyPod("csi-node-0", "d8-csi-nfs", map[string]string{"app": "csi-node"}))).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "csi-nfs")
			Expect(conditions.IsUnknown(&updated.Status, "csi-controller")).To(BeTrue())
			Expect(conditions.Get(&updated.Status, "csi-controller").Reason).To(Equal(v1alpha1.PendingReason))
		})

		It("marks a component Unknown/Pending when its DaemonSet schedules no pod", func(ctx SpecContext) {
			deployment(ctx, "csi-nfs", "csi-controller", "csi-controller", 1, nil)
			daemonSet(ctx, "csi-nfs", "csi-node", 0)
			Expect(client.Create(ctx, readyPod("csi-controller-0", "d8-csi-nfs", map[string]string{"app": "csi-controller"}))).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "csi-nfs")
			Expect(conditions.IsUnknown(&updated.Status, "csi-node")).To(BeTrue())
			Expect(conditions.Get(&updated.Status, "csi-node").Reason).To(Equal(v1alpha1.PendingReason))
		})

		It("marks a component Failure when its Deployment wants pods but none exist yet", func(ctx SpecContext) {
			deployment(ctx, "csi-nfs", "csi-controller", "csi-controller", 1, nil)
			daemonSet(ctx, "csi-nfs", "csi-node", 1)
			Expect(client.Create(ctx, readyPod("csi-node-0", "d8-csi-nfs", map[string]string{"app": "csi-node"}))).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "csi-nfs")
			Expect(conditions.IsFalse(&updated.Status, "csi-controller")).To(BeTrue())
			Expect(conditions.Get(&updated.Status, "csi-controller").Reason).To(Equal(v1alpha1.FailureReason))
		})

		It("checks a node plugin whose fullname does not extend the role under csi-node", func(ctx SpecContext) {
			module(ctx, "csi-hpe", "storage")
			csiDriver(ctx, "csi.hpe.com", "csi-hpe")
			deployment(ctx, "csi-hpe", "csi-controller", "csi-controller", 1, nil)
			daemonSet(ctx, "csi-hpe", "csi-hpe", 1)
			Expect(client.Create(ctx, readyPod("csi-hpe-0", "d8-csi-hpe", map[string]string{"app": "csi-hpe"}))).To(Succeed())
			Expect(client.Create(ctx, &v1alpha1.StorageModuleAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: "csi-hpe"},
				Spec:       v1alpha1.StorageModuleAvailabilitySpec{ModuleName: "csi-hpe"},
			})).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "csi-hpe")
			Expect(updated.Status.Conditions).To(HaveLen(2))
			Expect(conditions.IsTrue(&updated.Status, "csi-node")).To(BeTrue())
			Expect(conditions.IsFalse(&updated.Status, "csi-controller")).To(BeTrue())
		})

		It("checks a workload labelled with the availability check under the label value", func(ctx SpecContext) {
			deployment(ctx, "csi-nfs", "csi-controller", "csi-controller", 1, nil)
			daemonSet(ctx, "csi-nfs", "csi-node", 1)
			deployment(ctx, "csi-nfs", "webhooks", "webhooks", 1, map[string]string{v1alpha1.AvailabilityCheckLabel: "webhooks"})
			deployment(ctx, "csi-nfs", "controller", "controller", 1, nil)
			Expect(client.Create(ctx, readyPod("webhooks-0", "d8-csi-nfs", map[string]string{"app": "webhooks"}))).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "csi-nfs")
			Expect(updated.Status.Conditions).To(HaveLen(3))
			Expect(conditions.IsTrue(&updated.Status, "webhooks")).To(BeTrue())
			Expect(conditions.Get(&updated.Status, "controller")).To(BeNil(), "csi-nfs does not list its controller as a component")
		})

		It("drops the condition of a component the module no longer deploys", func(ctx SpecContext) {
			deployment(ctx, "csi-nfs", "csi-controller", "csi-controller", 1, nil)
			daemonSet(ctx, "csi-nfs", "csi-node", 1)
			var sma v1alpha1.StorageModuleAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: "csi-nfs"}, &sma)).To(Succeed())
			sma.Status.Conditions = []metav1.Condition{
				{Type: "csi-controller-legacy", Status: metav1.ConditionTrue, Reason: v1alpha1.ReadyReason, LastTransitionTime: metav1.Now()},
			}
			Expect(client.Status().Update(ctx, &sma)).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "csi-nfs")
			Expect(conditions.Get(&updated.Status, "csi-controller-legacy")).To(BeNil())
			Expect(updated.Status.Conditions).To(HaveLen(2))
		})

		// Nothing can check it any more, and nobody looks at the availability
		// of a module that is gone, so left in place it would report its last
		// verdict forever.
		It("deletes the StorageModuleAvailability of a module that is no longer deployed", func(ctx SpecContext) {
			module(ctx, "retired-module", "storage")
			unknown := &v1alpha1.StorageModuleAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: "retired-module"},
				Spec:       v1alpha1.StorageModuleAvailabilitySpec{ModuleName: "retired-module"},
			}
			Expect(client.Create(ctx, unknown)).To(Succeed())
			client.ClearCounters()

			var result reconcile.Result
			var err error
			client.ReconcilingDeleting(func(r controller.StorageModuleAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "retired-module"}})
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(reconcile.Result{}))

			var remaining v1alpha1.StorageModuleAvailability
			Expect(k8errors.IsNotFound(
				client.Get(ctx, types.NamespacedName{Name: "retired-module"}, &remaining),
			)).To(BeTrue())
		})
	})

	Context("existing check names", func() {
		It("keeps the per-driver checks of csi-ceph, also with one driver enabled", func(ctx SpecContext) {
			module(ctx, "csi-ceph", "storage")
			csiDriver(ctx, "rbd.csi.ceph.com", "csi-ceph")
			deployment(ctx, "csi-ceph", "csi-controller", "csi-controller-rbd", 1, nil)
			daemonSet(ctx, "csi-ceph", "csi-node-rbd", 1)
			for _, label := range []string{"csi-controller-rbd", "csi-node-rbd"} {
				Expect(client.Create(ctx, readyPod(label+"-0", "d8-csi-ceph", map[string]string{"app": label}))).To(Succeed())
			}
			Expect(client.Create(ctx, &v1alpha1.StorageModuleAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: "csi-ceph"},
				Spec:       v1alpha1.StorageModuleAvailabilitySpec{ModuleName: "csi-ceph"},
			})).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "csi-ceph")
			Expect(updated.Status.Conditions).To(HaveLen(2))
			Expect(conditions.IsTrue(&updated.Status, "csi-controller-rbd")).To(BeTrue())
			Expect(conditions.IsTrue(&updated.Status, "csi-node-rbd")).To(BeTrue())

			csiDriver(ctx, "cephfs.csi.ceph.com", "csi-ceph")
			deployment(ctx, "csi-ceph", "csi-controller", "csi-controller-cephfs", 1, nil)
			daemonSet(ctx, "csi-ceph", "csi-node-cephfs", 1)
			for _, label := range []string{"csi-controller-cephfs", "csi-node-cephfs"} {
				Expect(client.Create(ctx, readyPod(label+"-0", "d8-csi-ceph", map[string]string{"app": label}))).To(Succeed())
			}
			client.ClearCounters()

			updated = reconcileModule(ctx, "csi-ceph")
			Expect(updated.Status.Conditions).To(HaveLen(4))
			for _, check := range []string{"csi-controller-rbd", "csi-node-rbd", "csi-controller-cephfs", "csi-node-cephfs"} {
				Expect(conditions.IsTrue(&updated.Status, check)).To(BeTrue(), check)
			}
		})

		It("keeps the labelled controller check of sds-local-volume next to its CSI pair", func(ctx SpecContext) {
			csiModule(ctx, "sds-local-volume", "local.csi.storage.deckhouse.io", "csi-node")
			deployment(ctx, "sds-local-volume", "controller", "controller", 1, map[string]string{v1alpha1.AvailabilityCheckLabel: "controller"})
			deployment(ctx, "sds-local-volume", "webhooks", "webhooks", 1, nil)
			Expect(client.Create(ctx, &v1alpha1.StorageModuleAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: "sds-local-volume"},
				Spec:       v1alpha1.StorageModuleAvailabilitySpec{ModuleName: "sds-local-volume"},
			})).To(Succeed())
			client.ClearCounters()

			updated := reconcileModule(ctx, "sds-local-volume")
			types := make([]string, 0, len(updated.Status.Conditions))
			for _, condition := range updated.Status.Conditions {
				types = append(types, condition.Type)
			}
			Expect(types).To(ConsistOf("controller", "csi-controller", "csi-node"))
		})
	})
})

func mergeLabels(a, b map[string]string) map[string]string {
	result := make(map[string]string, len(a)+len(b))
	for k, v := range a {
		result[k] = v
	}
	for k, v := range b {
		result[k] = v
	}
	return result
}
