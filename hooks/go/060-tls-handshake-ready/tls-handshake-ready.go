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
	"fmt"

	"github.com/deckhouse/module-sdk/pkg"
	"github.com/deckhouse/module-sdk/pkg/registry"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/hooks/go/consts"
)

const (
	readyCASnapshot = "tls-handshake-ca"
	csiNFSHandover  = "tls-handshake-csi-nfs-handover"
	moduleV2Path    = "global.moduleV2Enabled"
	managedByLabel  = "storage.deckhouse.io/managed-by"
	handoverUID     = "storage.deckhouse.io/handover-uid"
	ownerCSINFS     = "csi-nfs"
	ownerFoundation = "storage-foundation"
)

type caState struct {
	Ready       bool   `json:"ready"`
	ManagedBy   string `json:"managedBy"`
	HandoverUID string `json:"handoverUID"`
}

type handoverState struct {
	UID             string `json:"uid"`
	ProtocolVersion string `json:"protocolVersion"`
	DesiredOwner    string `json:"desiredOwner"`
}

type ownershipState struct {
	HasReadyCA     bool
	HasActiveOwner bool
}

const (
	moduleEnabled  = "True"
	moduleDisabled = "False"
)

// The Module API version depends on the Deckhouse mode. Read it on
// synchronization, handover changes and a schedule instead of binding a
// watch to a version that may not be served.
var _ = registry.RegisterFunc(&pkg.HookConfig{
	Schedule: []pkg.ScheduleConfig{
		{Name: "refresh-module-state", Crontab: "*/10 * * * * *"},
	},
	Kubernetes: []pkg.KubernetesConfig{
		{
			Name: readyCASnapshot, APIVersion: "storage-foundation.deckhouse.io/v1alpha1", Kind: "KernelTrustedCA",
			ExecuteHookOnEvents: pointer(true), ExecuteHookOnSynchronization: pointer(true),
			JqFilter:     fmt.Sprintf(`{ready: (.status.observedGeneration == .metadata.generation and any(.status.conditions[]?; .type == "Ready" and .status == "True")), managedBy: (.metadata.labels[%q] // ""), handoverUID: (.metadata.annotations[%q] // "")}`, managedByLabel, handoverUID),
			AllowFailure: pointer(true),
		},
		{
			Name: csiNFSHandover, APIVersion: "v1", Kind: "ConfigMap",
			NameSelector:        &pkg.NameSelector{MatchNames: []string{"tlshd-handover"}},
			NamespaceSelector:   &pkg.NamespaceSelector{NameSelector: &pkg.NameSelector{MatchNames: []string{"d8-csi-nfs"}}},
			ExecuteHookOnEvents: pointer(true), ExecuteHookOnSynchronization: pointer(true),
			JqFilter:     `{uid: .metadata.uid, protocolVersion: (.data.protocolVersion // ""), desiredOwner: (.data.desiredOwner // "")}`,
			AllowFailure: pointer(true),
		},
	},
	Queue: fmt.Sprintf("modules/%s", consts.ModuleName),
}, reconcileReadyCA)

func reconcileReadyCA(ctx context.Context, input *pkg.HookInput) error {
	cas := make([]caState, 0, len(input.Snapshots.Get(readyCASnapshot)))
	for _, snapshot := range input.Snapshots.Get(readyCASnapshot) {
		var state caState
		if err := snapshot.UnmarshalTo(&state); err != nil {
			return fmt.Errorf("decode KernelTrustedCA readiness: %w", err)
		}
		cas = append(cas, state)
	}

	csiModuleState, err := effectiveCSINFSModuleState(ctx, input)
	if err != nil {
		return err
	}
	var handover *handoverState
	for _, snapshot := range input.Snapshots.Get(csiNFSHandover) {
		var state handoverState
		if err := snapshot.UnmarshalTo(&state); err != nil {
			return fmt.Errorf("decode csi-nfs handover: %w", err)
		}
		handover = &state
	}

	state := evaluateOwnership(cas, csiModuleState, handover)
	input.Values.Set(fmt.Sprintf("%s.internal.hasReadyCA", consts.ModuleName), state.HasReadyCA)
	input.Values.Set(fmt.Sprintf("%s.internal.hasActiveTLSHandshakeOwner", consts.ModuleName), state.HasActiveOwner)
	return nil
}

func effectiveCSINFSModuleState(ctx context.Context, input *pkg.HookInput) (string, error) {
	moduleV2 := input.Values.Get(moduleV2Path).Bool()
	version := "v1alpha1"
	if moduleV2 {
		version = "v1beta1"
	}
	cl, err := input.DC.GetK8sClient()
	if err != nil {
		return "Unknown", fmt.Errorf("create Kubernetes client: %w", err)
	}
	module := &unstructured.Unstructured{}
	module.SetGroupVersionKind(schema.GroupVersionKind{
		Group: "deckhouse.io", Version: version, Kind: "Module",
	})
	if err := cl.Get(ctx, client.ObjectKey{Name: ownerCSINFS}, module); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "Unknown", fmt.Errorf("read %s Module/csi-nfs: %w", version, err)
	}

	if moduleV2 {
		enabled, found, err := unstructured.NestedBool(module.Object, "status", "enabled")
		if err != nil {
			return "Unknown", fmt.Errorf("read Module/csi-nfs effective enabled state: %w", err)
		}
		if !found {
			return "Unknown", nil
		}
		if enabled {
			return moduleEnabled, nil
		}
		return moduleDisabled, nil
	}

	conditions, found, err := unstructured.NestedSlice(module.Object, "status", "conditions")
	if err != nil {
		return "Unknown", fmt.Errorf("read %s Module/csi-nfs conditions: %w", version, err)
	}
	if !found {
		return "Unknown", nil
	}
	return moduleStateFromConditions(conditions), nil
}

func moduleStateFromConditions(conditions []interface{}) string {
	for _, raw := range conditions {
		condition, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if condition["type"] == "EnabledByModuleManager" {
			status, ok := condition["status"].(string)
			if ok && (status == moduleEnabled || status == moduleDisabled) {
				return status
			}
			return "Unknown"
		}
	}
	return "Unknown"
}

func evaluateOwnership(cas []caState, csiModuleState string, handover *handoverState) ownershipState {
	if csiModuleState != "" && csiModuleState != moduleEnabled && csiModuleState != moduleDisabled {
		return ownershipState{}
	}
	csiEnabled := csiModuleState == moduleEnabled
	validHandover := handover != nil && handover.ProtocolVersion == "1" &&
		(handover.DesiredOwner == ownerCSINFS || handover.DesiredOwner == ownerFoundation)
	if csiEnabled && !validHandover {
		return ownershipState{}
	}

	state := ownershipState{HasActiveOwner: !csiEnabled || handover.DesiredOwner == ownerFoundation}
	for _, ca := range cas {
		if !ca.Ready {
			continue
		}
		if ca.ManagedBy != ownerCSINFS {
			state.HasReadyCA = true
			continue
		}
		if csiEnabled && ca.HandoverUID == handover.UID {
			state.HasReadyCA = true
		}
	}
	return state
}

func pointer[T any](v T) *T { return &v }
