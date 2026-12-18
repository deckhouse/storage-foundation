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

package conditions_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/deckhouse/storage-foundation/images/storage-status-common/conditions"
)

// MockStatus implements both Setter and Getter interfaces for testing
type MockStatus struct {
	conditions []metav1.Condition
}

func (m *MockStatus) GetConditions() []metav1.Condition {
	return m.conditions
}

func (m *MockStatus) SetConditions(conditions []metav1.Condition) {
	m.conditions = conditions
}

var _ = Describe("Conditions Package", func() {
	var mockStatus *MockStatus
	var testCondition metav1.Condition

	BeforeEach(func() {
		mockStatus = &MockStatus{
			conditions: []metav1.Condition{},
		}
		testCondition = metav1.Condition{
			Type:    "TestCondition",
			Status:  metav1.ConditionTrue,
			Reason:  "TestReason",
			Message: "Test message",
		}
	})

	When("condition doesn't exist", func() {
		It("SetConditionIfChanged should set the condition and return true", func() {
			beforeTime := time.Now()
			changed := conditions.SetConditionIfChanged(mockStatus, testCondition)
			afterTime := time.Now()

			Expect(changed).To(BeTrue())
			Expect(mockStatus.GetConditions()).To(SatisfyAll(
				HaveLen(1),
				ContainElement(MatchFields(IgnoreExtras, Fields{
					"Type":    Equal(testCondition.Type),
					"Status":  Equal(testCondition.Status),
					"Reason":  Equal(testCondition.Reason),
					"Message": Equal(testCondition.Message),
				})),
			))

			// Check that LastTransitionTime was set
			lastTransitionTime := mockStatus.GetConditions()[0].LastTransitionTime.Time
			Expect(lastTransitionTime).To(BeTemporally("~", beforeTime, 1*time.Second))
			Expect(lastTransitionTime).To(BeTemporally("~", afterTime, 1*time.Second))
		})

		It("Get should return nil", func() {
			condition := conditions.Get(mockStatus, "NonExistentCondition")

			Expect(condition).To(BeNil())
		})

		It("IsTrue should return false", func() {
			result := conditions.IsTrue(mockStatus, "NonExistentCondition")

			Expect(result).To(BeFalse())
		})

		It("IsFalse should return false", func() {
			result := conditions.IsFalse(mockStatus, "NonExistentCondition")

			Expect(result).To(BeFalse())
		})

		It("IsUnknown should return true", func() {
			result := conditions.IsUnknown(mockStatus, "NonExistentCondition")

			Expect(result).To(BeTrue())
		})
	})

	When("condition exists", func() {
		BeforeEach(func() {
			mockStatus.SetConditions([]metav1.Condition{testCondition})
		})

		It("Get should return the condition", func() {
			condition := conditions.Get(mockStatus, "TestCondition")

			Expect(condition).ToNot(BeNil())
			Expect(*condition).To(MatchFields(IgnoreExtras, Fields{
				"Type":    Equal("TestCondition"),
				"Status":  Equal(metav1.ConditionTrue),
				"Reason":  Equal("TestReason"),
				"Message": Equal("Test message"),
			}))
		})
	})

	When("condition exists with different status", func() {
		BeforeEach(func() {
			// Set condition time to 5 seconds ago to ensure it will be updated
			pastTime := metav1.NewTime(time.Now().Add(-5 * time.Second))
			existingCondition := metav1.Condition{
				Type:               "TestCondition",
				Status:             metav1.ConditionFalse,
				Reason:             "TestReason",
				Message:            "Test message",
				LastTransitionTime: pastTime,
			}
			mockStatus.SetConditions([]metav1.Condition{existingCondition})
		})

		It("SetConditionIfChanged should update the condition and return true", func() {
			// Get the original transition time
			originalTransitionTime := mockStatus.GetConditions()[0].LastTransitionTime.Time

			beforeTime := time.Now()
			changed := conditions.SetConditionIfChanged(mockStatus, testCondition)
			afterTime := time.Now()

			Expect(changed).To(BeTrue())
			Expect(mockStatus.GetConditions()).To(SatisfyAll(
				HaveLen(1),
				ContainElement(MatchFields(IgnoreExtras, Fields{
					"Type":    Equal(testCondition.Type),
					"Status":  Equal(testCondition.Status),
					"Reason":  Equal(testCondition.Reason),
					"Message": Equal(testCondition.Message),
				})),
			))

			// Check that LastTransitionTime was updated
			newTransitionTime := mockStatus.GetConditions()[0].LastTransitionTime.Time
			Expect(newTransitionTime).To(BeTemporally(">", originalTransitionTime))
			Expect(newTransitionTime).To(BeTemporally("~", beforeTime, 1*time.Second))
			Expect(newTransitionTime).To(BeTemporally("~", afterTime, 1*time.Second))
		})
	})

	When("condition exists with different reason", func() {
		BeforeEach(func() {
			existingCondition := testCondition
			existingCondition.Reason = "OldReason"
			mockStatus.SetConditions([]metav1.Condition{existingCondition})
		})

		It("SetConditionIfChanged should update the condition and return true", func() {
			changed := conditions.SetConditionIfChanged(mockStatus, testCondition)

			Expect(changed).To(BeTrue())
			Expect(mockStatus.GetConditions()).To(SatisfyAll(
				HaveLen(1),
				ContainElement(MatchFields(IgnoreExtras, Fields{
					"Type":    Equal(testCondition.Type),
					"Status":  Equal(testCondition.Status),
					"Reason":  Equal(testCondition.Reason),
					"Message": Equal(testCondition.Message),
				})),
			))
		})
	})

	When("condition exists with different message", func() {
		BeforeEach(func() {
			existingCondition := testCondition
			existingCondition.Message = "Old message"
			mockStatus.SetConditions([]metav1.Condition{existingCondition})
		})

		It("SetConditionIfChanged should update the condition and return true", func() {
			changed := conditions.SetConditionIfChanged(mockStatus, testCondition)

			Expect(changed).To(BeTrue())
			Expect(mockStatus.GetConditions()).To(SatisfyAll(
				HaveLen(1),
				ContainElement(MatchFields(IgnoreExtras, Fields{
					"Type":    Equal(testCondition.Type),
					"Status":  Equal(testCondition.Status),
					"Reason":  Equal(testCondition.Reason),
					"Message": Equal(testCondition.Message),
				})),
			))
		})
	})

	When("condition exists with same values", func() {
		BeforeEach(func() {
			// Set condition time to 5 seconds ago to ensure it will be updated if changed
			pastTime := metav1.NewTime(time.Now().Add(-5 * time.Second))
			existingCondition := testCondition
			existingCondition.LastTransitionTime = pastTime
			mockStatus.SetConditions([]metav1.Condition{existingCondition})
		})

		It("SetConditionIfChanged should not update the condition and return false", func() {
			// Get the original transition time
			originalTransitionTime := mockStatus.GetConditions()[0].LastTransitionTime.Time

			changed := conditions.SetConditionIfChanged(mockStatus, testCondition)

			Expect(changed).To(BeFalse())
			Expect(mockStatus.GetConditions()).To(SatisfyAll(
				HaveLen(1),
				ContainElement(MatchFields(IgnoreExtras, Fields{
					"Type":    Equal(testCondition.Type),
					"Status":  Equal(testCondition.Status),
					"Reason":  Equal(testCondition.Reason),
					"Message": Equal(testCondition.Message),
				})),
			))

			// Check that LastTransitionTime was NOT updated
			newTransitionTime := mockStatus.GetConditions()[0].LastTransitionTime.Time
			Expect(newTransitionTime).To(Equal(originalTransitionTime))
		})
	})

	When("condition is True", func() {
		BeforeEach(func() {
			mockStatus.SetConditions([]metav1.Condition{testCondition})
		})

		It("IsTrue should return true", func() {
			result := conditions.IsTrue(mockStatus, "TestCondition")

			Expect(result).To(BeTrue())
		})

		It("IsFalse should return false", func() {
			result := conditions.IsFalse(mockStatus, "TestCondition")

			Expect(result).To(BeFalse())
		})

		It("IsUnknown should return false", func() {
			result := conditions.IsUnknown(mockStatus, "TestCondition")

			Expect(result).To(BeFalse())
		})
	})

	When("condition is False", func() {
		BeforeEach(func() {
			condition := metav1.Condition{
				Type:    "TestCondition",
				Status:  metav1.ConditionFalse,
				Reason:  "TestReason",
				Message: "Test message",
			}
			mockStatus.SetConditions([]metav1.Condition{condition})
		})

		It("IsTrue should return false", func() {
			result := conditions.IsTrue(mockStatus, "TestCondition")

			Expect(result).To(BeFalse())
		})

		It("IsFalse should return true", func() {
			result := conditions.IsFalse(mockStatus, "TestCondition")

			Expect(result).To(BeTrue())
		})

		It("IsUnknown should return false", func() {
			result := conditions.IsUnknown(mockStatus, "TestCondition")

			Expect(result).To(BeFalse())
		})
	})

	When("condition is Unknown", func() {
		BeforeEach(func() {
			condition := metav1.Condition{
				Type:    "TestCondition",
				Status:  metav1.ConditionUnknown,
				Reason:  "TestReason",
				Message: "Test message",
			}
			mockStatus.SetConditions([]metav1.Condition{condition})
		})

		It("IsTrue should return false", func() {
			result := conditions.IsTrue(mockStatus, "TestCondition")

			Expect(result).To(BeFalse())
		})

		It("IsFalse should return false", func() {
			result := conditions.IsFalse(mockStatus, "TestCondition")

			Expect(result).To(BeFalse())
		})

		It("IsUnknown should return true", func() {
			result := conditions.IsUnknown(mockStatus, "TestCondition")

			Expect(result).To(BeTrue())
		})
	})

	When("multiple conditions exist", func() {
		BeforeEach(func() {
			condition1 := metav1.Condition{
				Type:    "Condition1",
				Status:  metav1.ConditionTrue,
				Reason:  "Reason1",
				Message: "Message1",
			}
			condition2 := metav1.Condition{
				Type:    "Condition2",
				Status:  metav1.ConditionFalse,
				Reason:  "Reason2",
				Message: "Message2",
			}
			mockStatus.SetConditions([]metav1.Condition{condition1, condition2})
		})

		It("Get should return the correct condition", func() {
			condition1 := conditions.Get(mockStatus, "Condition1")
			condition2 := conditions.Get(mockStatus, "Condition2")

			Expect(condition1).ToNot(BeNil())
			Expect(condition1.Type).To(Equal("Condition1"))
			Expect(condition1.Status).To(Equal(metav1.ConditionTrue))

			Expect(condition2).ToNot(BeNil())
			Expect(condition2.Type).To(Equal("Condition2"))
			Expect(condition2.Status).To(Equal(metav1.ConditionFalse))
		})
	})

	When("setting a new condition", func() {
		It("should set a condition", func() {
			beforeTime := time.Now()
			conditions.Set(mockStatus, testCondition)
			afterTime := time.Now()

			Expect(len(mockStatus.GetConditions())).To(Equal(1))
			Expect(mockStatus.GetConditions()[0].Type).To(Equal(testCondition.Type))
			Expect(mockStatus.GetConditions()[0].Status).To(Equal(testCondition.Status))
			Expect(mockStatus.GetConditions()[0].Reason).To(Equal(testCondition.Reason))
			Expect(mockStatus.GetConditions()[0].Message).To(Equal(testCondition.Message))

			// Check that LastTransitionTime was set
			lastTransitionTime := mockStatus.GetConditions()[0].LastTransitionTime.Time
			Expect(lastTransitionTime).To(BeTemporally("~", beforeTime, 1*time.Second))
			Expect(lastTransitionTime).To(BeTemporally("~", afterTime, 1*time.Second))
		})
	})

	When("replacing existing condition of same type", func() {
		BeforeEach(func() {
			// Set initial condition with time 5 seconds ago
			pastTime := metav1.NewTime(time.Now().Add(-5 * time.Second))
			initialCondition := metav1.Condition{
				Type:               "TestCondition",
				Status:             metav1.ConditionFalse,
				Reason:             "InitialReason",
				Message:            "Initial message",
				LastTransitionTime: pastTime,
			}
			conditions.Set(mockStatus, initialCondition)
		})

		It("should replace existing condition of same type", func() {
			// Get the original transition time
			originalTransitionTime := mockStatus.GetConditions()[0].LastTransitionTime.Time

			// Set new condition with same type
			newCondition := metav1.Condition{
				Type:    "TestCondition",
				Status:  metav1.ConditionTrue,
				Reason:  "NewReason",
				Message: "New message",
			}

			beforeTime := time.Now()
			conditions.Set(mockStatus, newCondition)
			afterTime := time.Now()

			Expect(mockStatus.GetConditions()).To(SatisfyAll(
				HaveLen(1),
				ContainElement(MatchFields(IgnoreExtras, Fields{
					"Type":    Equal(newCondition.Type),
					"Status":  Equal(newCondition.Status),
					"Reason":  Equal(newCondition.Reason),
					"Message": Equal(newCondition.Message),
				})),
			))

			// Check that LastTransitionTime was updated
			newTransitionTime := mockStatus.GetConditions()[0].LastTransitionTime.Time
			Expect(newTransitionTime).To(BeTemporally(">", originalTransitionTime))
			Expect(newTransitionTime).To(BeTemporally("~", beforeTime, 1*time.Second))
			Expect(newTransitionTime).To(BeTemporally("~", afterTime, 1*time.Second))
		})
	})

	When("setting multiple conditions of different types", func() {
		It("should add multiple conditions of different types", func() {
			condition1 := metav1.Condition{
				Type:    "Condition1",
				Status:  metav1.ConditionTrue,
				Reason:  "Reason1",
				Message: "Message1",
			}
			condition2 := metav1.Condition{
				Type:    "Condition2",
				Status:  metav1.ConditionFalse,
				Reason:  "Reason2",
				Message: "Message2",
			}

			conditions.Set(mockStatus, condition1)
			conditions.Set(mockStatus, condition2)

			// Check that both conditions exist with correct properties
			conditions := mockStatus.GetConditions()
			Expect(conditions).To(HaveLen(2))

			// Find each condition by type and verify properties
			var found1, found2 bool
			for _, cond := range conditions {
				switch cond.Type {
				case "Condition1":
					Expect(cond.Status).To(Equal(metav1.ConditionTrue))
					Expect(cond.Reason).To(Equal("Reason1"))
					Expect(cond.Message).To(Equal("Message1"))
					found1 = true
				case "Condition2":
					Expect(cond.Status).To(Equal(metav1.ConditionFalse))
					Expect(cond.Reason).To(Equal("Reason2"))
					Expect(cond.Message).To(Equal("Message2"))
					found2 = true
				}
			}
			Expect(found1).To(BeTrue())
			Expect(found2).To(BeTrue())
		})
	})

	Describe("RemoveIfPresent", func() {
		It("removes the condition and returns true when it exists", func() {
			conditions.Set(mockStatus, testCondition)

			removed := conditions.RemoveIfPresent(mockStatus, testCondition.Type)

			Expect(removed).To(BeTrue())
			Expect(conditions.Get(mockStatus, testCondition.Type)).To(BeNil())
		})

		It("returns false and changes nothing when the condition doesn't exist", func() {
			removed := conditions.RemoveIfPresent(mockStatus, "NonExistentCondition")

			Expect(removed).To(BeFalse())
			Expect(mockStatus.GetConditions()).To(BeEmpty())
		})

		It("only removes the named condition, leaving others untouched", func() {
			otherCondition := metav1.Condition{
				Type:    "OtherCondition",
				Status:  metav1.ConditionTrue,
				Reason:  "OtherReason",
				Message: "Other message",
			}
			conditions.Set(mockStatus, testCondition)
			conditions.Set(mockStatus, otherCondition)

			removed := conditions.RemoveIfPresent(mockStatus, testCondition.Type)

			Expect(removed).To(BeTrue())
			Expect(conditions.Get(mockStatus, testCondition.Type)).To(BeNil())
			Expect(conditions.Get(mockStatus, otherCondition.Type)).ToNot(BeNil())
		})
	})

	Describe("Integration Tests", func() {
		It("should work with multiple conditions and status checks", func() {
			// Set multiple conditions
			readyCondition := metav1.Condition{
				Type:    "Ready",
				Status:  metav1.ConditionTrue,
				Reason:  "AllGood",
				Message: "Everything is working",
			}
			mountedCondition := metav1.Condition{
				Type:    "Mounted",
				Status:  metav1.ConditionFalse,
				Reason:  "NotMounted",
				Message: "Volume is not mounted",
			}
			unknownCondition := metav1.Condition{
				Type:    "Unknown",
				Status:  metav1.ConditionUnknown,
				Reason:  "Pending",
				Message: "Status unknown",
			}

			conditions.Set(mockStatus, readyCondition)
			conditions.Set(mockStatus, mountedCondition)
			conditions.Set(mockStatus, unknownCondition)

			// Test status checks
			Expect(conditions.IsTrue(mockStatus, "Ready")).To(BeTrue())
			Expect(conditions.IsFalse(mockStatus, "Mounted")).To(BeTrue())
			Expect(conditions.IsUnknown(mockStatus, "Unknown")).To(BeTrue())

			// Test getting conditions
			ready := conditions.Get(mockStatus, "Ready")
			Expect(ready).ToNot(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionTrue))

			mounted := conditions.Get(mockStatus, "Mounted")
			Expect(mounted).ToNot(BeNil())
			Expect(mounted.Status).To(Equal(metav1.ConditionFalse))

			unknown := conditions.Get(mockStatus, "Unknown")
			Expect(unknown).ToNot(BeNil())
			Expect(unknown.Status).To(Equal(metav1.ConditionUnknown))

			// Test SetConditionIfChanged
			sameReadyCondition := metav1.Condition{
				Type:    "Ready",
				Status:  metav1.ConditionTrue,
				Reason:  "AllGood",
				Message: "Everything is working",
			}
			changed := conditions.SetConditionIfChanged(mockStatus, sameReadyCondition)
			Expect(changed).To(BeFalse())

			differentReadyCondition := metav1.Condition{
				Type:    "Ready",
				Status:  metav1.ConditionFalse,
				Reason:  "SomethingWrong",
				Message: "Something went wrong",
			}
			changed = conditions.SetConditionIfChanged(mockStatus, differentReadyCondition)
			Expect(changed).To(BeTrue())

			// Verify the condition was updated
			updatedReady := conditions.Get(mockStatus, "Ready")
			Expect(updatedReady).ToNot(BeNil())
			Expect(updatedReady.Status).To(Equal(metav1.ConditionFalse))
			Expect(updatedReady.Reason).To(Equal("SomethingWrong"))
		})
	})
})
