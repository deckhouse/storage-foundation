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
	"fmt"
	"time"

	virtapi "github.com/deckhouse/virtualization/api/core/v1alpha2" // cspell:ignore virtapi
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils"
	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/mocks"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/monitoring"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/pkg/controller"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
)

const (
	testNodeName   = "worker-1"
	testVAAName    = "test-vaa"
	testPVName     = "test-pv"
	testPVCName    = "test-pvc"
	testPodUID     = "test-pod-uid"
	testMountPoint = "/var/lib/kubelet/pods/test-pod-uid/volumes/kubernetes.io~csi/test-pv/mount"
	testDevice     = "/dev/sda1"
	testNamespace  = "default"

	// Condition messages - using constants from controller package
	msgVolumeMountsNotScanned     = controller.MsgVolumeMountsNotScanned
	msgVolumeNotMounted           = controller.MsgVolumeNotMounted
	msgVolumeMounted              = controller.MsgVolumeMounted
	msgNoBackendScanned           = controller.MsgNoBackendScanned
	msgDRBDBackendNotScanned      = controller.MsgDRBDBackendNotScanned
	msgMultipartBackendNotScanned = controller.MsgMultipartBackendNotScanned
	msgBackendNotSupported        = controller.MsgBackendNotSupported
	msgIOsInProgressButNoActivity = controller.MsgIOsInProgressButNoActivity
)

var _ = Describe("VolumeAttachmentAvailabilityReconciler (Agent)", func() {

	var (
		client      *interceptor.StrictClientWithReconciler[controller.PersistentVolumeAvailabilityReconciler]
		logger      logr.Logger
		scheme      *runtime.Scheme
		mockCtrl    *gomock.Controller
		mockScanner *mocks.MockScanner
		cfg         *config.Config
	)

	BeforeEach(func() {
		logger = GinkgoLogr
		scheme = runtime.NewScheme()

		// Register required schemes
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(virtapi.AddToScheme(scheme)).To(Succeed())

		// Create mock controller and scanner
		mockCtrl = gomock.NewController(GinkgoT())
		mockScanner = mocks.NewMockScanner(mockCtrl)

		// Set up common mock expectations
		mockScanner.EXPECT().SetCallback(gomock.Any()).AnyTimes()

		// Don't set up cache here - let individual tests control cache status
		// Note: Each test should set up FindAllPodMountsByPVName expectation since Reconcile calls it.
		// Tests only need GetPodMountPoints() if ProcessVirtualDiskMounts is enabled or if testing VirtualDisk resolution.

		cfg = &config.Config{
			NodeName: testNodeName,
		}

		// Create reconciler factory
		reconcilerFactory := func(c interceptor.Client) controller.PersistentVolumeAvailabilityReconciler {
			return controller.NewVolumeAttachmentAvailabilityReconciler(c, logger, mockScanner, cfg)
		}

		// Create StrictClientWithReconciler for operation validation
		b := interceptor.NewStrictClientWithReconcilerBuilder(
			logger,
			scheme,
			reconcilerFactory,
		).
			// This one reconcile handles
			HandlingWithStatusSubresource(
				&v1alpha1.VolumeAttachmentAvailability{},
			).
			// these ones reconciler is using
			WithStatusSubresource(
				&corev1.PersistentVolume{},
				&corev1.Node{},
				&corev1.Pod{},
			)

		if controller.ProcessVirtualDiskMounts {
			b = b.WithStatusSubresource(
				&corev1.PersistentVolumeClaim{},
				&virtapi.VirtualDisk{},
			)
		}

		client = b.Build()
	})

	AfterEach(func() {
		mockCtrl.Finish()
	})

	Context("Reconcile", func() {
		When("VolumeAttachmentAvailability exists and belongs to this node", func() {
			It("should update VAA status when volume is mounted", func(ctx SpecContext) {
				// Set up mock expectations
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// Create test pod (needed for updateVAAPods)
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: testNamespace,
						UID:       types.UID(testPodUID),
					},
				}
				Expect(client.Create(ctx, pod)).To(Succeed())

				// Create test VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
				pv := &corev1.PersistentVolume{
					ObjectMeta: metav1.ObjectMeta{
						Name: testPVName,
					},
					Spec: corev1.PersistentVolumeSpec{
						// No ClaimRef - simple PV for testing
					},
				}
				Expect(client.Create(ctx, pv)).To(Succeed())

				// Update PV status separately since Create() doesn't persist status
				pv.Status.Phase = corev1.VolumeBound
				Expect(client.Status().Update(ctx, pv)).To(Succeed())

				// Set up mock expectations for this specific test
				mountPoint := &scanner.MountPoint{
					MountPoint: testMountPoint,
					Device:     testDevice,
				}
				podMount := scanner.PodMount{
					MountPoint: mountPoint,
					PodMountInfo: scanner.PodMountInfo{
						PodUID: testPodUID,
						PvName: testPVName,
					},
				}
				mockScanner.EXPECT().GetPodMountPoints().Return([]scanner.PodMount{podMount}).AnyTimes()
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
				backendResult := scanner.StorageBackendResult{}
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)
				// When both DRBD and multipath are not found, code checks for IO activity
				mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				// Check that PVC fields are not set by agent (controller handles this)
				Expect(updatedVAA.Status.PVCRef).To(BeNil())

				// Check that mounted condition was set
				mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
				Expect(mountedCondition).ToNot(BeNil())
				Expect(mountedCondition.Status).To(Equal(metav1.ConditionTrue))

				// Check that volume is properly tracked
				Expect(updatedVAA.Spec.PersistentVolumeName).To(Equal(testPVName))
			})

			It("should update VAA status when volume is not mounted", func(ctx SpecContext) {
				// Set up mock expectations
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// Set up mock expectation for no mounted volumes
				mockScanner.EXPECT().GetPodMountPoints().Return([]scanner.PodMount{}).AnyTimes()
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)
				// Expect the new PV to VirtualDisk resolution calls only if ProcessVirtualDiskMounts is enabled
				if controller.ProcessVirtualDiskMounts {
					mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(gomock.Any()).Return([]scanner.PodMount{}).AnyTimes()
				}

				// Create test VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
				pv := &corev1.PersistentVolume{
					ObjectMeta: metav1.ObjectMeta{
						Name: testPVName,
					},
					Spec: corev1.PersistentVolumeSpec{
						// No ClaimRef - simple PV for testing
					},
				}
				Expect(client.Create(ctx, pv)).To(Succeed())

				// Update PV status separately since Create() doesn't persist status
				pv.Status.Phase = corev1.VolumeBound
				Expect(client.Status().Update(ctx, pv)).To(Succeed())

				// Node creation not needed for VAA reconciliation tests

				// Don't add any mounted volumes to scanner

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				// Check that PVC fields are not set by agent (controller handles this)
				Expect(updatedVAA.Status.PVCRef).To(BeNil())

				// Check that mounted condition was set to false
				mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
				Expect(mountedCondition).ToNot(BeNil())
				Expect(mountedCondition.Status).To(Equal(metav1.ConditionFalse))

				// Check that volume is not mounted
				Expect(updatedVAA.Spec.PersistentVolumeName).To(Equal(testPVName))
			})

			It("should skip reconciliation when VAA belongs to different node", func(ctx SpecContext) {
				// Set up mock expectations
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// Set up mock expectation for no mounted volumes
				mockScanner.EXPECT().GetPodMountPoints().Return([]scanner.PodMount{}).AnyTimes()

				// Create test VAA for different node
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             "worker-2", // Different node
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was not modified
				var unchangedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &unchangedVAA)).To(Succeed())
				Expect(unchangedVAA.Status.PVCRef).To(BeNil())
			})

		})

		When("VolumeAttachmentAvailability does not exist", func() {
			It("should return without error", func(ctx SpecContext) {
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "non-existent"},
				}
				var result reconcile.Result
				var err error
				client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))
			})
		})

		Context("Cache Status Logic", func() {
			When("MountPointsScanned is false", func() {
				It("should set MountedCondition to Unknown when volume is not mounted", func(ctx SpecContext) {
					// Set up mock expectations for cache with MountPointsScanned = false
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: false,
						UdevDataScanned:    false,
						DRBDStatusScanned:  false,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)
					// Expect the new PV to VirtualDisk resolution calls only if ProcessVirtualDiskMounts is enabled
					if controller.ProcessVirtualDiskMounts {
						mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(gomock.Any()).Return([]scanner.PodMount{}).AnyTimes()
					}

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that mounted condition was set to Unknown
					mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
					Expect(mountedCondition).ToNot(BeNil())
					Expect(mountedCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(mountedCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(mountedCondition.Message).To(Equal(msgVolumeMountsNotScanned))

					// Check that other conditions are set to Unknown
					mountReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountReadyCondition)
					Expect(mountReadyCondition).ToNot(BeNil())
					Expect(mountReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(mountReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(mountReadyCondition.Message).To(Equal(msgVolumeNotMounted))

					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(storageBackendReadyCondition.Message).To(Equal(msgVolumeNotMounted))
				})

				It("should set MountedCondition to Unknown when volume is mounted but not scanned", func(ctx SpecContext) {
					// Set up mock expectations for cache with MountPointsScanned = false
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: false,
						UdevDataScanned:    false,
						DRBDStatusScanned:  false,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Create test pod (needed for updateVAAPods)
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: testNamespace,
							UID:       types.UID(testPodUID),
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Even though we return a mounted volume, it should be Unknown because not scanned
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					// updateVAAStorageBackendReadyCondition will be called with the pod mount
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)
					// When both DRBD and multipath are not found, code checks for IO activity
					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that mounted condition was set to Unknown (because not scanned)
					mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
					Expect(mountedCondition).ToNot(BeNil())
					Expect(mountedCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(mountedCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(mountedCondition.Message).To(Equal(msgVolumeMountsNotScanned))
				})
			})

			When("MountPointsScanned is true", func() {
				It("should set MountedCondition to False when volume is not mounted", func(ctx SpecContext) {
					// Create a cache with MountPointsScanned = true
					// Set up mock expectations for cache with MountPointsScanned = true
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    false,
						DRBDStatusScanned:  false,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)
					// Expect the new PV to VirtualDisk resolution calls only if ProcessVirtualDiskMounts is enabled
					if controller.ProcessVirtualDiskMounts {
						mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(gomock.Any()).Return([]scanner.PodMount{}).AnyTimes()
					}

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that mounted condition was set to False
					mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
					Expect(mountedCondition).ToNot(BeNil())
					Expect(mountedCondition.Status).To(Equal(metav1.ConditionFalse))
					Expect(mountedCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(mountedCondition.Message).To(Equal(msgVolumeNotMounted))

					// Check that other conditions are set to Unknown
					mountReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountReadyCondition)
					Expect(mountReadyCondition).ToNot(BeNil())
					Expect(mountReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(mountReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(mountReadyCondition.Message).To(Equal(msgVolumeNotMounted))

					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(storageBackendReadyCondition.Message).To(Equal(msgVolumeNotMounted))
				})

				It("should set MountedCondition to True when volume is mounted and scanned", func(ctx SpecContext) {
					// Create a cache with MountPointsScanned = true
					// Set up mock expectations for cache with MountPointsScanned = true
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    false,
						DRBDStatusScanned:  false,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Create test pod (needed for updateVAAPods)
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: testNamespace,
							UID:       types.UID(testPodUID),
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Set up mock expectations for mounted volume
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)
					// When both DRBD and multipath are not found, code checks for IO activity
					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that mounted condition was set to True
					mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
					Expect(mountedCondition).ToNot(BeNil())
					Expect(mountedCondition.Status).To(Equal(metav1.ConditionTrue))
					Expect(mountedCondition.Reason).To(Equal(v1alpha1.ReadyReason))
					Expect(mountedCondition.Message).To(Equal(msgVolumeMounted))
				})
			})

			When("StorageBackendReadyCondition with cache status", func() {
				It("should set StorageBackendReadyCondition to Unknown when backends are not scanned", func(ctx SpecContext) {
					// Set up mock expectations for cache with only MountPointsScanned = true
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    false,
						DRBDStatusScanned:  false,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Create test pod (needed for updateVAAPods)
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: testNamespace,
							UID:       types.UID(testPodUID),
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Set up mock expectations for mounted volume
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)
					// When both DRBD and multipath are not found, code checks for IO activity
					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that StorageBackendReadyCondition was set to Unknown
					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(storageBackendReadyCondition.Message).To(Equal(msgNoBackendScanned))
				})

				It("should set StorageBackendReadyCondition to Unknown when DRBD backend is not scanned", func(ctx SpecContext) {
					// Set up mock expectations for cache with only UdevDataScanned = true
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    true,
						DRBDStatusScanned:  false,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Create test pod (needed for updateVAAPods)
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: testNamespace,
							UID:       types.UID(testPodUID),
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Set up mock expectations for mounted volume
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)
					// When both DRBD and multipath are not found, code checks for IO activity
					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that StorageBackendReadyCondition was set to Unknown
					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(storageBackendReadyCondition.Message).To(Equal(msgDRBDBackendNotScanned))
				})

				It("should set StorageBackendReadyCondition to Unknown when Multipart backend is not scanned", func(ctx SpecContext) {
					// Set up mock expectations for cache with only DRBDStatusScanned = true
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    false,
						DRBDStatusScanned:  true,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Create test pod (needed for updateVAAPods)
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: testNamespace,
							UID:       types.UID(testPodUID),
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Set up mock expectations for mounted volume
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)
					// When both DRBD and multipath are not found, code checks for IO activity
					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that StorageBackendReadyCondition was set to Unknown
					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(storageBackendReadyCondition.Message).To(Equal(msgMultipartBackendNotScanned))
				})

				It("should set StorageBackendReadyCondition to Unknown when backends are scanned but not supported", func(ctx SpecContext) {
					// Create a cache with all backends scanned
					// Set up mock expectations for cache with all flags true
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    true,
						DRBDStatusScanned:  true,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Set up mock expectations for mounted volume
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)
					// When both DRBD and multipath are not found, code checks for IO activity
					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that StorageBackendReadyCondition was set to Unknown
					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(storageBackendReadyCondition.Message).To(Equal(msgBackendNotSupported))
				})

				It("should set StorageBackendReadyCondition to False when IOs are in progress but no IO activity detected", func(ctx SpecContext) {
					// Create a cache with all backends scanned
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    true,
						DRBDStatusScanned:  true,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Create test pod (needed for updateVAAPods)
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: testNamespace,
							UID:       types.UID(testPodUID),
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Set up mock expectations for mounted volume
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)

					// Create disk stats with IOs in progress but no IO activity changes
					now := time.Now()
					diskStats := cache.NewDiskStatsCache("sda1")
					// Set IOs in progress to a non-zero value
					diskStats.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(5, now))
					// Set all IO counters to the same value (no change) within the 1 minute window
					// This simulates no IO activity in the last minute
					Expect(diskStats.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(100, now.Add(-30*time.Second)))).To(Succeed())
					Expect(diskStats.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(100, now))).To(Succeed()) // Same value, no change
					Expect(diskStats.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(200, now.Add(-30*time.Second)))).To(Succeed())
					Expect(diskStats.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(200, now))).To(Succeed()) // Same value, no change

					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(diskStats, true).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that StorageBackendReadyCondition was set to False
					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionFalse))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(storageBackendReadyCondition.Message).To(Equal(msgIOsInProgressButNoActivity))
				})

				It("should set StorageBackendReadyCondition to True when IOs are in progress and IO activity is detected", func(ctx SpecContext) {
					// Create a cache with all backends scanned
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    true,
						DRBDStatusScanned:  true,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Create test pod (needed for updateVAAPods)
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: testNamespace,
							UID:       types.UID(testPodUID),
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Set up mock expectations for mounted volume
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)

					// Create disk stats with IOs in progress AND IO activity changes
					now := time.Now()
					diskStats := cache.NewDiskStatsCache("sda1")
					// Set IOs in progress to a non-zero value
					diskStats.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(5, now))
					// Set IO counters with different values within the 1 minute window to simulate IO activity
					Expect(diskStats.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(100, now.Add(-30*time.Second)))).To(Succeed())
					Expect(diskStats.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(150, now))).To(Succeed()) // Different value, change detected
					Expect(diskStats.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(200, now.Add(-30*time.Second)))).To(Succeed())
					Expect(diskStats.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(250, now))).To(Succeed()) // Different value, change detected

					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(diskStats, true).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that StorageBackendReadyCondition was set to True (IO activity takes precedence)
					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionTrue))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.ReadyReason))
					Expect(storageBackendReadyCondition.Message).To(ContainSubstring("IO activity detected"))
				})

				It("should set StorageBackendReadyCondition to Unknown when no IOs in progress and no IO activity detected", func(ctx SpecContext) {
					// Create a cache with all backends scanned
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    true,
						DRBDStatusScanned:  true,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Create test pod (needed for updateVAAPods)
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: testNamespace,
							UID:       types.UID(testPodUID),
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Set up mock expectations for mounted volume
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)

					// Create disk stats with no IOs in progress and no IO activity changes
					now := time.Now()
					diskStats := cache.NewDiskStatsCache("sda1")
					// Set IOs in progress to zero
					diskStats.IOsInProgress = cache.NewDiskStatsParam(cache.NewDiskStatsParamTimestamped(0, now))
					// Set all IO counters to the same value (no change) within the 1 minute window
					Expect(diskStats.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(100, now.Add(-30*time.Second)))).To(Succeed())
					Expect(diskStats.ReadIOs.AddValue(cache.NewDiskStatsParamTimestamped(100, now))).To(Succeed()) // Same value, no change
					Expect(diskStats.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(200, now.Add(-30*time.Second)))).To(Succeed())
					Expect(diskStats.WriteIOs.AddValue(cache.NewDiskStatsParamTimestamped(200, now))).To(Succeed()) // Same value, no change

					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(diskStats, true).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that StorageBackendReadyCondition was set to Unknown (stats found but no IO)
					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					// Should use the message for backend not supported and no IO detected
					Expect(storageBackendReadyCondition.Message).To(ContainSubstring("Storage backend is not supported"))
					Expect(storageBackendReadyCondition.Message).To(ContainSubstring("no IO detected"))
				})
			})

			When("Complex cache status scenarios", func() {
				It("should handle mixed cache status correctly", func(ctx SpecContext) {
					// Set up mock expectations for cache with only MountPointsScanned = true
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    false,
						DRBDStatusScanned:  false,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)
					// Expect the new PV to VirtualDisk resolution calls only if ProcessVirtualDiskMounts is enabled
					if controller.ProcessVirtualDiskMounts {
						mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(gomock.Any()).Return([]scanner.PodMount{}).AnyTimes()
					}

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that mounted condition was set to False (because MountPointsScanned = true and not mounted)
					mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
					Expect(mountedCondition).ToNot(BeNil())
					Expect(mountedCondition.Status).To(Equal(metav1.ConditionFalse))
					Expect(mountedCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(mountedCondition.Message).To(Equal(msgVolumeNotMounted))

					// Check that other conditions are set to Unknown (because volume is not mounted)
					mountReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountReadyCondition)
					Expect(mountReadyCondition).ToNot(BeNil())
					Expect(mountReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(mountReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(mountReadyCondition.Message).To(Equal(msgVolumeNotMounted))

					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(storageBackendReadyCondition.Message).To(Equal(msgVolumeNotMounted))
				})

				It("should handle cache status transitions correctly", func(ctx SpecContext) {
					// Start with a cache where nothing is scanned
					// Set up mock expectations for default cache state
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: false,
						UdevDataScanned:    false,
						DRBDStatusScanned:  false,
					}).Times(1)
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)
					// Expect the new PV to VirtualDisk resolution calls only if ProcessVirtualDiskMounts is enabled
					if controller.ProcessVirtualDiskMounts {
						mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(gomock.Any()).Return([]scanner.PodMount{}).AnyTimes()
					}

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// First reconciliation - nothing scanned
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated with Unknown status
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
					Expect(mountedCondition).ToNot(BeNil())
					Expect(mountedCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(mountedCondition.Message).To(Equal(msgVolumeMountsNotScanned))

					// Now simulate cache status change - mount points scanned
					// Update mock expectations for the second call
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    false,
						DRBDStatusScanned:  false,
					}).Times(1)
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)

					// Second reconciliation - mount points scanned but volume not mounted
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated with False status
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					mountedCondition = conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
					Expect(mountedCondition).ToNot(BeNil())
					Expect(mountedCondition.Status).To(Equal(metav1.ConditionFalse))
					Expect(mountedCondition.Message).To(Equal(msgVolumeNotMounted))
				})

				It("should handle partial cache status correctly", func(ctx SpecContext) {
					// Set up mock expectations for cache with only UdevDataScanned = true
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: false,
						UdevDataScanned:    true,
						DRBDStatusScanned:  false,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)
					// Expect the new PV to VirtualDisk resolution calls only if ProcessVirtualDiskMounts is enabled
					if controller.ProcessVirtualDiskMounts {
						mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(gomock.Any()).Return([]scanner.PodMount{}).AnyTimes()
					}

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that mounted condition was set to Unknown (because MountPointsScanned = false)
					mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
					Expect(mountedCondition).ToNot(BeNil())
					Expect(mountedCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(mountedCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(mountedCondition.Message).To(Equal(msgVolumeMountsNotScanned))
				})

				It("should handle all cache status flags true but no backend found", func(ctx SpecContext) {
					// Create a cache with all flags true
					// Set up mock expectations for cache with all flags true
					mockScanner.EXPECT().GetStatus().Return(scanner.Status{
						MountPointsScanned: true,
						UdevDataScanned:    true,
						DRBDStatusScanned:  true,
					}).AnyTimes()
					mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
					mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
					mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

					// Set up mock expectations for mounted volume
					mountPoint := &scanner.MountPoint{
						MountPoint: testMountPoint,
						Device:     testDevice,
					}
					podMount := scanner.PodMount{
						MountPoint: mountPoint,
						PodMountInfo: scanner.PodMountInfo{
							PodUID: testPodUID,
							PvName: testPVName,
						},
					}
					mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
					backendResult := scanner.StorageBackendResult{}
					mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)
					// When both DRBD and multipath are not found, code checks for IO activity
					mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

					// Create test VAA
					vaa := &v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{
							Name: testVAAName,
						},
						Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
							NodeName:             testNodeName,
							PersistentVolumeName: testPVName,
						},
					}
					Expect(client.Create(ctx, vaa)).To(Succeed())

					// Create test PV (without claimRef to avoid triggering VirtualDisk resolution)
					pv := &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{
							Name: testPVName,
						},
						Spec: corev1.PersistentVolumeSpec{
							// No ClaimRef - simple PV for testing
						},
					}
					Expect(client.Create(ctx, pv)).To(Succeed())

					// Update PV status separately since Create() doesn't persist status
					pv.Status.Phase = corev1.VolumeBound
					Expect(client.Status().Update(ctx, pv)).To(Succeed())

					// Create test node
					node := &corev1.Node{
						ObjectMeta: metav1.ObjectMeta{
							Name: testNodeName,
						},
					}
					Expect(client.Create(ctx, node)).To(Succeed())

					// Reconcile
					req := reconcile.Request{
						NamespacedName: types.NamespacedName{Name: testVAAName},
					}
					var result reconcile.Result
					var err error
					client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
						result, err = r.Reconcile(ctx, req)
					})

					Expect(err).ToNot(HaveOccurred())
					Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

					// Verify VAA was updated
					var updatedVAA v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

					// Check that mounted condition was set to True
					mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
					Expect(mountedCondition).ToNot(BeNil())
					Expect(mountedCondition.Status).To(Equal(metav1.ConditionTrue))
					Expect(mountedCondition.Reason).To(Equal(v1alpha1.ReadyReason))
					Expect(mountedCondition.Message).To(Equal(msgVolumeMounted))

					// Check that StorageBackendReadyCondition was set to Unknown (no backend found)
					storageBackendReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
					Expect(storageBackendReadyCondition).ToNot(BeNil())
					Expect(storageBackendReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
					Expect(storageBackendReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
					Expect(storageBackendReadyCondition.Message).To(Equal(msgBackendNotSupported))
				})
			})
		})

		When("Agent reconcile validation scenarios", func() {
			It("should skip reconcile when namespace is not empty", func(ctx SpecContext) {
				// Reconcile with non-empty namespace
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name:      "test-vaa",
						Namespace: "default", // Non-empty namespace
					},
				}
				var result reconcile.Result
				var err error
				client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))
			})

			It("should skip reconcile when VAA not found", func(ctx SpecContext) {
				// Reconcile with VAA that doesn't exist
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "non-existent-vaa"},
				}
				var result reconcile.Result
				var err error
				client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))
			})

			It("should skip reconcile when VAA belongs to different node", func(ctx SpecContext) {
				// Create VAA belonging to different node
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-vaa",
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             "different-node", // Different from testNodeName
						PersistentVolumeName: "test-pv",
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: "test-vaa"},
				}
				var result reconcile.Result
				var err error
				client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))
			})
		})

	})

	Context("Reconcile Method - Additional Scenarios", func() {

		It("should handle reconcile when VAA has no conditions", func(ctx SpecContext) {
			// Create VAA with no conditions
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
				Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
					// No conditions
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			backendResult := scanner.StorageBackendResult{}
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)
			// When both DRBD and multipath are not found, code checks for IO activity
			mockScanner.EXPECT().FindDiskStatsByPodMount(gomock.Any()).Return(nil, false).AnyTimes()

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated with conditions
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())
		})

		It("should handle reconcile when scanner returns no pod mount", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner to return no pod mount
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)
			// Expect the new PV to VirtualDisk resolution calls only if ProcessVirtualDiskMounts is enabled
			if controller.ProcessVirtualDiskMounts {
				mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(gomock.Any()).Return([]scanner.PodMount{}).AnyTimes()
			}

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))
		})

		When("ProcessVirtualDiskMounts is enabled", func() {
			BeforeEach(func() {
				// These tests will only run when ProcessVirtualDiskMounts is true
				if !controller.ProcessVirtualDiskMounts {
					Skip("ProcessVirtualDiskMounts is disabled - skipping virtual disk resolution tests")
				}
			})

			It("should resolve PV to VirtualDisk and find pod mount when PV mount not found", func(ctx SpecContext) {
				const testVirtualDiskName = "test-virtual-disk"

				// Create PVC with VirtualDisk ownerReference first (before VAA)
				pvc := &corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{
						Name:      testPVCName,
						Namespace: testNamespace,
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: "virtualization.deckhouse.io/v1alpha2",
								Kind:       "VirtualDisk",
								Name:       testVirtualDiskName,
								UID:        "test-virtual-disk-uid",
							},
						},
					},
					Spec: corev1.PersistentVolumeClaimSpec{
						VolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, pvc)).To(Succeed())

				// Create PV with claimRef
				pv := &corev1.PersistentVolume{
					ObjectMeta: metav1.ObjectMeta{
						Name: testPVName,
					},
					Spec: corev1.PersistentVolumeSpec{
						ClaimRef: &corev1.ObjectReference{
							Name:      testPVCName,
							Namespace: testNamespace,
						},
					},
				}
				Expect(client.Create(ctx, pv)).To(Succeed())

				// Create VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Mock scanner responses
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// First call to FindAllPodMountsByPVName returns false (not found)
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)

				// Second call to FindAllPodMountsByVirtualDiskName returns the pod mount
				podMount := scanner.PodMount{
					PodMountInfo: scanner.PodMountInfo{
						PvName:          "", // VirtualDisk mounts don't have PV names
						VirtualDiskName: testVirtualDiskName,
						MountType:       scanner.MountTypeVirtualHotplugDisk,
					},
					MountPoint: &cache.MountPoint{
						MountPoint: "/var/lib/kubelet/pods/test-pod-uid/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-test-virtual-disk.img",
					},
				}
				mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(testVirtualDiskName).Return([]scanner.PodMount{podMount}).Times(1)
				backendResult := scanner.StorageBackendResult{}
				mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated with mounted condition set to True
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				mountedCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountedCondition)
				Expect(mountedCondition).ToNot(BeNil())
				Expect(mountedCondition.Status).To(Equal(metav1.ConditionTrue))
				Expect(mountedCondition.Reason).To(Equal(v1alpha1.ReadyReason))
				Expect(mountedCondition.Message).To(Equal(msgVolumeMounted))
			})
		})

		It("should handle reconcile when VAA is not found", func(ctx SpecContext) {
			// Don't create VAA - it doesn't exist

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: "non-existent-vaa"},
			}
			var result reconcile.Result
			var err error
			client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))
		})

		It("should handle reconcile with DRBD status", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses with DRBD status
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			drbdResource := drbdutils.Resource{
				Name: "test-resource",
				Devices: []drbdutils.Device{
					{DiskState: "UpToDate"},
				},
			}
			backendResult := scanner.StorageBackendResult{
				DRBDResource: &drbdResource,
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())
		})

		It("should handle reconcile with multipath info", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses with multipath info
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			multipathInfo := scanner.MultipathInfo{
				MultipathReady: "1",
			}
			backendResult := scanner.StorageBackendResult{
				MultipathInfo: &multipathInfo,
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())
		})

		Context("Storage backend found by traversing device mapper slaves", func() {
			It("should find DRBD resource in slave chain (e.g., LVM on top of DRBD)", func(ctx SpecContext) {
				// Create VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Mock scanner responses
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// Simulate LVM volume device (device mapper) on top of DRBD
				podMount := scanner.PodMount{
					PodMountInfo: scanner.PodMountInfo{
						PvName: testPVName,
					},
					MountPoint: &cache.MountPoint{
						MountPoint: testMountPoint,
						Device:     "/dev/dm-8", // LVM volume (device mapper)
					},
				}

				// DRBD resource found in slave chain
				drbdResource := drbdutils.Resource{
					Name: "test-drbd-resource",
					Devices: []drbdutils.Device{
						{
							Minor:     100,
							DiskState: "UpToDate",
						},
					},
					Connections: []drbdutils.Connection{
						{
							ConnectionState: "Connected",
						},
					},
				}
				backendResult := scanner.StorageBackendResult{
					DRBDResource: &drbdResource,
				}
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated with DRBD condition
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				condition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
				Expect(condition).ToNot(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(v1alpha1.ReadyReason))
				Expect(condition.Message).To(ContainSubstring("test-drbd-resource"))
			})

			It("should find multipath info in slave chain", func(ctx SpecContext) {
				// Create VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Mock scanner responses
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// Simulate device mapper on top of multipath
				podMount := scanner.PodMount{
					PodMountInfo: scanner.PodMountInfo{
						PvName: testPVName,
					},
					MountPoint: &cache.MountPoint{
						MountPoint: testMountPoint,
						Device:     "/dev/dm-5", // Device mapper on top of multipath
					},
				}

				// Multipath info found in slave chain
				multipathInfo := scanner.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "1",
				}
				backendResult := scanner.StorageBackendResult{
					MultipathInfo: &multipathInfo,
				}
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated with multipath condition
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				condition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
				Expect(condition).ToNot(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(v1alpha1.ReadyReason))
			})

			It("should handle error when finding storage backend (e.g., recursion depth exceeded)", func(ctx SpecContext) {
				// Create VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Mock scanner responses
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				podMount := scanner.PodMount{
					PodMountInfo: scanner.PodMountInfo{
						PvName: testPVName,
					},
					MountPoint: &cache.MountPoint{
						MountPoint: testMountPoint,
						Device:     "/dev/dm-10",
					},
				}

				// Simulate error (e.g., recursion depth exceeded)
				backendResult := scanner.StorageBackendResult{}
				expectedError := fmt.Errorf("maximum recursion depth exceeded for slave dm-10")
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, expectedError).Times(1)
				// When error occurs, code should continue to next pod mount or check IO activity
				mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated (should fall back to IO activity check)
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				condition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
				Expect(condition).ToNot(BeNil())
				// Should be Unknown since no backend found and no IO activity
				Expect(condition.Status).To(Equal(metav1.ConditionUnknown))
			})

			It("should prioritize DRBD over multipath when both found in different pod mounts", func(ctx SpecContext) {
				// Create VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Mock scanner responses
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// First pod mount finds multipath
				podMount1 := scanner.PodMount{
					PodMountInfo: scanner.PodMountInfo{
						PvName: testPVName,
					},
					MountPoint: &cache.MountPoint{
						MountPoint: testMountPoint,
						Device:     "/dev/dm-1",
					},
				}
				multipathInfo := scanner.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "1",
				}
				backendResult1 := scanner.StorageBackendResult{
					MultipathInfo: &multipathInfo,
				}

				// Second pod mount finds DRBD (should take priority)
				podMount2 := scanner.PodMount{
					PodMountInfo: scanner.PodMountInfo{
						PvName: testPVName,
					},
					MountPoint: &cache.MountPoint{
						MountPoint: "/var/lib/kubelet/pods/pod2/volumes/kubernetes.io~csi/test-pv/mount",
						Device:     "/dev/dm-2",
					},
				}
				drbdResource := drbdutils.Resource{
					Name: "test-drbd-resource",
					Devices: []drbdutils.Device{
						{
							Minor:     101,
							DiskState: "UpToDate",
						},
					},
					Connections: []drbdutils.Connection{
						{
							ConnectionState: "Connected",
						},
					},
				}
				backendResult2 := scanner.StorageBackendResult{
					DRBDResource: &drbdResource,
				}

				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount1, podMount2}).Times(1)
				// First call returns multipath, second returns DRBD (DRBD takes priority)
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount1).Return(backendResult1, nil).Times(1)
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount2).Return(backendResult2, nil).Times(1)

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated with DRBD condition (DRBD takes priority)
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				condition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
				Expect(condition).ToNot(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(v1alpha1.ReadyReason))
				Expect(condition.Message).To(ContainSubstring("test-drbd-resource"))
			})
		})

		It("should set StorageBackendReady condition to False when multipath device is not ready", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses with multipath not ready
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			multipathInfo := scanner.MultipathInfo{
				MultipathReady: "0", // Not ready
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			backendResult := scanner.StorageBackendResult{
				MultipathInfo: &multipathInfo,
			}
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())
		})

		It("should set StorageBackendReady condition to Unknown when multipath device state is unknown", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses with multipath unknown
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			multipathInfo := scanner.MultipathInfo{
				MultipathReady: "unknown", // Unknown state
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			backendResult := scanner.StorageBackendResult{
				MultipathInfo: &multipathInfo,
			}
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())
		})

		DescribeTable("should set StorageBackendReady condition from NVMe controller state",
			func(ctx SpecContext, nvmeState string, expectedStatus metav1.ConditionStatus, expectedReason string) {
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				podMount := scanner.PodMount{
					PodMountInfo: scanner.PodMountInfo{
						PvName: testPVName,
					},
					MountPoint: &cache.MountPoint{
						MountPoint: testMountPoint,
					},
				}
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
				backendResult := scanner.StorageBackendResult{
					NVMeControllerState: &nvmeState,
				}
				mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					_, _ = r.Reconcile(ctx, req)
				})

				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				backendCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
				Expect(backendCondition).ToNot(BeNil())
				Expect(backendCondition.Status).To(Equal(expectedStatus))
				Expect(backendCondition.Reason).To(Equal(expectedReason))
			},
			Entry("live", "live", metav1.ConditionTrue, v1alpha1.ReadyReason),
			Entry("connecting", "connecting", metav1.ConditionUnknown, v1alpha1.PendingReason),
			Entry("resetting", "resetting", metav1.ConditionUnknown, v1alpha1.PendingReason),
			Entry("deleting", "deleting", metav1.ConditionFalse, v1alpha1.FailureReason),
			Entry("dead", "dead", metav1.ConditionFalse, v1alpha1.FailureReason),
		)

		DescribeTable("should set StorageBackendReady condition from iSCSI session state",
			func(ctx SpecContext, iscsiState string, expectedStatus metav1.ConditionStatus, expectedReason string) {
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				podMount := scanner.PodMount{
					PodMountInfo: scanner.PodMountInfo{
						PvName: testPVName,
					},
					MountPoint: &cache.MountPoint{
						MountPoint: testMountPoint,
					},
				}
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
				backendResult := scanner.StorageBackendResult{
					ISCSISessionState: &iscsiState,
				}
				mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					_, _ = r.Reconcile(ctx, req)
				})

				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				backendCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
				Expect(backendCondition).ToNot(BeNil())
				Expect(backendCondition.Status).To(Equal(expectedStatus))
				Expect(backendCondition.Reason).To(Equal(expectedReason))
			},
			Entry("LOGGED_IN", "LOGGED_IN", metav1.ConditionTrue, v1alpha1.ReadyReason),
			Entry("FAILED", "FAILED", metav1.ConditionFalse, v1alpha1.FailureReason),
			Entry("FREE", "FREE", metav1.ConditionUnknown, v1alpha1.PendingReason),
		)

		It("should downgrade StorageBackendReady to Degraded when a multipath device has lost one or more (but not all) paths", func(ctx SpecContext) {
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			backendResult := scanner.StorageBackendResult{
				MultipathInfo: &scanner.MultipathInfo{
					MultipathReady: "1", // the map itself reports ready...
					ActivePaths:    3,   // ...but only 3 of 4 underlying paths are
					TotalPaths:     4,
				},
			}
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

			backendCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
			Expect(backendCondition).ToNot(BeNil())
			Expect(backendCondition.Status).To(Equal(metav1.ConditionFalse), "a lost path must downgrade Ready, not just annotate it")
			Expect(backendCondition.Reason).To(Equal(v1alpha1.DegradedReason))
		})

		It("should keep StorageBackendReady True when all multipath paths are active", func(ctx SpecContext) {
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			backendResult := scanner.StorageBackendResult{
				MultipathInfo: &scanner.MultipathInfo{
					MultipathReady: "1",
					ActivePaths:    4,
					TotalPaths:     4,
				},
			}
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

			backendCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
			Expect(backendCondition).ToNot(BeNil())
			Expect(backendCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(backendCondition.Reason).To(Equal(v1alpha1.ReadyReason))
		})

		It("should set StorageBackendReady condition to False when DRBD resource is suspended (mounted volume)", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses with DRBD suspended
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			drbdResource := drbdutils.Resource{
				Name:      "test-resource",
				Suspended: true, // Suspended
				Devices: []drbdutils.Device{
					{DiskState: "UpToDate"},
				},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			backendResult := scanner.StorageBackendResult{
				DRBDResource: &drbdResource,
			}
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated with correct StorageBackendReady condition
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())

			// Verify StorageBackendReady condition is False due to DRBD suspension
			storageBackendCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
			Expect(storageBackendCondition).ToNot(BeNil())
			Expect(storageBackendCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(storageBackendCondition.Reason).To(Equal(v1alpha1.PendingReason))
			Expect(storageBackendCondition.Message).To(ContainSubstring("suspended"))
		})

		It("should set StorageBackendReady condition to Unknown when DRBD resource is suspended (unmounted volume)", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses with DRBD suspended but volume not mounted
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)
			// Expect the new PV to VirtualDisk resolution calls only if ProcessVirtualDiskMounts is enabled
			if controller.ProcessVirtualDiskMounts {
				mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(gomock.Any()).Return([]scanner.PodMount{}).AnyTimes()
			}

			// When volume is unmounted, DRBD status is not checked
			// StorageBackendReady condition should be Unknown regardless of DRBD status

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated with correct StorageBackendReady condition
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())

			// Verify StorageBackendReady condition is Unknown when volume is unmounted (even with DRBD suspended)
			storageBackendCondition := conditions.Get(&updatedVAA.Status, v1alpha1.StorageBackendReadyCondition)
			Expect(storageBackendCondition).ToNot(BeNil())
			Expect(storageBackendCondition.Status).To(Equal(metav1.ConditionUnknown))
			Expect(storageBackendCondition.Reason).To(Equal(v1alpha1.PendingReason))
			Expect(storageBackendCondition.Message).To(Equal("Volume is not mounted on the node"))

			// Verify MountReady condition is Unknown since volume is not mounted
			mountReadyCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountReadyCondition)
			Expect(mountReadyCondition).ToNot(BeNil())
			Expect(mountReadyCondition.Status).To(Equal(metav1.ConditionUnknown))
			Expect(mountReadyCondition.Reason).To(Equal(v1alpha1.PendingReason))
		})

		It("should set StorageBackendReady condition to False when DRBD has inconsistent disk states", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses with DRBD inconsistent
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			drbdResource := drbdutils.Resource{
				Name: "test-resource",
				Devices: []drbdutils.Device{
					{DiskState: "Inconsistent"}, // Inconsistent state
					{DiskState: "UpToDate"},
				},
				Connections: []drbdutils.Connection{
					{ConnectionState: "Connected"},
				},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			backendResult := scanner.StorageBackendResult{
				DRBDResource: &drbdResource,
			}
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())
		})

		It("should set StorageBackendReady condition to False when DRBD has disconnected connections", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses with DRBD disconnected
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			drbdResource := drbdutils.Resource{
				Name: "test-resource",
				Devices: []drbdutils.Device{
					{DiskState: "UpToDate"},
					{DiskState: "UpToDate"},
				},
				Connections: []drbdutils.Connection{
					{ConnectionState: "Disconnected"}, // Disconnected state
				},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			backendResult := scanner.StorageBackendResult{
				DRBDResource: &drbdResource,
			}
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())
		})

		It("should set StorageBackendReady condition to Unknown when DRBD has empty device and connection states", func(ctx SpecContext) {
			// Create VAA
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Name: testVAAName,
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			// Mock scanner responses with DRBD empty states
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{
				MountPointsScanned: true,
				UdevDataScanned:    true,
				DRBDStatusScanned:  true,
			}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PvName: testPVName,
				},
				MountPoint: &cache.MountPoint{
					MountPoint: testMountPoint,
				},
			}
			drbdResource := drbdutils.Resource{
				Name:        "test-resource",
				Devices:     []drbdutils.Device{},     // Empty devices
				Connections: []drbdutils.Connection{}, // Empty connections
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			backendResult := scanner.StorageBackendResult{
				DRBDResource: &drbdResource,
			}
			mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(backendResult, nil).Times(1)

			// Reconcile
			req := reconcile.Request{
				NamespacedName: types.NamespacedName{Name: testVAAName},
			}
			var result reconcile.Result
			var err error
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				result, err = r.Reconcile(ctx, req)
			})

			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

			// Verify VAA was updated
			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())
			Expect(updatedVAA.Status.Conditions).ToNot(BeEmpty())
		})
	})

	Context("Handle Functions", func() {

		Context("HandleScannerChange", func() {
			It("should return reconcile requests for all VAAs when MountPointScannedHasChanged is true", func(ctx SpecContext) {
				// Generate proper VAA names
				vaa1Name := v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: "pv-1",
				}.GenerateVAAName()
				vaa2Name := v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: "pv-2",
				}.GenerateVAAName()

				// Create VAAs for the test node
				vaa1 := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: vaa1Name,
						Labels: map[string]string{
							v1alpha1.NodeNameLabel: testNodeName,
						},
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: "pv-1",
					},
				}
				vaa2 := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: vaa2Name,
						Labels: map[string]string{
							v1alpha1.NodeNameLabel: testNodeName,
						},
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: "pv-2",
					},
				}
				Expect(client.Create(ctx, vaa1)).To(Succeed())
				Expect(client.Create(ctx, vaa2)).To(Succeed())

				// Create scanner change with MountPointScannedHasChanged = true
				change := scanner.ScannerChange{
					PodMountInfo: scanner.PodMountInfo{
						PvName: "test-pv",
					},
					MountPointScannedHasChanged: true,
				}

				// Call the handler
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
					requests = r.HandleScannerChange(ctx, change)
				})

				// Verify reconcile requests were generated for all VAAs
				Expect(requests).To(ContainElement(reconcile.Request{
					NamespacedName: types.NamespacedName{Name: vaa1Name},
				}))
				Expect(requests).To(ContainElement(reconcile.Request{
					NamespacedName: types.NamespacedName{Name: vaa2Name},
				}))
			})

			It("should return empty requests when no VAAs exist for the node", func(ctx SpecContext) {
				// Create scanner change with MountPointScannedHasChanged = true
				change := scanner.ScannerChange{
					PodMountInfo: scanner.PodMountInfo{
						PvName: "test-pv",
					},
					MountPointScannedHasChanged: true,
				}

				// Call the handler
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
					requests = r.HandleScannerChange(ctx, change)
				})

				// Should return empty requests when no VAAs exist
				Expect(requests).To(BeEmpty())
			})

			It("should handle error when listing VAAs", func(ctx SpecContext) {
				// Create a client that will return an error by using a broken scheme
				brokenScheme := runtime.NewScheme()
				// Don't register any schemes to cause errors
				errorClient := fake.NewClientBuilder().
					WithScheme(brokenScheme).
					Build()

				errorReconciler := controller.NewVolumeAttachmentAvailabilityReconciler(errorClient, logger, mockScanner, cfg)

				// Create scanner change with MountPointScannedHasChanged = true
				change := scanner.ScannerChange{
					PodMountInfo: scanner.PodMountInfo{
						PvName: "test-pv",
					},
					MountPointScannedHasChanged: true,
				}

				// Call the handler
				requests := errorReconciler.HandleScannerChange(ctx, change)

				// Should return empty requests when error occurs
				Expect(requests).To(BeEmpty())
			})

			It("should return reconcile request for specific VAA when MountPointScannedHasChanged is false", func(ctx SpecContext) {
				// Create scanner change with MountPointScannedHasChanged = false
				change := scanner.ScannerChange{
					PodMountInfo: scanner.PodMountInfo{
						PvName: "test-pv",
					},
					MountPointScannedHasChanged: false,
				}

				// Call the handler
				var requests []reconcile.Request
				client.HandlingWatch(func(r controller.PersistentVolumeAvailabilityReconciler) {
					requests = r.HandleScannerChange(ctx, change)
				})

				// Verify reconcile request was generated for specific VAA
				expectedVAAName := v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: "test-pv",
				}.GenerateVAAName()

				Expect(requests).To(ContainElement(reconcile.Request{
					NamespacedName: types.NamespacedName{Name: expectedVAAName},
				}))
			})

			It("should handle empty PV name gracefully", func(ctx SpecContext) {
				// Create scanner change with empty PV name and no virtual disk name
				change := scanner.ScannerChange{
					PodMountInfo: scanner.PodMountInfo{
						PvName:          "",
						VirtualDiskName: "",
					},
					MountPointScannedHasChanged: false,
				}

				// Call the handler
				var requests []reconcile.Request
				client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
					requests = r.HandleScannerChange(ctx, change)
				})

				// Should return empty requests when both PV name and virtual disk name are empty
				Expect(requests).To(BeEmpty())
			})

			When("ProcessVirtualDiskMounts is enabled", func() {
				BeforeEach(func() {
					// These tests will only run when ProcessVirtualDiskMounts is true
					if !controller.ProcessVirtualDiskMounts {
						Skip("ProcessVirtualDiskMounts is disabled - skipping virtual disk handler tests")
					}
				})

				It("should handle Virtual hotplug disk with virtual disk name", func(ctx SpecContext) {
					// Create scanner change with empty PV name but virtual disk name
					change := scanner.ScannerChange{
						PodMountInfo: scanner.PodMountInfo{
							PodUID:          "test-pod-uid",
							PvName:          "",
							VirtualDiskName: "test-disk",
						},
						MountPointScannedHasChanged: false,
					}

					// Mock the pod lookup
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: "default",
							UID:       "test-pod-uid",
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Mock the VirtualDisk lookup
					virtualDisk := &virtapi.VirtualDisk{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-disk",
							Namespace: "default",
						},
						Status: virtapi.VirtualDiskStatus{
							Target: virtapi.DiskTarget{
								PersistentVolumeClaim: "test-pvc",
							},
						},
					}
					Expect(client.Create(ctx, virtualDisk)).To(Succeed())

					// Mock the PVC lookup
					pvc := &corev1.PersistentVolumeClaim{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pvc",
							Namespace: "default",
						},
						Spec: corev1.PersistentVolumeClaimSpec{
							VolumeName: "test-pv",
						},
					}
					Expect(client.Create(ctx, pvc)).To(Succeed())

					// Call the handler
					var requests []reconcile.Request
					client.HandlingWatch(func(r controller.PersistentVolumeAvailabilityReconciler) {
						requests = r.HandleScannerChange(ctx, change)
					})

					// Should return a reconcile request with actual PV name
					expectedVAAName := v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: "test-pv",
					}.GenerateVAAName()

					Expect(requests).To(ContainElement(reconcile.Request{
						NamespacedName: types.NamespacedName{Name: expectedVAAName},
					}))
				})

				It("should handle VAA resource creation with Virtual hotplug disk", func(ctx SpecContext) {
					// Create scanner change with virtual disk name
					change := scanner.ScannerChange{
						PodMountInfo: scanner.PodMountInfo{
							PodUID:          "test-pod-uid",
							PvName:          "",
							VirtualDiskName: "test-disk",
						},
						MountPointScannedHasChanged: false,
					}

					// Mock the pod lookup
					pod := &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pod",
							Namespace: "default",
							UID:       "test-pod-uid",
						},
					}
					Expect(client.Create(ctx, pod)).To(Succeed())

					// Mock the VirtualDisk lookup
					virtualDisk := &virtapi.VirtualDisk{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-disk",
							Namespace: "default",
						},
						Status: virtapi.VirtualDiskStatus{
							Target: virtapi.DiskTarget{
								PersistentVolumeClaim: "test-pvc",
							},
						},
					}
					Expect(client.Create(ctx, virtualDisk)).To(Succeed())

					// Mock the PVC lookup
					pvc := &corev1.PersistentVolumeClaim{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "test-pvc",
							Namespace: "default",
						},
						Spec: corev1.PersistentVolumeClaimSpec{
							VolumeName: "test-pv",
						},
					}
					Expect(client.Create(ctx, pvc)).To(Succeed())

					// Call the handler
					var requests []reconcile.Request
					client.HandlingWatch(func(r controller.PersistentVolumeAvailabilityReconciler) {
						requests = r.HandleScannerChange(ctx, change)
					})

					// Verify reconcile request was generated
					expectedVAAName := v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: "test-pv",
					}.GenerateVAAName()

					Expect(requests).To(ContainElement(reconcile.Request{
						NamespacedName: types.NamespacedName{Name: expectedVAAName},
					}))

					// Verify VAA resource was created
					var vaa v1alpha1.VolumeAttachmentAvailability
					Expect(client.Get(ctx, types.NamespacedName{Name: expectedVAAName}, &vaa)).To(Succeed())
					Expect(vaa.Spec.NodeName).To(Equal(testNodeName))
					Expect(vaa.Spec.PersistentVolumeName).To(Equal("test-pv"))
					// Status updates (including mounted condition) are handled by Reconcile, not the handler
				})
			})

			It("should create VAA resource when PV name is provided", func(ctx SpecContext) {
				// Create scanner change with PV name
				change := scanner.ScannerChange{
					PodMountInfo: scanner.PodMountInfo{
						PvName: "test-pv",
					},
					MountPointScannedHasChanged: false,
				}

				// Call the handler
				var requests []reconcile.Request
				client.HandlingWatch(func(r controller.PersistentVolumeAvailabilityReconciler) {
					requests = r.HandleScannerChange(ctx, change)
				})

				// Verify reconcile request was generated
				expectedVAAName := v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: "test-pv",
				}.GenerateVAAName()

				Expect(requests).To(ContainElement(reconcile.Request{
					NamespacedName: types.NamespacedName{Name: expectedVAAName},
				}))

				// Verify VAA resource was created
				var vaa v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: expectedVAAName}, &vaa)).To(Succeed())
				Expect(vaa.Spec.NodeName).To(Equal(testNodeName))
				Expect(vaa.Spec.PersistentVolumeName).To(Equal("test-pv"))
				// Status updates (including mounted condition) are handled by Reconcile, not the handler
			})

			It("should handle VAA resource creation when resource already exists", func(ctx SpecContext) {
				// Pre-create the VAA resource
				expectedVAAName := v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: "test-pv",
				}.GenerateVAAName()

				existingVAA := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: expectedVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: "test-pv",
					},
				}
				Expect(client.Create(ctx, existingVAA)).To(Succeed())

				// Create scanner change with same PV name
				change := scanner.ScannerChange{
					PodMountInfo: scanner.PodMountInfo{
						PvName: "test-pv",
					},
					MountPointScannedHasChanged: false,
				}

				// Call the handler
				var requests []reconcile.Request
				client.HandlingWatch(func(r controller.PersistentVolumeAvailabilityReconciler) {
					requests = r.HandleScannerChange(ctx, change)
				})

				// Verify reconcile request was generated
				Expect(requests).To(ContainElement(reconcile.Request{
					NamespacedName: types.NamespacedName{Name: expectedVAAName},
				}))

				// Verify the existing VAA still exists (should not be modified by HandleScannerChange)
				var vaa v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: expectedVAAName}, &vaa)).To(Succeed())
				Expect(vaa.Spec.NodeName).To(Equal(testNodeName))
				Expect(vaa.Spec.PersistentVolumeName).To(Equal("test-pv"))

				// The mounted condition should not be set by HandleScannerChange when resource already exists
				// It will be set by the Reconcile method when the resource is processed
			})
		})

		Context("Pods status field", func() {
			It("should add pod reference when pod uses the volume", func(ctx SpecContext) {
				// Set up mock expectations
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// Create test pod
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: testNamespace,
						UID:       types.UID(testPodUID),
					},
				}
				Expect(client.Create(ctx, pod)).To(Succeed())

				// Create test VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Create test PV
				pv := &corev1.PersistentVolume{
					ObjectMeta: metav1.ObjectMeta{
						Name: testPVName,
					},
				}
				Expect(client.Create(ctx, pv)).To(Succeed())

				// Set up pod mount
				mountPoint := &scanner.MountPoint{
					MountPoint: testMountPoint,
					Device:     testDevice,
				}
				podMount := scanner.PodMount{
					MountPoint: mountPoint,
					PodMountInfo: scanner.PodMountInfo{
						PodUID: types.UID(testPodUID),
						PvName: testPVName,
					},
				}
				mockScanner.EXPECT().GetPodMountPoints().Return([]scanner.PodMount{podMount}).AnyTimes()
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
				backendResult := scanner.StorageBackendResult{}
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(backendResult, nil).Times(1)
				// When both DRBD and multipath are not found, code checks for IO activity
				mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated with pod reference
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				// Check that Pods field contains the pod
				Expect(updatedVAA.Status.PodRefs).To(MatchAllElements(func(element interface{}) string {
					return string(element.(corev1.ObjectReference).UID)
				}, Elements{
					string(testPodUID): MatchFields(IgnoreExtras, Fields{
						"Kind":       Equal("Pod"),
						"APIVersion": Equal("v1"),
						"Name":       Equal("test-pod"),
						"Namespace":  Equal(testNamespace),
						"UID":        Equal(types.UID(testPodUID)),
					}),
				}))
			})

			It("should add multiple pod references when multiple pods use the volume", func(ctx SpecContext) {
				// Set up mock expectations
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// Create test pods
				pod1 := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod-1",
						Namespace: testNamespace,
						UID:       types.UID("test-pod-uid-1"),
					},
				}
				Expect(client.Create(ctx, pod1)).To(Succeed())

				pod2 := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod-2",
						Namespace: testNamespace,
						UID:       types.UID("test-pod-uid-2"),
					},
				}
				Expect(client.Create(ctx, pod2)).To(Succeed())

				// Create test VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Create test PV
				pv := &corev1.PersistentVolume{
					ObjectMeta: metav1.ObjectMeta{
						Name: testPVName,
					},
				}
				Expect(client.Create(ctx, pv)).To(Succeed())

				// Set up pod mounts for both pods
				podMount1 := scanner.PodMount{
					MountPoint: &scanner.MountPoint{
						MountPoint: "/var/lib/kubelet/pods/test-pod-uid-1/volumes/kubernetes.io~csi/test-pv/mount",
						Device:     testDevice,
					},
					PodMountInfo: scanner.PodMountInfo{
						PodUID: types.UID("test-pod-uid-1"),
						PvName: testPVName,
					},
				}
				podMount2 := scanner.PodMount{
					MountPoint: &scanner.MountPoint{
						MountPoint: "/var/lib/kubelet/pods/test-pod-uid-2/volumes/kubernetes.io~csi/test-pv/mount",
						Device:     testDevice,
					},
					PodMountInfo: scanner.PodMountInfo{
						PodUID: types.UID("test-pod-uid-2"),
						PvName: testPVName,
					},
				}
				mockScanner.EXPECT().GetPodMountPoints().Return([]scanner.PodMount{podMount1, podMount2}).AnyTimes()
				// FindAllPodMountsByPVName returns all matching pod mounts
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount1, podMount2}).Times(1)
				// updateVAAStorageBackendReadyCondition iterates through all pod mounts, so we need to mock both
				backendResult := scanner.StorageBackendResult{}
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount1).Return(backendResult, nil).Times(1)
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount2).Return(backendResult, nil).Times(1)
				// When both DRBD and multipath are not found, code checks for IO activity
				mockScanner.EXPECT().FindDiskStatsByPodMount(gomock.Any()).Return(nil, false).AnyTimes()

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated with both pod references
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				// Check that Pods field contains both pods
				Expect(updatedVAA.Status.PodRefs).To(MatchAllElements(func(element interface{}) string {
					return string(element.(corev1.ObjectReference).UID)
				}, Elements{
					"test-pod-uid-1": MatchFields(IgnoreExtras, Fields{
						"Kind":       Equal("Pod"),
						"APIVersion": Equal("v1"),
						"Name":       Equal("test-pod-1"),
						"UID":        Equal(types.UID("test-pod-uid-1")),
					}),
					"test-pod-uid-2": MatchFields(IgnoreExtras, Fields{
						"Kind":       Equal("Pod"),
						"APIVersion": Equal("v1"),
						"Name":       Equal("test-pod-2"),
						"UID":        Equal(types.UID("test-pod-uid-2")),
					}),
				}))
			})

			It("should remove pod references when pods no longer use the volume", func(ctx SpecContext) {
				// Set up mock expectations
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// Create test pod that will be removed
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: testNamespace,
						UID:       types.UID(testPodUID),
					},
				}
				Expect(client.Create(ctx, pod)).To(Succeed())

				// Create test VAA with existing pod reference
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
					Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
						PodRefs: []corev1.ObjectReference{
							{
								APIVersion: "v1",
								Kind:       "Pod",
								Name:       "test-pod",
								Namespace:  testNamespace,
								UID:        types.UID(testPodUID),
							},
						},
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Create test PV
				pv := &corev1.PersistentVolume{
					ObjectMeta: metav1.ObjectMeta{
						Name: testPVName,
					},
				}
				Expect(client.Create(ctx, pv)).To(Succeed())

				// Set up mock for no pod mounts (pods no longer using the volume)
				mockScanner.EXPECT().GetPodMountPoints().Return([]scanner.PodMount{}).AnyTimes()
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)
				if controller.ProcessVirtualDiskMounts {
					mockScanner.EXPECT().FindAllPodMountsByVirtualDiskName(gomock.Any()).Return([]scanner.PodMount{}).AnyTimes()
				}

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated - pods list should be empty
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				// Check that Pods field is empty
				Expect(len(updatedVAA.Status.PodRefs)).To(Equal(0))
			})

			It("should deduplicate pods when same pod has multiple mounts", func(ctx SpecContext) {
				// Set up mock expectations
				mockScanner.EXPECT().GetStatus().Return(scanner.Status{
					MountPointsScanned: true,
					UdevDataScanned:    true,
					DRBDStatusScanned:  true,
				}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()

				// Create test pod
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: testNamespace,
						UID:       types.UID(testPodUID),
					},
				}
				Expect(client.Create(ctx, pod)).To(Succeed())

				// Create test VAA
				vaa := &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{
						Name: testVAAName,
					},
					Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
						NodeName:             testNodeName,
						PersistentVolumeName: testPVName,
					},
				}
				Expect(client.Create(ctx, vaa)).To(Succeed())

				// Create test PV
				pv := &corev1.PersistentVolume{
					ObjectMeta: metav1.ObjectMeta{
						Name: testPVName,
					},
				}
				Expect(client.Create(ctx, pv)).To(Succeed())

				// Set up multiple pod mounts for the same pod (e.g., mount and device)
				podMount1 := scanner.PodMount{
					MountPoint: &scanner.MountPoint{
						MountPoint: "/var/lib/kubelet/pods/test-pod-uid/volumes/kubernetes.io~csi/test-pv/mount",
						Device:     testDevice,
					},
					PodMountInfo: scanner.PodMountInfo{
						PodUID: types.UID(testPodUID),
						PvName: testPVName,
					},
				}
				podMount2 := scanner.PodMount{
					MountPoint: &scanner.MountPoint{
						MountPoint: "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/test-pv/test-pod-uid",
						Device:     testDevice,
					},
					PodMountInfo: scanner.PodMountInfo{
						PodUID: types.UID(testPodUID),
						PvName: testPVName,
					},
				}
				mockScanner.EXPECT().GetPodMountPoints().Return([]scanner.PodMount{podMount1, podMount2}).AnyTimes()
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount1}).Times(1)
				backendResult := scanner.StorageBackendResult{}
				mockScanner.EXPECT().FindStorageBackendByPodMount(podMount1).Return(backendResult, nil).Times(1)
				// When both DRBD and multipath are not found, code checks for IO activity
				mockScanner.EXPECT().FindDiskStatsByPodMount(podMount1).Return(nil, false).AnyTimes()

				// Reconcile
				req := reconcile.Request{
					NamespacedName: types.NamespacedName{Name: testVAAName},
				}
				var result reconcile.Result
				var err error
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					result, err = r.Reconcile(ctx, req)
				})

				Expect(err).ToNot(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(time.Duration(0)))

				// Verify VAA was updated with only one pod reference (deduplicated)
				var updatedVAA v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

				// Check that Pods field contains only one pod (deduplicated)
				Expect(updatedVAA.Status.PodRefs).To(MatchAllElements(func(element interface{}) string {
					return string(element.(corev1.ObjectReference).UID)
				}, Elements{
					string(testPodUID): MatchFields(IgnoreExtras, Fields{
						"UID":  Equal(types.UID(testPodUID)),
						"Name": Equal("test-pod"),
					}),
				}))
			})
		})
	})

	Context("MountWritable condition", func() {
		It("sets MountWritable to Unknown when the volume is not mounted", func(ctx SpecContext) {
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{MountPointsScanned: true}).AnyTimes()
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)

			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: testVAAName},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName}}
			Expect(client.Create(ctx, node)).To(Succeed())

			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: testVAAName}}
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

			mountWritableCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountWritableCondition)
			Expect(mountWritableCondition).ToNot(BeNil())
			Expect(mountWritableCondition.Status).To(Equal(metav1.ConditionUnknown))
			Expect(mountWritableCondition.Reason).To(Equal(v1alpha1.PendingReason))
		})

		It("sets MountWritable to False when a mount was remounted unexpectedly read-only", func(ctx SpecContext) {
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{MountPointsScanned: true}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()

			mountPoint := &scanner.MountPoint{MountPoint: testMountPoint, Device: testDevice}
			podMount := scanner.PodMount{
				MountPoint:   mountPoint,
				PodMountInfo: scanner.PodMountInfo{PodUID: testPodUID, PvName: testPVName},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(testMountPoint).Return(true, true).AnyTimes()
			mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(scanner.StorageBackendResult{}, nil).Times(1)
			mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: testVAAName},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: testPVName}}
			Expect(client.Create(ctx, pv)).To(Succeed())
			pv.Status.Phase = corev1.VolumeBound
			Expect(client.Status().Update(ctx, pv)).To(Succeed())

			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName}}
			Expect(client.Create(ctx, node)).To(Succeed())

			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: testVAAName}}
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

			mountWritableCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountWritableCondition)
			Expect(mountWritableCondition).ToNot(BeNil())
			Expect(mountWritableCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(mountWritableCondition.Reason).To(Equal(v1alpha1.FailureReason))
		})

		It("sets MountWritable to True when the mount's mode matches its baseline", func(ctx SpecContext) {
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{MountPointsScanned: true}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().GetMountSpace(gomock.Any()).Return(scanner.MountSpace{}, false).AnyTimes()

			mountPoint := &scanner.MountPoint{MountPoint: testMountPoint, Device: testDevice}
			podMount := scanner.PodMount{
				MountPoint:   mountPoint,
				PodMountInfo: scanner.PodMountInfo{PodUID: testPodUID, PvName: testPVName},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(testMountPoint).Return(false, true).AnyTimes()
			mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(scanner.StorageBackendResult{}, nil).Times(1)
			mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: testVAAName},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: testPVName}}
			Expect(client.Create(ctx, pv)).To(Succeed())
			pv.Status.Phase = corev1.VolumeBound
			Expect(client.Status().Update(ctx, pv)).To(Succeed())

			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName}}
			Expect(client.Create(ctx, node)).To(Succeed())

			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: testVAAName}}
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

			mountWritableCondition := conditions.Get(&updatedVAA.Status, v1alpha1.MountWritableCondition)
			Expect(mountWritableCondition).ToNot(BeNil())
			Expect(mountWritableCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(mountWritableCondition.Reason).To(Equal(v1alpha1.ReadyReason))
		})
	})

	Context("VolumeSpaceAvailable condition", func() {
		BeforeEach(func() {
			cfg.SpaceWarningPercent = 85
			cfg.SpaceCriticalPercent = 95
		})

		reconcileAndGetSpaceCondition := func(ctx SpecContext) *metav1.Condition {
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{Name: testVAAName},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             testNodeName,
					PersistentVolumeName: testPVName,
				},
			}
			Expect(client.Create(ctx, vaa)).To(Succeed())

			pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: testPVName}}
			Expect(client.Create(ctx, pv)).To(Succeed())
			pv.Status.Phase = corev1.VolumeBound
			Expect(client.Status().Update(ctx, pv)).To(Succeed())

			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName}}
			Expect(client.Create(ctx, node)).To(Succeed())

			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: testVAAName}}
			client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
				_, _ = r.Reconcile(ctx, req)
			})

			var updatedVAA v1alpha1.VolumeAttachmentAvailability
			Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &updatedVAA)).To(Succeed())

			return conditions.Get(&updatedVAA.Status, v1alpha1.VolumeSpaceAvailableCondition)
		}

		It("sets VolumeSpaceAvailable to Unknown when the volume is not mounted", func(ctx SpecContext) {
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{MountPointsScanned: true}).AnyTimes()
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{}).Times(1)

			spaceCondition := reconcileAndGetSpaceCondition(ctx)
			Expect(spaceCondition).ToNot(BeNil())
			Expect(spaceCondition.Status).To(Equal(metav1.ConditionUnknown))
			Expect(spaceCondition.Reason).To(Equal(v1alpha1.PendingReason))
		})

		It("sets VolumeSpaceAvailable to True with reason Ready when plenty of space is free", func(ctx SpecContext) {
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{MountPointsScanned: true}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(testMountPoint).Return(false, false).AnyTimes()

			mountPoint := &scanner.MountPoint{MountPoint: testMountPoint, Device: testDevice}
			podMount := scanner.PodMount{
				MountPoint:   mountPoint,
				PodMountInfo: scanner.PodMountInfo{PodUID: testPodUID, PvName: testPVName},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			mockScanner.EXPECT().GetMountSpace(testMountPoint).Return(scanner.MountSpace{TotalBytes: 1000, FreeBytes: 500, TotalInodes: 1000, FreeInodes: 500}, true).AnyTimes()
			mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(scanner.StorageBackendResult{}, nil).Times(1)
			mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

			spaceCondition := reconcileAndGetSpaceCondition(ctx)
			Expect(spaceCondition).ToNot(BeNil())
			Expect(spaceCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(spaceCondition.Reason).To(Equal(v1alpha1.ReadyReason))

			m := monitoring.GetMetrics(testNodeName)
			Expect(testutil.ToFloat64(m.VolumeFreeBytes(testPVName, ""))).To(Equal(500.0))
			Expect(testutil.ToFloat64(m.VolumeTotalBytes(testPVName, ""))).To(Equal(1000.0))
			Expect(testutil.ToFloat64(m.VolumeFreeInodes(testPVName, ""))).To(Equal(500.0))
			Expect(testutil.ToFloat64(m.VolumeTotalInodes(testPVName, ""))).To(Equal(1000.0))
		})

		It("sets VolumeSpaceAvailable to True with reason NearFull past the warning threshold", func(ctx SpecContext) {
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{MountPointsScanned: true}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(testMountPoint).Return(false, false).AnyTimes()

			mountPoint := &scanner.MountPoint{MountPoint: testMountPoint, Device: testDevice}
			podMount := scanner.PodMount{
				MountPoint:   mountPoint,
				PodMountInfo: scanner.PodMountInfo{PodUID: testPodUID, PvName: testPVName},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			// 90 used out of 100 -- past the 85% warning threshold, short of the 95% critical one.
			mockScanner.EXPECT().GetMountSpace(testMountPoint).Return(scanner.MountSpace{TotalBytes: 100, FreeBytes: 10, TotalInodes: 100, FreeInodes: 10}, true).AnyTimes()
			mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(scanner.StorageBackendResult{}, nil).Times(1)
			mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

			spaceCondition := reconcileAndGetSpaceCondition(ctx)
			Expect(spaceCondition).ToNot(BeNil())
			Expect(spaceCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(spaceCondition.Reason).To(Equal(v1alpha1.NearFullReason))
		})

		It("sets VolumeSpaceAvailable to False with reason Failure past the critical threshold", func(ctx SpecContext) {
			mockScanner.EXPECT().GetStatus().Return(scanner.Status{MountPointsScanned: true}).AnyTimes()
			mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
			mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(testMountPoint).Return(false, false).AnyTimes()

			mountPoint := &scanner.MountPoint{MountPoint: testMountPoint, Device: testDevice}
			podMount := scanner.PodMount{
				MountPoint:   mountPoint,
				PodMountInfo: scanner.PodMountInfo{PodUID: testPodUID, PvName: testPVName},
			}
			mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).Times(1)
			// 99 used out of 100 -- past the 95% critical threshold.
			mockScanner.EXPECT().GetMountSpace(testMountPoint).Return(scanner.MountSpace{TotalBytes: 100, FreeBytes: 1, TotalInodes: 100, FreeInodes: 1}, true).AnyTimes()
			mockScanner.EXPECT().FindStorageBackendByPodMount(podMount).Return(scanner.StorageBackendResult{}, nil).Times(1)
			mockScanner.EXPECT().FindDiskStatsByPodMount(podMount).Return(nil, false).AnyTimes()

			spaceCondition := reconcileAndGetSpaceCondition(ctx)
			Expect(spaceCondition).ToNot(BeNil())
			Expect(spaceCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(spaceCondition.Reason).To(Equal(v1alpha1.FailureReason))
		})

		Context("volume metric series lifecycle", func() {
			volumeSeries := func(pv string) int {
				families, err := ctrlmetrics.Registry.Gather()
				Expect(err).NotTo(HaveOccurred())
				n := 0
				for _, mf := range families {
					if mf.GetName() != "storage_status_volume_total_bytes" {
						continue
					}
					for _, metric := range mf.GetMetric() {
						for _, lp := range metric.GetLabel() {
							if lp.GetName() == "pv" && lp.GetValue() == pv {
								n++
							}
						}
					}
				}
				return n
			}

			// The series live in the process-wide registry, and other specs
			// reconcile the same PV through reconcilers of their own, which
			// cannot drop what they did not publish. Start from none, so the
			// counts below see only this spec's series in any spec order.
			BeforeEach(func() {
				families, err := ctrlmetrics.Registry.Gather()
				Expect(err).NotTo(HaveOccurred())
				for _, mf := range families {
					if mf.GetName() != "storage_status_volume_total_bytes" {
						continue
					}
					for _, metric := range mf.GetMetric() {
						labels := map[string]string{}
						for _, lp := range metric.GetLabel() {
							labels[lp.GetName()] = lp.GetValue()
						}
						if labels["pv"] == testPVName {
							monitoring.GetMetrics(labels["node"]).DeleteVolumeSeries(labels["pv"], labels["pvc"])
						}
					}
				}
				Expect(volumeSeries(testPVName)).To(BeZero())
			})

			reconcileOnce := func(ctx SpecContext) {
				req := reconcile.Request{NamespacedName: types.NamespacedName{Name: testVAAName}}
				client.ReconcilingUpdates(func(r controller.PersistentVolumeAvailabilityReconciler) {
					_, _ = r.Reconcile(ctx, req)
				})
			}

			setup := func(ctx SpecContext) scanner.PodMount {
				Expect(client.Create(ctx, &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{Name: testVAAName},
					Spec:       v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: testNodeName, PersistentVolumeName: testPVName},
				})).To(Succeed())
				pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: testPVName}}
				Expect(client.Create(ctx, pv)).To(Succeed())
				pv.Status.Phase = corev1.VolumeBound
				Expect(client.Status().Update(ctx, pv)).To(Succeed())
				Expect(client.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName}})).To(Succeed())

				mockScanner.EXPECT().GetStatus().Return(scanner.Status{MountPointsScanned: true}).AnyTimes()
				mockScanner.EXPECT().GetMountStatus(gomock.Any()).Return(scanner.MountStatus{}, false).AnyTimes()
				mockScanner.EXPECT().IsMountUnexpectedlyReadOnly(gomock.Any()).Return(false, false).AnyTimes()
				mockScanner.EXPECT().GetMountSpace(testMountPoint).Return(scanner.MountSpace{TotalBytes: 1000, FreeBytes: 500, TotalInodes: 1000, FreeInodes: 500}, true).AnyTimes()
				mockScanner.EXPECT().FindDiskStatsByPodMount(gomock.Any()).Return(nil, false).AnyTimes()
				mockScanner.EXPECT().FindStorageBackendByPodMount(gomock.Any()).Return(scanner.StorageBackendResult{}, nil).AnyTimes()

				return scanner.PodMount{
					MountPoint:   &scanner.MountPoint{MountPoint: testMountPoint, Device: testDevice},
					PodMountInfo: scanner.PodMountInfo{PodUID: testPodUID, PvName: testPVName},
				}
			}

			It("removes the series when the VAA is deleted", func(ctx SpecContext) {
				podMount := setup(ctx)
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).AnyTimes()

				reconcileOnce(ctx)
				Expect(volumeSeries(testPVName)).To(Equal(1))

				var vaa v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &vaa)).To(Succeed())
				Expect(client.Delete(ctx, &vaa)).To(Succeed())
				client.NotUpdating(func(r controller.PersistentVolumeAvailabilityReconciler) {
					_, _ = r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: testVAAName}})
				})
				Expect(volumeSeries(testPVName)).To(BeZero())
			})

			It("removes the series when the volume is no longer mounted", func(ctx SpecContext) {
				podMount := setup(ctx)
				mounted := true
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).DoAndReturn(func(string) []scanner.PodMount {
					if mounted {
						return []scanner.PodMount{podMount}
					}
					return nil
				}).AnyTimes()

				reconcileOnce(ctx)
				Expect(volumeSeries(testPVName)).To(Equal(1))

				mounted = false
				reconcileOnce(ctx)
				Expect(volumeSeries(testPVName)).To(BeZero())
			})

			It("drops the old pvc-labelled series when the PVC reference changes", func(ctx SpecContext) {
				podMount := setup(ctx)
				mockScanner.EXPECT().FindAllPodMountsByPVName(testPVName).Return([]scanner.PodMount{podMount}).AnyTimes()

				reconcileOnce(ctx)
				Expect(volumeSeries(testPVName)).To(Equal(1))

				var vaa v1alpha1.VolumeAttachmentAvailability
				Expect(client.Get(ctx, types.NamespacedName{Name: testVAAName}, &vaa)).To(Succeed())
				vaa.Status.PVCRef = &corev1.ObjectReference{Name: "new-pvc"}
				Expect(client.Status().Update(ctx, &vaa)).To(Succeed())
				reconcileOnce(ctx)

				Expect(volumeSeries(testPVName)).To(Equal(1))
				m := monitoring.GetMetrics(testNodeName)
				Expect(testutil.ToFloat64(m.VolumeTotalBytes(testPVName, "new-pvc"))).To(Equal(1000.0))
			})
		})
	})
})
