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

package v1alpha1_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
)

var _ = Describe("VolumeAttachmentAvailability", func() {

	When("testing UpdateLabels functionality", func() {
		It("should initialize labels map if nil", func() {
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             "worker-1",
					PersistentVolumeName: "pv-123",
				},
				Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
					PVCRef: &corev1.ObjectReference{
						Name:      "pvc-123",
						Namespace: "default",
					},
				},
			}

			labelsChanged := vaa.UpdateLabels()

			Expect(labelsChanged).To(BeTrue(), "should return true when initializing labels from nil")
			Expect(vaa.ObjectMeta.Labels).ToNot(BeNil())
			Expect(vaa.ObjectMeta.Labels[v1alpha1.NodeNameLabel]).To(Equal("worker-1"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvNameLabel]).To(Equal("pv-123"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNameLabel]).To(Equal("pvc-123"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNamespaceLabel]).To(Equal("default"))
		})

		It("should update existing labels", func() {
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"existing": "label",
					},
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             "worker-2",
					PersistentVolumeName: "pv-456",
				},
				Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
					PVCRef: &corev1.ObjectReference{
						Name:      "pvc-456",
						Namespace: "kube-system",
					},
				},
			}

			labelsChanged := vaa.UpdateLabels()

			Expect(labelsChanged).To(BeTrue(), "should return true when updating existing labels")
			Expect(vaa.ObjectMeta.Labels["existing"]).To(Equal("label"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.NodeNameLabel]).To(Equal("worker-2"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvNameLabel]).To(Equal("pv-456"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNameLabel]).To(Equal("pvc-456"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNamespaceLabel]).To(Equal("kube-system"))
		})

		It("should return false when labels don't change", func() {
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						v1alpha1.NodeNameLabel:     "worker-1",
						v1alpha1.PvNameLabel:       "pv-123",
						v1alpha1.PvcNameLabel:      "pvc-123",
						v1alpha1.PvcNamespaceLabel: "default",
					},
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             "worker-1",
					PersistentVolumeName: "pv-123",
				},
				Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
					PVCRef: &corev1.ObjectReference{
						Name:      "pvc-123",
						Namespace: "default",
					},
				},
			}

			labelsChanged := vaa.UpdateLabels()

			Expect(labelsChanged).To(BeFalse(), "should return false when labels are already correct")
			Expect(vaa.ObjectMeta.Labels[v1alpha1.NodeNameLabel]).To(Equal("worker-1"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvNameLabel]).To(Equal("pv-123"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNameLabel]).To(Equal("pvc-123"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNamespaceLabel]).To(Equal("default"))
		})

		It("should return true when only some labels change", func() {
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						v1alpha1.NodeNameLabel:     "worker-1",
						v1alpha1.PvNameLabel:       "pv-123",
						v1alpha1.PvcNameLabel:      "old-pvc", // This will change
						v1alpha1.PvcNamespaceLabel: "default",
					},
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             "worker-1",
					PersistentVolumeName: "pv-123",
				},
				Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
					PVCRef: &corev1.ObjectReference{
						Name:      "new-pvc", // This will change
						Namespace: "default",
					},
				},
			}

			labelsChanged := vaa.UpdateLabels()

			Expect(labelsChanged).To(BeTrue(), "should return true when some labels change")
			Expect(vaa.ObjectMeta.Labels[v1alpha1.NodeNameLabel]).To(Equal("worker-1"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvNameLabel]).To(Equal("pv-123"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNameLabel]).To(Equal("new-pvc"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNamespaceLabel]).To(Equal("default"))
		})

		It("should return false when labels are already correct and no changes needed", func() {
			// Set up VAA with labels that already match the spec and status
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						v1alpha1.NodeNameLabel:     "worker-1",
						v1alpha1.PvNameLabel:       "pv-123",
						v1alpha1.PvcNameLabel:      "pvc-123",
						v1alpha1.PvcNamespaceLabel: "default",
					},
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             "worker-1",
					PersistentVolumeName: "pv-123",
				},
				Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
					PVCRef: &corev1.ObjectReference{
						Name:      "pvc-123",
						Namespace: "default",
					},
				},
			}

			// Call UpdateLabels - should return false since labels are already correct
			labelsChanged := vaa.UpdateLabels()

			// Verify it returns false
			Expect(labelsChanged).To(BeFalse(), "should return false when labels are already correct")

			// Verify labels are still correct after the call
			Expect(vaa.ObjectMeta.Labels[v1alpha1.NodeNameLabel]).To(Equal("worker-1"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvNameLabel]).To(Equal("pv-123"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNameLabel]).To(Equal("pvc-123"))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNamespaceLabel]).To(Equal("default"))
		})

		It("should return true when labels are missing but values are empty", func() {
			// Set up VAA with empty labels map but empty spec/status values
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{}, // Empty labels map
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             "", // Empty values
					PersistentVolumeName: "",
				},
				Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
					PVCRef: &corev1.ObjectReference{
						Name:      "", // Empty values
						Namespace: "",
					},
				},
			}

			// Call UpdateLabels - should return true since labels were missing and needed to be set
			labelsChanged := vaa.UpdateLabels()

			// Verify it returns true (labels were missing and needed to be set)
			Expect(labelsChanged).To(BeTrue(), "should return true when labels are missing even if values are empty")

			// Verify labels are set to empty strings
			Expect(vaa.ObjectMeta.Labels[v1alpha1.NodeNameLabel]).To(Equal(""))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvNameLabel]).To(Equal(""))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNameLabel]).To(Equal(""))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNamespaceLabel]).To(Equal(""))
		})

		It("should return false when labels exist and match empty values", func() {
			// Set up VAA with labels already set to empty strings matching empty spec/status
			vaa := &v1alpha1.VolumeAttachmentAvailability{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						v1alpha1.NodeNameLabel:     "", // Already set to empty
						v1alpha1.PvNameLabel:       "",
						v1alpha1.PvcNameLabel:      "",
						v1alpha1.PvcNamespaceLabel: "",
					},
				},
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             "", // Empty values
					PersistentVolumeName: "",
				},
				Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
					PVCRef: &corev1.ObjectReference{
						Name:      "", // Empty values
						Namespace: "",
					},
				},
			}

			// Call UpdateLabels - should return false since labels already match
			labelsChanged := vaa.UpdateLabels()

			// Verify it returns false
			Expect(labelsChanged).To(BeFalse(), "should return false when labels already match empty values")

			// Verify labels are still empty strings
			Expect(vaa.ObjectMeta.Labels[v1alpha1.NodeNameLabel]).To(Equal(""))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvNameLabel]).To(Equal(""))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNameLabel]).To(Equal(""))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNamespaceLabel]).To(Equal(""))
		})

		It("should truncate long label values to 63 characters", func() {
			// Create values that are longer than 63 characters
			longNodeName := "this-is-a-very-long-node-name-that-exceeds-the-kubernetes-label-limit-of-sixty-three-characters"
			longPvName := "this-is-a-very-long-persistent-volume-name-that-exceeds-the-kubernetes-label-limit-of-sixty-three-characters"
			longPvcName := "this-is-a-very-long-persistent-volume-claim-name-that-exceeds-the-kubernetes-label-limit-of-sixty-three-characters"
			longPvcNamespace := "this-is-a-very-long-namespace-name-that-exceeds-the-kubernetes-label-limit-of-sixty-three-characters"

			// Expected truncated values (first 54 chars + dash + 8-char hash)
			expectedNodeName := "this-is-a-very-long-node-name-that-exceeds-the-kuberne-ce5bf405" // cspell:words kuberne
			expectedPvName := "this-is-a-very-long-persistent-volume-name-that-exceed-11958d89"
			expectedPvcName := "this-is-a-very-long-persistent-volume-claim-name-that--674b9316"
			expectedPvcNamespace := "this-is-a-very-long-namespace-name-that-exceeds-the-ku-e7da6fa6"

			vaa := &v1alpha1.VolumeAttachmentAvailability{
				Spec: v1alpha1.VolumeAttachmentAvailabilitySpec{
					NodeName:             longNodeName,
					PersistentVolumeName: longPvName,
				},
				Status: v1alpha1.VolumeAttachmentAvailabilityStatus{
					PVCRef: &corev1.ObjectReference{
						Name:      longPvcName,
						Namespace: longPvcNamespace,
					},
				},
			}

			labelsChanged := vaa.UpdateLabels()

			Expect(labelsChanged).To(BeTrue(), "should return true when setting labels")

			// Verify exact truncated values
			Expect(vaa.ObjectMeta.Labels[v1alpha1.NodeNameLabel]).To(Equal(expectedNodeName))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvNameLabel]).To(Equal(expectedPvName))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNameLabel]).To(Equal(expectedPvcName))
			Expect(vaa.ObjectMeta.Labels[v1alpha1.PvcNamespaceLabel]).To(Equal(expectedPvcNamespace))

			// Verify all label values are exactly 63 characters
			Expect(len(expectedNodeName)).To(Equal(63))
			Expect(len(expectedPvName)).To(Equal(63))
			Expect(len(expectedPvcName)).To(Equal(63))
			Expect(len(expectedPvcNamespace)).To(Equal(63))
		})
	})

	When("testing GenerateVAAName functionality", func() {
		It("should generate consistent names for same inputs", func() {
			spec := v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: "worker-1", PersistentVolumeName: "pv-123"}
			name1 := spec.GenerateVAAName()
			name2 := spec.GenerateVAAName()

			Expect(name1).To(Equal(name2))
			Expect(name1).To(HavePrefix("vaa-"))
		})

		It("should generate different names for different inputs", func() {
			name1 := (v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: "worker-1", PersistentVolumeName: "pv-123"}).GenerateVAAName()
			name2 := (v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: "worker-2", PersistentVolumeName: "pv-123"}).GenerateVAAName()
			name3 := (v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: "worker-1", PersistentVolumeName: "pv-456"}).GenerateVAAName()

			Expect(name1).ToNot(Equal(name2))
			Expect(name1).ToNot(Equal(name3))
			Expect(name2).ToNot(Equal(name3))
		})

		It("should handle special characters in names", func() {
			name := (v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: "worker-1.example.com", PersistentVolumeName: "pv-123@namespace"}).GenerateVAAName()

			Expect(name).To(HavePrefix("vaa-"))
			Expect(len(name)).To(Equal(68)) // "vaa-" + 64 hex chars
		})

		It("should generate stable names across releases", func() {
			// Test with specific inputs to ensure the hash is stable across releases
			// This prevents breaking changes in naming when the algorithm is updated
			expectedName := "vaa-9b5799dbc31a6caba3536c8d2ae9cf5d7c3c27244ec5e8c735c3dce39b7553c9"
			name := (v1alpha1.VolumeAttachmentAvailabilitySpec{NodeName: "test-node", PersistentVolumeName: "test-pv"}).GenerateVAAName()

			Expect(name).To(Equal(expectedName), "generated name should be stable across releases")
		})
	})

	// TODO: Add proper CRD validation tests using sigs.k8s.io/cluster-api/internal/test/envtest
	// to test actual Kubernetes API validation (required fields, minLength, immutability, etc.)
	// instead of testing basic Go struct field assignment
})
