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

package proxyservice

import (
	"context"
	"fmt"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/csiproxy"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/volumes"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

const (
	// deviceTimeout bounds one publish: kubelet calls again on failure.
	deviceTimeout  = 5 * time.Second
	resyncInterval = time.Minute

	PodUIDIndex = "metadata.uid"
)

// Service answers the proxies of the node and keeps their markers.
type Service struct {
	Client   client.Client
	NodeName string
	Markers  csiproxy.Markers
	Backings csiproxy.Backings
	DRBD     *drbdconverge.DRBD
	// Kick reconciles a source holder of this node now.
	Kick func(types.NamespacedName)

	once    sync.Once
	changed chan struct{}
	last    map[string]*csiproxy.Marker
}

// DeviceFor returns the DRBD device of a replicated claim for the pod that asks for its replication.
func (s *Service) DeviceFor(ctx context.Context, volumeHandle, podUID string) (string, error) {
	m, err := s.Markers.Get(volumeHandle)
	if err != nil {
		return "", status.Error(codes.Unavailable, err.Error())
	}
	if m != nil && m.Holder == podUID {
		return "", nil
	}
	if podUID == "" {
		return "", nil
	}
	pod := s.pod(ctx, podUID)
	if pod == nil {
		return "", status.Error(codes.Unavailable, "the pod is not known to the DR agent yet")
	}
	pvc, err := s.claimOf(ctx, pod, volumeHandle)
	if err != nil {
		return "", status.Error(codes.Unavailable, err.Error())
	}
	if m == nil {
		return "", s.unmarked(ctx, pod, pvc)
	}
	if m.Kind == holder.RoleTarget {
		return "", waitingForReplica(pvc)
	}
	if drapi.ProjectPeer(pod) == "" {
		return "", status.Errorf(codes.Unavailable, "the claim %s is replicated for another pod: it is given to this one once that pod is gone", pvc.Name)
	}
	h := &corev1.Pod{}
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: m.Name}, h); err != nil {
		return "", status.Errorf(codes.Unavailable, "the holder of the claim: %v", err)
	}
	if !kube.OwnedBy(h, pod.UID) {
		return "", status.Errorf(codes.Unavailable, "the claim %s is replicated for another pod: it is given to this one once that pod is gone", pvc.Name)
	}
	if _, err := volumes.BackingDevice(s.Backings, volumeHandle); err != nil {
		return "", status.Errorf(codes.Unavailable, "the device of the driver for the claim %s is not published yet", pvc.Name)
	}
	if s.Kick != nil {
		s.Kick(client.ObjectKeyFromObject(h))
	}
	ctx, cancel := context.WithTimeout(ctx, deviceTimeout)
	defer cancel()
	var dev string
	err = wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		res, err := s.DRBD.Status(ctx, holder.ResourceName(h))
		if err != nil {
			return false, nil
		}
		if d := res.Device(m.Volume); d != nil && d.DiskState == drbdutils.DiskUpToDate {
			dev = devicePath(uint(d.Minor))
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return "", status.Errorf(codes.Unavailable, "the DRBD device of the claim %s does not reach the data yet", pvc.Name)
	}
	return dev, nil
}

// Unpublished has the holder of the volume look at its devices again.
func (s *Service) Unpublished(_ context.Context, volumeHandle, _ string) error {
	m, err := s.Markers.Get(volumeHandle)
	if err != nil || m == nil || m.Kind != holder.RoleSource {
		return nil
	}
	if s.Kick != nil {
		s.Kick(types.NamespacedName{Namespace: m.Namespace, Name: m.Name})
	}
	return nil
}

// Start keeps the markers until ctx is done.
func (s *Service) Start(ctx context.Context) error {
	t := time.NewTicker(resyncInterval)
	defer t.Stop()
	full := true
	for {
		if err := s.syncMarkers(ctx, full); err != nil {
			log.FromContext(ctx).Error(err, "syncing the markers of the proxies")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.events():
			full = false
		case <-t.C:
			full = true
		}
	}
}

func (s *Service) Resync() {
	select {
	case s.events() <- struct{}{}:
	default:
	}
}

func (s *Service) WatchHolders(ctx context.Context, c cache.Cache) error {
	pods, err := c.GetInformer(ctx, &corev1.Pod{})
	if err != nil {
		return err
	}
	if _, err := pods.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc: s.resyncFor,
		UpdateFunc: func(old, cur any) {
			a, ok := old.(*corev1.Pod)
			b, valid := cur.(*corev1.Pod)
			if !ok || !valid {
				return
			}
			before, after := holder.Role(a), holder.Role(b)
			if before != after || (after != "" && a.UID != b.UID) {
				s.Resync()
			}
		},
		DeleteFunc: s.resyncFor,
	}); err != nil {
		return err
	}
	claims, err := c.GetInformer(ctx, &corev1.PersistentVolumeClaim{})
	if err != nil {
		return err
	}
	_, err = claims.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc: func(o any) {
			if pvc, ok := o.(*corev1.PersistentVolumeClaim); ok && (pvc.Spec.VolumeName != "" || holder.SourceUID(pvc.Name) != "") {
				s.resyncClaim(ctx, pvc)
			}
		},
		UpdateFunc: func(old, cur any) {
			o, ok1 := old.(*corev1.PersistentVolumeClaim)
			n, ok2 := cur.(*corev1.PersistentVolumeClaim)
			if !ok1 || !ok2 {
				return
			}
			if o.UID != n.UID {
				s.resyncClaim(ctx, o)
			}
			if o.Spec.VolumeName != n.Spec.VolumeName || o.UID != n.UID {
				s.resyncClaim(ctx, n)
			}
		},
		DeleteFunc: func(o any) { s.resyncClaim(ctx, o) },
	})
	return err
}

func (s *Service) events() chan struct{} {
	s.once.Do(func() { s.changed = make(chan struct{}, 1) })
	return s.changed
}

func deletedObject(o any) any {
	if t, ok := o.(toolscache.DeletedFinalStateUnknown); ok {
		return t.Obj
	}
	return o
}

func (s *Service) resyncClaim(ctx context.Context, o any) {
	pvc, ok := deletedObject(o).(*corev1.PersistentVolumeClaim)
	if !ok {
		return
	}
	for _, name := range []string{pvc.Name, holder.MetadataClaimName(pvc.UID)} {
		pods, err := holder.ForClaim(ctx, s.Client, pvc.Namespace, name)
		if err != nil || len(pods) > 0 {
			s.Resync()
			return
		}
	}
}

func (s *Service) resyncFor(o any) {
	o = deletedObject(o)
	if pod, ok := o.(*corev1.Pod); ok && holder.IsHolder(pod) {
		s.Resync()
	}
}

func (s *Service) unmarked(ctx context.Context, pod *corev1.Pod, pvc *corev1.PersistentVolumeClaim) error {
	if holder.IsReplica(pvc) {
		return waitingForReplica(pvc)
	}
	if drapi.ProjectPeer(pod) != "" {
		msg := "waiting for the replication of the claim " + pvc.Name
		if st, err := drapi.SourceStatusOf(pvc); err == nil && st != nil && len(st.Peers) > 0 && st.Peers[0].Message != "" {
			msg += ": " + st.Peers[0].Message
		}
		return status.Error(codes.Unavailable, msg)
	}
	if pvc.Labels[drapi.SourceClaimUIDLabelKey] != "" {
		return s.checkTakeOver(ctx, pvc)
	}
	meta := &corev1.PersistentVolumeClaim{}
	err := s.Client.Get(ctx, types.NamespacedName{Namespace: pvc.Namespace, Name: holder.MetadataClaimName(pvc.UID)}, meta)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	if meta.DeletionTimestamp == nil {
		log.FromContext(ctx).Info("a pod writes past DRBD to a replicated claim: its replication starts anew", "claim", pvc.Name, "pod", pod.Name)
		if err := client.IgnoreNotFound(s.Client.Delete(ctx, meta)); err != nil {
			return status.Error(codes.Unavailable, err.Error())
		}
	}
	return nil
}

func (s *Service) checkTakeOver(ctx context.Context, pvc *corev1.PersistentVolumeClaim) error {
	st, err := drapi.TargetStatusOf(pvc)
	if err != nil || st == nil || st.Reason != drapi.ReasonTakenOver {
		return status.Errorf(codes.Unavailable, "waiting for the take-over of the claim %s", pvc.Name)
	}
	for _, name := range []string{holder.MetadataClaimName(pvc.UID), holder.SnapshotClaimName(pvc.UID)} {
		err := s.Client.Get(ctx, types.NamespacedName{Namespace: pvc.Namespace, Name: name}, &corev1.PersistentVolumeClaim{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return status.Error(codes.Unavailable, err.Error())
		}
		return status.Errorf(codes.Unavailable, "waiting for the service claim %s to be deleted", name)
	}
	return nil
}

func (s *Service) sync(ctx context.Context) error { return s.syncMarkers(ctx, true) }

func (s *Service) syncMarkers(ctx context.Context, full bool) error {
	want, err := s.desiredMarkers(ctx)
	if err != nil {
		return err
	}
	if !full && equality.Semantic.DeepEqual(want, s.last) {
		return nil
	}
	s.last = nil
	if err := s.writeMarkers(want); err != nil {
		return err
	}
	s.last = want
	return nil
}

func (s *Service) writeMarkers(want map[string]*csiproxy.Marker) error {
	have, err := s.Markers.List()
	if err != nil {
		return err
	}
	for _, m := range have {
		if _, ok := want[m.VolumeHandle]; !ok {
			if err := s.Markers.Delete(m.VolumeHandle); err != nil {
				return err
			}
		}
	}
	for _, m := range want {
		old, err := s.Markers.Get(m.VolumeHandle)
		if err == nil && old != nil && equality.Semantic.DeepEqual(old, m) {
			continue
		}
		if err := s.Markers.Put(m); err != nil {
			return err
		}
	}
	return nil
}

// desiredMarkers returns the claims of the holders of the node.
func (s *Service) desiredMarkers(ctx context.Context) (map[string]*csiproxy.Marker, error) {
	pods := &corev1.PodList{}
	if err := s.Client.List(ctx, pods); err != nil {
		return nil, err
	}
	want := map[string]*csiproxy.Marker{}
	for i := range pods.Items {
		h := &pods.Items[i]
		if h.Spec.NodeName != s.NodeName || !holder.IsHolder(h) {
			continue
		}
		var claims []string
		switch holder.Role(h) {
		case holder.RoleTarget:
			claims = holder.Claims(h, holder.Data)
		case holder.RoleSource:
			for _, name := range holder.Claims(h, holder.Meta) {
				src, err := volumes.SourceClaimOf(ctx, s.Client, h.Namespace, name)
				if err != nil {
					return nil, err
				}
				claims = append(claims, src.Name)
			}
		default:
			continue
		}
		for vol, name := range claims {
			handle, err := volumes.VolumeHandleOf(ctx, s.Client, h.Namespace, name)
			if err != nil {
				return nil, err
			}
			if handle == "" {
				continue
			}
			want[handle] = &csiproxy.Marker{VolumeHandle: handle, Namespace: h.Namespace, Name: h.Name,
				Kind: holder.Role(h), Volume: vol, Holder: string(h.UID)}
		}
	}
	return want, nil
}

func (s *Service) pod(ctx context.Context, uid string) *corev1.Pod {
	pods := &corev1.PodList{}
	if err := s.Client.List(ctx, pods, client.MatchingFields{PodUIDIndex: uid}); err != nil || len(pods.Items) == 0 {
		return nil
	}
	return &pods.Items[0]
}

// claimOf is the claim of the pod bound to the volume handle.
func (s *Service) claimOf(ctx context.Context, pod *corev1.Pod, volumeHandle string) (*corev1.PersistentVolumeClaim, error) {
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		handle, err := volumes.VolumeHandleOf(ctx, s.Client, pod.Namespace, v.PersistentVolumeClaim.ClaimName)
		if err != nil {
			return nil, err
		}
		if handle == volumeHandle {
			pvc := &corev1.PersistentVolumeClaim{}
			return pvc, s.Client.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: v.PersistentVolumeClaim.ClaimName}, pvc)
		}
	}
	return nil, fmt.Errorf("the pod %s has no claim of the volume %s", pod.Name, volumeHandle)
}

func PodUID(o client.Object) []string { return []string{string(o.GetUID())} }

func devicePath(minor uint) string { return fmt.Sprintf("/dev/drbd%d", minor) }

func waitingForReplica(pvc *corev1.PersistentVolumeClaim) error {
	return status.Errorf(codes.FailedPrecondition,
		"the claim %s is a replica: it is given to the pod once the annotation %s is removed from it", pvc.Name, drapi.ReplicationEnabledAnnotationKey)
}
