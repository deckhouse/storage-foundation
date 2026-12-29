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

package replica

import (
	"testing"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
)

func TestGetReturnsACopy(t *testing.T) {
	r := &Registry{}
	r.Update("sfr-r-x", true, func(rs *Replica) {
		f := &DiskFailure{}
		rs.AddVolume(0, resyncsnap.Layout{}).Failure = f
	})
	c := r.Get("sfr-r-x")
	c.Volumes[0].Point = true
	c.Volumes[0].Failure.Next = time.Now()
	if got := r.Get("sfr-r-x").Volumes[0]; got.Point || !got.Failure.Next.IsZero() {
		t.Fatal("a copy changes the registry")
	}
}

func TestUpdateWithoutCreateSkipsAMissingReplica(t *testing.T) {
	r := &Registry{}
	r.Update("sfr-r-x", false, func(*Replica) { t.Fatal("ran on a missing replica") })
	if r.replicas["sfr-r-x"] != nil {
		t.Fatal("made a replica")
	}
}
