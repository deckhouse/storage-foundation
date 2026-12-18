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

package interceptor

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// Funcs is a type alias for interceptor.Funcs to make it easier to use
type Funcs = interceptor.Funcs

// CleanupInterface defines the interface for objects that need cleanup
type CleanupInterface interface {
	Cleanup(func())
}

// OperationFlags defines which operations to set
type OperationFlags uint16

const (
	Get OperationFlags = 1 << iota
	List
	Create
	Delete
	DeleteAllOf
	Update
	Patch
	Apply
	Watch
	SubResourceGet
	SubResourceCreate
	SubResourceUpdate
	SubResourcePatch

	// Convenience combinations
	UpdateOpts = Update | Patch | Apply | SubResourceUpdate | SubResourcePatch
	ReadOps    = Get | List | Watch | SubResourceGet
	ModifyOps  = Create | Delete | DeleteAllOf | Update | Patch | Apply | SubResourceCreate | SubResourceUpdate | SubResourcePatch
	AllOps     = ReadOps | ModifyOps
)

// String returns a string representation of the operation flags
func (of OperationFlags) String() string {
	// Convenience combinations
	switch of {
	case ReadOps:
		return "ReadOps"
	case ModifyOps:
		return "ModifyOps"
	case AllOps:
		return "AllOps"
	case 0:
		return "None"
	}

	var flags []string

	// Individual operation flags
	if of&Get != 0 {
		flags = append(flags, "Get")
	}
	if of&List != 0 {
		flags = append(flags, "List")
	}
	if of&Create != 0 {
		flags = append(flags, "Create")
	}
	if of&Delete != 0 {
		flags = append(flags, "Delete")
	}
	if of&DeleteAllOf != 0 {
		flags = append(flags, "DeleteAllOf")
	}
	if of&Update != 0 {
		flags = append(flags, "Update")
	}
	if of&Patch != 0 {
		flags = append(flags, "Patch")
	}
	if of&Apply != 0 {
		flags = append(flags, "Apply")
	}
	if of&Watch != 0 {
		flags = append(flags, "Watch")
	}
	if of&SubResourceGet != 0 {
		flags = append(flags, "SubResourceGet")
	}
	if of&SubResourceCreate != 0 {
		flags = append(flags, "SubResourceCreate")
	}
	if of&SubResourceUpdate != 0 {
		flags = append(flags, "SubResourceUpdate")
	}
	if of&SubResourcePatch != 0 {
		flags = append(flags, "SubResourcePatch")
	}

	if len(flags) == 0 {
		return "None"
	}
	return strings.Join(flags, "|")
}

// ResourceAction represents a specific resource and action combination
type ResourceAction struct {
	Resource    string
	Action      OperationFlags
	SubResource string // Empty for regular operations, "status" for status subresource, etc.
}

// OperationTracker tracks client operations using simple counters
type OperationTracker struct {
	// counters is a map of ResourceAction -> *int64
	counters map[ResourceAction]*int64
	// unexpectedCounter tracks operations we don't have dedicated counters for
	unexpectedCounter *int64
	// logger for tracing operations
	logger logr.Logger
	// scheme for GVK resolution
	scheme *runtime.Scheme
}

// NewOperationTracker creates a new operation tracker
func NewOperationTracker(cleanup CleanupInterface, logger logr.Logger, scheme *runtime.Scheme) *OperationTracker {
	ot := &OperationTracker{
		counters: make(map[ResourceAction]*int64),
		logger:   logger,
		scheme:   scheme,
	}

	cleanup.Cleanup(ot.cleanup)

	return ot
}

// getResourceName gets the resource name from a client.Object using GVK
func (ot *OperationTracker) getResourceName(obj client.Object) string {
	gvk, err := apiutil.GVKForObject(obj, ot.scheme)
	if err != nil {
		// Fallback to %T if GVK resolution fails
		ot.logger.Error(err, "Failed to get GVK for object, falling back to type name",
			"objectType", fmt.Sprintf("%T", obj))
		return fmt.Sprintf("%T", obj)
	}
	return gvk.String()
}

// getResourceNameFromList gets the resource name from a client.ObjectList using GVK
func (ot *OperationTracker) getResourceNameFromList(list client.ObjectList) string {
	gvk, err := apiutil.GVKForObject(list, ot.scheme)
	if err != nil {
		// Fallback to %T if GVK resolution fails
		ot.logger.Error(err, "Failed to get GVK for object list, falling back to type name",
			"objectType", fmt.Sprintf("%T", list))
		return fmt.Sprintf("%T", list)
	}
	return gvk.String()
}

// getResourceNameFromApplyConfig gets the resource name from a runtime.ApplyConfiguration
// Since ApplyConfiguration doesn't implement runtime.Object, we fall back to type name
func (ot *OperationTracker) getResourceNameFromApplyConfig(obj runtime.ApplyConfiguration) string {
	// ApplyConfiguration doesn't implement runtime.Object, so we can't use GVK resolution
	// Fall back to type name
	return fmt.Sprintf("%T", obj)
}

// SetCounters sets counters for multiple resources
func (ot *OperationTracker) SetCounters(ops OperationFlags, counter *int64, resources ...client.Object) {
	for _, resource := range resources {
		ot.setCounter(resource, ops, counter)
	}
}

// SetStatusCounters sets status counters for multiple resources
func (ot *OperationTracker) SetStatusCounters(ops OperationFlags, counter *int64, resources ...client.Object) {
	for _, resource := range resources {
		ot.setStatusCounter(resource, ops, counter)
	}
}

// SetCountersWithStatus sets both regular and status counters for multiple resources
func (ot *OperationTracker) SetCountersWithStatus(ops OperationFlags, counter *int64, resources ...client.Object) {
	for _, resource := range resources {
		ot.setCounter(resource, ops, counter)
		ot.setStatusCounter(resource, ops, counter)
	}
}

// setCounter is a private method that sets a counter for a specific resource and action
// It automatically registers both the object and its corresponding list type
func (ot *OperationTracker) setCounter(resource client.Object, ops OperationFlags, counter *int64) {
	resourceName := ot.getResourceName(resource)
	ot.setSubResourceCounter(resourceName, ops, "", counter)

	// Also register the corresponding list type for List and Watch operations
	if ops&(List|Watch) != 0 {
		listName := resourceName + "List"
		ot.setSubResourceCounter(listName, ops&(List|Watch), "", counter)
	}
}

// setStatusCounter is a private method that sets status counters
func (ot *OperationTracker) setStatusCounter(resource client.Object, ops OperationFlags, counter *int64) {
	resourceName := ot.getResourceName(resource)
	ot.setSubResourceCounter(resourceName, ops, "status", counter)
}

// setSubResourceCounter is a private method that sets a counter for a specific resource, action, and subresource
func (ot *OperationTracker) setSubResourceCounter(resourceName string, ops OperationFlags, subResource string, counter *int64) {
	if subResource == "" {
		for _, action := range []OperationFlags{Get,
			List,
			Create,
			Delete,
			DeleteAllOf,
			Update,
			Patch,
			Apply,
			Watch} {
			if action&ops != 0 {
				ra := ResourceAction{Resource: resourceName, Action: action, SubResource: subResource}
				ot.counters[ra] = counter
			}
		}
		return
	}

	for _, action := range []OperationFlags{
		SubResourceGet,
		SubResourceCreate,
		SubResourceUpdate,
		SubResourcePatch} {
		if action&ops != 0 {
			ra := ResourceAction{Resource: resourceName, Action: action, SubResource: subResource}
			ot.counters[ra] = counter
		}
	}
}

// SetUnexpectedCounter sets a counter for operations we don't have dedicated counters for
// This should be called during test setup when no operations are happening
func (ot *OperationTracker) SetUnexpectedCounter(counter *int64) {
	ot.unexpectedCounter = counter
}

// cleanup clears all registered counters (private method)
func (ot *OperationTracker) cleanup() {
	ot.counters = make(map[ResourceAction]*int64)
	ot.unexpectedCounter = nil
}

// incrementCounter increments the counter for a resource/action
func (ot *OperationTracker) incrementCounter(resource string, action OperationFlags) {
	ra := ResourceAction{Resource: resource, Action: action}
	operationName := action.String()

	if counter, exists := ot.counters[ra]; exists {
		atomic.AddInt64(counter, 1)
		ot.logger.V(1).Info("Expected operation",
			"operation", operationName,
			"resource", resource,
			"count", atomic.LoadInt64(counter))
	} else if ot.unexpectedCounter != nil {
		// If no dedicated counter is set, increment the unexpected counter
		atomic.AddInt64(ot.unexpectedCounter, 1)
		ot.logger.Error(nil, "Unexpected operation",
			"operation", operationName,
			"resource", resource,
			"unexpectedCount", atomic.LoadInt64(ot.unexpectedCounter))
	}
}

// incrementSubResourceCounter increments the counter for a resource/action/subresource
func (ot *OperationTracker) incrementSubResourceCounter(resource string, action OperationFlags, subResource string) {
	ra := ResourceAction{Resource: resource, Action: action, SubResource: subResource}
	operationName := action.String()

	if counter, exists := ot.counters[ra]; exists {
		atomic.AddInt64(counter, 1)
		ot.logger.V(1).Info("Expected operation",
			"operation", operationName,
			"resource", resource,
			"subResource", subResource,
			"count", atomic.LoadInt64(counter))
	} else if ot.unexpectedCounter != nil {
		// If no dedicated counter is set, increment the unexpected counter
		atomic.AddInt64(ot.unexpectedCounter, 1)
		ot.logger.Error(nil, "Unexpected operation",
			"operation", operationName,
			"resource", resource,
			"subResource", subResource,
			"unexpectedCount", atomic.LoadInt64(ot.unexpectedCounter))
	}
}

// CreateInterceptorFuncs creates interceptor functions for the fake client
func (ot *OperationTracker) CreateInterceptorFuncs() interceptor.Funcs {
	logger := ot.logger.WithName("interceptor")
	return interceptor.Funcs{
		Get: func(ctx context.Context, client client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("Get").Info("interceptor called", "resource", resourceName)
			ot.incrementCounter(resourceName, Get)
			return client.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, client client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			resourceName := ot.getResourceNameFromList(list)
			logger.WithName("List").Info("interceptor called", "resource", resourceName)
			ot.incrementCounter(resourceName, List)
			return client.List(ctx, list, opts...)
		},
		Create: func(ctx context.Context, client client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("Create").Info("interceptor called", "resource", resourceName)
			ot.incrementCounter(resourceName, Create)
			return client.Create(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, client client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("Delete").Info("interceptor called", "resource", resourceName)
			ot.incrementCounter(resourceName, Delete)
			return client.Delete(ctx, obj, opts...)
		},
		DeleteAllOf: func(ctx context.Context, client client.WithWatch, obj client.Object, opts ...client.DeleteAllOfOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("DeleteAllOf").Info("interceptor called", "resource", resourceName)
			ot.incrementCounter(resourceName, DeleteAllOf)
			return client.DeleteAllOf(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, client client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("Update").Info("interceptor called", "resource", resourceName)
			ot.incrementCounter(resourceName, Update)
			return client.Update(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, client client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("Patch").Info("interceptor called", "resource", resourceName)
			ot.incrementCounter(resourceName, Patch)
			return client.Patch(ctx, obj, patch, opts...)
		},
		Apply: func(ctx context.Context, client client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			resourceName := ot.getResourceNameFromApplyConfig(obj)
			logger.WithName("Apply").Info("interceptor called", "resource", resourceName)
			ot.incrementCounter(resourceName, Apply)
			return client.Apply(ctx, obj, opts...)
		},
		Watch: func(ctx context.Context, client client.WithWatch, obj client.ObjectList, opts ...client.ListOption) (watch.Interface, error) {
			resourceName := ot.getResourceNameFromList(obj)
			logger.WithName("Watch").Info("interceptor called", "resource", resourceName)
			ot.incrementCounter(resourceName, Watch)
			return client.Watch(ctx, obj, opts...)
		},
		SubResourceGet: func(ctx context.Context, client client.Client, subResourceName string, obj client.Object, subResource client.Object, opts ...client.SubResourceGetOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("SubResourceGet").Info("interceptor called", "resource", resourceName)
			ot.incrementSubResourceCounter(resourceName, SubResourceGet, subResourceName)
			return client.SubResource(subResourceName).Get(ctx, obj, subResource, opts...)
		},
		SubResourceCreate: func(ctx context.Context, client client.Client, subResourceName string, obj client.Object, subResource client.Object, opts ...client.SubResourceCreateOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("SubResourceCreate").Info("interceptor called", "resource", resourceName)
			ot.incrementSubResourceCounter(resourceName, SubResourceCreate, subResourceName)
			return client.SubResource(subResourceName).Create(ctx, obj, subResource, opts...)
		},
		SubResourceUpdate: func(ctx context.Context, client client.Client, subResourceName string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("SubResourceUpdate").Info("interceptor called", "resource", resourceName)
			ot.incrementSubResourceCounter(resourceName, SubResourceUpdate, subResourceName)
			return client.SubResource(subResourceName).Update(ctx, obj, opts...)
		},
		SubResourcePatch: func(ctx context.Context, client client.Client, subResourceName string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			resourceName := ot.getResourceName(obj)
			logger.WithName("SubResourcePatch").Info("interceptor called", "resource", resourceName)
			ot.incrementSubResourceCounter(resourceName, SubResourcePatch, subResourceName)
			return client.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
		},
	}
}
