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

//go:generate go tool mockgen -typed -package csimock -copyright_file ../../../../../hack/boilerplate.txt -destination=csimock/csi.go github.com/container-storage-interface/spec/lib/go/csi NodeServer,IdentityServer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/agentapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/csiproxy/grpcpass"
)

type Proxy struct {
	csi.UnimplementedNodeServer

	Driver    *grpc.ClientConn
	Markers   Markers
	Published Records
	Backings  Backings
	Agent     agentapi.Agent
	Log       logr.Logger

	// bind and unbind replace the mount syscalls in tests.
	bind       func(device, target string) error
	unbind     func(target string) error
	sameDevice func(path, device string) bool
}

// intercepted are the methods of the node service the proxy answers.
func intercepted() []string {
	return []string{"NodePublishVolume", "NodeUnpublishVolume", "NodeUnstageVolume"}
}

// Serve listens on socket until ctx is done.
func (p *Proxy) Serve(ctx context.Context, socket string) error {
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing the old socket: %w", err)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		return err
	}
	srv := p.Server()
	go func() {
		<-ctx.Done()
		srv.GracefulStop()
	}()
	return srv.Serve(ln)
}

// Server is the gRPC server of the proxy without a listener.
func (p *Proxy) Server() *grpc.Server {
	srv := grpc.NewServer(
		grpc.ForceServerCodec(grpcpass.Codec{}),
		grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			return h(grpcpass.Outgoing(ctx), req)
		}),
		grpc.UnknownServiceHandler(grpcpass.Handler(p.Driver)),
	)
	desc := csi.Node_ServiceDesc
	desc.Methods = slices.DeleteFunc(slices.Clone(desc.Methods), func(m grpc.MethodDesc) bool {
		return !slices.Contains(intercepted(), m.MethodName)
	})
	desc.Streams = nil
	srv.RegisterService(&desc, p)
	healthpb.RegisterHealthServer(srv, health.NewServer())
	return srv
}

func Dial(socket string) (*grpc.ClientConn, error) {
	return grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
}

// Probe checks that the proxy answers on socket. It does not reach the driver:
// a restart of the proxy does not help a driver that is down.
func Probe(ctx context.Context, socket string) error {
	conn, err := Dial(socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		return err
	}
	if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		return fmt.Errorf("the proxy is %s", resp.GetStatus())
	}
	return nil
}
