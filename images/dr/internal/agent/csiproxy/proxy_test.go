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
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/go-logr/logr"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/agentapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/agentapi/agentapimock"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/csiproxy/csimock"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

type driver struct {
	calls   []string
	targets []string
}

type driverServer struct {
	*csimock.MockNodeServer
	*csimock.MockIdentityServer
	unimplementedServer
}

type unimplementedServer struct {
	csi.UnimplementedNodeServer
	csi.UnimplementedIdentityServer
}

type agent struct {
	calls    []string
	device   string
	err      error
	diskful  bool
	backings Backings
}

type env struct {
	agentDown func()
	driver    *driver
	agent     *agent
	agentMock *agentapimock.MockAgent
	markers   Markers
	mounted   map[string]string
	node      csi.NodeClient
	ident     csi.IdentityClient
}

func newDriver(ctrl *gomock.Controller, d *driver) *driverServer {
	ident := csimock.NewMockIdentityServer(ctrl)
	ident.EXPECT().GetPluginInfo(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, *csi.GetPluginInfoRequest) (*csi.GetPluginInfoResponse, error) {
		d.calls = append(d.calls, "info")
		return &csi.GetPluginInfoResponse{Name: "fake.csi", VendorVersion: "1"}, nil
	}).AnyTimes()
	node := csimock.NewMockNodeServer(ctrl)
	node.EXPECT().NodeStageVolume(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req *csi.NodeStageVolumeRequest) (*csi.NodeStageVolumeResponse, error) {
		d.calls = append(d.calls, "stage "+req.GetVolumeId())
		if req.GetVolumeId() == "broken" {
			return nil, status.Error(codes.ResourceExhausted, "no space")
		}
		return &csi.NodeStageVolumeResponse{}, nil
	}).AnyTimes()
	node.EXPECT().NodePublishVolume(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req *csi.NodePublishVolumeRequest) (*csi.NodePublishVolumeResponse, error) {
		d.calls = append(d.calls, "publish "+req.GetVolumeId())
		d.targets = append(d.targets, req.GetTargetPath())
		_ = os.WriteFile(req.GetTargetPath(), nil, 0o600)
		return &csi.NodePublishVolumeResponse{}, nil
	}).AnyTimes()
	node.EXPECT().NodeUnpublishVolume(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req *csi.NodeUnpublishVolumeRequest) (*csi.NodeUnpublishVolumeResponse, error) {
		d.calls = append(d.calls, "unpublish "+req.GetVolumeId())
		d.targets = append(d.targets, req.GetTargetPath())
		return &csi.NodeUnpublishVolumeResponse{}, nil
	}).AnyTimes()
	node.EXPECT().NodeUnstageVolume(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req *csi.NodeUnstageVolumeRequest) (*csi.NodeUnstageVolumeResponse, error) {
		d.calls = append(d.calls, "unstage "+req.GetVolumeId())
		return &csi.NodeUnstageVolumeResponse{}, nil
	}).AnyTimes()
	node.EXPECT().NodeGetCapabilities(gomock.Any(), gomock.Any()).
		Return(nil, status.Error(codes.Unimplemented, "method NodeGetCapabilities not implemented")).AnyTimes()
	return &driverServer{MockNodeServer: node, MockIdentityServer: ident}
}

func newAgent(ctrl *gomock.Controller, a *agent) *agentapimock.MockAgent {
	m := agentapimock.NewMockAgent(ctrl)
	m.EXPECT().DeviceFor(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, volumeHandle, podUID string) (string, error) {
		a.calls = append(a.calls, "device "+volumeHandle+" "+podUID)
		if a.diskful {
			if _, err := os.Stat(a.backings.Path(volumeHandle)); err != nil {
				return "", status.Error(codes.Unavailable, "no device of the driver")
			}
		}
		return a.device, a.err
	}).AnyTimes()
	m.EXPECT().Unpublished(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, volumeHandle, podUID string) error {
		a.calls = append(a.calls, "unpublished "+volumeHandle+" "+podUID)
		return a.err
	}).AnyTimes()
	return m
}

func dialer(l *bufconn.Listener) grpc.DialOption {
	return grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return l.DialContext(ctx) })
}

func setup(t *testing.T, agentOverHTTP bool) *env {
	t.Helper()
	backings := Backings(filepath.Join(t.TempDir(), "backing"))
	e := &env{driver: &driver{}, agent: &agent{device: "/dev/drbd1000", backings: backings}, markers: Markers(t.TempDir()), mounted: map[string]string{}}
	ctrl := gomock.NewController(t)
	e.agentMock = newAgent(ctrl, e.agent)
	srv := newDriver(ctrl, e.driver)

	dl := bufconn.Listen(1 << 20)
	ds := grpc.NewServer()
	csi.RegisterNodeServer(ds, srv)
	csi.RegisterIdentityServer(ds, srv)
	go func() { _ = ds.Serve(dl) }()
	t.Cleanup(ds.Stop)
	dconn, err := grpc.NewClient("passthrough:///driver", dialer(dl), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}

	var agent agentapi.Agent = e.agentMock
	if agentOverHTTP {
		agent = serveAgent(t, e)
	}
	p := &Proxy{
		Driver: dconn, Markers: e.markers, Published: Records(t.TempDir()), Backings: backings, Agent: agent, Log: logr.Discard(),
		bind:       func(device, target string) error { e.mounted[target] = device; return nil },
		unbind:     func(target string) error { delete(e.mounted, target); return nil },
		sameDevice: func(path, device string) bool { return e.mounted[path] == device },
	}
	pl := bufconn.Listen(1 << 20)
	ps := p.Server()
	go func() { _ = ps.Serve(pl) }()
	t.Cleanup(ps.Stop)
	pconn, err := grpc.NewClient("passthrough:///proxy", dialer(pl), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	e.node = csi.NewNodeClient(pconn)
	e.ident = csi.NewIdentityClient(pconn)
	return e
}

func blockPublish(t *testing.T, volume, pod string) *csi.NodePublishVolumeRequest {
	t.Helper()
	return &csi.NodePublishVolumeRequest{
		VolumeId:         volume,
		TargetPath:       filepath.Join(t.TempDir(), "volumeDevices", "publish", "pv-"+volume, pod),
		VolumeCapability: &csi.VolumeCapability{AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}}},
	}
}

func TestTheProxyForwardsCallsUnchanged(t *testing.T) {
	e := setup(t, false)
	e.agent.device = ""
	ctx := context.Background()

	info, err := e.ident.GetPluginInfo(ctx, &csi.GetPluginInfoRequest{})
	if err != nil || info.GetName() != "fake.csi" {
		t.Fatalf("plugin info: %v %v", info, err)
	}
	if _, err := e.node.NodeStageVolume(ctx, &csi.NodeStageVolumeRequest{VolumeId: "v1"}); err != nil {
		t.Fatal(err)
	}
	_, err = e.node.NodeStageVolume(ctx, &csi.NodeStageVolumeRequest{VolumeId: "broken"})
	if status.Code(err) != codes.ResourceExhausted || !strings.Contains(err.Error(), "no space") {
		t.Fatalf("the error of the driver is not passed through: %v", err)
	}
	if _, err := e.node.NodeGetCapabilities(ctx, &csi.NodeGetCapabilitiesRequest{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("unimplemented call: %v", err)
	}
	req := blockPublish(t, "v1", "pod-a")
	if _, err := e.node.NodePublishVolume(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := e.node.NodeUnpublishVolume(ctx, &csi.NodeUnpublishVolumeRequest{VolumeId: "v1", TargetPath: req.TargetPath}); err != nil {
		t.Fatal(err)
	}
	want := []string{"info", "stage v1", "stage broken", "publish v1", "unpublish v1"}
	if strings.Join(e.driver.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("driver calls %v, want %v", e.driver.calls, want)
	}
	if len(e.mounted) != 0 {
		t.Fatalf("a volume without a marker is published by the driver: %v", e.mounted)
	}
}

func TestTheProxyPublishesTheDRBDDeviceOfAReplicatedVolume(t *testing.T) {
	for _, overHTTP := range []bool{false, true} {
		e := setup(t, overHTTP)
		ctx := context.Background()
		must(t, e.markers.Put(&Marker{VolumeHandle: "v1", Namespace: "ns", Name: "g", Kind: holder.RoleSource, Holder: "holder-uid"}))

		owner := blockPublish(t, "v1", "holder-uid")
		if _, err := e.node.NodePublishVolume(ctx, owner); err != nil {
			t.Fatal(err)
		}
		pod := blockPublish(t, "v1", "pod-a")
		if _, err := e.node.NodePublishVolume(ctx, pod); err != nil {
			t.Fatal(err)
		}
		if e.mounted[pod.TargetPath] != "/dev/drbd1000" {
			t.Fatalf("mounted %v", e.mounted)
		}
		if _, err := e.node.NodePublishVolume(ctx, pod); err != nil {
			t.Fatal(err)
		}
		must(t, e.markers.Delete("v1"))
		if _, err := e.node.NodeUnpublishVolume(ctx, &csi.NodeUnpublishVolumeRequest{VolumeId: "v1", TargetPath: pod.TargetPath}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.node.NodeUnpublishVolume(ctx, &csi.NodeUnpublishVolumeRequest{VolumeId: "v1", TargetPath: owner.TargetPath}); err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Join(e.driver.calls, ","), "publish v1,publish v1,publish v1,unpublish v1"; got != want {
			t.Fatalf("driver calls %q, want %q", got, want)
		}
		if got, want := strings.Join(e.agent.calls, ","), "device v1 pod-a,device v1 pod-a,unpublished v1 pod-a"; got != want {
			t.Fatalf("agent calls %q, want %q", got, want)
		}
		if len(e.mounted) != 0 {
			t.Fatalf("still mounted: %v", e.mounted)
		}
	}
}

func TestTheDiskfulGetsTheDeviceOfTheDriverAtTheBackingPath(t *testing.T) {
	for _, overHTTP := range []bool{false, true} {
		e := setup(t, overHTTP)
		ctx := context.Background()
		must(t, e.markers.Put(&Marker{VolumeHandle: "v1", Kind: holder.RoleSource}))
		e.agent.diskful = true
		pod := blockPublish(t, "v1", "pod-a")
		pod.Readonly = true
		if _, err := e.node.NodePublishVolume(ctx, pod); err != nil {
			t.Fatal(err)
		}
		backing := e.agent.backings.Path("v1")
		if e.mounted[pod.TargetPath] != "/dev/drbd1000" || len(e.driver.targets) != 1 || e.driver.targets[0] != backing {
			t.Fatalf("the pod gets the DRBD device over the device of the driver at the backing path: mounted %v, driver %v", e.mounted, e.driver.targets)
		}
		if got, want := strings.Join(e.agent.calls, ","), "device v1 pod-a"; got != want {
			t.Fatalf("agent calls %q, want %q", got, want)
		}
		if _, err := e.node.NodeUnpublishVolume(ctx, &csi.NodeUnpublishVolumeRequest{VolumeId: "v1", TargetPath: pod.TargetPath}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(backing); err != nil {
			t.Fatal("the backing path stays while the volume is staged")
		}
		if _, err := e.node.NodeUnstageVolume(ctx, &csi.NodeUnstageVolumeRequest{VolumeId: "v1"}); err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Join(e.driver.calls, ","), "publish v1,unpublish v1,unstage v1"; got != want {
			t.Fatalf("driver calls %q, want %q", got, want)
		}
		if _, err := os.Stat(backing); !os.IsNotExist(err) {
			t.Fatalf("the backing path goes before the unstage: %v", err)
		}
	}
}

func TestTheProxyUsesTheDeviceWhenTheAgentSeesTheMarkerFirst(t *testing.T) {
	for _, overHTTP := range []bool{false, true} {
		e := setup(t, overHTTP)
		req := blockPublish(t, "v1", "pod-a")
		if _, err := e.node.NodePublishVolume(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		if e.mounted[req.TargetPath] != e.agent.device || len(e.driver.calls) != 0 || len(e.agent.calls) != 1 {
			t.Fatalf("mounted %v, driver %v, agent %v", e.mounted, e.driver.calls, e.agent.calls)
		}
		if _, err := e.node.NodeUnpublishVolume(t.Context(), &csi.NodeUnpublishVolumeRequest{VolumeId: "v1", TargetPath: req.TargetPath}); err != nil {
			t.Fatal(err)
		}
		if len(e.mounted) != 0 || len(e.driver.calls) != 0 {
			t.Fatalf("mounted %v, driver %v", e.mounted, e.driver.calls)
		}
	}
}

func TestAPodAskingForTheReplicationWaitsForTheMarker(t *testing.T) {
	for _, overHTTP := range []bool{false, true} {
		e := setup(t, overHTTP)
		e.agent.err = status.Error(codes.Unavailable, "waiting for their group")
		_, err := e.node.NodePublishVolume(context.Background(), blockPublish(t, "v1", "pod-a"))
		if status.Code(err) != codes.Unavailable || len(e.driver.calls) != 0 {
			t.Fatalf("the pod waits: %v, driver %v", err, e.driver.calls)
		}
	}
}

func TestAPodIsPublishedWhenTheAgentIsDown(t *testing.T) {
	e := setup(t, true)
	e.agentDown()
	if _, err := e.node.NodePublishVolume(context.Background(), blockPublish(t, "v1", "pod-a")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.driver.calls, ","); got != "publish v1" {
		t.Fatalf("driver calls %q", got)
	}
}

func TestTheProxyPassesTheRefusalOfTheAgent(t *testing.T) {
	for _, overHTTP := range []bool{false, true} {
		e := setup(t, overHTTP)
		ctx := context.Background()
		must(t, e.markers.Put(&Marker{VolumeHandle: "v1"}))
		e.agent.err = status.Error(codes.FailedPrecondition, "the source of the replica is alive")
		_, err := e.node.NodePublishVolume(ctx, blockPublish(t, "v1", "pod-a"))
		if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "source of the replica is alive") {
			t.Fatalf("got %v", err)
		}
		if len(e.driver.calls) != 0 || len(e.mounted) != 0 {
			t.Fatalf("driver %v mounted %v", e.driver.calls, e.mounted)
		}
	}
}

func TestTheAgentCanLetTheDriverPublish(t *testing.T) {
	e := setup(t, true)
	must(t, e.markers.Put(&Marker{VolumeHandle: "v1", Kind: holder.RoleTarget}))
	e.agent.device = ""
	if _, err := e.node.NodePublishVolume(context.Background(), blockPublish(t, "v1", "pod-a")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.driver.calls, ","); got != "publish v1" || len(e.mounted) != 0 {
		t.Fatalf("driver %q mounted %v", got, e.mounted)
	}
}

func TestTheProxyRefusesAFilesystemVolume(t *testing.T) {
	e := setup(t, false)
	must(t, e.markers.Put(&Marker{VolumeHandle: "v1"}))
	req := blockPublish(t, "v1", "pod-a")
	req.VolumeCapability = &csi.VolumeCapability{AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{}}}
	if _, err := e.node.NodePublishVolume(context.Background(), req); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("got %v", err)
	}
}

func TestMarkers(t *testing.T) {
	d := Markers(t.TempDir())
	if m, err := d.Get("ns/pvc-1"); m != nil || err != nil {
		t.Fatalf("missing marker: %v %v", m, err)
	}
	must(t, d.Put(&Marker{VolumeHandle: "ns/pvc-1", Volume: 2}))
	must(t, d.Put(&Marker{VolumeHandle: "pvc-2"}))
	m, err := d.Get("ns/pvc-1")
	if err != nil || m.Volume != 2 {
		t.Fatalf("%v %v", m, err)
	}
	stale := d.path("pvc-old")
	must(t, os.WriteFile(stale, []byte(`{"volumeHandle":"pvc-old","volume":"0"}`), 0o600))
	all, err := d.List()
	if err != nil || len(all) != 2 {
		t.Fatalf("%v %v", all, err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an undecodable marker is removed: %v", err)
	}
	must(t, d.Delete("ns/pvc-1"))
	must(t, d.Delete("ns/pvc-1"))
	if m, _ := d.Get("ns/pvc-1"); m != nil {
		t.Fatal("not deleted")
	}
}

func TestPodUID(t *testing.T) {
	if got := podUIDOf("/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/pvc-1/0f8e-uid/"); got != "0f8e-uid" {
		t.Fatal(got)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAFailedBindReleasesTheVolume(t *testing.T) {
	e := setup(t, false)
	must(t, e.markers.Put(&Marker{VolumeHandle: "v1"}))
	req := blockPublish(t, "v1", "pod-a")
	failing := &Proxy{Driver: nil, Markers: e.markers, Published: Records(t.TempDir()), Agent: e.agentMock, Log: logr.Discard(),
		bind:       func(string, string) error { return errors.New("no such file or directory") },
		sameDevice: func(string, string) bool { return false },
	}
	if _, err := failing.NodePublishVolume(context.Background(), req); status.Code(err) != codes.Internal {
		t.Fatalf("got %v", err)
	}
	if got := strings.Join(e.agent.calls, ","); got != "device v1 pod-a,unpublished v1 pod-a" {
		t.Fatalf("agent calls %q", got)
	}
	if r, _ := failing.Published.Get(req.TargetPath); r != nil {
		t.Fatal("the record of a failed publish must go")
	}
}

// serveAgent serves the mock agent on a unix socket; e.agentDown stops it.
func serveAgent(t *testing.T, e *env) agentapi.Agent {
	t.Helper()
	// Not t.TempDir(): the name of the test makes the socket path too long.
	dir, err := os.MkdirTemp("", "agentapi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "agent.sock")
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = agentapi.Serve(ctx, socket, e.agentMock)
	}()
	e.agentDown = func() { stop(); <-done }
	t.Cleanup(e.agentDown)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent does not listen")
		}
	}
	return agentapi.NewClient(socket)
}

func TestTheProbeChecksTheProxyAndNotTheDriver(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "p.sock")
	conn, err := Dial(filepath.Join(dir, "driver.sock"))
	must(t, err)
	defer conn.Close()

	probe := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		return Probe(ctx, socket)
	}
	if probe() == nil {
		t.Fatal("the probe passed without a proxy")
	}

	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	must(t, err)
	srv := (&Proxy{Driver: conn, Log: logr.Discard()}).Server()
	go func() { _ = srv.Serve(l) }()
	must(t, probe())

	srv.Stop()
	if probe() == nil {
		t.Fatal("the probe passed after the proxy stopped")
	}
}
