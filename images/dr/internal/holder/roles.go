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
	"k8s.io/apimachinery/pkg/types"
)

const SecretKey = "sharedSecret"

func Name(first types.UID) string { return Prefix + string(first) }

func SharedSecretName(name string) string {
	return "storage-replication-shared-secret-" + strings.TrimPrefix(name, Prefix)
}

func UnsealingKeyName(name string) string {
	return "storage-replication-unsealing-key-" + strings.TrimPrefix(name, Prefix)
}

// ResourceName is the DRBD resource of a
func ResourceName(pod *corev1.Pod) string {
	if Role(pod) == RoleTarget {
		return "sfr-r-" + strings.TrimPrefix(pod.Name, Prefix)
	}
	return "sfr-s-" + strings.TrimPrefix(pod.Name, Prefix)
}
