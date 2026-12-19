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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	lvmv1alpha1 "github.com/deckhouse/sds-node-configurator/api/v1alpha1" // cspell:ignore lvmv
	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

const (
	testVGSpaceWarningPercent  = 85
	testVGSpaceCriticalPercent = 95
	testLVGName                = "vg-worker-1-9f2c3a"
)

var _ = Describe("VolumeGroupAvailabilityReconciler", func() {
	var (
		client *interceptor.StrictClientWithReconciler[controller.VolumeGroupAvailabilityReconciler]
		req    reconcile.Request
	)

	BeforeEach(func(_ SpecContext) {
		logger := GinkgoLogr
		scheme := runtime.NewScheme()

		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(lvmv1alpha1.AddToScheme(scheme)).To(Succeed())

		reconcilerFactory := func(c interceptor.Client) controller.VolumeGroupAvailabilityReconciler {
			return controller.NewVolumeGroupAvailabilityReconciler(c, logger, testVGSpaceWarningPercent, testVGSpaceCriticalPercent)
		}

		client = interceptor.NewStrictClientWithReconcilerBuilder(
			logger,
			scheme,
			reconcilerFactory,
		).
			WithStatusSubresource(
				&lvmv1alpha1.LVMVolumeGroup{},
			).
			HandlingWithStatusSubresource(
				&v1alpha1.VolumeGroupAvailability{},
			).
			Build()

		req = reconcile.Request{NamespacedName: types.NamespacedName{Name: testLVGName}}
	})

	lvgWithUsage := func(usedPercent float64) *lvmv1alpha1.LVMVolumeGroup {
		const totalBytes = 100 * 1024 * 1024 * 1024 // 100Gi
		freeBytes := int64(totalBytes * (100 - usedPercent) / 100)
		return &lvmv1alpha1.LVMVolumeGroup{
			ObjectMeta: metav1.ObjectMeta{Name: testLVGName},
			Spec: lvmv1alpha1.LVMVolumeGroupSpec{
				Local: lvmv1alpha1.LVMVolumeGroupLocalSpec{NodeName: testNodeName},
			},
			Status: lvmv1alpha1.LVMVolumeGroupStatus{
				Phase:  lvmv1alpha1.PhaseReady,
				VGSize: *resource.NewQuantity(totalBytes, resource.BinarySI),
				VGFree: *resource.NewQuantity(freeBytes, resource.BinarySI),
			},
		}
	}

	It("creates a VolumeGroupAvailability with Ready when usage is below the warning threshold", func(ctx SpecContext) {
		Expect(client.Create(ctx, lvgWithUsage(50))).To(Succeed())

		client.ReconcilingUpdates(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var vga v1alpha1.VolumeGroupAvailability
		Expect(client.Get(ctx, req.NamespacedName, &vga)).To(Succeed())
		Expect(vga.Spec.LVMVolumeGroupName).To(Equal(testLVGName))
		Expect(conditions.IsTrue(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)).To(BeTrue())
		cond := conditions.Get(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.ReadyReason))

		Expect(testutil.GatherAndCompare(ctrlmetrics.Registry, strings.NewReader(`
# HELP storage_status_volume_group_free_bytes Free capacity of an LVM Volume Group, from sds-node-configurator's LVMVolumeGroup.Status.VGFree.
# TYPE storage_status_volume_group_free_bytes gauge
storage_status_volume_group_free_bytes{lvmVolumeGroup="`+testLVGName+`",node="`+testNodeName+`"} 53687091200
# HELP storage_status_volume_group_total_bytes Total capacity of an LVM Volume Group, from sds-node-configurator's LVMVolumeGroup.Status.VGSize.
# TYPE storage_status_volume_group_total_bytes gauge
storage_status_volume_group_total_bytes{lvmVolumeGroup="`+testLVGName+`",node="`+testNodeName+`"} 107374182400
`), "storage_status_volume_group_free_bytes", "storage_status_volume_group_total_bytes")).To(Succeed())
	})

	It("stays True with reason NearFull at or above the warning threshold", func(ctx SpecContext) {
		Expect(client.Create(ctx, lvgWithUsage(90))).To(Succeed())

		client.ReconcilingUpdates(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var vga v1alpha1.VolumeGroupAvailability
		Expect(client.Get(ctx, req.NamespacedName, &vga)).To(Succeed())
		Expect(conditions.IsTrue(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)).To(BeTrue())
		cond := conditions.Get(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.NearFullReason))
	})

	It("goes False with reason Failure at or above the critical threshold", func(ctx SpecContext) {
		Expect(client.Create(ctx, lvgWithUsage(97))).To(Succeed())

		client.ReconcilingUpdates(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var vga v1alpha1.VolumeGroupAvailability
		Expect(client.Get(ctx, req.NamespacedName, &vga)).To(Succeed())
		Expect(conditions.IsFalse(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)).To(BeTrue())
		cond := conditions.Get(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.FailureReason))
	})

	It("reports Unknown/Pending when VGSize hasn't been populated yet", func(ctx SpecContext) {
		lvg := &lvmv1alpha1.LVMVolumeGroup{
			ObjectMeta: metav1.ObjectMeta{Name: testLVGName},
		}
		Expect(client.Create(ctx, lvg)).To(Succeed())

		client.ReconcilingUpdates(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var vga v1alpha1.VolumeGroupAvailability
		Expect(client.Get(ctx, req.NamespacedName, &vga)).To(Succeed())
		Expect(conditions.IsUnknown(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)).To(BeTrue())
		cond := conditions.Get(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.PendingReason))
	})

	It("reports Unknown/Pending instead of trusting a stale reading when the LVMVolumeGroup is not Ready", func(ctx SpecContext) {
		lvg := lvgWithUsage(97) // stale reading: would be Critical if trusted
		lvg.Status.Phase = lvmv1alpha1.PhaseNotReady
		Expect(client.Create(ctx, lvg)).To(Succeed())

		client.ReconcilingUpdates(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var vga v1alpha1.VolumeGroupAvailability
		Expect(client.Get(ctx, req.NamespacedName, &vga)).To(Succeed())
		Expect(conditions.IsUnknown(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)).To(BeTrue())
		cond := conditions.Get(&vga.Status, v1alpha1.VolumeGroupSpaceAvailableCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.PendingReason))
	})

	It("deletes the VolumeGroupAvailability once its LVMVolumeGroup is gone", func(ctx SpecContext) {
		Expect(client.Create(ctx, lvgWithUsage(50))).To(Succeed())
		client.ReconcilingUpdates(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var lvg lvmv1alpha1.LVMVolumeGroup
		Expect(client.Get(ctx, req.NamespacedName, &lvg)).To(Succeed())
		Expect(client.Delete(ctx, &lvg)).To(Succeed())

		client.ReconcilingDeleting(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var vga v1alpha1.VolumeGroupAvailability
		err := client.Get(ctx, req.NamespacedName, &vga)
		Expect(err).To(HaveOccurred())
	})

	volumeGroupSeriesNodes := func(lvgName string) []string {
		families, err := ctrlmetrics.Registry.Gather()
		Expect(err).ToNot(HaveOccurred())
		var nodes []string
		for _, family := range families {
			if family.GetName() != "storage_status_volume_group_free_bytes" {
				continue
			}
			for _, metric := range family.GetMetric() {
				labels := map[string]string{}
				for _, l := range metric.GetLabel() {
					labels[l.GetName()] = l.GetValue()
				}
				if labels["lvmVolumeGroup"] == lvgName {
					nodes = append(nodes, labels["node"])
				}
			}
		}
		return nodes
	}

	It("deletes the capacity series once its LVMVolumeGroup is gone", func(ctx SpecContext) {
		Expect(client.Create(ctx, lvgWithUsage(50))).To(Succeed())
		client.ReconcilingUpdates(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})
		Expect(volumeGroupSeriesNodes(testLVGName)).To(ConsistOf(testNodeName))

		var lvg lvmv1alpha1.LVMVolumeGroup
		Expect(client.Get(ctx, req.NamespacedName, &lvg)).To(Succeed())
		Expect(client.Delete(ctx, &lvg)).To(Succeed())
		client.ReconcilingDeleting(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		Expect(volumeGroupSeriesNodes(testLVGName)).To(BeEmpty())
	})

	It("moves the capacity series to the new node label when the LVMVolumeGroup's node changes", func(ctx SpecContext) {
		Expect(client.Create(ctx, lvgWithUsage(50))).To(Succeed())
		client.ReconcilingUpdates(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})
		Expect(volumeGroupSeriesNodes(testLVGName)).To(ConsistOf(testNodeName))

		var lvg lvmv1alpha1.LVMVolumeGroup
		Expect(client.Get(ctx, req.NamespacedName, &lvg)).To(Succeed())
		lvg.Spec.Local.NodeName = testNodeName + "-moved"
		Expect(client.Update(ctx, &lvg)).To(Succeed())
		client.NotUpdating(func(r controller.VolumeGroupAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		Expect(volumeGroupSeriesNodes(testLVGName)).To(ConsistOf(testNodeName + "-moved"))
	})

	It("does nothing when neither the LVMVolumeGroup nor the VolumeGroupAvailability exist", func(ctx SpecContext) {
		var result reconcile.Result
		var err error
		client.NotUpdating(func(r controller.VolumeGroupAvailabilityReconciler) {
			result, err = r.Reconcile(ctx, req)
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(reconcile.Result{}))
	})

	It("HandleLVMVolumeGroupWatch enqueues a request keyed by the LVMVolumeGroup's own name", func(ctx SpecContext) {
		lvg := &lvmv1alpha1.LVMVolumeGroup{ObjectMeta: metav1.ObjectMeta{Name: testLVGName}}

		var requests []reconcile.Request
		client.NotUpdating(func(r controller.VolumeGroupAvailabilityReconciler) {
			requests = r.HandleLVMVolumeGroupWatch(ctx, lvg)
		})

		Expect(requests).To(Equal([]reconcile.Request{{NamespacedName: types.NamespacedName{Name: testLVGName}}}))
	})
})
