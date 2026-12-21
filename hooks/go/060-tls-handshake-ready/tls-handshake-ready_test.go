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

package hooks_common

import (
	"context"
	"testing"

	"github.com/deckhouse/module-sdk/pkg"
	"github.com/deckhouse/module-sdk/testing/helpers"
	sdkmock "github.com/deckhouse/module-sdk/testing/mock"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestEvaluateOwnership(t *testing.T) {
	other := caState{Ready: true}
	csi := func(uid string) caState { return caState{Ready: true, ManagedBy: ownerCSINFS, HandoverUID: uid} }
	for name, tc := range map[string]struct {
		cas      []caState
		module   string
		handover *handoverState
		want     ownershipState
	}{
		"other source without csi-nfs":           {[]caState{other}, "", nil, ownershipState{true, true}},
		"disabled csi source is ignored":         {[]caState{csi("old")}, moduleDisabled, nil, ownershipState{false, true}},
		"unknown module state fails closed":      {[]caState{other}, "Unknown", nil, ownershipState{}},
		"enabled without marker fails closed":    {[]caState{other}, moduleEnabled, nil, ownershipState{}},
		"unknown protocol fails closed":          {[]caState{other}, moduleEnabled, &handoverState{ProtocolVersion: "2", DesiredOwner: ownerFoundation}, ownershipState{}},
		"unknown owner fails closed":             {[]caState{other}, moduleEnabled, &handoverState{ProtocolVersion: "1", DesiredOwner: "other"}, ownershipState{}},
		"csi owner keeps foundation passive":     {[]caState{csi("current")}, moduleEnabled, &handoverState{UID: "current", ProtocolVersion: "1", DesiredOwner: ownerCSINFS}, ownershipState{true, false}},
		"foundation owns current csi source":     {[]caState{csi("current")}, moduleEnabled, &handoverState{UID: "current", ProtocolVersion: "1", DesiredOwner: ownerFoundation}, ownershipState{true, true}},
		"stale handover uid excludes csi source": {[]caState{csi("old")}, moduleEnabled, &handoverState{UID: "current", ProtocolVersion: "1", DesiredOwner: ownerFoundation}, ownershipState{false, true}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := evaluateOwnership(tc.cas, tc.module, tc.handover); got != tc.want {
				t.Fatalf("evaluateOwnership() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPointer(t *testing.T) {
	if v := pointer(true); v == nil || !*v {
		t.Fatal("pointer must preserve the value")
	}
}

func TestModuleStateFromConditions(t *testing.T) {
	for name, tc := range map[string]struct {
		conditions []interface{}
		want       string
	}{
		"enabled": {
			conditions: []interface{}{map[string]interface{}{"type": "EnabledByModuleManager", "status": "True"}},
			want:       moduleEnabled,
		},
		"disabled": {
			conditions: []interface{}{map[string]interface{}{"type": "EnabledByModuleManager", "status": "False"}},
			want:       moduleDisabled,
		},
		"condition absent": {
			conditions: []interface{}{map[string]interface{}{"type": "Ready", "status": "True"}},
			want:       "Unknown",
		},
		"invalid status": {
			conditions: []interface{}{map[string]interface{}{"type": "EnabledByModuleManager", "status": "Unknown"}},
			want:       "Unknown",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := moduleStateFromConditions(tc.conditions); got != tc.want {
				t.Fatalf("moduleStateFromConditions() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEffectiveCSINFSModuleStateUsesV2Status(t *testing.T) {
	module := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1beta1",
		"kind":       "Module",
		"metadata":   map[string]interface{}{"name": ownerCSINFS},
		"spec":       map[string]interface{}{"enabled": false},
		"status":     map[string]interface{}{"enabled": true},
	}}
	client := fake.NewClientBuilder().WithObjects(module).Build()
	k8sClient := hookK8sClient{Client: client}
	dc := sdkmock.NewDependencyContainerMock(t)
	dc.GetK8sClientMock.Set(func(_ ...pkg.KubernetesOption) (pkg.KubernetesClient, error) {
		return k8sClient, nil
	})
	values := helpers.NewValues(map[string]interface{}{
		"global": map[string]interface{}{"moduleV2Enabled": true},
	})
	input := helpers.NewInputBuilder(t).WithValues(values).WithDependencyContainer(dc).Build()

	state, err := effectiveCSINFSModuleState(context.Background(), input)
	if err != nil {
		t.Fatalf("effectiveCSINFSModuleState() error = %v", err)
	}
	if state != moduleEnabled {
		t.Fatalf("effectiveCSINFSModuleState() = %q, want %q", state, moduleEnabled)
	}
	if err := client.Delete(context.Background(), module); err != nil {
		t.Fatal(err)
	}
	state, err = effectiveCSINFSModuleState(context.Background(), input)
	if err != nil || state != "" {
		t.Fatalf("absent csi-nfs: effectiveCSINFSModuleState() = %q, %v; want empty state and no error", state, err)
	}
}

type hookK8sClient struct {
	ctrlclient.Client
}

func (hookK8sClient) Dynamic() dynamic.Interface {
	return nil
}
