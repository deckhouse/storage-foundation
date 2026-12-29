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
	"encoding/json"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// PatchAnnotations sets the annotations on the object when they differ; an empty value removes one.
func PatchAnnotations(ctx context.Context, c client.Client, obj client.Object, set map[string]string) error {
	ann := obj.GetAnnotations()
	changed := false
	patch := make(map[string]any, len(set))
	for k, v := range set {
		if old, ok := ann[k]; v == "" && ok || v != "" && old != v {
			changed = true
		}
		if v == "" {
			patch[k] = nil
		} else {
			patch[k] = v
		}
	}
	if !changed {
		return nil
	}
	b, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": patch}})
	if err != nil {
		return err
	}
	return c.Patch(ctx, obj, client.RawPatch(types.MergePatchType, b))
}
