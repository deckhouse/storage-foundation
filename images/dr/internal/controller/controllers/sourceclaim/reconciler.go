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

package sourceclaim

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/eligibility"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/provision"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
	"github.com/deckhouse/storage-foundation/images/dr/internal/replstatus"
	"github.com/deckhouse/storage-foundation/images/dr/internal/sizing"
)

type Reconciler struct {
	Client client.Client
	Config provision.Config
	Peer   Peer
	Clock  clock.PassiveClock
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	if err := r.Client.Get(ctx, req.NamespacedName, pvc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if holder.IsServiceClaim(pvc.Name) {
		return ctrl.Result{}, provision.ReleaseServiceClaim(ctx, r.Client, pvc)
	}
	if pvc.Labels[drapi.SourceClaimUIDLabelKey] != "" {
		return ctrl.Result{}, nil
	}
	pod, err := r.replicatingPod(ctx, pvc)
	if err != nil {
		return ctrl.Result{}, err
	}
	old, _ := drapi.SourceStatusOf(pvc)
	peer := replicatedPeer(pod, old)
	if peer == "" {
		return ctrl.Result{}, replstatus.Write(ctx, r.Client, pvc, nil)
	}
	cur, keep, err := r.replication(ctx, pvc, pod, peer, old)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !keep {
		return ctrl.Result{RequeueAfter: time.Minute}, replstatus.Write(ctx, r.Client, pvc, nil)
	}
	if err := r.report(ctx, pvc, peer, old, cur); err != nil {
		return ctrl.Result{}, err
	}
	if pod == nil {
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

// replicatingPod is the oldest live pod that asks for the replication of the claim.
func (r *Reconciler) replicatingPod(ctx context.Context, pvc *corev1.PersistentVolumeClaim) (*corev1.Pod, error) {
	pods, err := eligibility.PodsWithClaim(ctx, r.Client, pvc.Namespace, pvc.Name)
	if err != nil {
		return nil, err
	}
	var res *corev1.Pod
	for i := range pods {
		p := &pods[i]
		if holder.IsHolder(p) || !kube.Live(p) || p.DeletionTimestamp != nil || drapi.ProjectPeer(p) == "" {
			continue
		}
		if res == nil || p.CreationTimestamp.Before(&res.CreationTimestamp) {
			res = p
		}
	}
	return res, nil
}

// replication tells how the claim is replicated to the peer.
func (r *Reconciler) replication(ctx context.Context, pvc *corev1.PersistentVolumeClaim, pod *corev1.Pod, peer string, old *drapi.SourceStatus) (cur drapi.Replication, keep bool, err error) {
	h, err := r.holderOf(ctx, pvc)
	if err != nil {
		return cur, false, err
	}
	if pod != nil {
		why, err := r.refusal(ctx, pvc, pod, h)
		if err != nil {
			return cur, false, err
		}
		if why != nil {
			return *why, true, nil
		}
	}
	t := r.target(ctx, pvc, peer)
	if pod == nil && (t.absent() || t.claim != nil && t.claim.DeletionTimestamp != nil && t.claim.Labels[drapi.SourceClaimUIDLabelKey] == string(pvc.UID)) {
		return cur, false, nil
	}
	if t.claim != nil {
		verdict, err := r.targetVerdict(ctx, pvc, t, h, peer)
		if err != nil {
			return cur, false, err
		}
		if verdict != nil {
			return *verdict, true, nil
		}
	}
	if pod == nil {
		return stop(ctx, pvc, t, "No pod that asks for the replication runs on the claim."), true, nil
	}
	if !t.absent() && pod.Status.Phase != corev1.PodRunning {
		return stop(ctx, pvc, t, fmt.Sprintf("The pod %s that asks for the replication does not run yet.", pod.Name)), true, nil
	}
	if h == nil || !kube.OwnedBy(h, pod.UID) {
		if t.err != "" {
			return drapi.Replication{Reason: drapi.ReasonPeerNotReady, Message: t.err}, true, nil
		}
		return drapi.Replication{Reason: drapi.ReasonStarting, Message: "Waiting for the holder of the claims on the node of the pod."}, true, nil
	}
	if t.err == "" {
		var sizes map[types.UID]int64
		sizeErr := json.Unmarshal([]byte(h.Annotations[drapi.DeviceSizesAnnotationKey]), &sizes)
		size := sizes[pvc.UID]
		if sizeErr != nil || size <= 0 || size%sizing.SectorSize != 0 {
			return drapi.Replication{Reason: drapi.ReasonStarting, Message: "Waiting for the source device size."}, true, nil
		}
		if t.absent() {
			return createTarget(ctx, pvc, t, peer, size), true, nil
		}
		if why := growTarget(ctx, size, t, peer); why != nil {
			return *why, true, nil
		}
		if err := r.exchangeAddresses(ctx, pvc, t, h); err != nil {
			return cur, false, err
		}
	}

	var was drapi.Reason
	if old != nil && len(old.Peers) > 0 {
		was = old.Peers[0].Reason
	}
	return linkReplication(t, was, h.Annotations[drapi.TargetAddressAnnotationKey] != ""), true, nil
}

func (r *Reconciler) refusal(ctx context.Context, pvc *corev1.PersistentVolumeClaim, pod, h *corev1.Pod) (*drapi.Replication, error) {
	why, err := eligibility.ClaimRefusal(ctx, r.Client, pvc)
	if err != nil {
		return nil, err
	}
	if why != nil {
		return &drapi.Replication{Reason: why.Reason, Message: why.Message}, nil
	}
	if h != nil {
		return nil, nil
	}
	inUse, err := eligibility.UsedByOthers(ctx, r.Client, pod, []*corev1.PersistentVolumeClaim{pvc})
	if err != nil || !inUse {
		return nil, err
	}
	return &drapi.Replication{Reason: drapi.ReasonVolumeInUse, Message: "Another pod uses the claim: it is replicated for one pod at a time."}, nil
}

func (r *Reconciler) targetVerdict(ctx context.Context, pvc *corev1.PersistentVolumeClaim, t peerTarget, h *corev1.Pod, peer string) (*drapi.Replication, error) {
	switch {
	case t.claim.Labels[drapi.SourceClaimUIDLabelKey] != string(pvc.UID):
		return &drapi.Replication{Reason: drapi.ReasonTargetConflict, Message: fmt.Sprintf("The claim %s in the project peer %s is not a replica of this claim.", pvc.Name, peer)}, nil
	case t.claim.DeletionTimestamp != nil:
		return &drapi.Replication{Reason: drapi.ReasonTargetConflict, Message: fmt.Sprintf("The target claim %s is being deleted in the project peer %s.", pvc.Name, peer)}, nil
	case !drapi.ReplicationEnabled(t.claim):
		if h != nil {
			if err := kube.PatchAnnotations(ctx, r.Client, h, map[string]string{drapi.TargetAddressAnnotationKey: ""}); err != nil {
				return nil, err
			}
		}
		msg := fmt.Sprintf("The target claim %s was taken over in the project peer %s.", pvc.Name, peer)
		if t.status != nil && t.status.Reason == drapi.ReasonTakenOver && !t.status.ConsistentCopy {
			msg += " The data are not consistent."
		}
		return &drapi.Replication{Reason: drapi.ReasonTakenOver, Message: msg}, nil
	}
	return nil, nil
}

func stop(ctx context.Context, pvc *corev1.PersistentVolumeClaim, t peerTarget, msg string) drapi.Replication {
	if t.claim != nil {
		if err := kube.PatchAnnotations(ctx, t.client, t.claim, map[string]string{drapi.SourceAddressAnnotationKey: ""}); err != nil {
			log.FromContext(ctx).Info("the target claim keeps the address of the source", "claim", pvc.Name, "err", err.Error())
		}
	}
	return drapi.Replication{Reason: drapi.ReasonStopped, Message: msg}
}

func createTarget(ctx context.Context, pvc *corev1.PersistentVolumeClaim, t peerTarget, peer string, size int64) drapi.Replication {
	if err := t.client.Create(ctx, targetClaim(pvc, t.self, size)); err != nil && !apierrors.IsAlreadyExists(err) {
		return drapi.Replication{Reason: drapi.ReasonPeerNotReady, Message: fmt.Sprintf("Creating the target claim %s in the project peer %s: %v.", pvc.Name, peer, err)}
	}
	return drapi.Replication{Reason: drapi.ReasonStarting, Message: "The target claim is created in the project peer."}
}

func (r *Reconciler) holderOf(ctx context.Context, pvc *corev1.PersistentVolumeClaim) (*corev1.Pod, error) {
	holders, err := holder.List(ctx, r.Client, pvc.Namespace, holder.RoleSource)
	if err != nil {
		return nil, err
	}
	for _, h := range holders {
		if slices.Contains(holder.Claims(h, holder.Meta), holder.MetadataClaimName(pvc.UID)) && h.DeletionTimestamp == nil {
			return h, nil
		}
	}
	return nil, nil
}
