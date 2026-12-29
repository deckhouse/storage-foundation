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

package holder

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

const (
	Prefix = "d8sf-holder-"

	RoleSource = "source"
	RoleTarget = "target"
)

// Role is the role of a holder pod, empty for a non DR pod.
func Role(pod metav1.Object) string {
	p, ok := pod.(*corev1.Pod)
	if !ok || p.Labels[kube.ModuleLabelKey] != kube.ModuleName || !strings.HasPrefix(p.Name, Prefix) {
		return ""
	}
	if Claim(p, Volume(Data, 0)) != "" {
		return RoleTarget
	}
	return RoleSource
}

// IsHolder tells whether the pod is a holder pod of the disaster recovery.
func IsHolder(pod metav1.Object) bool { return Role(pod) != "" }

func AddressAnnotationKey(role string) string {
	if role == RoleTarget {
		return drapi.TargetAddressAnnotationKey
	}
	return drapi.SourceAddressAnnotationKey
}

func Address(pod metav1.Object) string {
	if !IsHolder(pod) {
		return ""
	}
	return pod.GetAnnotations()[AddressAnnotationKey(Role(pod))]
}
