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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +k8s:deepcopy-gen=true
type CommonProbeStatus struct {
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// LastProbeTime is when the controller last attempted a probe for this
	// resource, regardless of the outcome. Unlike a Condition's
	// LastTransitionTime (which only moves when the status/reason/message
	// actually changes, so it freezes while a probe keeps succeeding
	// repeatedly), this is updated on every attempt -- it's what lets a
	// consumer tell "probing stopped happening a while ago" apart from
	// "probing keeps succeeding".
	// +optional
	LastProbeTime *metav1.Time `json:"lastProbeTime,omitempty"`
}

// GetConditions implements the conditions.Getter interface for CommonProbeStatus.
// It returns the list of conditions associated with this probe status.
func (c *CommonProbeStatus) GetConditions() []metav1.Condition {
	return c.Conditions
}

// SetConditions implements the conditions.Setter interface for CommonProbeStatus.
// It sets the list of conditions for this probe status.
func (c *CommonProbeStatus) SetConditions(conditions []metav1.Condition) {
	c.Conditions = conditions
}
