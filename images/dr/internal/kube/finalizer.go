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

package kube

import (
	"context"
	"fmt"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/deckhouse/storage-foundation/api/drapi"
)

func RemoveFinalizer(ctx context.Context, c client.Client, obj client.Object, when func(client.Object) bool) error {
	key := client.ObjectKeyFromObject(obj)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur, ok := obj.DeepCopyObject().(client.Object)
		if !ok {
			return fmt.Errorf("copying %T", obj)
		}
		if err := c.Get(ctx, key, cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if when != nil && !when(cur) {
			return nil
		}
		base, ok := cur.DeepCopyObject().(client.Object)
		if !ok {
			return fmt.Errorf("copying %T", cur)
		}
		patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
		if !controllerutil.RemoveFinalizer(cur, drapi.Finalizer) {
			return nil
		}
		return client.IgnoreNotFound(c.Patch(ctx, cur, patch))
	})
}
