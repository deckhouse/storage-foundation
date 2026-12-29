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

package controllers

import (
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/controllers/source"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/controllers/target"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/csiproxy"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/dmsetup"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/replica"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/usermodehelper"
)

type Options struct {
	// Namespace is the namespace of the module.
	Namespace string
	NodeName  string
	Backings  csiproxy.Backings
	Replicas  *replica.Node
	Kicks     source.Kicks
	DRBD      *drbdconverge.DRBD
	DM        *dmsetup.Tool
	Helper    *usermodehelper.Host
}

func BuildAll(mgr ctrl.Manager, o Options) error {
	c, live := mgr.GetClient(), mgr.GetAPIReader()
	if err := (&source.Reconciler{
		Client: c, APIReader: live, Namespace: o.Namespace, NodeName: o.NodeName, Backings: o.Backings, Kicks: o.Kicks, DRBD: o.DRBD,
	}).SetupWithManager(mgr); err != nil {
		return err
	}
	return (&target.Reconciler{
		Client: c, APIReader: live, Namespace: o.Namespace, NodeName: o.NodeName, Replicas: o.Replicas,
		DRBD: o.DRBD, DM: o.DM, Helper: o.Helper,
	}).SetupWithManager(mgr)
}
