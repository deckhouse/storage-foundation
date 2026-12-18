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

package controller

import (
	"errors"
	"testing"

	"github.com/go-logr/logr"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestVAAWriteOutcome(t *testing.T) {
	gr := schema.GroupResource{Group: "storage.deckhouse.io", Resource: "volumeattachmentavailabilities"}

	if quiet, err := vaaWriteOutcome(logr.Discard(), k8errors.NewNotFound(gr, "vaa")); err != nil || !quiet {
		t.Fatalf("a vanished object must end the reconcile quietly, got %v, %v", err, quiet)
	}
	conflict := k8errors.NewConflict(gr, "vaa", errors.New("modified"))
	if quiet, err := vaaWriteOutcome(logr.Discard(), conflict); !k8errors.IsConflict(err) || !quiet {
		t.Fatalf("a conflict must be returned for a quiet requeue, got %v, %v", err, quiet)
	}
	boom := errors.New("boom")
	if quiet, err := vaaWriteOutcome(logr.Discard(), boom); err != boom || quiet {
		t.Fatalf("other errors must be reported, got %v, %v", err, quiet)
	}
}
