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

package replica

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/usermodehelper"
)

func (n *Node) HandleHelperRequest(ctx context.Context, req usermodehelper.Request) usermodehelper.Response {
	if req.Event == usermodehelper.EventDisconnected {
		if n.Get(req.Resource).Disconnecting {
			return usermodehelper.Response{}
		}
		unlock := n.Lock(req.Resource)
		defer unlock()
		if err := n.ArmAll(ctx, req.Resource); err != nil {
			log.FromContext(ctx).Error(err, "snapshotting a disconnected replica", "resource", req.Resource)
		}
		return usermodehelper.Response{}
	}
	res, err := n.DRBD.Status(ctx, req.Resource)
	rs := n.Get(req.Resource)
	if err != nil || !rs.KnowsVolume(res, req.Minor) {
		n.Refused(req.Resource)
		return usermodehelper.Response{ExitCode: usermodehelper.ExitNotReconciled, Message: "replica not reconciled yet"}
	}
	unlock := n.Lock(req.Resource)
	defer unlock()
	if err := n.ArmAll(ctx, req.Resource); err != nil {
		n.Refused(req.Resource)
		return usermodehelper.Response{ExitCode: usermodehelper.ExitArmFailed, Message: err.Error()}
	}
	return usermodehelper.Response{}
}
