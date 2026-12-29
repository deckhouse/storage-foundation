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

package csiproxy

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/agentapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

func (p *Proxy) NodePublishVolume(ctx context.Context, req *csi.NodePublishVolumeRequest) (*csi.NodePublishVolumeResponse, error) {
	m, err := p.Markers.Get(req.GetVolumeId())
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "reading the marker of the volume: %v", err)
	}
	podUID := podUIDOf(req.GetTargetPath())
	block := req.GetVolumeCapability().GetBlock() != nil
	if (m == nil && !block) || (m != nil && m.Holder == podUID) {
		return p.node().NodePublishVolume(ctx, req)
	}
	if !block {
		return nil, status.Error(codes.FailedPrecondition, "disaster recovery replicates only block volumes")
	}
	if m != nil && m.Kind == holder.RoleSource {
		if err := p.publishBacking(ctx, req); err != nil {
			return nil, err
		}
	}
	device, err := p.Agent.DeviceFor(ctx, req.GetVolumeId(), podUID)
	if m == nil && errors.Is(err, agentapi.ErrUnreachable) {
		return p.node().NodePublishVolume(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	if device == "" {
		return p.node().NodePublishVolume(ctx, req)
	}
	if err := p.Published.Put(req.GetTargetPath(), Record{Target: req.GetTargetPath(), VolumeHandle: req.GetVolumeId(), PodUID: podUID, Device: device}); err != nil {
		return nil, status.Errorf(codes.Internal, "recording the target: %v", err)
	}
	if err := p.bindDevice(device, req.GetTargetPath()); err != nil {
		// kubelet does not unpublish a target it failed to publish.
		_ = p.Published.Delete(req.GetTargetPath())
		if derr := p.Agent.Unpublished(ctx, req.GetVolumeId(), podUID); derr != nil {
			p.Log.Error(derr, "releasing the volume after a failed publish", "volume", req.GetVolumeId(), "pod", podUID)
		}
		return nil, err
	}
	p.Log.Info("published the DRBD device", "volume", req.GetVolumeId(), "pod", podUID, "device", device)
	return &csi.NodePublishVolumeResponse{}, nil
}

func (p *Proxy) NodeUnpublishVolume(ctx context.Context, req *csi.NodeUnpublishVolumeRequest) (*csi.NodeUnpublishVolumeResponse, error) {
	target := req.GetTargetPath()
	rec, err := p.Published.Get(target)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "reading the record of the target: %v", err)
	}
	if rec == nil {
		return p.node().NodeUnpublishVolume(ctx, req)
	}
	if err := p.unbindDevice(target); err != nil {
		return nil, err
	}
	if err := p.Agent.Unpublished(ctx, rec.VolumeHandle, rec.PodUID); err != nil {
		return nil, err
	}
	if err := p.Published.Delete(target); err != nil {
		return nil, status.Errorf(codes.Internal, "removing the record of the target: %v", err)
	}
	p.Log.Info("unpublished the DRBD device", "volume", rec.VolumeHandle, "pod", rec.PodUID)
	return &csi.NodeUnpublishVolumeResponse{}, nil
}

// NodeUnstageVolume unpublishes the backing path of the volume.
func (p *Proxy) NodeUnstageVolume(ctx context.Context, req *csi.NodeUnstageVolumeRequest) (*csi.NodeUnstageVolumeResponse, error) {
	target := p.Backings.Path(req.GetVolumeId())
	if _, err := os.Lstat(target); err == nil {
		if _, err := p.node().NodeUnpublishVolume(ctx, &csi.NodeUnpublishVolumeRequest{VolumeId: req.GetVolumeId(), TargetPath: target}); err != nil {
			return nil, err
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, status.Errorf(codes.Internal, "removing %s: %v", target, err)
		}
		p.Log.Info("unpublished the device of the driver for the holder", "volume", req.GetVolumeId())
	}
	return p.node().NodeUnstageVolume(ctx, req)
}

// publishBacking has the driver publish the volume to its backing path.
func (p *Proxy) publishBacking(ctx context.Context, req *csi.NodePublishVolumeRequest) error {
	target := p.Backings.Path(req.GetVolumeId())
	if fi, err := os.Stat(target); err == nil && fi.Mode()&os.ModeDevice != 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return status.Errorf(codes.Internal, "creating the backing directory: %v", err)
	}
	backing, ok := proto.Clone(req).(*csi.NodePublishVolumeRequest)
	if !ok {
		return status.Error(codes.Internal, "copying the publish request")
	}
	backing.TargetPath = target
	backing.Readonly = false
	if _, err := p.node().NodePublishVolume(ctx, backing); err != nil {
		return err
	}
	p.Log.Info("published the device of the driver for the holder", "volume", req.GetVolumeId(), "target", target)
	return nil
}

func (p *Proxy) node() csi.NodeClient {
	return csi.NewNodeClient(p.Driver)
}

// podUIDOf is the pod a target path of kubelet is for.
func podUIDOf(target string) string {
	return filepath.Base(filepath.Clean(target))
}
