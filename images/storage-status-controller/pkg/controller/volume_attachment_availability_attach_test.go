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

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	volumehelpers "k8s.io/component-helpers/storage/volume"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	crinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/conditions"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/interceptor"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

// The attach step is optional: a CSI driver may declare attachRequired=false,
// and a volume that is not CSI at all (local path, hostPath) never gets a
// VolumeAttachment. For such volumes the mount the agent observes is the only
// signal, so a missing VolumeAttachment must not delete the VAA or make it
// Unknown.
var _ = Describe("VolumeAttachmentAvailabilityReconciler without an attach step", func() {
	const (
		nodeName = "worker-1"
		pvName   = "test-pv"
		vaaName  = "test-vaa"
	)

	var client *interceptor.StrictClientWithReconciler[controller.VolumeAttachmentAvailabilityReconciler]

	BeforeEach(func(_ SpecContext) {
		logger := logr.Discard()
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(storagev1.AddToScheme(scheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())

		client = interceptor.NewStrictClientWithReconcilerBuilder(
			logger,
			scheme,
			func(c interceptor.Client) controller.VolumeAttachmentAvailabilityReconciler {
				return controller.NewVolumeAttachmentAvailabilityReconciler(c, logger)
			},
		).
			WithStatusSubresource(
				&corev1.Node{},
				&corev1.PersistentVolume{},
				&storagev1.VolumeAttachment{},
				&storagev1.CSIDriver{},
			).
			HandlingWithStatusSubresource(&v1alpha1.VolumeAttachmentAvailability{}).
			Build()
	})

	boolPtr := func(b bool) *bool { return &b }
	ptrTo := func(s string) *string { return &s }

	// setup creates the node, the PV (source decides CSI or not), an optional
	// CSIDriver and the VAA with the given status conditions.
	setup := func(ctx SpecContext, source corev1.PersistentVolumeSource, driver *storagev1.CSIDriver, status []metav1.Condition, annotations ...map[string]string) {
		var pvAnnotations map[string]string
		if len(annotations) > 0 {
			pvAnnotations = annotations[0]
		}
		Expect(client.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: nodeName}})).To(Succeed())
		Expect(client.Create(ctx, &corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: pvName, Annotations: pvAnnotations},
			Spec:       corev1.PersistentVolumeSpec{PersistentVolumeSource: source},
		})).To(Succeed())
		if driver != nil {
			Expect(client.Create(ctx, driver)).To(Succeed())
		}
		vaa := &v1alpha1.VolumeAttachmentAvailability{
			ObjectMeta: metav1.ObjectMeta{Name: vaaName},
			Spec:       v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: nodeName, PersistentVolumeName: pvName},
		}
		Expect(client.Create(ctx, vaa)).To(Succeed())
		vaa.Status.Conditions = status
		Expect(client.Status().Update(ctx, vaa)).To(Succeed())
	}

	condition := func(t string, s metav1.ConditionStatus) metav1.Condition {
		return metav1.Condition{Type: t, Status: s, Reason: v1alpha1.ReadyReason}
	}

	csiSource := corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "noattach.csi.example"}}
	localSource := corev1.PersistentVolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/data"}}
	noAttachDriver := func(attachRequired *bool) *storagev1.CSIDriver {
		return &storagev1.CSIDriver{
			ObjectMeta: metav1.ObjectMeta{Name: "noattach.csi.example"},
			Spec:       storagev1.CSIDriverSpec{AttachRequired: attachRequired},
		}
	}

	getVAA := func(ctx SpecContext) (*v1alpha1.VolumeAttachmentAvailability, error) {
		var vaa v1alpha1.VolumeAttachmentAvailability
		err := client.Get(ctx, types.NamespacedName{Name: vaaName}, &vaa)
		return &vaa, err
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: vaaName}}

	DescribeTable("keeps a mounted VAA and takes Ready from the mount-side conditions",
		func(ctx SpecContext, source corev1.PersistentVolumeSource, driver *storagev1.CSIDriver) {
			setup(ctx, source, driver, []metav1.Condition{
				condition(v1alpha1.MountedCondition, metav1.ConditionTrue),
				condition(v1alpha1.StorageBackendReadyCondition, metav1.ConditionTrue),
			})

			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			vaa, err := getVAA(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(conditions.IsTrue(&vaa.Status, v1alpha1.ReadyCondition)).To(BeTrue())
		},
		Entry("CSI driver with attachRequired=false", csiSource, noAttachDriver(boolPtr(false))),
		Entry("a volume that is not CSI", localSource, nil),
	)

	DescribeTable("keeps a VAA whose mount state is not known yet and reports Ready Unknown",
		func(ctx SpecContext, source corev1.PersistentVolumeSource, driver *storagev1.CSIDriver) {
			setup(ctx, source, driver, []metav1.Condition{
				condition(v1alpha1.MountedCondition, metav1.ConditionUnknown),
			})

			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			vaa, err := getVAA(ctx)
			Expect(err).ToNot(HaveOccurred())
			ready := conditions.Get(&vaa.Status, v1alpha1.ReadyCondition)
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionUnknown))
		},
		Entry("CSI driver with attachRequired=false", csiSource, noAttachDriver(boolPtr(false))),
		Entry("a volume that is not CSI", localSource, nil),
	)

	DescribeTable("deletes the VAA once the agent has scanned and found no mount",
		func(ctx SpecContext, source corev1.PersistentVolumeSource, driver *storagev1.CSIDriver) {
			setup(ctx, source, driver, []metav1.Condition{
				condition(v1alpha1.MountedCondition, metav1.ConditionFalse),
			})

			client.ReconcilingDeleting(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			_, err := getVAA(ctx)
			Expect(err).To(Satisfy(k8errors.IsNotFound))
		},
		Entry("CSI driver with attachRequired=false", csiSource, noAttachDriver(boolPtr(false))),
		Entry("a volume that is not CSI", localSource, nil),
	)

	DescribeTable("still requires a VolumeAttachment when the driver needs the attach step",
		func(ctx SpecContext, driver *storagev1.CSIDriver) {
			setup(ctx, csiSource, driver, []metav1.Condition{
				condition(v1alpha1.StorageBackendReadyCondition, metav1.ConditionTrue),
			})

			client.ReconcilingDeleting(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			_, err := getVAA(ctx)
			Expect(err).To(Satisfy(k8errors.IsNotFound))
		},
		Entry("attachRequired=true", noAttachDriver(boolPtr(true))),
		Entry("attachRequired unset (defaults to true)", noAttachDriver(nil)),
		Entry("no CSIDriver object (defaults to true)", nil),
	)

	ebsSource := corev1.PersistentVolumeSource{AWSElasticBlockStore: &corev1.AWSElasticBlockStoreVolumeSource{VolumeID: "vol-1"}}
	nfsSource := corev1.PersistentVolumeSource{NFS: &corev1.NFSVolumeSource{Server: "nfs.example", Path: "/export"}}
	mountedAndHealthy := func() []metav1.Condition {
		return []metav1.Condition{
			condition(v1alpha1.MountedCondition, metav1.ConditionTrue),
			condition(v1alpha1.StorageBackendReadyCondition, metav1.ConditionTrue),
		}
	}
	migrated := map[string]string{volumehelpers.AnnMigratedTo: "ebs.csi.aws.com"}

	readyStatus := func(ctx SpecContext) metav1.ConditionStatus {
		vaa, err := getVAA(ctx)
		Expect(err).ToNot(HaveOccurred())
		ready := conditions.Get(&vaa.Status, v1alpha1.ReadyCondition)
		Expect(ready).ToNot(BeNil())
		return ready.Status
	}

	Context("a migrated in-tree volume and sources of unconfirmed semantics", func() {
		It("is not Ready from a mount alone: a migrated volume needs its VolumeAttachment", func(ctx SpecContext) {
			setup(ctx, ebsSource, &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: "ebs.csi.aws.com"}}, mountedAndHealthy(), migrated)

			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			Expect(readyStatus(ctx)).To(Equal(metav1.ConditionUnknown))
		})

		It("becomes Ready once the VolumeAttachment of the migrated volume is attached", func(ctx SpecContext) {
			setup(ctx, ebsSource, &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: "ebs.csi.aws.com"}}, mountedAndHealthy(), migrated)
			va := &storagev1.VolumeAttachment{
				ObjectMeta: metav1.ObjectMeta{Name: "test-va"},
				Spec: storagev1.VolumeAttachmentSpec{
					Attacher: "ebs.csi.aws.com",
					NodeName: nodeName,
					Source:   storagev1.VolumeAttachmentSource{PersistentVolumeName: ptrTo(pvName)},
				},
			}
			Expect(client.Create(ctx, va)).To(Succeed())
			va.Status.Attached = true
			Expect(client.Status().Update(ctx, va)).To(Succeed())

			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			Expect(readyStatus(ctx)).To(Equal(metav1.ConditionTrue))
		})

		It("follows attachRequired=false of the driver a volume was migrated to", func(ctx SpecContext) {
			noAttach := &storagev1.CSIDriver{
				ObjectMeta: metav1.ObjectMeta{Name: "ebs.csi.aws.com"},
				Spec:       storagev1.CSIDriverSpec{AttachRequired: boolPtr(false)},
			}
			setup(ctx, ebsSource, noAttach, mountedAndHealthy(), migrated)

			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			Expect(readyStatus(ctx)).To(Equal(metav1.ConditionTrue))
		})

		It("keeps the attach requirement for an in-tree volume without the migration annotation", func(ctx SpecContext) {
			setup(ctx, ebsSource, nil, mountedAndHealthy())

			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			Expect(readyStatus(ctx)).To(Equal(metav1.ConditionUnknown))
		})

		It("keeps the attach requirement for a source with unconfirmed semantics (iSCSI)", func(ctx SpecContext) {
			iscsi := corev1.PersistentVolumeSource{ISCSI: &corev1.ISCSIPersistentVolumeSource{TargetPortal: "10.0.0.1", IQN: "iqn.x", Lun: 0}}
			setup(ctx, iscsi, nil, mountedAndHealthy())

			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})

			Expect(readyStatus(ctx)).To(Equal(metav1.ConditionUnknown))
		})
	})

	// Native NFS never gets a VolumeAttachment, so the mount decides.
	Context("a native NFS volume", func() {
		It("is Ready from a healthy mount without a VolumeAttachment", func(ctx SpecContext) {
			setup(ctx, nfsSource, nil, mountedAndHealthy())
			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})
			Expect(readyStatus(ctx)).To(Equal(metav1.ConditionTrue))
		})

		It("keeps the VAA with Ready Unknown while the mount is Unknown", func(ctx SpecContext) {
			setup(ctx, nfsSource, nil, []metav1.Condition{condition(v1alpha1.MountedCondition, metav1.ConditionUnknown)})
			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})
			Expect(readyStatus(ctx)).To(Equal(metav1.ConditionUnknown))
		})

		It("keeps the VAA with Ready Unknown while no Mounted condition exists", func(ctx SpecContext) {
			setup(ctx, nfsSource, nil, nil)
			client.ReconcilingUpdates(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})
			Expect(readyStatus(ctx)).To(Equal(metav1.ConditionUnknown))
		})

		It("deletes the VAA once the mount is scanned and absent", func(ctx SpecContext) {
			setup(ctx, nfsSource, nil, []metav1.Condition{condition(v1alpha1.MountedCondition, metav1.ConditionFalse)})
			client.ReconcilingDeleting(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				_, err := r.Reconcile(ctx, req)
				Expect(err).ToNot(HaveOccurred())
			})
			_, err := getVAA(ctx)
			Expect(err).To(Satisfy(k8errors.IsNotFound))
		})
	})

	Context("a failed CSIDriver read", func() {
		It("returns the error and keeps the VAA", func(ctx SpecContext) {
			logger := logr.Discard()
			scheme := runtime.NewScheme()
			Expect(corev1.AddToScheme(scheme)).To(Succeed())
			Expect(storagev1.AddToScheme(scheme)).To(Succeed())
			Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())

			readErr := errors.New("apiserver unavailable")
			c := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(
					&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: nodeName}},
					&corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{Name: pvName},
						Spec:       corev1.PersistentVolumeSpec{PersistentVolumeSource: csiSource},
					},
					&v1alpha1.VolumeAttachmentAvailability{
						ObjectMeta: metav1.ObjectMeta{Name: vaaName},
						Spec:       v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: nodeName, PersistentVolumeName: pvName},
					},
				).
				WithInterceptorFuncs(crinterceptor.Funcs{
					Get: func(ctx context.Context, cl ctrlclient.WithWatch, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
						if _, isDriver := obj.(*storagev1.CSIDriver); isDriver {
							return readErr
						}
						return cl.Get(ctx, key, obj, opts...)
					},
				}).
				Build()

			_, err := controller.NewVolumeAttachmentAvailabilityReconciler(c, logger).Reconcile(ctx, req)

			Expect(err).To(MatchError(readErr))
			var vaa v1alpha1.VolumeAttachmentAvailability
			Expect(c.Get(ctx, types.NamespacedName{Name: vaaName}, &vaa)).To(Succeed())
		})
	})

	Context("HandleCSIDriverWatch", func() {
		// Two volumes of the driver (one native, one migrated) and one of another
		// driver, each with its own VAA.
		seed := func(ctx SpecContext) {
			for _, n := range []struct {
				pv, driver string
				migrated   bool
			}{
				{"pv-native", "a.csi.example", false},
				{"pv-migrated", "a.csi.example", true},
				{"pv-other", "b.csi.example", false},
			} {
				pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: n.pv}}
				if n.migrated {
					pv.Annotations = map[string]string{volumehelpers.AnnMigratedTo: n.driver}
					pv.Spec.AWSElasticBlockStore = &corev1.AWSElasticBlockStoreVolumeSource{VolumeID: "vol"}
				} else {
					pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: n.driver}
				}
				Expect(client.Create(ctx, pv)).To(Succeed())
				Expect(client.Create(ctx, &v1alpha1.VolumeAttachmentAvailability{
					ObjectMeta: metav1.ObjectMeta{Name: "vaa-" + n.pv},
					Spec:       v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: nodeName, PersistentVolumeName: n.pv},
				})).To(Succeed())
			}
		}
		driverA := &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: "a.csi.example"}}
		wantA := []reconcile.Request{
			{NamespacedName: types.NamespacedName{Name: "vaa-pv-native"}},
			{NamespacedName: types.NamespacedName{Name: "vaa-pv-migrated"}},
		}

		It("enqueues only the VAAs of volumes served by the driver, native and migrated", func(ctx SpecContext) {
			seed(ctx)

			var requests []reconcile.Request
			client.NotUpdating(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				requests = r.HandleCSIDriverWatch(ctx, driverA)
			})
			Expect(requests).To(ConsistOf(wantA))
		})

		It("lets through creation, deletion and an attachRequired change of a CSIDriver only", func() {
			required, notRequired := boolPtr(true), boolPtr(false)
			withAttach := func(v *bool) *storagev1.CSIDriver {
				return &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: "a.csi.example"}, Spec: storagev1.CSIDriverSpec{AttachRequired: v}}
			}
			p := controller.CSIDriverWatchPredicate

			Expect(p.Create(event.CreateEvent{Object: driverA})).To(BeTrue())
			Expect(p.Delete(event.DeleteEvent{Object: driverA})).To(BeTrue())
			Expect(p.Update(event.UpdateEvent{ObjectOld: withAttach(required), ObjectNew: withAttach(notRequired)})).To(BeTrue())
			Expect(p.Update(event.UpdateEvent{ObjectOld: withAttach(nil), ObjectNew: withAttach(notRequired)})).To(BeTrue())
			Expect(p.Update(event.UpdateEvent{ObjectOld: withAttach(required), ObjectNew: withAttach(required)})).To(BeFalse())
			Expect(p.Update(event.UpdateEvent{ObjectOld: &corev1.Node{}, ObjectNew: withAttach(required)})).To(BeFalse())
			Expect(p.Generic(event.GenericEvent{Object: driverA})).To(BeFalse())
		})

		It("enqueues nothing when no VAA uses the driver", func(ctx SpecContext) {
			seed(ctx)

			var requests []reconcile.Request
			client.NotUpdating(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				requests = r.HandleCSIDriverWatch(ctx, &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: "unused.csi.example"}})
			})
			Expect(requests).To(BeEmpty())
		})

		It("ignores a nil object and a wrong type", func(ctx SpecContext) {
			var requests []reconcile.Request
			client.NotUpdating(func(r controller.VolumeAttachmentAvailabilityReconciler) {
				requests = r.HandleCSIDriverWatch(ctx, nil)
				requests = append(requests, r.HandleCSIDriverWatch(ctx, &corev1.Node{})...)
			})
			Expect(requests).To(BeEmpty())
		})
	})
})
