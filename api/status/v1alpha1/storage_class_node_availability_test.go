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

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
)

var _ = Describe("StorageClassNodeAvailabilitySpec.GenerateName", func() {
	It("generates consistent names for the same inputs", func() {
		spec := v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: "worker-1", StorageClassName: "ceph-rbd"}

		Expect(spec.GenerateName()).To(Equal(spec.GenerateName()))
		Expect(spec.GenerateName()).To(HavePrefix("scna-"))
	})

	It("generates different names for different inputs", func() {
		name1 := (v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: "worker-1", StorageClassName: "ceph-rbd"}).GenerateName()
		name2 := (v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: "worker-2", StorageClassName: "ceph-rbd"}).GenerateName()
		name3 := (v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: "worker-1", StorageClassName: "nfs"}).GenerateName()

		Expect(name1).ToNot(Equal(name2))
		Expect(name1).ToNot(Equal(name3))
		Expect(name2).ToNot(Equal(name3))
	})

	It("generates stable names across releases", func() {
		// Fixed inputs, fixed expected hash -- this must never change once
		// released, or every existing StorageClassNodeAvailability object
		// effectively becomes orphaned and gets recreated under a new name.
		spec := v1alpha1.StorageClassNodeAvailabilitySpec{NodeName: "worker-1", StorageClassName: "ceph-rbd"}

		Expect(spec.GenerateName()).To(Equal("scna-0da86f8fd91240ce08d3d0df6d393648277ad56a049bb33dc5d86f3d4b948ee0"))
	})
})
