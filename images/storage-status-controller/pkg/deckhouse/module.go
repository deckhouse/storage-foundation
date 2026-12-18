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

// Package deckhouse declares the part of the Deckhouse Module resource
// (deckhouse.io/v1alpha1) that storage-status reads: the module's namespace
// and subsystems, which Deckhouse copies from the module's module.yaml.
package deckhouse

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// StorageSubsystem is the subsystem every storage module declares in its
	// module.yaml.
	StorageSubsystem = "storage"
)

var (
	SchemeGroupVersion = schema.GroupVersion{Group: "deckhouse.io", Version: "v1alpha1"}
	SchemeBuilder      = runtime.NewSchemeBuilder(addKnownTypes)
	AddToScheme        = SchemeBuilder.AddToScheme
)

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(SchemeGroupVersion, &Module{}, &ModuleList{})
	metav1.AddToGroupVersion(scheme, SchemeGroupVersion)
	return nil
}

type Module struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Properties ModuleProperties `json:"properties,omitempty"`
}

type ModuleProperties struct {
	Namespace  string   `json:"namespace,omitempty"`
	Subsystems []string `json:"subsystems,omitempty"`
}

type ModuleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []Module `json:"items"`
}

func (in *Module) DeepCopyInto(out *Module) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	if in.Properties.Subsystems != nil {
		out.Properties.Subsystems = make([]string, len(in.Properties.Subsystems))
		copy(out.Properties.Subsystems, in.Properties.Subsystems)
	}
}

func (in *Module) DeepCopy() *Module {
	if in == nil {
		return nil
	}
	out := new(Module)
	in.DeepCopyInto(out)
	return out
}

func (in *Module) DeepCopyObject() runtime.Object {
	return in.DeepCopy()
}

func (in *ModuleList) DeepCopyInto(out *ModuleList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		out.Items = make([]Module, len(in.Items))
		for i := range in.Items {
			in.Items[i].DeepCopyInto(&out.Items[i])
		}
	}
}

func (in *ModuleList) DeepCopy() *ModuleList {
	if in == nil {
		return nil
	}
	out := new(ModuleList)
	in.DeepCopyInto(out)
	return out
}

func (in *ModuleList) DeepCopyObject() runtime.Object {
	return in.DeepCopy()
}

// IsStorage reports whether the module declares the storage subsystem.
func (in *Module) IsStorage() bool {
	for _, subsystem := range in.Properties.Subsystems {
		if subsystem == StorageSubsystem {
			return true
		}
	}
	return false
}
