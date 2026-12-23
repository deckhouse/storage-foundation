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

package controllers

import (
	"context"
	"fmt"
	"time"

	deckhousev1alpha1 "github.com/deckhouse/deckhouse/deckhouse-controller/pkg/apis/deckhouse.io/v1alpha1"
	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	storagev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/controller/pkg/config"
)

// TestVolumeRestoreRequest is part of the unified test suite
// All controller tests are run together via TestControllers to avoid Ginkgo "Rerunning Suite" error

// staleVolumeListClient is a cache that has not received any PersistentVolume yet.
type staleVolumeListClient struct {
	client.Client
}

func (c staleVolumeListClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*corev1.PersistentVolumeList); ok {
		return nil
	}
	return c.Client.List(ctx, list, opts...)
}

var _ = Describe("VolumeRestoreRequest", func() {
	var (
		ctx    context.Context
		client client.Client
		ctrl   *VolumeRestoreRequestController
		scheme *runtime.Scheme
		cfg    *config.Options
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme = runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(storagev1.AddToScheme(scheme)).To(Succeed())
		Expect(storagev1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(snapshotv1.AddToScheme(scheme)).To(Succeed())
		Expect(deckhousev1alpha1.AddToScheme(scheme)).To(Succeed())

		cfg = &config.Options{}

		client = fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(&snapshotv1.VolumeSnapshotContent{}).
			WithStatusSubresource(&storagev1alpha1.VolumeRestoreRequest{}).
			WithStatusSubresource(&corev1.PersistentVolumeClaim{}).
			Build()

		ctrl = &VolumeRestoreRequestController{
			Client:    client,
			APIReader: client, // Use same client for tests
			Scheme:    scheme,
			Config:    cfg,
		}
	})

	// Helper function to get condition by type
	getCondition := func(conditions []metav1.Condition, conditionType string) *metav1.Condition {
		for i := range conditions {
			if conditions[i].Type == conditionType {
				return &conditions[i]
			}
		}
		return nil
	}

	// Helper to create VSC with ReadyToUse=true
	createReadyVSC := func(name string) *snapshotv1.VolumeSnapshotContent {
		vsc := &snapshotv1.VolumeSnapshotContent{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				UID:  types.UID(fmt.Sprintf("vsc-uid-%s", name)),
			},
			Spec: snapshotv1.VolumeSnapshotContentSpec{
				Driver: "test-driver",
				Source: snapshotv1.VolumeSnapshotContentSource{
					VolumeHandle: ptr.To("test-volume-handle"),
				},
				VolumeSnapshotRef: corev1.ObjectReference{Namespace: "default", Name: name},
			},
			Status: &snapshotv1.VolumeSnapshotContentStatus{
				ReadyToUse: ptr.To(true),
			},
		}
		Expect(client.Create(ctx, vsc)).To(Succeed())
		return vsc
	}

	// Helper to create PV
	createPV := func(name string) *corev1.PersistentVolume {
		pv := &corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				UID:  types.UID(fmt.Sprintf("pv-uid-%s", name)),
			},
			Spec: corev1.PersistentVolumeSpec{
				PersistentVolumeSource: corev1.PersistentVolumeSource{
					CSI: &corev1.CSIPersistentVolumeSource{
						Driver:       "test-driver",
						VolumeHandle: "test-volume-handle",
					},
				},
				ClaimRef: &corev1.ObjectReference{Namespace: "default", Name: name},
			},
		}
		Expect(client.Create(ctx, pv)).To(Succeed())
		return pv
	}

	// Helper to create Bound PVC (simulating external-provisioner)
	createBoundPVC := func(namespace, name string) *corev1.PersistentVolumeClaim {
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
				UID:       types.UID(fmt.Sprintf("pvc-uid-%s", name)),
			},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			},
			Status: corev1.PersistentVolumeClaimStatus{
				Phase: corev1.ClaimBound,
			},
		}
		Expect(client.Create(ctx, pvc)).To(Succeed())
		return pvc
	}

	// Helper to create Pending PVC
	createPendingPVC := func(namespace, name string) *corev1.PersistentVolumeClaim {
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
				UID:       types.UID(fmt.Sprintf("pvc-uid-%s", name)),
			},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			},
			Status: corev1.PersistentVolumeClaimStatus{
				Phase: corev1.ClaimPending,
			},
		}
		Expect(client.Create(ctx, pvc)).To(Succeed())
		return pvc
	}

	// Helper to verify no VolumeSnapshot objects exist
	verifyNoVolumeSnapshots := func() {
		vsList := &snapshotv1.VolumeSnapshotList{}
		Expect(client.List(ctx, vsList)).To(Succeed())
		Expect(vsList.Items).To(BeEmpty(), "No VolumeSnapshot objects should exist")
	}

	// Helper to verify no PV/PVC created by controller
	// This is a critical architectural invariant: VRR controller MUST NOT create PVC
	verifyNoPVCCreatedByController := func(namespace, name string) {
		pvc := &corev1.PersistentVolumeClaim{}
		err := client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, pvc)
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "PVC should not exist until created by external-provisioner")
	}

	// reconcileUntilObjectKeeperReady handles fake client workaround for ObjectKeeper UID
	// In real apiserver, UID is always populated immediately after Create.
	// Fake client may not populate UID, so we need to set it manually and reconcile again.
	// This helper encapsulates this test-specific workaround so tests don't need to know
	// about controller internals.
	reconcileUntilObjectKeeperReady := func(req reconcile.Request, vrrUID types.UID) (reconcile.Result, error) {
		for i := 0; i < 3; i++ {
			result, err := ctrl.Reconcile(ctx, req)
			if err != nil {
				return result, err
			}
			// If RequeueAfter is set (due to empty UID), ObjectKeeper was created but UID not populated by fake client
			if result.RequeueAfter > 0 && result.RequeueAfter == time.Second {
				retainerName := NamePrefixRetainerPVC + string(vrrUID)
				objectKeeper := &deckhousev1alpha1.ObjectKeeper{}
				if err := client.Get(ctx, types.NamespacedName{Name: retainerName}, objectKeeper); err != nil {
					return result, err
				}
				if objectKeeper.UID == "" {
					// Set UID manually to simulate apiserver behavior
					objectKeeper.UID = types.UID("ok-uid-" + string(vrrUID))
					if err := client.Update(ctx, objectKeeper); err != nil {
						return result, err
					}
					// Continue loop to reconcile again
					continue
				}
			}
			// ObjectKeeper is ready (either existed already or UID is now populated)
			return result, nil
		}
		// Fallback: return last result even if ObjectKeeper UID still not set
		// This should not happen in practice, but prevents infinite loop
		result, err := ctrl.Reconcile(ctx, req)
		return result, err
	}

	Describe("Restore from VolumeSnapshotContent - Happy Path", func() {
		It("should finalize VRR when PVC becomes Bound", func() {
			// Given: VSC exists and is ReadyToUse
			createReadyVSC("test-vsc")

			// Given: VRR exists
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr",
					Namespace: "default",
					UID:       types.UID("vrr-uid-123"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Reconcile called (PVC doesn't exist yet)
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr", Namespace: "default"}}
			result, err := reconcileUntilObjectKeeperReady(req, vrr.UID)
			Expect(err).ToNot(HaveOccurred())
			// Should requeue to wait for PVC (polling interval)
			Expect(result.RequeueAfter).To(BeNumerically(">", 0), "Should requeue when PVC not found")

			// Verify ObjectKeeper created
			retainerName := NamePrefixRetainerPVC + string(vrr.UID)
			objectKeeper := &deckhousev1alpha1.ObjectKeeper{}
			Expect(client.Get(ctx, types.NamespacedName{Name: retainerName}, objectKeeper)).To(Succeed())
			Expect(objectKeeper.Spec.Mode).To(Equal("FollowObject"))
			Expect(objectKeeper.Spec.FollowObjectRef.UID).To(Equal(string(vrr.UID)))

			// When: Test creates PVC (simulating external-provisioner)
			createBoundPVC("default", "restored-pvc")

			// When: Reconcile called again
			result, err = ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
			Expect(result.RequeueAfter).To(BeZero())

			// Then: VRR finalized
			finalVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr", Namespace: "default"}, finalVRR)).To(Succeed())

			readyCondition := getCondition(finalVRR.Status.Conditions, storagev1alpha1.ConditionTypeReady)
			Expect(readyCondition).ToNot(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCondition.Reason).To(Equal(storagev1alpha1.ConditionReasonCompleted))
			Expect(finalVRR.Status.CompletionTimestamp).ToNot(BeNil())
			Expect(finalVRR.Status.PvcRef).ToNot(BeNil())
			Expect(finalVRR.Status.PvcRef.Kind).To(Equal(KindPersistentVolumeClaim))
			Expect(finalVRR.Status.PvcRef.Name).To(Equal("restored-pvc"))
			Expect(finalVRR.Status.PvcRef.Namespace).To(Equal("default"))
			Expect(finalVRR.Status.PvcRef.UID).To(Equal("pvc-uid-restored-pvc"))

			// Then: No VolumeSnapshot objects created
			verifyNoVolumeSnapshots()

			// Then: Terminal VRR not reconciled again
			result, err = ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
			Expect(result.RequeueAfter).To(BeZero())

			// Verify status unchanged
			unchangedVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr", Namespace: "default"}, unchangedVRR)).To(Succeed())
			Expect(unchangedVRR.Status.CompletionTimestamp).To(Equal(finalVRR.Status.CompletionTimestamp))
		})
	})

	Describe("Restore into a StorageClass that does not exist", func() {
		const className = "gone"

		reconcileRequest := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-sc", Namespace: "default"}}

		createVRR := func(sourceKind string) *storagev1alpha1.VolumeRestoreRequest {
			if sourceKind == SourceKindPersistentVolume {
				createPV("test-source")
			} else {
				createReadyVSC("test-source")
			}
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{Name: "test-vrr-sc", Namespace: "default", UID: types.UID("vrr-uid-sc")},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{Kind: sourceKind, Name: "test-source"},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-sc"},
						PersistentVolumeClaimSpec:             storagev1alpha1.PersistentVolumeClaimSpec{StorageClassName: ptr.To(className)},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())
			return vrr
		}

		createClass := func() *storagev1.StorageClass {
			sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: className}, Provisioner: "test-driver"}
			Expect(client.Create(ctx, sc)).To(Succeed())
			return sc
		}

		readStatus := func() storagev1alpha1.VolumeRestoreRequestStatus {
			vrr := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, reconcileRequest.NamespacedName, vrr)).To(Succeed())
			return vrr.Status
		}

		expireGrace := func() {
			vrr := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, reconcileRequest.NamespacedName, vrr)).To(Succeed())
			ready := getCondition(vrr.Status.Conditions, storagev1alpha1.ConditionTypeReady)
			Expect(ready).NotTo(BeNil())
			ready.LastTransitionTime = metav1.NewTime(time.Now().Add(-storageClassMissingGrace - time.Second))
			Expect(client.Status().Update(ctx, vrr)).To(Succeed())
		}

		for _, sourceKind := range []string{SourceKindVolumeSnapshotContent, SourceKindPersistentVolume} {
			It("should wait for the class first and then fail the request, source "+sourceKind, func() {
				vrr := createVRR(sourceKind)

				result, err := reconcileUntilObjectKeeperReady(reconcileRequest, vrr.UID)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(restorePollInterval))
				status := readStatus()
				ready := getCondition(status.Conditions, storagev1alpha1.ConditionTypeReady)
				Expect(ready).NotTo(BeNil())
				Expect(ready.Status).To(Equal(metav1.ConditionUnknown))
				Expect(ready.Reason).To(Equal(storagev1alpha1.ConditionReasonStorageClassNotFound))
				Expect(status.CompletionTimestamp).To(BeNil())

				expireGrace()
				result, err = ctrl.Reconcile(ctx, reconcileRequest)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(BeZero())
				status = readStatus()
				ready = getCondition(status.Conditions, storagev1alpha1.ConditionTypeReady)
				Expect(ready.Status).To(Equal(metav1.ConditionFalse))
				Expect(ready.Reason).To(Equal(storagev1alpha1.ConditionReasonStorageClassNotFound))
				Expect(ready.Message).To(ContainSubstring(className))
				Expect(status.CompletionTimestamp).NotTo(BeNil())
			})
		}

		It("should go on when the class appears, and start the wait anew when it disappears again", func() {
			vrr := createVRR(SourceKindVolumeSnapshotContent)
			_, err := reconcileUntilObjectKeeperReady(reconcileRequest, vrr.UID)
			Expect(err).NotTo(HaveOccurred())
			expireGrace()

			sc := createClass()
			result, err := ctrl.Reconcile(ctx, reconcileRequest)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(restorePollInterval))
			Expect(getCondition(readStatus().Conditions, storagev1alpha1.ConditionTypeReady)).To(BeNil())
			Expect(getCondition(readStatus().Conditions, storagev1alpha1.ConditionTypeSourceVerified)).NotTo(BeNil())

			Expect(client.Delete(ctx, sc)).To(Succeed())
			result, err = ctrl.Reconcile(ctx, reconcileRequest)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(restorePollInterval))
			Expect(getCondition(readStatus().Conditions, storagev1alpha1.ConditionTypeReady).Status).To(Equal(metav1.ConditionUnknown))
		})

		It("should not fail the request once the provisioner has created the volume", func() {
			vrr := createVRR(SourceKindVolumeSnapshotContent)
			_, err := reconcileUntilObjectKeeperReady(reconcileRequest, vrr.UID)
			Expect(err).NotTo(HaveOccurred())
			expireGrace()

			pv := createPV("restored-volume")
			pv.Spec.ClaimRef = &corev1.ObjectReference{Namespace: "default", Name: "restored-pvc-sc"}
			Expect(client.Update(ctx, pv)).To(Succeed())
			result, err := ctrl.Reconcile(ctx, reconcileRequest)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(restorePollInterval))
			Expect(getCondition(readStatus().Conditions, storagev1alpha1.ConditionTypeReady).Status).To(Equal(metav1.ConditionUnknown))
		})

		It("should not fail the request when the cache does not show the created volume yet", func() {
			vrr := createVRR(SourceKindVolumeSnapshotContent)
			_, err := reconcileUntilObjectKeeperReady(reconcileRequest, vrr.UID)
			Expect(err).NotTo(HaveOccurred())
			expireGrace()

			pv := createPV("restored-volume")
			pv.Spec.ClaimRef = &corev1.ObjectReference{Namespace: "default", Name: "restored-pvc-sc"}
			Expect(client.Update(ctx, pv)).To(Succeed())
			ctrl.Client = staleVolumeListClient{Client: client}
			_, err = ctrl.Reconcile(ctx, reconcileRequest)
			Expect(err).NotTo(HaveOccurred())
			Expect(getCondition(readStatus().Conditions, storagev1alpha1.ConditionTypeReady).Status).To(Equal(metav1.ConditionUnknown))
		})

		It("should complete the request when the claim is bound, whether the class still exists or not", func() {
			vrr := createVRR(SourceKindVolumeSnapshotContent)
			_, err := reconcileUntilObjectKeeperReady(reconcileRequest, vrr.UID)
			Expect(err).NotTo(HaveOccurred())
			expireGrace()

			createBoundPVC("default", "restored-pvc-sc")
			_, err = ctrl.Reconcile(ctx, reconcileRequest)
			Expect(err).NotTo(HaveOccurred())
			ready := getCondition(readStatus().Conditions, storagev1alpha1.ConditionTypeReady)
			Expect(ready.Status).To(Equal(metav1.ConditionTrue))
			Expect(ready.Reason).To(Equal(storagev1alpha1.ConditionReasonCompleted))
		})
	})

	Describe("Restore from PersistentVolume - Happy Path", func() {
		It("should finalize VRR when PVC becomes Bound", func() {
			// Given: PV exists
			createPV("test-pv")

			// Given: VRR exists
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-pv",
					Namespace: "default",
					UID:       types.UID("vrr-uid-pv-123"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindPersistentVolume,
						Name: "test-pv",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-pv"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Reconcile called (PVC doesn't exist yet)
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-pv", Namespace: "default"}}
			result, err := reconcileUntilObjectKeeperReady(req, vrr.UID)
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0), "Should requeue when PVC not found")

			// Verify ObjectKeeper created
			retainerName := NamePrefixRetainerPVC + string(vrr.UID)
			objectKeeper := &deckhousev1alpha1.ObjectKeeper{}
			Expect(client.Get(ctx, types.NamespacedName{Name: retainerName}, objectKeeper)).To(Succeed())

			// When: Test creates PVC (simulating external-provisioner)
			createBoundPVC("default", "restored-pvc-pv")

			// When: Reconcile called again
			result, err = ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())

			// Then: VRR finalized
			finalVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-pv", Namespace: "default"}, finalVRR)).To(Succeed())

			readyCondition := getCondition(finalVRR.Status.Conditions, storagev1alpha1.ConditionTypeReady)
			Expect(readyCondition).ToNot(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionTrue))
			Expect(readyCondition.Reason).To(Equal(storagev1alpha1.ConditionReasonCompleted))
			Expect(finalVRR.Status.CompletionTimestamp).ToNot(BeNil())

			// Then: No VolumeSnapshot objects created
			verifyNoVolumeSnapshots()
		})
	})

	Describe("Polling Scenarios", func() {
		It("should requeue when PVC is not found", func() {
			// Given: VSC exists and is ReadyToUse
			createReadyVSC("test-vsc-poll")

			// Given: VRR exists
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-poll",
					Namespace: "default",
					UID:       types.UID("vrr-uid-poll"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc-poll",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-poll"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Reconcile called
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-poll", Namespace: "default"}}
			result, err := reconcileUntilObjectKeeperReady(req, vrr.UID)
			Expect(err).ToNot(HaveOccurred())

			// Then: RequeueAfter set (for PVC polling)
			Expect(result.RequeueAfter).To(BeNumerically(">", 0), "Should requeue when PVC not found")

			// Then: VRR status not finalized (key invariant check)
			updatedVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-poll", Namespace: "default"}, updatedVRR)).To(Succeed())
			Expect(updatedVRR.Status.CompletionTimestamp).To(BeNil())

			// Then: ObjectKeeper created
			retainerName := NamePrefixRetainerPVC + string(vrr.UID)
			objectKeeper := &deckhousev1alpha1.ObjectKeeper{}
			Expect(client.Get(ctx, types.NamespacedName{Name: retainerName}, objectKeeper)).To(Succeed())

			// Then: PVC not created by controller (critical architectural invariant)
			verifyNoPVCCreatedByController("default", "restored-pvc-poll")
		})

		It("should requeue when PVC exists but not Bound", func() {
			// Given: VSC exists and is ReadyToUse
			createReadyVSC("test-vsc-pending")

			// Given: VRR exists
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-pending",
					Namespace: "default",
					UID:       types.UID("vrr-uid-pending"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc-pending",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-pending"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// Given: PVC exists but is Pending (simulating external-provisioner still working)
			createPendingPVC("default", "restored-pvc-pending")

			// When: Reconcile called
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-pending", Namespace: "default"}}
			result, err := reconcileUntilObjectKeeperReady(req, vrr.UID)
			Expect(err).ToNot(HaveOccurred())

			// Then: RequeueAfter set (for PVC polling)
			Expect(result.RequeueAfter).To(BeNumerically(">", 0), "Should requeue when PVC not Bound")
		})
	})

	Describe("Error Scenarios - Terminal", func() {
		It("should mark VRR failed when VSC is not found", func() {
			// Given: VRR exists but VSC doesn't
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-not-found",
					Namespace: "default",
					UID:       types.UID("vrr-uid-not-found"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "non-existent-vsc",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-not-found"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Reconcile called
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-not-found", Namespace: "default"}}
			result, err := ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())

			// Then: VRR marked as failed
			updatedVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-not-found", Namespace: "default"}, updatedVRR)).To(Succeed())

			readyCondition := getCondition(updatedVRR.Status.Conditions, storagev1alpha1.ConditionTypeReady)
			Expect(readyCondition).ToNot(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCondition.Reason).To(Equal(storagev1alpha1.ConditionReasonNotFound))
			Expect(updatedVRR.Status.CompletionTimestamp).ToNot(BeNil())

			// Then: ObjectKeeper not created
			retainerName := NamePrefixRetainerPVC + string(vrr.UID)
			objectKeeper := &deckhousev1alpha1.ObjectKeeper{}
			err = client.Get(ctx, types.NamespacedName{Name: retainerName}, objectKeeper)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())

			// Then: Repeated reconcile is no-op
			result, err = ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
		})

		It("should mark VRR failed when PV is not found", func() {
			// Given: VRR exists but PV doesn't
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-pv-not-found",
					Namespace: "default",
					UID:       types.UID("vrr-uid-pv-not-found"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindPersistentVolume,
						Name: "non-existent-pv",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-pv-not-found"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Reconcile called
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-pv-not-found", Namespace: "default"}}
			result, err := ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())

			// Then: VRR marked as failed
			updatedVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-pv-not-found", Namespace: "default"}, updatedVRR)).To(Succeed())

			readyCondition := getCondition(updatedVRR.Status.Conditions, storagev1alpha1.ConditionTypeReady)
			Expect(readyCondition).ToNot(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCondition.Reason).To(Equal(storagev1alpha1.ConditionReasonNotFound))
		})

		It("should requeue when VSC exists but ReadyToUse is false", func() {
			// Given: VSC exists but not ready
			vsc := &snapshotv1.VolumeSnapshotContent{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-vsc-not-ready",
					UID:  types.UID("vsc-uid-not-ready"),
				},
				Spec: snapshotv1.VolumeSnapshotContentSpec{
					Driver:            "test-driver",
					VolumeSnapshotRef: corev1.ObjectReference{Namespace: "default", Name: "test-vs"},
				},
				Status: &snapshotv1.VolumeSnapshotContentStatus{
					ReadyToUse: ptr.To(false),
				},
			}
			Expect(client.Create(ctx, vsc)).To(Succeed())

			// Given: VRR exists
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-vsc-not-ready",
					Namespace: "default",
					UID:       types.UID("vrr-uid-vsc-not-ready"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc-not-ready",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-not-ready"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Reconcile called
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-vsc-not-ready", Namespace: "default"}}
			result, err := reconcileUntilObjectKeeperReady(req, vrr.UID)
			Expect(err).ToNot(HaveOccurred())

			// Then: RequeueAfter set (waiting for VSC to become ReadyToUse)
			Expect(result.RequeueAfter).To(BeNumerically(">", 0), "Should requeue when VSC not ReadyToUse")
		})

		It("should mark VRR failed when VSC has terminal error", func() {
			// Given: VSC exists with terminal error
			errorMsg := "CSI snapshot creation failed"
			vsc := &snapshotv1.VolumeSnapshotContent{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-vsc-error",
					UID:  types.UID("vsc-uid-error"),
				},
				Spec: snapshotv1.VolumeSnapshotContentSpec{
					Driver:            "test-driver",
					VolumeSnapshotRef: corev1.ObjectReference{Namespace: "default", Name: "test-vs"},
				},
				Status: &snapshotv1.VolumeSnapshotContentStatus{
					ReadyToUse: ptr.To(false),
					Error: &snapshotv1.VolumeSnapshotError{
						Message: &errorMsg,
						Time:    &metav1.Time{Time: time.Now()},
					},
				},
			}
			Expect(client.Create(ctx, vsc)).To(Succeed())

			// Given: VRR exists
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-vsc-error",
					Namespace: "default",
					UID:       types.UID("vrr-uid-vsc-error"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc-error",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-error"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Reconcile called
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-vsc-error", Namespace: "default"}}
			result, err := ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())

			// Then: VRR marked as failed
			updatedVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-vsc-error", Namespace: "default"}, updatedVRR)).To(Succeed())

			readyCondition := getCondition(updatedVRR.Status.Conditions, storagev1alpha1.ConditionTypeReady)
			Expect(readyCondition).ToNot(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionFalse))
			Expect(readyCondition.Reason).To(Equal(storagev1alpha1.ConditionReasonInternalError))
			Expect(readyCondition.Message).To(ContainSubstring(errorMsg))
		})

	})

	Describe("ObjectKeeper Behavior", func() {
		It("should create ObjectKeeper only once", func() {
			// Given: VSC exists
			createReadyVSC("test-vsc-ok")

			// Given: VRR exists
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-ok",
					Namespace: "default",
					UID:       types.UID("vrr-uid-ok"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc-ok",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-ok"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: First reconcile
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-ok", Namespace: "default"}}
			_, err := reconcileUntilObjectKeeperReady(req, vrr.UID)
			Expect(err).ToNot(HaveOccurred())

			// Get ObjectKeeper UID
			retainerName := NamePrefixRetainerPVC + string(vrr.UID)
			objectKeeper := &deckhousev1alpha1.ObjectKeeper{}
			Expect(client.Get(ctx, types.NamespacedName{Name: retainerName}, objectKeeper)).To(Succeed())
			originalUID := objectKeeper.UID

			// When: Second reconcile
			_, err = ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())

			// Then: ObjectKeeper still exists with same UID
			updatedObjectKeeper := &deckhousev1alpha1.ObjectKeeper{}
			Expect(client.Get(ctx, types.NamespacedName{Name: retainerName}, updatedObjectKeeper)).To(Succeed())
			Expect(updatedObjectKeeper.UID).To(Equal(originalUID), "ObjectKeeper should not be recreated")
		})

		It("should return error when ObjectKeeper UID mismatch", func() {
			// CRITICAL: This tests a hard invariant violation.
			// ObjectKeeper UID mismatch indicates corrupted system state:
			// - VRR was deleted and recreated with same name but different UID
			// - ObjectKeeper from previous VRR still exists
			// This should never happen in normal operation, but controller must detect and fail fast.
			// Controller returns error (not markFailed) because this is a programming/system error, not a user error.

			// Given: VSC exists
			createReadyVSC("test-vsc-uid-mismatch")

			// Given: VRR exists
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-uid-mismatch",
					Namespace: "default",
					UID:       types.UID("vrr-uid-correct"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc-uid-mismatch",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-uid-mismatch"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// Given: ObjectKeeper exists with wrong UID (simulating corrupted state)
			retainerName := NamePrefixRetainerPVC + string(vrr.UID)
			objectKeeper := &deckhousev1alpha1.ObjectKeeper{
				ObjectMeta: metav1.ObjectMeta{
					Name: retainerName,
					UID:  types.UID("ok-uid-wrong"),
				},
				Spec: deckhousev1alpha1.ObjectKeeperSpec{
					Mode: "FollowObject",
					FollowObjectRef: &deckhousev1alpha1.FollowObjectRef{
						APIVersion: APIGroupStorageDeckhouse,
						Kind:       KindVolumeRestoreRequest,
						Namespace:  "default",
						Name:       "test-vrr-uid-mismatch",
						UID:        "wrong-uid", // Wrong UID - invariant violation
					},
				},
			}
			Expect(client.Create(ctx, objectKeeper)).To(Succeed())

			// When: Reconcile called
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-uid-mismatch", Namespace: "default"}}
			_, err := ctrl.Reconcile(ctx, req)

			// Then: Error returned (hard invariant violation)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("UID mismatch"))

			// Then: VRR status not updated (controller failed before status update)
			updatedVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-uid-mismatch", Namespace: "default"}, updatedVRR)).To(Succeed())
			Expect(updatedVRR.Status.CompletionTimestamp).To(BeNil())
		})

		It("should requeue when ObjectKeeper UID not populated", func() {
			// Given: VSC exists
			createReadyVSC("test-vsc-no-uid")

			// Given: VRR exists
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-no-uid",
					Namespace: "default",
					UID:       types.UID("vrr-uid-no-uid"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc-no-uid",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-no-uid"},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Reconcile called (may create ObjectKeeper)
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-no-uid", Namespace: "default"}}
			_, err := reconcileUntilObjectKeeperReady(req, vrr.UID)
			Expect(err).ToNot(HaveOccurred())

			// Then: VRR not finalized (waiting for PVC or ObjectKeeper UID)
			updatedVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-no-uid", Namespace: "default"}, updatedVRR)).To(Succeed())
			Expect(updatedVRR.Status.CompletionTimestamp).To(BeNil())
		})
	})

	Describe("Idempotency", func() {
		It("should not process terminal VRR again", func() {
			// Given: Terminal VRR (Ready=True)
			completionTime := metav1.Now()
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-terminal",
					Namespace: "default",
					UID:       types.UID("vrr-uid-terminal"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc-terminal",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-terminal"},
					},
				},
				Status: storagev1alpha1.VolumeRestoreRequestStatus{
					CompletionTimestamp: &completionTime,
					Conditions: []metav1.Condition{
						{
							Type:               storagev1alpha1.ConditionTypeReady,
							Status:             metav1.ConditionTrue,
							Reason:             storagev1alpha1.ConditionReasonCompleted,
							LastTransitionTime: completionTime,
						},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Reconcile called
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-terminal", Namespace: "default"}}
			result, err := ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())

			// Then: No requeue, no processing
			Expect(result.RequeueAfter).To(BeZero())
			Expect(result.RequeueAfter).To(BeZero())

			// Then: Status unchanged (time may differ slightly, so check that it exists and Ready condition unchanged)
			updatedVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-terminal", Namespace: "default"}, updatedVRR)).To(Succeed())
			Expect(updatedVRR.Status.CompletionTimestamp).ToNot(BeNil())
			readyCondition := getCondition(updatedVRR.Status.Conditions, storagev1alpha1.ConditionTypeReady)
			Expect(readyCondition).ToNot(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionTrue))

			// Then: ObjectKeeper not created
			retainerName := NamePrefixRetainerPVC + string(vrr.UID)
			objectKeeper := &deckhousev1alpha1.ObjectKeeper{}
			err = client.Get(ctx, types.NamespacedName{Name: retainerName}, objectKeeper)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})

		It("should ignore spec changes after Ready", func() {
			// Given: Terminal VRR (Ready=True)
			completionTime := metav1.Now()
			vrr := &storagev1alpha1.VolumeRestoreRequest{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-vrr-spec-change",
					Namespace: "default",
					UID:       types.UID("vrr-uid-spec-change"),
				},
				Spec: storagev1alpha1.VolumeRestoreRequestSpec{
					SourceRef: storagev1alpha1.ObjectReference{
						Kind: SourceKindVolumeSnapshotContent,
						Name: "test-vsc-spec-change",
					},
					PvcTemplate: storagev1alpha1.PersistentVolumeClaimTemplateSpec{
						PersistentVolumeClaimTemplateMetadata: storagev1alpha1.PersistentVolumeClaimTemplateMetadata{Name: "restored-pvc-spec-change"},
					},
				},
				Status: storagev1alpha1.VolumeRestoreRequestStatus{
					CompletionTimestamp: &completionTime,
					Conditions: []metav1.Condition{
						{
							Type:               storagev1alpha1.ConditionTypeReady,
							Status:             metav1.ConditionTrue,
							Reason:             storagev1alpha1.ConditionReasonCompleted,
							LastTransitionTime: completionTime,
						},
					},
				},
			}
			Expect(client.Create(ctx, vrr)).To(Succeed())

			// When: Spec changed manually
			updatedVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-spec-change", Namespace: "default"}, updatedVRR)).To(Succeed())
			updatedVRR.Spec.PvcTemplate.Name = "changed-pvc-name"
			Expect(client.Update(ctx, updatedVRR)).To(Succeed())

			// When: Reconcile called
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "test-vrr-spec-change", Namespace: "default"}}
			result, err := ctrl.Reconcile(ctx, req)
			Expect(err).ToNot(HaveOccurred())

			// Then: No-op (terminal VRR ignored)
			Expect(result.RequeueAfter).To(BeZero())
			Expect(result.RequeueAfter).To(BeZero())

			// Then: Status unchanged (time may differ slightly, so check that it exists and Ready condition unchanged)
			finalVRR := &storagev1alpha1.VolumeRestoreRequest{}
			Expect(client.Get(ctx, types.NamespacedName{Name: "test-vrr-spec-change", Namespace: "default"}, finalVRR)).To(Succeed())
			Expect(finalVRR.Status.CompletionTimestamp).ToNot(BeNil())
			readyCondition := getCondition(finalVRR.Status.Conditions, storagev1alpha1.ConditionTypeReady)
			Expect(readyCondition).ToNot(BeNil())
			Expect(readyCondition.Status).To(Equal(metav1.ConditionTrue))
		})
	})
})
