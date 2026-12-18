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

package controller

import (
	"testing"
	"time"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
)

// The lifecycle probe writes into a freshly provisioned volume as a non-root
// user, so the Pod must ask kubelet to hand the volume to its group.
func TestLifecyclePodSetsFSGroupOfProbeUser(t *testing.T) {
	r := &storageClassVolumeLifecycleReconciler{}
	pod := r.buildLifecyclePod(&v1alpha1.StorageClassAvailability{}, "scl-test", "test", time.Minute)

	sc := pod.Spec.SecurityContext
	if sc == nil || sc.FSGroup == nil || *sc.FSGroup != probeRunAsUserAndGroup {
		t.Fatalf("FSGroup = %v, want %d", sc, probeRunAsUserAndGroup)
	}
	if sc.RunAsUser == nil || *sc.RunAsUser != *sc.FSGroup {
		t.Fatalf("RunAsUser %v does not match FSGroup %d", sc.RunAsUser, *sc.FSGroup)
	}
}
