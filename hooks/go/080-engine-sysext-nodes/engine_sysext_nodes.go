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

package enginesysextnodes

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/deckhouse/module-sdk/pkg"
	objectpatch "github.com/deckhouse/module-sdk/pkg/object-patch"
	"github.com/deckhouse/module-sdk/pkg/registry"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/deckhouse/storage-foundation/hooks/go/consts"
)

const (
	nodeGroupsSnapshot = "engineSysextNodeGroups"
	drbdNodesSnapshot  = "engineSysextDRBDNodes"
	nfsv3NodesSnapshot = "engineSysextNFSV3Nodes"

	valuesPath = consts.ModuleName + ".internal.engineSysext"

	nodeGroupLabel   = "node.deckhouse.io/group"
	drbdVersionLabel = "storage.deckhouse.io/sds-replicated-volume-drbd"
	nfsv3Label       = "storage.deckhouse.io/csi-nfs-v3"

	systemTypeDeckhouseEngine = "DeckhouseEngine"
	systemTypeLegacyImmutable = "Immutable"

	drbdRequestPrefix  = consts.ModulePluralName + "-drbd"
	nfsv3RequestPrefix = consts.ModulePluralName + "-nfsv3"

	maxRequestNameLen = 253
)

var (
	nodeGroupsJqFilter = `{name: .metadata.name, systemType: (.spec.systemType // "")}`
	drbdNodesJqFilter  = fmt.Sprintf(
		`{nodeName: .metadata.name, nodeGroup: (.metadata.labels[%q] // ""), version: (.metadata.labels[%q] // "")}`,
		nodeGroupLabel, drbdVersionLabel,
	)
	nfsv3NodesJqFilter = fmt.Sprintf(
		`{nodeName: .metadata.name, nodeGroup: (.metadata.labels[%q] // ""), hasLabel: (.metadata.labels | has(%q)), value: (.metadata.labels[%q] // "")}`,
		nodeGroupLabel, nfsv3Label, nfsv3Label,
	)
)

var _ = registry.RegisterFunc(
	&pkg.HookConfig{
		OnBeforeHelm: &pkg.OrderedConfig{Order: 10},
		Queue:        fmt.Sprintf("modules/%s", consts.ModuleName),
		Kubernetes: []pkg.KubernetesConfig{
			{
				Name:         nodeGroupsSnapshot,
				APIVersion:   "deckhouse.io/v1",
				Kind:         "NodeGroup",
				JqFilter:     nodeGroupsJqFilter,
				AllowFailure: ptrBool(true),
			},
			{
				Name:       drbdNodesSnapshot,
				APIVersion: "v1",
				Kind:       "Node",
				LabelSelector: &metav1.LabelSelector{
					MatchExpressions: []metav1.LabelSelectorRequirement{
						{Key: drbdVersionLabel, Operator: metav1.LabelSelectorOpExists},
					},
				},
				JqFilter: drbdNodesJqFilter,
			},
			{
				Name:       nfsv3NodesSnapshot,
				APIVersion: "v1",
				Kind:       "Node",
				LabelSelector: &metav1.LabelSelector{
					MatchExpressions: []metav1.LabelSelectorRequirement{
						{Key: nfsv3Label, Operator: metav1.LabelSelectorOpExists},
					},
				},
				JqFilter: nfsv3NodesJqFilter,
			},
		},
	},
	discoverEngineSysextNodes,
)

func ptrBool(v bool) *bool { return &v }

// NodeGroup holds the subset of NodeGroup fields needed to identify Deckhouse Engine groups.
type NodeGroup struct {
	Name       string `json:"name"`
	SystemType string `json:"systemType"`
}

// DRBDSnapshot holds the subset of Node fields needed to render a per-node DRBD request.
type DRBDSnapshot struct {
	NodeName  string `json:"nodeName"`
	NodeGroup string `json:"nodeGroup"`
	Version   string `json:"version"`
}

// NFSV3Snapshot holds the subset of Node fields needed to render a per-node NFSv3 request.
type NFSV3Snapshot struct {
	NodeName  string `json:"nodeName"`
	NodeGroup string `json:"nodeGroup"`
	HasLabel  bool   `json:"hasLabel"`
	Value     string `json:"value"`
}

// DRBDNode is a Deckhouse Engine node that requested a specific DRBD sysext version.
type DRBDNode struct {
	NodeName    string `json:"nodeName"`
	Version     string `json:"version"`
	RequestName string `json:"requestName"`
}

// NFSV3Node is a Deckhouse Engine node that requested the NFSv3 sysext.
type NFSV3Node struct {
	NodeName    string `json:"nodeName"`
	RequestName string `json:"requestName"`
}

// Values is published under storageFoundation.internal.engineSysext.
type Values struct {
	// HasEngineNodeGroups gates every system extension request: without a Deckhouse
	// Engine NodeGroup node-manager has nowhere to deliver one.
	HasEngineNodeGroups bool        `json:"hasEngineNodeGroups"`
	DRBDNodes           []DRBDNode  `json:"drbdNodes"`
	NFSV3Nodes          []NFSV3Node `json:"nfsv3Nodes"`
}

func isDeckhouseEngine(systemType string) bool {
	return systemType == systemTypeDeckhouseEngine || systemType == systemTypeLegacyImmutable
}

// requestName builds a valid Kubernetes DNS subdomain name (at most 253 chars)
// for a per-node NodeExtensionRequest. Long node names are truncated with a
// deterministic hash suffix so distinct nodes cannot collide.
func requestName(prefix, nodeName string) string {
	full := prefix + "-" + nodeName
	if len(full) <= maxRequestNameLen {
		return full
	}
	sum := sha256.Sum256([]byte(nodeName))
	suffix := "-" + hex.EncodeToString(sum[:4])
	head := strings.TrimRight(full[:maxRequestNameLen-len(suffix)], "-.")
	return head + suffix
}

// Evaluate reports whether the cluster has Deckhouse Engine NodeGroups, filters
// labeled nodes down to them and returns deterministically sorted slices ready for Helm rendering.
func Evaluate(groups []NodeGroup, drbd []DRBDSnapshot, nfsv3 []NFSV3Snapshot) Values {
	engineGroups := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		if g.Name != "" && isDeckhouseEngine(g.SystemType) {
			engineGroups[g.Name] = struct{}{}
		}
	}

	drbdSeen := make(map[string]struct{}, len(drbd))
	drbdNodes := make([]DRBDNode, 0, len(drbd))
	for _, n := range drbd {
		if n.NodeName == "" || n.Version == "" {
			continue
		}
		if _, ok := engineGroups[n.NodeGroup]; !ok {
			continue
		}
		if _, dup := drbdSeen[n.NodeName]; dup {
			continue
		}
		drbdSeen[n.NodeName] = struct{}{}
		drbdNodes = append(drbdNodes, DRBDNode{
			NodeName:    n.NodeName,
			Version:     n.Version,
			RequestName: requestName(drbdRequestPrefix, n.NodeName),
		})
	}
	slices.SortFunc(drbdNodes, func(a, b DRBDNode) int {
		return cmp.Compare(a.NodeName, b.NodeName)
	})

	nfsv3Seen := make(map[string]struct{}, len(nfsv3))
	nfsv3Nodes := make([]NFSV3Node, 0, len(nfsv3))
	for _, n := range nfsv3 {
		if n.NodeName == "" || !n.HasLabel || n.Value != "" {
			continue
		}
		if _, ok := engineGroups[n.NodeGroup]; !ok {
			continue
		}
		if _, dup := nfsv3Seen[n.NodeName]; dup {
			continue
		}
		nfsv3Seen[n.NodeName] = struct{}{}
		nfsv3Nodes = append(nfsv3Nodes, NFSV3Node{
			NodeName:    n.NodeName,
			RequestName: requestName(nfsv3RequestPrefix, n.NodeName),
		})
	}
	slices.SortFunc(nfsv3Nodes, func(a, b NFSV3Node) int {
		return cmp.Compare(a.NodeName, b.NodeName)
	})

	return Values{
		HasEngineNodeGroups: len(engineGroups) > 0,
		DRBDNodes:           drbdNodes,
		NFSV3Nodes:          nfsv3Nodes,
	}
}

func discoverEngineSysextNodes(_ context.Context, input *pkg.HookInput) error {
	groups, err := objectpatch.UnmarshalToStruct[NodeGroup](input.Snapshots, nodeGroupsSnapshot)
	if err != nil {
		return fmt.Errorf("unmarshal %s: %w", nodeGroupsSnapshot, err)
	}
	drbd, err := objectpatch.UnmarshalToStruct[DRBDSnapshot](input.Snapshots, drbdNodesSnapshot)
	if err != nil {
		return fmt.Errorf("unmarshal %s: %w", drbdNodesSnapshot, err)
	}
	nfsv3, err := objectpatch.UnmarshalToStruct[NFSV3Snapshot](input.Snapshots, nfsv3NodesSnapshot)
	if err != nil {
		return fmt.Errorf("unmarshal %s: %w", nfsv3NodesSnapshot, err)
	}
	input.Values.Set(valuesPath, Evaluate(groups, drbd, nfsv3))
	return nil
}
