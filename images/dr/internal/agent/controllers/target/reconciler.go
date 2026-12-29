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

package target

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/dmsetup"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/replica"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/resyncsnap"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/usermodehelper"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/volumes"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
	"github.com/deckhouse/storage-foundation/images/dr/internal/replstatus"
	"github.com/deckhouse/storage-foundation/images/dr/internal/sizing"
)

const statusInterval = 10 * time.Second

type Reconciler struct {
	Client    client.Client
	APIReader client.Reader
	// Namespace is the namespace of the module.
	Namespace string
	NodeName  string
	Replicas  *replica.Node
	DRBD      *drbdconverge.DRBD
	DM        *dmsetup.Tool
	Helper    *usermodehelper.Host
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pod := &corev1.Pod{}
	if err := r.Client.Get(ctx, req.NamespacedName, pod); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if holder.Role(pod) != holder.RoleTarget || pod.Spec.NodeName != r.NodeName {
		return ctrl.Result{}, nil
	}
	resource := holder.ResourceName(pod)
	if pod.DeletionTimestamp != nil {
		if err := r.dismantle(ctx, resource); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, kube.RemoveFinalizer(ctx, r.Client, pod, nil)
	}
	claims, err := r.claims(ctx, r.Client, pod)
	if err != nil {
		log.FromContext(ctx).Info("reading the target claims of the holder", "holder", pod.Name, "err", err.Error())
		return ctrl.Result{RequeueAfter: statusInterval}, nil
	}
	if released(claims) {
		return ctrl.Result{}, r.release(ctx, pod, resource)
	}
	if pod.Annotations[drapi.TargetAddressAnnotationKey] == "" || !holder.Running(pod) {
		// The controller tells the claims of a holder that does not run.
		return ctrl.Result{RequeueAfter: statusInterval}, nil
	}
	address, err := netip.ParseAddrPort(pod.Annotations[drapi.TargetAddressAnnotationKey])
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("peer address of the holder: %w", err)
	}
	layouts, err := r.layouts(ctx, pod, resource, claims)
	if err != nil {
		return ctrl.Result{RequeueAfter: statusInterval}, reportWaiting(ctx, r.Client, claims, err.Error())
	}
	if grown, err := r.outgrown(ctx, layouts); err != nil || grown {
		if err != nil {
			return ctrl.Result{}, err
		}
		log.FromContext(ctx).Info("the volumes of the replica grew: building it anew", "resource", resource)
		return ctrl.Result{RequeueAfter: 2 * time.Second}, r.dismantle(ctx, resource)
	}
	res, err := r.prepare(ctx, resource, claims, layouts)
	if err != nil {
		return ctrl.Result{}, errors.Join(err, reportWaiting(ctx, r.Client, claims, err.Error()))
	}
	want, err := r.desired(ctx, pod, resource, address, claims, layouts, res)
	if err != nil {
		return ctrl.Result{RequeueAfter: statusInterval}, reportWaiting(ctx, r.Client, claims, err.Error())
	}
	changed, convergeErr := r.DRBD.ConvergeFrom(ctx, want, res)
	if convergeErr != nil {
		log.FromContext(ctx).Error(convergeErr, "converging the DRBD resource", "resource", resource)
	}
	if changed || convergeErr != nil {
		if res, err = r.DRBD.Status(ctx, resource); err != nil {
			return ctrl.Result{}, errors.Join(err, reportWaiting(ctx, r.Client, claims, err.Error()))
		}
	}
	r.observe(ctx, resource, len(layouts), res)
	states, err := r.protect(ctx, resource, layouts, res)
	if err != nil {
		return ctrl.Result{}, errors.Join(err, reportWaiting(ctx, r.Client, claims, err.Error()))
	}
	return ctrl.Result{RequeueAfter: statusInterval}, r.report(ctx, resource, claims, res, states, convergeErr)
}

// prepare places the volumes of the replica on their snapshot layers and records them, and returns the DRBD status.
func (r *Reconciler) prepare(ctx context.Context, resource string, claims []*corev1.PersistentVolumeClaim, layouts []resyncsnap.Layout) (*drbdutils.Resource, error) {
	res, err := r.prepareVolumes(ctx, resource, layouts)
	if err != nil {
		return nil, err
	}
	if err := r.Helper.SetProtected(resource, true); err != nil {
		return nil, fmt.Errorf("marking %s protected: %w", resource, err)
	}
	reset, err := r.joinSession(ctx, resource, claims, res, layouts)
	if err != nil || !reset {
		return res, err
	}
	return r.DRBD.Status(ctx, resource)
}

func (r *Reconciler) prepareVolumes(ctx context.Context, resource string, layouts []resyncsnap.Layout) (*drbdutils.Resource, error) {
	res, err := r.DRBD.Status(ctx, resource)
	if err != nil {
		return nil, err
	}
	unlock := r.Replicas.Lock(resource)
	for _, l := range layouts {
		if err = resyncsnap.NewManager(r.DM, l).Ensure(ctx); err != nil {
			break
		}
	}
	unlock()
	if err != nil {
		return nil, fmt.Errorf("preparing the snapshot layers: %w", err)
	}
	now := time.Now()
	for vol, l := range layouts {
		ds := res.DiskState(vol)
		var has, known bool
		if ds == "" {
			has, known = r.readPoint(ctx, l.MetaLayer())
		}
		var failed *replica.DiskFailure
		r.Replicas.Update(resource, true, func(rs *replica.Replica) {
			v := rs.AddVolume(vol, l)
			if known {
				v.Point = has
			}
			// A replica takes its disks down only with the whole resource: a volume without its disk lost it to an I/O error.
			if ds == drbdutils.DiskDiskless {
				if f, first := v.DiskFailed(now); first {
					failed = &f
				}
			}
		})
		if failed != nil {
			log.FromContext(ctx).Info("the disk of a volume of the replica failed", "resource", resource, "volume", vol, "attachAt", failed.Next)
		}
	}
	return res, nil
}

// desired is the DRBD resource of the replica.
func (r *Reconciler) desired(ctx context.Context, pod *corev1.Pod, resource string, address netip.AddrPort, claims []*corev1.PersistentVolumeClaim, layouts []resyncsnap.Layout, res *drbdutils.Resource) (drbdconverge.Resource, error) {
	now := time.Now()
	want := drbdconverge.Resource{
		Name:   resource,
		NodeID: drbdconverge.RemoteNodeID,
	}
	for vol, l := range layouts {
		keep := false
		if res.DiskState(vol) == drbdutils.DiskDiskless {
			r.Replicas.Update(resource, false, func(rs *replica.Replica) {
				if v := rs.Volumes[vol]; v != nil {
					keep = !v.MayAttach(now)
				}
			})
		}
		want.Volumes = append(want.Volumes, drbdconverge.Volume{
			Disk:         drbdconverge.Disk{Data: l.DataLayer(), Meta: l.MetaLayer()},
			KeepDiskless: keep,
		})
	}
	if source := sourceAddress(claims); source != "" {
		sourceAddr, err := netip.ParseAddrPort(source)
		if err != nil {
			return want, fmt.Errorf("the source address %q: %w", source, err)
		}
		secret, err := holder.SharedSecret(ctx, r.Client, r.Namespace, holder.SharedSecretName(pod.Name))
		if err != nil {
			return want, err
		}
		rs := r.Replicas.Get(resource)
		want.Peers = []drbdconverge.Peer{{
			NodeID:       drbdconverge.SourceNodeID,
			Local:        address,
			Remote:       sourceAddr,
			SharedSecret: secret,
			Down:         rs.HoldingReconnects(now),
			CMinRate:     "100M",
		}}
	} else {
		// The stopped source comes back with the bitmap of the replica.
		want.Peers = []drbdconverge.Peer{{NodeID: drbdconverge.SourceNodeID, Keep: true}}
	}
	return want, nil
}

// observe records what DRBD tells of the disks of the replica after converging.
func (r *Reconciler) observe(ctx context.Context, resource string, volumes int, res *drbdutils.Resource) {
	for vol := range volumes {
		ds := res.DiskState(vol)
		recovered := false
		r.Replicas.Update(resource, false, func(rs *replica.Replica) {
			v := rs.Volumes[vol]
			if v == nil {
				return
			}
			if ds == drbdutils.DiskUpToDate && v.Failure != nil {
				v.Failure, recovered = nil, true
			}
			if has, known := diskHoldsPoint(ds); known {
				v.Point = has
			}
		})
		if recovered {
			log.FromContext(ctx).Info("the volume of the replica whose disk failed is in sync again", "resource", resource, "volume", vol)
		}
	}
}

// report tells every target claim the state of its volume.
func (r *Reconciler) report(ctx context.Context, resource string, claims []*corev1.PersistentVolumeClaim, res *drbdutils.Resource, states []resyncsnap.State, convergeErr error) error {
	msg := r.failedDisksMessage(resource, res, len(claims))
	if convergeErr != nil {
		msg = convergeErr.Error()
	}
	rs := r.Replicas.Get(resource)
	point := (replicaStatus{res}).consistentCopy(len(claims), rs, states)
	return reportVolumes(ctx, r.Client, claims, r.volumeStates(resource, res, len(claims)), point, msg)
}

func reportVolumes(ctx context.Context, c client.Client, claims []*corev1.PersistentVolumeClaim, volumes []VolumeState, point bool, msg string) error {
	now := time.Now()
	var errs []error
	for vol, v := range volumes {
		if err := replstatus.WriteTarget(ctx, c, claims[vol], TargetStatus(claims[vol], v, point, msg), now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// claims are the target claims the holder maps, in the order of the volumes.
func (r *Reconciler) claims(ctx context.Context, c client.Reader, pod *corev1.Pod) ([]*corev1.PersistentVolumeClaim, error) {
	var res []*corev1.PersistentVolumeClaim
	for _, name := range holder.Claims(pod, holder.Data) {
		pvc := &corev1.PersistentVolumeClaim{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: name}, pvc); err != nil {
			return nil, fmt.Errorf("the target claim %s: %w", name, err)
		}
		res = append(res, pvc)
	}
	if len(res) == 0 {
		return nil, errors.New("the holder maps no target claims")
	}
	return res, nil
}

// layouts place the volumes of the replica on the devices of its holder pod.
func (r *Reconciler) layouts(ctx context.Context, pod *corev1.Pod, resource string, claims []*corev1.PersistentVolumeClaim) ([]resyncsnap.Layout, error) {
	metas, snaps := holder.Claims(pod, holder.Meta), holder.Claims(pod, holder.Snapshot)
	if len(metas) != len(claims) || len(snaps) != len(claims) {
		return nil, fmt.Errorf("the holder pod %s maps %d metadata and %d snapshot claims for %d target claims", pod.Name, len(metas), len(snaps), len(claims))
	}
	var layouts []resyncsnap.Layout
	for vol, c := range claims {
		l, err := r.layout(ctx, pod, c, metas[vol], snaps[vol], replica.LayoutName(resource, vol))
		if err != nil {
			return nil, fmt.Errorf("volume %d: %w", vol, err)
		}
		layouts = append(layouts, l)
	}
	return layouts, nil
}

func (r *Reconciler) layout(ctx context.Context, pod *corev1.Pod, claim *corev1.PersistentVolumeClaim, metaClaim, snapClaim, name string) (resyncsnap.Layout, error) {
	size := claim.Spec.Resources.Requests.Storage().Value()
	if size <= 0 || size%sizing.SectorSize != 0 {
		return resyncsnap.Layout{}, fmt.Errorf("invalid replica size %d for %s", size, claim.Name)
	}
	l := resyncsnap.Layout{
		Name:        name,
		DataSectors: uint64(size / sizing.SectorSize),
		MetaSectors: uint64(sizing.MetadataSizeBytes(size) / sizing.SectorSize),
	}
	var err error
	for _, d := range []struct {
		claim string
		dev   *string
		least uint64
	}{
		{claim.Name, &l.DataDevice, l.DataSectors},
		{metaClaim, &l.MetaDevice, l.MetaSectors},
		{snapClaim, &l.SnapshotDevice, l.SnapshotSectors()},
	} {
		if *d.dev, err = volumes.ClaimDevice(ctx, r.Client, pod, d.claim); err != nil {
			return l, err
		}
		sectors, err := sectorsOf(*d.dev)
		if err != nil {
			return l, fmt.Errorf("size of %s: %w", d.claim, err)
		}
		if sectors < d.least {
			return l, fmt.Errorf("the claim %s has %d sectors, needs %d", d.claim, sectors, d.least)
		}
	}
	return l, nil
}

// outgrown tells whether a volume of the replica is larger than the layers built on it.
func (r *Reconciler) outgrown(ctx context.Context, layouts []resyncsnap.Layout) (bool, error) {
	t, err := r.DM.ReadTables(ctx)
	if err != nil {
		return false, err
	}
	for _, l := range layouts {
		if resyncsnap.NewManager(r.DM, l).OutgrownIn(t) {
			return true, nil
		}
	}
	return false, nil
}

// dismantle takes a released replica down and removes its layers.
func (r *Reconciler) dismantle(ctx context.Context, resource string) error {
	return r.Replicas.Teardown(ctx, resource, true)
}

func reportWaiting(ctx context.Context, c client.Client, claims []*corev1.PersistentVolumeClaim, msg string) error {
	return reportVolumes(ctx, c, claims, make([]VolumeState, len(claims)), false, msg)
}

// sourceAddress is the address of the source.
func sourceAddress(claims []*corev1.PersistentVolumeClaim) string {
	addr := claims[0].Annotations[drapi.SourceAddressAnnotationKey]
	for _, c := range claims[1:] {
		if c.Annotations[drapi.SourceAddressAnnotationKey] != addr {
			return ""
		}
	}
	return addr
}

func (r *Reconciler) failedDisksMessage(resource string, res *drbdutils.Resource, volumes int) string {
	rs := r.Replicas.Get(resource)
	var parts []string
	for vol := range volumes {
		v := rs.Volumes[vol]
		if v == nil || v.Failure == nil {
			continue
		}
		f := v.Failure
		next := "it is resynchronized"
		if res.DiskState(vol) == drbdutils.DiskDiskless {
			next = "it is attached again at " + f.Next.UTC().Format(time.RFC3339)
		}
		parts = append(parts, fmt.Sprintf("the disk of volume %d failed at %s: %s", vol, f.Since.UTC().Format(time.RFC3339), next))
	}
	return strings.Join(parts, "; ")
}

// sectorsOf returns the size of a block device in 512-byte sectors.
func sectorsOf(dev string) (uint64, error) {
	f, err := os.Open(dev)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	return uint64(n) / 512, nil
}
