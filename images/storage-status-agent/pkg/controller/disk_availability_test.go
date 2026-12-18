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
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	crinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/sds-common-lib/fs"
	"github.com/deckhouse/sds-common-lib/fs/fake"
	lvmv1alpha1 "github.com/deckhouse/sds-node-configurator/api/v1alpha1" // cspell:ignore lvmv
	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/mocks"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/smart"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/pkg/controller"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
)

const (
	testDiskName                    = "test-disk"
	testBlockDeviceName             = "test-block-device"
	testSmartCheckDelay             = 30 * time.Minute
	testNVMeEnduranceWarningPercent = 90
)

var _ = Describe("DiskAvailabilityReconciler", func() {
	var (
		client            *interceptor.StrictClientWithReconciler[controller.DiskAvailabilityReconciler]
		mockCtrl          *gomock.Controller
		mockHealthChecker *mocks.MockHealthChecker
		// buildClient (re)builds client against the given filesystem. Called
		// once in BeforeEach with an empty default; a test that needs sysfs
		// entries of its own calls it again with a custom one, before
		// creating any objects -- NewStrictClientWithReconcilerBuilder binds
		// the reconciler's dependencies once at Build() time, so swapping
		// fileSystem afterwards wouldn't reach an already-built reconciler.
		buildClient func(fs.OS)
		req         reconcile.Request
	)

	BeforeEach(func(_ SpecContext) {
		logger := GinkgoLogr
		scheme := runtime.NewScheme()

		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(lvmv1alpha1.AddToScheme(scheme)).To(Succeed())

		mockCtrl = gomock.NewController(GinkgoT())
		mockHealthChecker = mocks.NewMockHealthChecker(mockCtrl)

		cfg := &config.Config{
			NodeName:                    testNodeName,
			SmartCheckInterval:          testSmartCheckDelay,
			NVMeEnduranceWarningPercent: testNVMeEnduranceWarningPercent,
		}

		buildClient = func(fileSystem fs.OS) {
			reconcilerFactory := func(c interceptor.Client) controller.DiskAvailabilityReconciler {
				return controller.NewDiskAvailabilityReconciler(c, logger, mockHealthChecker, fileSystem, cfg)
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
		}

		defaultFS, err := fake.NewBuilder("/").Build()
		Expect(err).ToNot(HaveOccurred())
		buildClient(defaultFS)

		req = reconcile.Request{NamespacedName: types.NamespacedName{Name: testDiskName}}
	})

	newDiskAvailability := func(nodeName string) *v1alpha1.DiskAvailability {
		return &v1alpha1.DiskAvailability{
			ObjectMeta: metav1.ObjectMeta{Name: testDiskName},
			Spec: v1alpha1.DiskAvailabilitySpec{
				NodeName:        nodeName,
				BlockDeviceName: testBlockDeviceName,
			},
		}
	}

	newBlockDevice := func() *lvmv1alpha1.BlockDevice {
		return &lvmv1alpha1.BlockDevice{
			ObjectMeta: metav1.ObjectMeta{Name: testBlockDeviceName},
			Status:     lvmv1alpha1.BlockDeviceStatus{Path: "/dev/sda"},
		}
	}

	It("marks the disk healthy when smartctl reports passing", func(ctx SpecContext) {
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())
		mockHealthChecker.EXPECT().CheckHealth(gomock.Any(), "/dev/sda").Return(smart.HealthResult{Passed: true}, nil)

		var result reconcile.Result
		var err error
		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			result, err = r.Reconcile(ctx, req)
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(testSmartCheckDelay))

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(updated.Status.DevicePath).To(Equal("/dev/sda"))
		Expect(conditions.IsTrue(&updated.Status, v1alpha1.DiskSMARTHealthyCondition)).To(BeTrue())
		cond := conditions.Get(&updated.Status, v1alpha1.DiskSMARTHealthyCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.ReadyReason))
	})

	It("marks the disk failing when smartctl reports DISK FAILING", func(ctx SpecContext) {
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())
		mockHealthChecker.EXPECT().CheckHealth(gomock.Any(), "/dev/sda").Return(smart.HealthResult{Passed: false}, nil)

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(conditions.IsFalse(&updated.Status, v1alpha1.DiskSMARTHealthyCondition)).To(BeTrue())
		cond := conditions.Get(&updated.Status, v1alpha1.DiskSMARTHealthyCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.FailureReason))
	})

	It("reports Unknown/Unreachable when smartctl itself fails to run", func(ctx SpecContext) {
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())
		mockHealthChecker.EXPECT().CheckHealth(gomock.Any(), "/dev/sda").Return(smart.HealthResult{}, errors.New("smartctl: no such file or directory"))

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(conditions.IsUnknown(&updated.Status, v1alpha1.DiskSMARTHealthyCondition)).To(BeTrue())
		cond := conditions.Get(&updated.Status, v1alpha1.DiskSMARTHealthyCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.UnreachableReason))
	})

	It("leaves NVMeMediaHealthy unset for a SATA/SAS disk", func(ctx SpecContext) {
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())
		mockHealthChecker.EXPECT().CheckHealth(gomock.Any(), "/dev/sda").Return(smart.HealthResult{Passed: true}, nil)

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(updated.Status.NVMe).To(BeNil())
		Expect(conditions.Get(&updated.Status, v1alpha1.NVMeMediaHealthyCondition)).To(BeNil())
	})

	It("marks NVMeMediaHealthy Ready well below the endurance warning threshold", func(ctx SpecContext) {
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())
		mockHealthChecker.EXPECT().CheckHealth(gomock.Any(), "/dev/sda").
			Return(smart.HealthResult{Passed: true, NVMe: &v1alpha1.NVMeHealthInfo{PercentageUsed: 5}}, nil)

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(updated.Status.NVMe.PercentageUsed).To(BeEquivalentTo(5))
		Expect(conditions.IsTrue(&updated.Status, v1alpha1.NVMeMediaHealthyCondition)).To(BeTrue())
		cond := conditions.Get(&updated.Status, v1alpha1.NVMeMediaHealthyCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.ReadyReason))
	})

	It("marks NVMeMediaHealthy NearFull at or above the endurance warning threshold", func(ctx SpecContext) {
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())
		mockHealthChecker.EXPECT().CheckHealth(gomock.Any(), "/dev/sda").
			Return(smart.HealthResult{Passed: true, NVMe: &v1alpha1.NVMeHealthInfo{PercentageUsed: testNVMeEnduranceWarningPercent}}, nil)

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(conditions.IsTrue(&updated.Status, v1alpha1.NVMeMediaHealthyCondition)).To(BeTrue())
		cond := conditions.Get(&updated.Status, v1alpha1.NVMeMediaHealthyCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.NearFullReason))
	})

	It("marks NVMeMediaHealthy Failure once rated endurance is exceeded", func(ctx SpecContext) {
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())
		mockHealthChecker.EXPECT().CheckHealth(gomock.Any(), "/dev/sda").
			Return(smart.HealthResult{Passed: true, NVMe: &v1alpha1.NVMeHealthInfo{PercentageUsed: 100}}, nil)

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(conditions.IsFalse(&updated.Status, v1alpha1.NVMeMediaHealthyCondition)).To(BeTrue())
		cond := conditions.Get(&updated.Status, v1alpha1.NVMeMediaHealthyCondition)
		Expect(cond.Reason).To(Equal(v1alpha1.FailureReason))
	})

	It("updates status when only the device path changed", func(ctx SpecContext) {
		existing := newDiskAvailability(testNodeName)
		existing.Status.DevicePath = "/dev/sdz" // stale, e.g. from before a reboot renumbered it
		conditions.Set(&existing.Status, metav1.Condition{
			Type: v1alpha1.DiskSMARTHealthyCondition, Status: metav1.ConditionTrue,
			Reason: v1alpha1.ReadyReason, Message: "Disk reports its SMART health as passing",
		})
		Expect(client.Create(ctx, existing)).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())
		mockHealthChecker.EXPECT().CheckHealth(gomock.Any(), "/dev/sda").Return(smart.HealthResult{Passed: true}, nil)

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(updated.Status.DevicePath).To(Equal("/dev/sda"))
	})

	It("skips a DiskAvailability that belongs to a different node", func(ctx SpecContext) {
		Expect(client.Create(ctx, newDiskAvailability("other-node"))).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())

		var result reconcile.Result
		var err error
		client.NotUpdating(func(r controller.DiskAvailabilityReconciler) {
			result, err = r.Reconcile(ctx, req)
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(reconcile.Result{}))
	})

	It("does nothing when the DiskAvailability no longer exists", func(ctx SpecContext) {
		var result reconcile.Result
		var err error
		client.NotUpdating(func(r controller.DiskAvailabilityReconciler) {
			result, err = r.Reconcile(ctx, req)
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(reconcile.Result{}))
	})

	It("does nothing when the referenced BlockDevice no longer exists", func(ctx SpecContext) {
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())

		var result reconcile.Result
		var err error
		client.NotUpdating(func(r controller.DiskAvailabilityReconciler) {
			result, err = r.Reconcile(ctx, req)
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(reconcile.Result{}))
	})

	It("does nothing when the BlockDevice kind is not served", func(ctx SpecContext) {
		scheme := runtime.NewScheme()
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(lvmv1alpha1.AddToScheme(scheme)).To(Succeed())
		dka := newDiskAvailability(testNodeName)
		c := crfake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(dka).
			WithStatusSubresource(dka).
			WithInterceptorFuncs(crinterceptor.Funcs{
				Get: func(ctx context.Context, c crclient.WithWatch, key crclient.ObjectKey, obj crclient.Object, opts ...crclient.GetOption) error {
					if _, ok := obj.(*lvmv1alpha1.BlockDevice); ok {
						return &meta.NoKindMatchError{GroupKind: lvmv1alpha1.SchemeGroupVersion.WithKind("BlockDevice").GroupKind()}
					}
					return c.Get(ctx, key, obj, opts...)
				},
				SubResourceUpdate: func(context.Context, crclient.Client, string, crclient.Object, ...crclient.SubResourceUpdateOption) error {
					return errors.New("status must not be updated")
				},
			}).
			Build()
		cfg := &config.Config{NodeName: testNodeName}
		r := controller.NewDiskAvailabilityReconciler(c, GinkgoLogr, mockHealthChecker, nil, cfg)

		result, err := r.Reconcile(ctx, req)

		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(reconcile.Result{}))
	})

	It("skips SMART checking, and clears a stale verdict, for an iSCSI-attached disk", func(ctx SpecContext) {
		fileSystem, err := fake.NewBuilder("/").
			WithFileAtPath("sys/class/iscsi_session/session5/state", fake.RWContentFromString("LOGGED_IN")).
			Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(fileSystem.MkdirAll("/sys/class/block", 0755)).To(Succeed())
		Expect(fileSystem.Symlink(
			"../../devices/platform/host10/session5/target10:0:0/10:0:0:1/block/sda",
			"/sys/class/block/sda",
		)).To(Succeed())
		buildClient(fileSystem)

		existing := newDiskAvailability(testNodeName)
		conditions.Set(&existing.Status, metav1.Condition{
			Type: v1alpha1.DiskSMARTHealthyCondition, Status: metav1.ConditionFalse,
			Reason: v1alpha1.FailureReason, Message: "stale verdict from before this disk was recognized as iSCSI-attached",
		})
		Expect(client.Create(ctx, existing)).To(Succeed())
		Expect(client.Create(ctx, newBlockDevice())).To(Succeed())
		// No mockHealthChecker.EXPECT() call is set up: gomock fails the test
		// if CheckHealth ends up called anyway.

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(conditions.Get(&updated.Status, v1alpha1.DiskSMARTHealthyCondition)).To(BeNil())
	})

	It("skips SMART checking for an NVMe-oF namespace", func(ctx SpecContext) {
		fileSystem, err := fake.NewBuilder("/").
			WithFileAtPath("sys/class/nvme/nvme0/transport", fake.RWContentFromString("tcp")).
			Build()
		Expect(err).ToNot(HaveOccurred())
		buildClient(fileSystem)

		bd := newBlockDevice()
		bd.Status.Path = "/dev/nvme0n1"
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())
		Expect(client.Create(ctx, bd)).To(Succeed())
		// No mockHealthChecker.EXPECT() call is set up: gomock fails the test
		// if CheckHealth ends up called anyway.

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(updated.Status.DevicePath).To(Equal("/dev/nvme0n1"))
		Expect(conditions.Get(&updated.Status, v1alpha1.DiskSMARTHealthyCondition)).To(BeNil())
	})

	It("checks SMART health normally for a physically attached (pcie) NVMe drive", func(ctx SpecContext) {
		fileSystem, err := fake.NewBuilder("/").
			WithFileAtPath("sys/class/nvme/nvme0/transport", fake.RWContentFromString("pcie")).
			Build()
		Expect(err).ToNot(HaveOccurred())
		buildClient(fileSystem)

		bd := newBlockDevice()
		bd.Status.Path = "/dev/nvme0n1"
		Expect(client.Create(ctx, newDiskAvailability(testNodeName))).To(Succeed())
		Expect(client.Create(ctx, bd)).To(Succeed())
		mockHealthChecker.EXPECT().CheckHealth(gomock.Any(), "/dev/nvme0n1").Return(smart.HealthResult{Passed: true}, nil)

		client.ReconcilingUpdates(func(r controller.DiskAvailabilityReconciler) {
			_, _ = r.Reconcile(ctx, req)
		})

		var updated v1alpha1.DiskAvailability
		Expect(client.Get(ctx, req.NamespacedName, &updated)).To(Succeed())
		Expect(conditions.IsTrue(&updated.Status, v1alpha1.DiskSMARTHealthyCondition)).To(BeTrue())
	})
})
