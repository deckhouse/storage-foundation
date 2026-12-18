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

	virtapi "github.com/deckhouse/virtualization/api/core/v1alpha2" // cspell:ignore virtapi
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

var _ = Describe("status update conflicts", func() {
	newClient := func(onStatusUpdate error) client.Client {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(storagev1.AddToScheme(scheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(virtapi.AddToScheme(scheme)).To(Succeed())
		return fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&v1alpha1.VolumeAttachmentAvailability{}).
			WithInterceptorFuncs(ctrlinterceptor.Funcs{
				SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					if onStatusUpdate != nil {
						return onStatusUpdate
					}
					return c.SubResource(sub).Update(ctx, obj, opts...)
				},
			}).Build()
	}
	setup := func(ctx SpecContext, c client.Client) {
		Expect(c.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}})).To(Succeed())
		Expect(c.Create(ctx, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "test-pv"}})).To(Succeed())
		pvName := "test-pv"
		Expect(c.Create(ctx, &storagev1.VolumeAttachment{
			ObjectMeta: metav1.ObjectMeta{Name: "va-1"},
			Spec: storagev1.VolumeAttachmentSpec{
				Attacher: "test.csi", NodeName: "worker-1",
				Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: &pvName},
			},
			Status: storagev1.VolumeAttachmentStatus{Attached: true},
		})).To(Succeed())
		Expect(c.Create(ctx, &v1alpha1.VolumeAttachmentAvailability{
			ObjectMeta: metav1.ObjectMeta{Name: "test-vaa"},
			Spec:       v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: "worker-1", PersistentVolumeName: "test-pv"},
		})).To(Succeed())
	}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vaa"}}

	It("requeues quietly when the VolumeAttachmentAvailability status update conflicts", func(ctx SpecContext) {
		conflict := k8errors.NewConflict(schema.GroupResource{Resource: "volumeattachmentavailabilities"}, "test-vaa", fmt.Errorf("the object has been modified"))
		c := newClient(conflict)
		setup(ctx, c)

		result, err := controller.NewVolumeAttachmentAvailabilityReconciler(c, GinkgoLogr).Reconcile(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Requeue).To(BeTrue())
	})

	It("still returns other update errors", func(ctx SpecContext) {
		c := newClient(fmt.Errorf("etcd is on fire"))
		setup(ctx, c)

		_, err := controller.NewVolumeAttachmentAvailabilityReconciler(c, GinkgoLogr).Reconcile(ctx, req)
		Expect(err).To(HaveOccurred())
	})
})
