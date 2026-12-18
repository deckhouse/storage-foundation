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

package smart

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("parseHealthOutput", func() {
	When("smart_status.passed is true", func() {
		It("returns true", func() {
			result, err := parseHealthOutput([]byte(`{"smart_status":{"passed":true}}`))
			Expect(err).ToNot(HaveOccurred())
			Expect(result.Passed).To(BeTrue())
			Expect(result.NVMe).To(BeNil())
		})
	})

	When("smart_status.passed is false (a real, expected DISK FAILING result)", func() {
		It("returns false without an error", func() {
			result, err := parseHealthOutput([]byte(`{"smart_status":{"passed":false}}`))
			Expect(err).ToNot(HaveOccurred())
			Expect(result.Passed).To(BeFalse())
		})
	})

	When("the output includes other fields alongside smart_status", func() {
		It("still extracts passed correctly", func() {
			result, err := parseHealthOutput([]byte(`{
				"smartctl": {"version": [7, 5]},
				"device": {"name": "/dev/sda", "type": "sat"},
				"smart_status": {"passed": true}
			}`))
			Expect(err).ToNot(HaveOccurred())
			Expect(result.Passed).To(BeTrue())
		})
	})

	When("the output is not valid JSON", func() {
		It("returns an error", func() {
			_, err := parseHealthOutput([]byte("not json"))
			Expect(err).To(HaveOccurred())
		})
	})

	When("the output is empty", func() {
		It("returns an error", func() {
			_, err := parseHealthOutput([]byte(""))
			Expect(err).To(HaveOccurred())
		})
	})

	When("the device is a SATA/SAS disk (no NVMe log page)", func() {
		It("leaves NVMe nil", func() {
			result, err := parseHealthOutput([]byte(`{
				"device": {"name": "/dev/sda", "type": "sat"},
				"smart_status": {"passed": true}
			}`))
			Expect(err).ToNot(HaveOccurred())
			Expect(result.NVMe).To(BeNil())
		})
	})

	When("the device is NVMe and reports its health log", func() {
		It("extracts every field", func() {
			result, err := parseHealthOutput([]byte(`{
				"device": {"name": "/dev/nvme0n1", "type": "nvme"},
				"smart_status": {"passed": true},
				"nvme_smart_health_information_log": {
					"critical_warning": 0,
					"temperature": 42,
					"available_spare": 100,
					"available_spare_threshold": 10,
					"percentage_used": 5,
					"data_units_read": 123456,
					"data_units_written": 654321,
					"power_cycles": 42,
					"power_on_hours": 8760,
					"unsafe_shutdowns": 2,
					"media_errors": 0
				}
			}`))
			Expect(err).ToNot(HaveOccurred())
			Expect(result.NVMe).ToNot(BeNil())
			Expect(result.NVMe.CriticalWarning).To(BeEquivalentTo(0))
			Expect(*result.NVMe.TemperatureCelsius).To(BeEquivalentTo(42))
			Expect(result.NVMe.AvailableSparePercent).To(BeEquivalentTo(100))
			Expect(result.NVMe.AvailableSpareThresholdPercent).To(BeEquivalentTo(10))
			Expect(result.NVMe.PercentageUsed).To(BeEquivalentTo(5))
			Expect(result.NVMe.DataUnitsRead).To(BeEquivalentTo(123456))
			Expect(result.NVMe.DataUnitsWritten).To(BeEquivalentTo(654321))
			Expect(result.NVMe.PowerCycles).To(BeEquivalentTo(42))
			Expect(result.NVMe.PowerOnHours).To(BeEquivalentTo(8760))
			Expect(result.NVMe.UnsafeShutdowns).To(BeEquivalentTo(2))
			Expect(result.NVMe.MediaErrors).To(BeEquivalentTo(0))
		})
	})

	When("the NVMe drive omits temperature (smartctl only writes it when nonzero)", func() {
		It("leaves TemperatureCelsius nil rather than defaulting to 0", func() {
			result, err := parseHealthOutput([]byte(`{
				"smart_status": {"passed": true},
				"nvme_smart_health_information_log": {
					"critical_warning": 0,
					"available_spare": 100,
					"available_spare_threshold": 10,
					"percentage_used": 0,
					"media_errors": 0
				}
			}`))
			Expect(err).ToNot(HaveOccurred())
			Expect(result.NVMe).ToNot(BeNil())
			Expect(result.NVMe.TemperatureCelsius).To(BeNil())
		})
	})
})
