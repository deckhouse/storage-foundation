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
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var moduleGVK = schema.GroupVersionKind{Group: "deckhouse.io", Version: "v1alpha1", Kind: "Module"}

type ModuleStatusPublisher struct {
	Client client.Client
	Reader client.Reader
	Now    func() time.Time
}

func (p *ModuleStatusPublisher) Publish(ctx context.Context, status, reason, message string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		module := &unstructured.Unstructured{}
		module.SetGroupVersionKind(moduleGVK)
		reader := p.Reader
		if reader == nil {
			reader = p.Client
		}
		if err := reader.Get(ctx, client.ObjectKey{Name: "storage-foundation"}, module); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return fmt.Errorf("read Module/storage-foundation: %w", err)
		}
		before := module.DeepCopy()
		conditions, _, err := unstructured.NestedSlice(module.Object, "status", "conditions")
		if err != nil {
			return err
		}
		index := -1
		var old map[string]interface{}
		for i, item := range conditions {
			if condition, ok := item.(map[string]interface{}); ok && condition["type"] == "TLSHandshakeReady" {
				index, old = i, condition
				break
			}
		}
		if old != nil && old["status"] == status && old["reason"] == reason && old["message"] == message {
			return nil
		}
		now := time.Now().UTC()
		if p.Now != nil {
			now = p.Now().UTC()
		}
		stamp := now.Format(time.RFC3339)
		transition := stamp
		if old != nil && old["status"] == status {
			if value, ok := old["lastTransitionTime"].(string); ok {
				transition = value
			}
		}
		condition := map[string]interface{}{"type": "TLSHandshakeReady", "status": status, "reason": reason, "message": message, "lastTransitionTime": transition, "lastProbeTime": stamp}
		if index < 0 {
			conditions = append(conditions, condition)
		} else {
			conditions[index] = condition
		}
		if err := unstructured.SetNestedSlice(module.Object, conditions, "status", "conditions"); err != nil {
			return err
		}
		return p.Client.Status().Patch(ctx, module, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	})
}
