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

package reconcileutil_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/go-logr/logr"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/deckhouse/storage-foundation/images/storage-status-common/reconcileutil"
)

func TestQuietConflict(t *testing.T) {
	conflict := k8errors.NewConflict(schema.GroupResource{Resource: "volumeattachmentavailabilities"}, "vaa", fmt.Errorf("the object has been modified"))

	res, err := reconcileutil.QuietConflict(logr.Discard(), reconcile.Result{RequeueAfter: time.Minute}, fmt.Errorf("updating status: %w", conflict))
	if err != nil || !res.Requeue || res.RequeueAfter != 0 {
		t.Fatalf("a (wrapped) conflict must become a quiet requeue, got %+v, %v", res, err)
	}

	other := fmt.Errorf("boom")
	res, err = reconcileutil.QuietConflict(logr.Discard(), reconcile.Result{RequeueAfter: time.Minute}, other)
	if err != other || res.RequeueAfter != time.Minute {
		t.Fatalf("other errors must pass through unchanged, got %+v, %v", res, err)
	}

	res, err = reconcileutil.QuietConflict(logr.Discard(), reconcile.Result{RequeueAfter: time.Second}, nil)
	if err != nil || res.RequeueAfter != time.Second {
		t.Fatalf("success must pass through unchanged, got %+v, %v", res, err)
	}
}
