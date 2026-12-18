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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlinterceptor "sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
)

// Finishing a volume-lifecycle cycle must persist the outcome and the bound
// volume before deleting anything, must delete exactly the claim version
// whose volume it recorded, and must be safe to repeat after a failure or a
// restart at any step: otherwise a lost status write, a stale read or a claim
// bound between read and delete forgets a volume whose claim is already
// gone, and the next cycle starts without waiting for that volume to be
// reclaimed.
var _ = Describe("StorageClassVolumeLifecycleReconciler finishing a cycle", func() {
	const (
		scaUID     = types.UID("sca-uid")
		volumeName = "pv-finish"
		testFinal  = "test/hold"
	)
	var (
		// c is the API server; cache is what the reconciler is given as its
		// cached client, which can be made to lag behind.
		c     client.Client
		cache client.Client
		req   reconcile.Request
		// Hooks for the next calls; a hook returning an error fails the call.
		statusUpdateHook func() error
		createHook       func(ctx context.Context, cl client.WithWatch, obj client.Object) error
		deleteHook       func(ctx context.Context, cl client.WithWatch, obj client.Object) error
		staleCache       bool
		statusUpdates    int
		deletes          []string
		uidCounter       int
	)
	objectKey := types.NamespacedName{Name: "scl-" + testStorageClassName, Namespace: testProbeNamespace}
	conflict := func(resource string) error {
		return k8errors.NewConflict(schema.GroupResource{Resource: resource}, testStorageClassName, fmt.Errorf("the object has been modified"))
	}

	reconcileOnce := func(ctx SpecContext) (reconcile.Result, error) {
		// A fresh instance per call stands for a controller restart: nothing
		// but what is stored in the API carries over.
		r := controller.NewStorageClassVolumeLifecycleReconciler(cache, c, GinkgoLogr, testProbeInterval, testMaxProbeDuration, testProbeImage, testProbeNamespace)
		return r.Reconcile(ctx, req)
	}
	mustReconcile := func(ctx SpecContext) reconcile.Result {
		result, err := reconcileOnce(ctx)
		Expect(err).ToNot(HaveOccurred())
		return result
	}
	getSCA := func(ctx SpecContext) v1alpha1.StorageClassAvailability {
		var sca v1alpha1.StorageClassAvailability
		Expect(c.Get(ctx, req.NamespacedName, &sca)).To(Succeed())
		return sca
	}
	statusOf := func(ctx SpecContext) *v1alpha1.StorageClassAvailabilityStatus {
		sca := getSCA(ctx)
		return &sca.Status
	}
	updateSCAStatus := func(ctx SpecContext, mutate func(*v1alpha1.StorageClassAvailabilityStatus)) {
		sca := getSCA(ctx)
		mutate(&sca.Status)
		Expect(c.Status().Update(ctx, &sca)).To(Succeed())
	}
	getPod := func(ctx SpecContext) *corev1.Pod {
		var pod corev1.Pod
		err := c.Get(ctx, objectKey, &pod)
		if k8errors.IsNotFound(err) {
			return nil
		}
		Expect(err).ToNot(HaveOccurred())
		return &pod
	}
	getPVC := func(ctx SpecContext) *corev1.PersistentVolumeClaim {
		var pvc corev1.PersistentVolumeClaim
		err := c.Get(ctx, objectKey, &pvc)
		if k8errors.IsNotFound(err) {
			return nil
		}
		Expect(err).ToNot(HaveOccurred())
		return &pvc
	}
	createPV := func(ctx SpecContext, name string) {
		Expect(c.Create(ctx, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: name}})).To(Succeed())
	}
	deletePV := func(ctx SpecContext, name string) {
		Expect(c.Delete(ctx, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: name}})).To(Succeed())
	}
	bindPVC := func(ctx context.Context, cl client.Client, name string) {
		var pvc corev1.PersistentVolumeClaim
		Expect(cl.Get(ctx, objectKey, &pvc)).To(Succeed())
		pvc.Spec.VolumeName = name
		Expect(cl.Update(ctx, &pvc)).To(Succeed())
	}
	setPod := func(ctx SpecContext, mutate func(*corev1.Pod), status func(*corev1.PodStatus)) {
		pod := getPod(ctx)
		Expect(pod).ToNot(BeNil())
		if mutate != nil {
			mutate(pod)
			Expect(c.Update(ctx, pod)).To(Succeed())
		}
		if status != nil {
			status(&pod.Status)
			Expect(c.Status().Update(ctx, pod)).To(Succeed())
		}
	}
	finishPod := func(ctx SpecContext, phase corev1.PodPhase) {
		setPod(ctx, nil, func(s *corev1.PodStatus) { s.Phase = phase })
	}
	holdPod := func(ctx SpecContext) {
		setPod(ctx, func(p *corev1.Pod) { p.Finalizers = append(p.Finalizers, testFinal) }, nil)
	}
	clearCounters := func() {
		statusUpdates = 0
		deletes = nil
	}
	// beginCycle starts a cycle and, unless volume is empty, binds its claim
	// to a newly provisioned volume of that name.
	beginCycle := func(ctx SpecContext, volume string) {
		mustReconcile(ctx)
		Expect(getPod(ctx)).ToNot(BeNil())
		Expect(getPVC(ctx).OwnerReferences).To(ContainElement(HaveField("UID", scaUID)))
		if volume != "" {
			createPV(ctx, volume)
			bindPVC(ctx, c, volume)
		}
		clearCounters()
	}

	BeforeEach(func(ctx SpecContext) {
		statusUpdateHook, createHook, deleteHook = nil, nil, nil
		staleCache = false
		uidCounter = 0
		clearCounters()

		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(storagev1.AddToScheme(scheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
		c = fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&v1alpha1.StorageClassAvailability{}, &corev1.Pod{}, &corev1.PersistentVolume{}).
			WithInterceptorFuncs(ctrlinterceptor.Funcs{
				Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					// The fake API server does not assign UIDs; the real one does.
					if obj.GetUID() == "" {
						uidCounter++
						obj.SetUID(types.UID(fmt.Sprintf("uid-%d", uidCounter)))
					}
					if hook := createHook; hook != nil {
						createHook = nil
						if err := hook(ctx, cl, obj); err != nil {
							return err
						}
					}
					return cl.Create(ctx, obj, opts...)
				},
				SubResourceUpdate: func(ctx context.Context, cl client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					if _, ok := obj.(*v1alpha1.StorageClassAvailability); ok {
						if hook := statusUpdateHook; hook != nil {
							statusUpdateHook = nil
							if err := hook(); err != nil {
								return err
							}
						}
						statusUpdates++
					}
					return cl.SubResource(sub).Update(ctx, obj, opts...)
				},
				Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					if hook := deleteHook; hook != nil {
						deleteHook = nil
						if err := hook(ctx, cl, obj); err != nil {
							return err
						}
					}
					err := cl.Delete(ctx, obj, opts...)
					if err == nil {
						switch obj.(type) {
						case *corev1.PersistentVolumeClaim:
							deletes = append(deletes, "pvc")
						case *corev1.Pod:
							deletes = append(deletes, "pod")
						}
					}
					return err
				},
			}).Build()
		// The cached client: reads of the probe objects and volumes can be
		// made to miss, as an informer that has not caught up would.
		cache = ctrlinterceptor.NewClient(c.(client.WithWatch), ctrlinterceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				switch obj.(type) {
				case *corev1.Pod, *corev1.PersistentVolumeClaim, *corev1.PersistentVolume:
					if staleCache {
						return k8errors.NewNotFound(schema.GroupResource{}, key.Name)
					}
				}
				return cl.Get(ctx, key, obj, opts...)
			},
		})

		Expect(c.Create(ctx, &storagev1.StorageClass{
			ObjectMeta:  metav1.ObjectMeta{Name: testStorageClassName},
			Provisioner: "nfs.csi.k8s.io",
		})).To(Succeed())
		Expect(c.Create(ctx, &v1alpha1.StorageClassAvailability{
			ObjectMeta: metav1.ObjectMeta{Name: testStorageClassName, UID: scaUID},
			Spec:       v1alpha1.StorageClassAvailabilitySpec{StorageClassName: testStorageClassName},
		})).To(Succeed())
		req = reconcile.Request{NamespacedName: types.NamespacedName{Name: testStorageClassName}}
	})

	Context("persisting before deleting", func() {
		BeforeEach(func(ctx SpecContext) { beginCycle(ctx, volumeName) })

		It("deletes nothing when persisting the outcome conflicts, and finishes on the retry", func(ctx SpecContext) {
			finishPod(ctx, corev1.PodSucceeded)
			statusUpdateHook = func() error { return conflict("storageclassavailabilities") }

			result := mustReconcile(ctx)
			Expect(result.Requeue).To(BeTrue(), "a conflict is a quiet requeue")
			Expect(deletes).To(BeEmpty(), "nothing may be deleted before the volume name is persisted")
			Expect(getPod(ctx)).ToNot(BeNil())
			Expect(getPVC(ctx)).ToNot(BeNil())
			Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(BeEmpty())

			mustReconcile(ctx)
			sca := getSCA(ctx)
			Expect(sca.Status.LastProvisionedVolumeName).To(Equal(volumeName))
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
			Expect(deletes).To(Equal([]string{"pvc", "pod"}), "the claim goes first, the pod last")
			Expect(getPod(ctx)).To(BeNil())
			Expect(getPVC(ctx)).To(BeNil())
		})

		It("finishes the clean-up after a restart that followed the status write but preceded the deletes", func(ctx SpecContext) {
			finishPod(ctx, corev1.PodSucceeded)
			deleteHook = func(context.Context, client.WithWatch, client.Object) error { return fmt.Errorf("apiserver went away") }

			_, err := reconcileOnce(ctx)
			Expect(err).To(HaveOccurred())
			Expect(statusUpdates).To(Equal(1))
			Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(Equal(volumeName))
			Expect(getPod(ctx)).ToNot(BeNil())
			Expect(getPVC(ctx)).ToNot(BeNil())

			clearCounters()
			mustReconcile(ctx)
			Expect(getPod(ctx)).To(BeNil())
			Expect(getPVC(ctx)).To(BeNil())
			sca := getSCA(ctx)
			Expect(sca.Status.LastProvisionedVolumeName).To(Equal(volumeName))
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
		})

		It("keeps the volume name when the restart came after the claim was deleted but before the pod", func(ctx SpecContext) {
			finishPod(ctx, corev1.PodSucceeded)
			// The claim is deleted, then the call deleting the pod fails.
			deleteHook = func(_ context.Context, _ client.WithWatch, obj client.Object) error { //nolint:unparam // the hook signature returns an error; this one never fails
				Expect(obj).To(BeAssignableToTypeOf(&corev1.PersistentVolumeClaim{}))
				deleteHook = func(context.Context, client.WithWatch, client.Object) error { return fmt.Errorf("apiserver went away") }
				return nil
			}

			_, err := reconcileOnce(ctx)
			Expect(err).To(HaveOccurred())
			Expect(getPVC(ctx)).To(BeNil())
			Expect(getPod(ctx)).ToNot(BeNil())

			deleteHook = nil
			mustReconcile(ctx)
			Expect(getPod(ctx)).To(BeNil())
			Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(Equal(volumeName), "a claim already gone must not clear the recorded volume")
		})

		It("does not start the next cycle until the volume of the finished one is gone", func(ctx SpecContext) {
			finishPod(ctx, corev1.PodSucceeded)
			mustReconcile(ctx)
			past := metav1.NewTime(time.Now().Add(-testProbeInterval - time.Minute))
			updateSCAStatus(ctx, func(s *v1alpha1.StorageClassAvailabilityStatus) { s.LastProbeTime = &past })

			mustReconcile(ctx)
			Expect(getPod(ctx)).To(BeNil(), "the volume of the previous cycle still exists")
			Expect(getPVC(ctx)).To(BeNil())

			deletePV(ctx, volumeName)
			mustReconcile(ctx)
			sca := getSCA(ctx)
			Expect(sca.Status.LastProvisionedVolumeName).To(BeEmpty())
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			Expect(getPod(ctx)).ToNot(BeNil(), "the reclaim is confirmed, the next cycle starts")
		})

		It("remembers the bound volume of a failed cycle as well", func(ctx SpecContext) {
			finishPod(ctx, corev1.PodFailed)
			mustReconcile(ctx)
			sca := getSCA(ctx)
			Expect(conditions.IsFalse(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
			Expect(sca.Status.LastProvisionedVolumeName).To(Equal(volumeName))
			Expect(getPod(ctx)).To(BeNil())
			Expect(getPVC(ctx)).To(BeNil())
		})

		It("records the volume through the API server when the cache has not seen the claim, the pod or the volume", func(ctx SpecContext) {
			finishPod(ctx, corev1.PodSucceeded)
			staleCache = true

			mustReconcile(ctx)
			Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(Equal(volumeName))
			Expect(getPod(ctx)).To(BeNil())
			Expect(getPVC(ctx)).To(BeNil())

			// Nor does a stale miss of the volume count as its reclaim.
			mustReconcile(ctx)
			Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(Equal(volumeName))
		})
	})

	It("does not delete a claim bound between the read and the delete before its volume is recorded", func(ctx SpecContext) {
		beginCycle(ctx, "")
		createPV(ctx, volumeName)
		finishPod(ctx, corev1.PodSucceeded)
		deleteHook = func(ctx context.Context, cl client.WithWatch, obj client.Object) error { //nolint:unparam // the hook signature returns an error; this one never fails
			if _, ok := obj.(*corev1.PersistentVolumeClaim); ok {
				bindPVC(ctx, cl, volumeName)
			}
			return nil
		}

		result := mustReconcile(ctx)
		Expect(result.Requeue).To(BeTrue(), "the failed precondition is a quiet requeue")
		Expect(getPVC(ctx)).ToNot(BeNil(), "the claim changed after it was read: not deleted")
		Expect(getPod(ctx)).ToNot(BeNil(), "the pod stays as the marker of the unfinished clean-up")
		sca := getSCA(ctx)
		Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
		Expect(sca.Status.LastProvisionedVolumeName).To(BeEmpty())

		mustReconcile(ctx)
		Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(Equal(volumeName))
		Expect(getPVC(ctx)).To(BeNil())
		Expect(getPod(ctx)).To(BeNil())
	})

	It("does not replace a recorded volume that is not confirmed reclaimed with the volume of a later claim", func(ctx SpecContext) {
		beginCycle(ctx, "pv-b")
		createPV(ctx, "pv-a")
		updateSCAStatus(ctx, func(s *v1alpha1.StorageClassAvailabilityStatus) { s.LastProvisionedVolumeName = "pv-a" })
		finishPod(ctx, corev1.PodSucceeded)

		mustReconcile(ctx)
		sca := getSCA(ctx)
		Expect(sca.Status.LastProvisionedVolumeName).To(Equal("pv-a"))
		Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
		Expect(getPVC(ctx)).ToNot(BeNil(), "the claim of the untracked volume is kept")
		Expect(getPod(ctx)).ToNot(BeNil())

		deletePV(ctx, "pv-a")
		mustReconcile(ctx)
		sca = getSCA(ctx)
		Expect(sca.Status.LastProvisionedVolumeName).To(Equal("pv-b"))
		Expect(conditions.IsTrue(&sca.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
		Expect(getPVC(ctx)).To(BeNil())
		Expect(getPod(ctx)).To(BeNil())
	})

	Context("a leftover claim of the recorded volume once its pod is gone", func() {
		BeforeEach(func(ctx SpecContext) {
			beginCycle(ctx, volumeName)
			updateSCAStatus(ctx, func(s *v1alpha1.StorageClassAvailabilityStatus) { s.LastProvisionedVolumeName = volumeName })
			Expect(c.Delete(ctx, getPod(ctx))).To(Succeed())
			clearCounters()
		})

		It("is deleted", func(ctx SpecContext) {
			mustReconcile(ctx)
			Expect(deletes).To(Equal([]string{"pvc"}))
			Expect(getPVC(ctx)).To(BeNil())
			Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(Equal(volumeName))
		})

		It("is not deleted in a version changed after the read, and is deleted on the retry", func(ctx SpecContext) {
			deleteHook = func(ctx context.Context, cl client.WithWatch, obj client.Object) error { //nolint:unparam // the hook signature returns an error; this one never fails
				pvc, ok := obj.(*corev1.PersistentVolumeClaim)
				if !ok {
					return nil
				}
				var current corev1.PersistentVolumeClaim
				Expect(cl.Get(ctx, client.ObjectKeyFromObject(pvc), &current)).To(Succeed())
				current.Labels["changed"] = "true"
				Expect(cl.Update(ctx, &current)).To(Succeed())
				return nil
			}

			result := mustReconcile(ctx)
			Expect(result.Requeue).To(BeTrue())
			Expect(getPVC(ctx)).ToNot(BeNil())

			mustReconcile(ctx)
			Expect(getPVC(ctx)).To(BeNil())
		})
	})

	Context("a probe pod that is being deleted", func() {
		It("keeps checking the recorded volume while a finalizer holds the pod, and starts no new cycle", func(ctx SpecContext) {
			beginCycle(ctx, volumeName)
			holdPod(ctx)
			finishPod(ctx, corev1.PodSucceeded)

			mustReconcile(ctx)
			pod := getPod(ctx)
			Expect(pod).ToNot(BeNil())
			Expect(pod.DeletionTimestamp).ToNot(BeNil())
			Expect(getPVC(ctx)).To(BeNil())

			// The grace period of the still Bound volume is over.
			past := metav1.NewTime(time.Now().Add(-3 * testMaxProbeDuration))
			updateSCAStatus(ctx, func(s *v1alpha1.StorageClassAvailabilityStatus) { s.LastProbeTime = &past })

			result := mustReconcile(ctx)
			Expect(result.RequeueAfter).To(Equal(10 * time.Second))
			sca := getSCA(ctx)
			Expect(conditions.IsFalse(&sca.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue(), "the leak is reported although the pod is still there")
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue(), "the recorded outcome is kept")
			Expect(getPVC(ctx)).To(BeNil(), "no new cycle while the pod of the old one exists")
		})

		It("does not judge again a pod it cut off itself", func(ctx SpecContext) {
			beginCycle(ctx, "")
			holdPod(ctx)
			setPod(ctx, func(p *corev1.Pod) {
				p.CreationTimestamp = metav1.NewTime(time.Now().Add(-testMaxProbeDuration - time.Minute))
			}, func(s *corev1.PodStatus) { s.Phase = corev1.PodRunning })

			mustReconcile(ctx)
			sca := getSCA(ctx)
			first := conditions.Get(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)
			Expect(first).ToNot(BeNil())
			Expect(first.Status).To(Equal(metav1.ConditionFalse))
			Expect(first.Message).To(ContainSubstring("did not finish"))
			Expect(getPod(ctx).DeletionTimestamp).ToNot(BeNil())

			clearCounters()
			mustReconcile(ctx)
			Expect(statusUpdates).To(BeZero(), "neither \"claim missing\" nor \"deleted from outside\" may replace the cause")
			sca = getSCA(ctx)
			again := conditions.Get(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)
			Expect(again.Message).To(Equal(first.Message))
		})

		It("marks a pod deleted from outside before it finished as interrupted, not as a failure", func(ctx SpecContext) {
			beginCycle(ctx, volumeName)
			holdPod(ctx)
			setPod(ctx, nil, func(s *corev1.PodStatus) { s.Phase = corev1.PodRunning })
			Expect(c.Delete(ctx, getPod(ctx))).To(Succeed())

			mustReconcile(ctx)
			sca := getSCA(ctx)
			cond := conditions.Get(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)
			Expect(cond).ToNot(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionUnknown))
			Expect(cond.Message).To(ContainSubstring("deleted from outside"))
			Expect(sca.Status.LastRecordedProbePodUID).To(Equal(getPod(ctx).UID))
			Expect(sca.Status.LastProvisionedVolumeName).To(Equal(volumeName), "the volume is tracked whatever ended the cycle")
			Expect(getPVC(ctx)).To(BeNil())
		})
	})

	Context("objects it does not own", func() {
		replaceWithForeign := func(ctx SpecContext, obj client.Object, mutate func(client.Object)) {
			Expect(c.Delete(ctx, obj)).To(Succeed())
			obj.SetResourceVersion("")
			obj.SetUID("")
			obj.SetOwnerReferences(nil)
			if mutate != nil {
				mutate(obj)
			}
			Expect(c.Create(ctx, obj)).To(Succeed())
		}
		expectNoProbeStarted := func(ctx SpecContext, kind string) {
			sca := getSCA(ctx)
			cond := conditions.Get(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)
			Expect(cond).ToNot(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionUnknown))
			Expect(cond.Message).To(ContainSubstring(kind))
			Expect(cond.Message).To(ContainSubstring("no probe is started"))
			Expect(sca.Status.LastProbeTime).To(BeNil())
		}

		It("neither reads the outcome of nor deletes a pod of the probe name it does not own", func(ctx SpecContext) {
			beginCycle(ctx, volumeName)
			replaceWithForeign(ctx, getPod(ctx), nil)
			finishPod(ctx, corev1.PodSucceeded)
			clearCounters()

			mustReconcile(ctx)
			Expect(deletes).To(BeEmpty())
			Expect(getPod(ctx)).ToNot(BeNil())
			Expect(getPVC(ctx)).ToNot(BeNil())
			sca := getSCA(ctx)
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeFalse())
			Expect(sca.Status.LastProvisionedVolumeName).To(BeEmpty())
		})

		It("does not delete or record a claim of the probe name it does not own", func(ctx SpecContext) {
			beginCycle(ctx, volumeName)
			replaceWithForeign(ctx, getPVC(ctx), nil)
			finishPod(ctx, corev1.PodSucceeded)
			clearCounters()

			mustReconcile(ctx)
			Expect(deletes).To(Equal([]string{"pod"}))
			Expect(getPVC(ctx)).ToNot(BeNil())
			Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(BeEmpty())
		})

		It("does not mount a claim of the probe name owned by something else", func(ctx SpecContext) {
			Expect(c.Create(ctx, &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: objectKey.Name, Namespace: objectKey.Namespace},
				Spec:       corev1.PersistentVolumeClaimSpec{StorageClassName: ptr.To(testStorageClassName)},
			})).To(Succeed())
			before := getPVC(ctx)
			clearCounters()

			mustReconcile(ctx)
			Expect(getPod(ctx)).To(BeNil())
			Expect(deletes).To(BeEmpty())
			Expect(getPVC(ctx).ResourceVersion).To(Equal(before.ResourceVersion), "not adopted or changed")
			expectNoProbeStarted(ctx, "PVC")
		})

		It("does not mount its own claim of the probe name that asks for another StorageClass", func(ctx SpecContext) {
			beginCycle(ctx, "")
			replaceWithForeign(ctx, getPVC(ctx), func(o client.Object) {
				pvc := o.(*corev1.PersistentVolumeClaim)
				pvc.OwnerReferences = []metav1.OwnerReference{{
					APIVersion: v1alpha1.SchemeGroupVersion.String(), Kind: "StorageClassAvailability", Name: testStorageClassName, UID: scaUID,
				}}
				pvc.Spec.StorageClassName = ptr.To("other")
			})
			Expect(c.Delete(ctx, getPod(ctx))).To(Succeed())
			updateSCAStatus(ctx, func(s *v1alpha1.StorageClassAvailabilityStatus) { s.LastProbeTime = nil })
			clearCounters()

			mustReconcile(ctx)
			Expect(getPod(ctx)).To(BeNil())
			Expect(deletes).To(BeEmpty())
			expectNoProbeStarted(ctx, "does not ask for StorageClass")
		})

		It("does not mount a foreign claim that won the race to create the probe claim", func(ctx SpecContext) {
			createHook = func(ctx context.Context, cl client.WithWatch, obj client.Object) error { //nolint:unparam // the hook signature returns an error; this one never fails
				if _, ok := obj.(*corev1.PersistentVolumeClaim); !ok {
					return nil
				}
				Expect(cl.Create(ctx, &corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{Name: objectKey.Name, Namespace: objectKey.Namespace, UID: "foreign"},
					Spec:       corev1.PersistentVolumeClaimSpec{StorageClassName: ptr.To(testStorageClassName)},
				})).To(Succeed())
				return nil
			}

			mustReconcile(ctx)
			Expect(getPod(ctx)).To(BeNil())
			Expect(getPVC(ctx).UID).To(Equal(types.UID("foreign")))
			expectNoProbeStarted(ctx, "PVC")
		})
	})

	Context("gates on starting a new cycle", func() {
		makeDue := func(ctx SpecContext) {
			past := metav1.NewTime(time.Now().Add(-testProbeInterval - time.Minute))
			updateSCAStatus(ctx, func(s *v1alpha1.StorageClassAvailabilityStatus) { s.LastProbeTime = &past })
		}
		setModuleReady := func(ctx SpecContext, ready bool) {
			status := metav1.ConditionFalse
			if ready {
				status = metav1.ConditionTrue
			}
			var sma v1alpha1.StorageModuleAvailability
			err := c.Get(ctx, types.NamespacedName{Name: "csi-nfs"}, &sma)
			if k8errors.IsNotFound(err) {
				Expect(c.Create(ctx, &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{
					Name: "nfs.csi.k8s.io", Labels: map[string]string{"heritage": "deckhouse", "module": "csi-nfs"},
				}})).To(Succeed())
				sma = v1alpha1.StorageModuleAvailability{
					ObjectMeta: metav1.ObjectMeta{Name: "csi-nfs"},
					Spec:       v1alpha1.StorageModuleAvailabilitySpec{ModuleName: "csi-nfs"},
				}
				sma.Status.Conditions = []metav1.Condition{{Type: "csi-controller", Status: status, Reason: v1alpha1.FailureReason, LastTransitionTime: metav1.Now()}}
				Expect(c.Create(ctx, &sma)).To(Succeed())
				return
			}
			Expect(err).ToNot(HaveOccurred())
			sma.Status.Conditions[0].Status = status
			Expect(c.Update(ctx, &sma)).To(Succeed())
		}
		setRetain := func(ctx SpecContext) {
			var sc storagev1.StorageClass
			Expect(c.Get(ctx, types.NamespacedName{Name: testStorageClassName}, &sc)).To(Succeed())
			sc.ReclaimPolicy = ptr.To(corev1.PersistentVolumeReclaimRetain)
			Expect(c.Update(ctx, &sc)).To(Succeed())
		}

		It("finishes and cleans up a cycle while the module is not ready, and keeps its outcome", func(ctx SpecContext) {
			beginCycle(ctx, volumeName)
			setModuleReady(ctx, false)
			finishPod(ctx, corev1.PodSucceeded)
			// The claim goes, the pod delete fails: a partial clean-up.
			deleteHook = func(_ context.Context, _ client.WithWatch, obj client.Object) error { //nolint:unparam // the hook signature returns an error; this one never fails
				Expect(obj).To(BeAssignableToTypeOf(&corev1.PersistentVolumeClaim{}))
				deleteHook = func(context.Context, client.WithWatch, client.Object) error { return fmt.Errorf("apiserver went away") }
				return nil
			}
			_, err := reconcileOnce(ctx)
			Expect(err).To(HaveOccurred())
			sca := getSCA(ctx)
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
			Expect(sca.Status.LastProvisionedVolumeName).To(Equal(volumeName))

			deleteHook = nil
			mustReconcile(ctx)
			Expect(getPod(ctx)).To(BeNil(), "the gate does not stop the clean-up")
			Expect(conditions.IsUnknown(statusOf(ctx), v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue(), "the volume is checked")

			deletePV(ctx, volumeName)
			makeDue(ctx)
			mustReconcile(ctx)
			sca = getSCA(ctx)
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue(), "a passing gate does not overwrite the recorded outcome")
			Expect(getPod(ctx)).To(BeNil(), "no new cycle while the module is not ready")
			Expect(getPVC(ctx)).To(BeNil())

			setModuleReady(ctx, true)
			mustReconcile(ctx)
			Expect(getPod(ctx)).ToNot(BeNil())
		})

		It("finishes a cycle started before the StorageClass was switched to Retain and reports a volume that kept Retain", func(ctx SpecContext) {
			beginCycle(ctx, "")
			setRetain(ctx)
			// Provisioned after the switch: the volume carries Retain.
			Expect(c.Create(ctx, &corev1.PersistentVolume{
				ObjectMeta: metav1.ObjectMeta{Name: volumeName},
				Spec:       corev1.PersistentVolumeSpec{PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimRetain},
			})).To(Succeed())
			bindPVC(ctx, c, volumeName)
			finishPod(ctx, corev1.PodSucceeded)

			mustReconcile(ctx)
			sca := getSCA(ctx)
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
			Expect(sca.Status.LastProvisionedVolumeName).To(Equal(volumeName))
			Expect(getPod(ctx)).To(BeNil())
			Expect(getPVC(ctx)).To(BeNil())

			mustReconcile(ctx)
			cond := conditions.Get(statusOf(ctx), v1alpha1.DeleteVolumeAvailableCondition)
			Expect(cond.Status).To(Equal(metav1.ConditionUnknown), "a Retain volume is not a reclaim failure")
			Expect(cond.Message).To(ContainSubstring("reclaimPolicy Retain"))

			deletePV(ctx, volumeName)
			makeDue(ctx)
			mustReconcile(ctx)
			sca = getSCA(ctx)
			Expect(sca.Status.LastProvisionedVolumeName).To(BeEmpty())
			Expect(conditions.Get(&sca.Status, v1alpha1.CreateVolumeAvailableCondition).Message).To(ContainSubstring("reclaimPolicy=Retain"))
			Expect(getPod(ctx)).To(BeNil(), "no new cycle on a Retain StorageClass")
		})

		It("verifies the reclaim of a Delete volume of a cycle started before the switch to Retain", func(ctx SpecContext) {
			beginCycle(ctx, volumeName)
			setRetain(ctx)
			finishPod(ctx, corev1.PodSucceeded)

			mustReconcile(ctx)
			Expect(getPod(ctx)).To(BeNil())
			Expect(conditions.IsUnknown(statusOf(ctx), v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())

			deletePV(ctx, volumeName)
			mustReconcile(ctx)
			sca := getSCA(ctx)
			Expect(sca.Status.LastProvisionedVolumeName).To(BeEmpty())
			Expect(conditions.IsTrue(&sca.Status, v1alpha1.DeleteVolumeAvailableCondition)).To(BeTrue())
		})
	})

	It("records a late binding of a deleted claim that a finalizer still holds", func(ctx SpecContext) {
		beginCycle(ctx, "")
		var pvc corev1.PersistentVolumeClaim
		Expect(c.Get(ctx, objectKey, &pvc)).To(Succeed())
		pvc.Finalizers = append(pvc.Finalizers, testFinal)
		Expect(c.Update(ctx, &pvc)).To(Succeed())
		finishPod(ctx, corev1.PodSucceeded)

		mustReconcile(ctx)
		Expect(getPod(ctx)).To(BeNil())
		Expect(getPVC(ctx).DeletionTimestamp).ToNot(BeNil())
		Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(BeEmpty(), "nothing bound yet")

		createPV(ctx, volumeName)
		bindPVC(ctx, c, volumeName)
		mustReconcile(ctx)
		Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(Equal(volumeName))

		Expect(c.Get(ctx, objectKey, &pvc)).To(Succeed())
		pvc.Finalizers = nil
		Expect(c.Update(ctx, &pvc)).To(Succeed())
		past := metav1.NewTime(time.Now().Add(-testProbeInterval - time.Minute))
		updateSCAStatus(ctx, func(s *v1alpha1.StorageClassAvailabilityStatus) { s.LastProbeTime = &past })
		mustReconcile(ctx)
		Expect(getPod(ctx)).To(BeNil(), "the late-bound volume still exists")

		deletePV(ctx, volumeName)
		mustReconcile(ctx)
		Expect(getSCA(ctx).Status.LastProvisionedVolumeName).To(BeEmpty())
		Expect(getPod(ctx)).ToNot(BeNil())
	})

	It("finishes a cycle left by a version that did not record the pod UID", func(ctx SpecContext) {
		beginCycle(ctx, volumeName)
		finishPod(ctx, corev1.PodSucceeded)
		Expect(getSCA(ctx).Status.LastRecordedProbePodUID).To(BeEmpty())

		mustReconcile(ctx)
		sca := getSCA(ctx)
		Expect(conditions.IsTrue(&sca.Status, v1alpha1.CreateVolumeAvailableCondition)).To(BeTrue())
		Expect(sca.Status.LastProvisionedVolumeName).To(Equal(volumeName))
		Expect(sca.Status.LastRecordedProbePodUID).ToNot(BeEmpty())
	})
})
