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

	"github.com/deckhouse/storage-foundation/hooks/go/consts"
)

const (
	readyCASnapshot = "tls-handshake-ca"
	csiNFSModule    = "tls-handshake-csi-nfs-module"
	csiNFSHandover  = "tls-handshake-csi-nfs-handover"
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

var _ = registry.RegisterFunc(&pkg.HookConfig{
	Kubernetes: []pkg.KubernetesConfig{
		{
			Name: readyCASnapshot, APIVersion: "storage-foundation.deckhouse.io/v1alpha1", Kind: "KernelTrustedCA",
			ExecuteHookOnEvents: pointer(true), ExecuteHookOnSynchronization: pointer(true),
			JqFilter:     fmt.Sprintf(`{ready: (.status.observedGeneration == .metadata.generation and any(.status.conditions[]?; .type == "Ready" and .status == "True")), managedBy: (.metadata.labels[%q] // ""), handoverUID: (.metadata.annotations[%q] // "")}`, managedByLabel, handoverUID),
			AllowFailure: pointer(true),
		},
		{
			Name: csiNFSModule, APIVersion: "deckhouse.io/v1alpha1", Kind: "Module",
			NameSelector:        &pkg.NameSelector{MatchNames: []string{"csi-nfs"}},
			ExecuteHookOnEvents: pointer(true), ExecuteHookOnSynchronization: pointer(true),
			JqFilter: `([.status.conditions[]? | select(.type == "EnabledByModuleManager") | .status][0] // "Unknown")`, AllowFailure: pointer(true),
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

func reconcileReadyCA(_ context.Context, input *pkg.HookInput) error {
	cas := make([]caState, 0, len(input.Snapshots.Get(readyCASnapshot)))
	for _, snapshot := range input.Snapshots.Get(readyCASnapshot) {
		var state caState
		if err := snapshot.UnmarshalTo(&state); err != nil {
			return fmt.Errorf("decode KernelTrustedCA readiness: %w", err)
		}
		cas = append(cas, state)
	}

	csiModuleState := ""
	for _, snapshot := range input.Snapshots.Get(csiNFSModule) {
		if err := snapshot.UnmarshalTo(&csiModuleState); err != nil {
			return fmt.Errorf("decode csi-nfs Module state: %w", err)
		}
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
