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

// Package reconcileutil holds helpers shared by the storage status reconcilers.
package reconcileutil

import (
	"github.com/go-logr/logr"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// QuietConflict turns an optimistic-concurrency conflict into a quiet retry.
// The agent and the controller both write the status of the same objects, so a
// "the object has been modified" conflict is routine. Returned as an error it
// would be logged as a Reconciler error and counted in the reconcile error
// metric; as a requeue it goes through the same rate-limited queue, re-reads
// the object and tries again without either. Any other error is returned
// unchanged.
func QuietConflict(log logr.Logger, result reconcile.Result, err error) (reconcile.Result, error) {
	if err != nil && k8errors.IsConflict(err) {
		log.V(1).Info("Object was modified concurrently, requeueing", "reason", err.Error())
		return reconcile.Result{Requeue: true}, nil
	}
	return result, err
}
