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

// Wrapper for sigs.k8s.io/cluster-api/util/conditions package
//
// Adding the functions returning bool if conditions are changed.
// All the rest of functions are wrapped to import just this package.
package conditions

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/cluster-api/util/conditions"
)

// Setter interface for setting conditions
type Setter = conditions.Setter

// Getter interface for getting conditions
type Getter = conditions.Getter

// SetConditionIfChanged sets a condition on a conditions.Setter and returns true if it was changed
func SetConditionIfChanged(status Setter, condition metav1.Condition) bool {
	oldCondition := Get(status, condition.Type)
	// Only update if condition actually changed
	if oldCondition == nil || oldCondition.Status != condition.Status || oldCondition.Reason != condition.Reason || oldCondition.Message != condition.Message {
		Set(status, condition)
		return true
	}
	return false
}

// Set sets the given condition on the object
func Set(status Setter, condition metav1.Condition) {
	conditions.Set(status, condition)
}

// Get returns the condition with the given type
func Get(status Getter, conditionType string) *metav1.Condition {
	return conditions.Get(status, conditionType)
}

// IsTrue returns true if the condition with the given type is True
func IsTrue(status Getter, conditionType string) bool {
	return conditions.IsTrue(status, conditionType)
}

// IsFalse returns true if the condition with the given type is False
func IsFalse(status Getter, conditionType string) bool {
	return conditions.IsFalse(status, conditionType)
}

// IsUnknown returns true if the condition with the given type is Unknown
func IsUnknown(status Getter, conditionType string) bool {
	return conditions.IsUnknown(status, conditionType)
}

// RemoveIfPresent deletes the condition with the given type if it exists,
// and returns true if it did -- for a condition that's found to no longer
// apply at all (as opposed to becoming Unknown), so a stale verdict from
// before that determination don't linger forever.
func RemoveIfPresent(status interface {
	Setter
	Getter
}, conditionType string) bool {
	if Get(status, conditionType) == nil {
		return false
	}
	conditions.Delete(status, conditionType)
	return true
}
