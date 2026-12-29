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

package target

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/deckhouse/storage-foundation/api/drapi"
)

func sessionClaim(source, replica string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
		drapi.SourceSessionAnnotationKey:  source,
		drapi.ReplicaSessionAnnotationKey: replica,
	}}}
}

func TestTheSessionIsNamedOnlyWhenTheSourceNamedItOnAllTheClaims(t *testing.T) {
	if !sessionNamed([]*corev1.PersistentVolumeClaim{sessionClaim("m1", ""), sessionClaim("m2", "")}) {
		t.Fatal("claims that name the sessions of their metadata name the session")
	}
	if sessionNamed([]*corev1.PersistentVolumeClaim{sessionClaim("m1", ""), sessionClaim("", "")}) {
		t.Fatal("a claim with no session of the source leaves the session unnamed")
	}
}

func TestAReplicaIsInTheSessionOnlyWhenAllItsClaimsJoinedIt(t *testing.T) {
	if !inSession([]*corev1.PersistentVolumeClaim{sessionClaim("m1", "m1"), sessionClaim("m2", "m2")}) {
		t.Fatal("a replica whose claims joined the sessions of their metadata is in the session")
	}
	if inSession([]*corev1.PersistentVolumeClaim{sessionClaim("m1", "m1"), sessionClaim("m3", "m2")}) {
		t.Fatal("a replica with a claim of an old session gets all the data again")
	}
}
