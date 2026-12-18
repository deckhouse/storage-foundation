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
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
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
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/mocks"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/pkg/controller"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
)

var _ = Describe("status update conflicts (agent)", func() {
	build := func(ctx SpecContext, onStatusUpdate error) controller.PersistentVolumeAvailabilityReconciler {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(virtapi.AddToScheme(scheme)).To(Succeed())
		c := fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&v1alpha1.VolumeAttachmentAvailability{}, &corev1.PersistentVolume{}, &corev1.Node{}).
			WithInterceptorFuncs(ctrlinterceptor.Funcs{
				SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
					return onStatusUpdate
				},
			}).Build()

		Expect(c.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName}})).To(Succeed())
		Expect(c.Create(ctx, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: testPVName}})).To(Succeed())
		Expect(c.Create(ctx, &v1alpha1.VolumeAttachmentAvailability{
			ObjectMeta: metav1.ObjectMeta{Name: testVAAName},
			Spec:       v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: testNodeName, PersistentVolumeName: testPVName},
		})).To(Succeed())

		mockScanner := mocks.NewMockScanner(gomock.NewController(GinkgoT()))
		mockScanner.EXPECT().SetCallback(gomock.Any()).AnyTimes()
		mockScanner.EXPECT().GetStatus().Return(scanner.Status{MountPointsScanned: true}).AnyTimes()
		mockScanner.EXPECT().FindAllPodMountsByPVName(gomock.Any()).Return(nil).AnyTimes()
		return controller.NewVolumeAttachmentAvailabilityReconciler(c, GinkgoLogr, mockScanner, &config.Config{NodeName: testNodeName})
	}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: testVAAName}}

	It("requeues quietly when the VolumeAttachmentAvailability status update conflicts", func(ctx SpecContext) {
		conflict := k8errors.NewConflict(schema.GroupResource{Resource: "volumeattachmentavailabilities"}, testVAAName, fmt.Errorf("the object has been modified"))
		result, err := build(ctx, conflict).Reconcile(ctx, req)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Requeue).To(BeTrue())
	})

	It("still returns other update errors", func(ctx SpecContext) {
		_, err := build(ctx, fmt.Errorf("etcd is on fire")).Reconcile(ctx, req)
		Expect(err).To(HaveOccurred())
	})
})
