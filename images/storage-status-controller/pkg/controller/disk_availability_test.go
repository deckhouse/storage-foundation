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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	lvmv1alpha1 "github.com/deckhouse/sds-node-configurator/api/v1alpha1" // cspell:ignore lvmv
	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

const testBlockDeviceName = "dev-worker-1-a1b2c3"

var _ = Describe("DiskAvailabilityReconciler", func() {
	var (
		client *interceptor.StrictClientWithReconciler[controller.DiskAvailabilityReconciler]
		req    reconcile.Request
	)

	BeforeEach(func(_ SpecContext) {
		logger := GinkgoLogr
		scheme := runtime.NewScheme()

		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(lvmv1alpha1.AddToScheme(scheme)).To(Succeed())

		reconcilerFactory := func(c interceptor.Client) controller.DiskAvailabilityReconciler {
			return controller.NewDiskAvailabilityReconciler(c, logger)
		}

		client = interceptor.NewStrictClientWithReconcilerBuilder(
			logger,
			scheme,
			reconcilerFactory,
		).
			WithStatusSubresource(
				&lvmv1alpha1.BlockDevice{},
			).
			HandlingWithStatusSubresource(
				&v1alpha1.DiskAvailability{},
			).
			Build()

		req = reconcile.Request{NamespacedName: types.NamespacedName{Name: testBlockDeviceName}}
	})

	blockDevice := func(deviceType string) *lvmv1alpha1.BlockDevice {
		return &lvmv1alpha1.BlockDevice{
			ObjectMeta: metav1.ObjectMeta{Name: testBlockDeviceName},
			Status: lvmv1alpha1.BlockDeviceStatus{
				Type:     deviceType,
				NodeName: "worker-1",
				Path:     "/dev/sda",
			},
		}
	}

	It("creates a DiskAvailability for a whole disk, labeled by node", func(ctx SpecContext) {
		Expect(client.Create(ctx, blockDevice("disk"))).To(Succeed())

		client.ReconcilingCreating(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var dka v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &dka)).To(Succeed())
		Expect(dka.Spec.NodeName).To(Equal("worker-1"))
		Expect(dka.Spec.BlockDeviceName).To(Equal(testBlockDeviceName))
		Expect(dka.Labels[v1alpha1.NodeNameLabel]).To(Equal("worker-1"))
	})

	It("does not create a DiskAvailability for a partition", func(ctx SpecContext) {
		Expect(client.Create(ctx, blockDevice("part"))).To(Succeed())

		var result reconcile.Result
		var err error
		client.NotUpdating(func(r controller.DiskAvailabilityReconciler) {
			result, err = r.Reconcile(ctx, req)
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(reconcile.Result{}))
	})

	It("does not create a DiskAvailability for an LVM member", func(ctx SpecContext) {
		Expect(client.Create(ctx, blockDevice("lvm"))).To(Succeed())

		client.NotUpdating(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var dka v1alpha1.DiskAvailability
		err := client.Get(ctx, req.NamespacedName, &dka)
		Expect(err).To(HaveOccurred())
	})

	It("deletes the DiskAvailability once its BlockDevice is gone", func(ctx SpecContext) {
		Expect(client.Create(ctx, blockDevice("disk"))).To(Succeed())
		client.ReconcilingCreating(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var bd lvmv1alpha1.BlockDevice
		Expect(client.Get(ctx, req.NamespacedName, &bd)).To(Succeed())
		Expect(client.Delete(ctx, &bd)).To(Succeed())

		client.ReconcilingDeleting(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var dka v1alpha1.DiskAvailability
		err := client.Get(ctx, req.NamespacedName, &dka)
		Expect(err).To(HaveOccurred())
	})

	It("deletes an existing DiskAvailability if its BlockDevice's type changes away from disk", func(ctx SpecContext) {
		Expect(client.Create(ctx, blockDevice("disk"))).To(Succeed())
		client.ReconcilingCreating(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var bd lvmv1alpha1.BlockDevice
		Expect(client.Get(ctx, req.NamespacedName, &bd)).To(Succeed())
		bd.Status.Type = "part"
		Expect(client.Status().Update(ctx, &bd)).To(Succeed())

		client.ReconcilingDeleting(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var dka v1alpha1.DiskAvailability
		err := client.Get(ctx, req.NamespacedName, &dka)
		Expect(err).To(HaveOccurred())
	})

	It("does nothing when neither the BlockDevice nor the DiskAvailability exist", func(ctx SpecContext) {
		var result reconcile.Result
		var err error
		client.NotUpdating(func(r controller.DiskAvailabilityReconciler) {
			result, err = r.Reconcile(ctx, req)
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(reconcile.Result{}))
	})

	It("HandleBlockDeviceWatch enqueues a request keyed by the BlockDevice's own name", func(ctx SpecContext) {
		bd := &lvmv1alpha1.BlockDevice{ObjectMeta: metav1.ObjectMeta{Name: testBlockDeviceName}}

		var requests []reconcile.Request
		client.NotUpdating(func(r controller.DiskAvailabilityReconciler) {
			requests = r.HandleBlockDeviceWatch(ctx, bd)
		})

		Expect(requests).To(Equal([]reconcile.Request{{NamespacedName: types.NamespacedName{Name: testBlockDeviceName}}}))
	})
})
