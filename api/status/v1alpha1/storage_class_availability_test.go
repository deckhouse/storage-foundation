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

package v1alpha1_test

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
)

var _ = Describe("StorageClassAvailabilityStatus", func() {
	It("reads a status written before lastRecordedProbePodUID existed", func() {
		var status v1alpha1.StorageClassAvailabilityStatus
		Expect(json.Unmarshal([]byte(`{"lastProvisionedVolumeName":"pv-1"}`), &status)).To(Succeed())
		Expect(status.LastProvisionedVolumeName).To(Equal("pv-1"))
		Expect(status.LastRecordedProbePodUID).To(BeEmpty())
	})

	It("leaves an unset lastRecordedProbePodUID out of the written status", func() {
		out, err := json.Marshal(v1alpha1.StorageClassAvailabilityStatus{LastProvisionedVolumeName: "pv-1"})
		Expect(err).ToNot(HaveOccurred())
		Expect(string(out)).To(Equal(`{"lastProvisionedVolumeName":"pv-1"}`))
	})

	It("round-trips lastRecordedProbePodUID", func() {
		out, err := json.Marshal(v1alpha1.StorageClassAvailabilityStatus{LastRecordedProbePodUID: "uid-1"})
		Expect(err).ToNot(HaveOccurred())
		var status v1alpha1.StorageClassAvailabilityStatus
		Expect(json.Unmarshal(out, &status)).To(Succeed())
		Expect(status.LastRecordedProbePodUID).To(BeEquivalentTo("uid-1"))
	})
})
