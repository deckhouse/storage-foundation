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

package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/csiproxy"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/volumes"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
	"github.com/deckhouse/storage-foundation/images/dr/internal/sizing"
)

// statusInterval is how often a resource reports its state; linkInterval while it replicates.
const (
	statusInterval = 10 * time.Second
	linkInterval   = 5 * time.Second
)

type Reconciler struct {
	Client    client.Client
	APIReader client.Reader
	// Namespace is the namespace of the module.
	Namespace string
	NodeName  string
	Backings  csiproxy.Backings
	DRBD      *drbdconverge.DRBD
	Kicks     Kicks
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pod := &corev1.Pod{}
	if err := r.Client.Get(ctx, req.NamespacedName, pod); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if holder.Role(pod) != holder.RoleSource || pod.Spec.NodeName != r.NodeName {
		return ctrl.Result{}, nil
	}
	resource := holder.ResourceName(pod)
	if pod.DeletionTimestamp != nil {
		return r.takeDown(ctx, pod, resource)
	}
	volumes, err := r.volumes(ctx, pod)
	if err != nil {
		log.FromContext(ctx).Info("waiting for the volumes of the resource", "resource", resource, "reason", err.Error())
		return ctrl.Result{RequeueAfter: statusInterval}, nil
	}
	peers, err := r.peers(ctx, pod)
	if err != nil {
		return ctrl.Result{}, err
	}
	cur, err := r.DRBD.Status(ctx, resource)
	if err != nil {
		return ctrl.Result{}, err
	}
	want := drbdconverge.Resource{Name: resource, NodeID: drbdconverge.SourceNodeID, Volumes: volumes, Peers: peers}
	changed, convergeErr := r.DRBD.ConvergeFrom(ctx, want, cur)
	if convergeErr != nil {
		log.FromContext(ctx).Error(convergeErr, "converging the DRBD resource", "resource", resource)
	} else {
		if changed {
			cur, err = r.DRBD.Status(ctx, resource)
			if err != nil {
				return ctrl.Result{}, err
			}
		}
		if err := r.reportSizes(ctx, pod, cur); err != nil {
			return ctrl.Result{}, err
		}
	}
	if len(peers) > 0 {
		return ctrl.Result{RequeueAfter: linkInterval}, nil
	}
	return ctrl.Result{RequeueAfter: statusInterval}, nil
}

func (r *Reconciler) reportSizes(ctx context.Context, pod *corev1.Pod, res *drbdutils.Resource) error {
	sizes := make(map[types.UID]int64)
	for vol, meta := range holder.Claims(pod, holder.Meta) {
		d := res.Device(vol)
		if d == nil || d.DiskState != drbdutils.DiskUpToDate {
			return nil
		}
		uid := holder.SourceUID(meta)
		if uid == "" {
			return fmt.Errorf("invalid metadata claim name %s", meta)
		}
		raw, err := os.ReadFile(fmt.Sprintf("/sys/class/block/drbd%d/size", d.Minor))
		if err != nil {
			return err
		}
		sectors, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil || sectors <= 0 {
			return fmt.Errorf("invalid sector count %q for drbd%d", raw, d.Minor)
		}
		sizes[uid] = sectors * sizing.SectorSize
	}
	value, err := json.Marshal(sizes)
	if err != nil || pod.Annotations[drapi.DeviceSizesAnnotationKey] == string(value) {
		return err
	}
	patch := client.MergeFromWithOptions(pod.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if pod.Annotations == nil {
		pod.Annotations = make(map[string]string)
	}
	pod.Annotations[drapi.DeviceSizesAnnotationKey] = string(value)
	return r.Client.Patch(ctx, pod, patch)
}

// takeDown takes the resource of a holder that goes down once the pod closed its devices, and lets the holder go.
func (r *Reconciler) takeDown(ctx context.Context, pod *corev1.Pod, resource string) (ctrl.Result, error) {
	inUse, err := r.DRBD.Down(ctx, resource)
	if err != nil {
		return ctrl.Result{}, err
	}
	if inUse {
		log.FromContext(ctx).Info("waiting for the pod to close the DRBD devices before taking them down", "resource", resource)
		return ctrl.Result{RequeueAfter: statusInterval}, nil
	}
	return ctrl.Result{}, kube.RemoveFinalizer(ctx, r.Client, pod, nil)
}

// volumes are the volumes of the resource, one per metadata claim of the holder; an error tells what they wait for.
func (r *Reconciler) volumes(ctx context.Context, pod *corev1.Pod) ([]drbdconverge.Volume, error) {
	var res []drbdconverge.Volume
	for _, name := range holder.Claims(pod, holder.Meta) {
		disk, err := r.disk(ctx, pod, name)
		if err != nil {
			return nil, err
		}
		res = append(res, drbdconverge.Volume{Disk: disk})
	}
	return res, nil
}

// peers are the target of the resource once the holder knows both addresses.
func (r *Reconciler) peers(ctx context.Context, pod *corev1.Pod) ([]drbdconverge.Peer, error) {
	local, remote := pod.Annotations[drapi.SourceAddressAnnotationKey], pod.Annotations[drapi.TargetAddressAnnotationKey]
	if local == "" || remote == "" {
		return nil, nil
	}
	localAddr, err := netip.ParseAddrPort(local)
	if err != nil {
		return nil, fmt.Errorf("peer address of the holder: %w", err)
	}
	remoteAddr, err := netip.ParseAddrPort(remote)
	if err != nil {
		return nil, fmt.Errorf("target address of the holder: %w", err)
	}
	secret, err := holder.SharedSecret(ctx, r.Client, r.Namespace, holder.SharedSecretName(pod.Name))
	if err != nil {
		return nil, err
	}
	return []drbdconverge.Peer{{
		NodeID:         drbdconverge.RemoteNodeID,
		Local:          localAddr,
		Remote:         remoteAddr,
		SharedSecret:   secret,
		DenyRemoteRead: true,
	}}, nil
}

func (r *Reconciler) disk(ctx context.Context, pod *corev1.Pod, metaClaim string) (drbdconverge.Disk, error) {
	src, err := volumes.SourceClaimOf(ctx, r.Client, pod.Namespace, metaClaim)
	if err != nil {
		return drbdconverge.Disk{}, err
	}
	handle, err := volumes.VolumeHandleOf(ctx, r.Client, pod.Namespace, src.Name)
	if err != nil {
		return drbdconverge.Disk{}, err
	}
	data, err := volumes.BackingDevice(r.Backings, handle)
	if err != nil {
		return drbdconverge.Disk{}, fmt.Errorf("waiting for the pod to publish the claim %s on the node", src.Name)
	}
	if !holder.Running(pod) {
		return drbdconverge.Disk{}, errors.New("waiting for the holder pod to run")
	}
	metaDev, err := volumes.ClaimDevice(ctx, r.Client, pod, metaClaim)
	if err != nil {
		return drbdconverge.Disk{}, err
	}
	return drbdconverge.Disk{Data: data, Meta: metaDev, NewUUIDOnCreate: true}, nil
}
