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

// Package agentapi is the API of the DR agent of a node for the proxies of the node: HTTP on a unix socket.
package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const DefaultSocket = "/run/storage-foundation/replication/proxy-agent.sock"

// ErrUnreachable tells that the agent did not answer.
var ErrUnreachable = errors.New("the DR agent is unreachable")

//go:generate go tool mockgen -typed -package agentapimock -copyright_file ../../../../../hack/boilerplate.txt -write_source_comment -destination=agentapimock/$GOFILE -source=$GOFILE

// Agent is the DR agent of the node, as the proxies see it.
type Agent interface {
	// DeviceFor returns the device to publish the volume to the pod.
	DeviceFor(ctx context.Context, volumeHandle, podUID string) (string, error)
	// Unpublished notifies that the proxy took the device away.
	Unpublished(ctx context.Context, volumeHandle, podUID string) error
}

type request struct {
	VolumeHandle string `json:"volumeHandle"`
	PodUID       string `json:"podUID"`
}

type response struct {
	Device  string     `json:"device,omitempty"`
	Code    codes.Code `json:"code,omitempty"`
	Message string     `json:"message,omitempty"`
}

// Client is the Agent behind the socket of the agent.
type Client struct {
	http *http.Client
	base string
}

type unreachable struct{ s *status.Status }

// NewClient calls the agent on socket.
func NewClient(socket string) *Client {
	return &Client{base: "http://agent", http: &http.Client{
		Timeout: time.Minute,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}},
	}}
}

func (c *Client) DeviceFor(ctx context.Context, volumeHandle, podUID string) (string, error) {
	resp, err := c.call(ctx, "/device", volumeHandle, podUID)
	if err != nil {
		return "", err
	}
	return resp.Device, nil
}

func (c *Client) Unpublished(ctx context.Context, volumeHandle, podUID string) error {
	_, err := c.call(ctx, "/unpublished", volumeHandle, podUID)
	return err
}

func (c *Client) call(ctx context.Context, path, volumeHandle, podUID string) (*response, error) {
	body, err := json.Marshal(request{VolumeHandle: volumeHandle, PodUID: podUID})
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	r, err := c.http.Do(req)
	if err != nil {
		return nil, unreachable{status.Newf(codes.Unavailable, "calling the DR agent: %v", err)}
	}
	defer r.Body.Close()
	resp := &response{}
	if err := json.NewDecoder(r.Body).Decode(resp); err != nil {
		return nil, unreachable{status.Newf(codes.Unavailable, "decoding the answer of the DR agent: %v", err)}
	}
	if resp.Code != codes.OK {
		return nil, status.Error(resp.Code, resp.Message)
	}
	return resp, nil
}

func (u unreachable) Error() string { return u.s.Err().Error() }

func (u unreachable) GRPCStatus() *status.Status { return u.s }

func (u unreachable) Is(target error) bool { return target == ErrUnreachable }

// Serve serves the agent to the proxies of the node on socket until ctx is done.
func Serve(ctx context.Context, socket string, a Agent) error {
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing the old socket: %w", err)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: handler(a), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// handler is the HTTP handler of the agent.
func handler(a Agent) http.Handler {
	mux := http.NewServeMux()
	serve := func(call func(ctx context.Context, req request) (string, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			req := request{}
			resp := response{}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				resp.Code, resp.Message = codes.InvalidArgument, err.Error()
			} else if device, err := call(r.Context(), req); err != nil {
				s, ok := status.FromError(err)
				if !ok {
					s = status.New(codes.Unavailable, err.Error())
				}
				resp.Code, resp.Message = s.Code(), s.Message()
			} else {
				resp.Device = device
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
		}
	}
	mux.Handle("POST /device", serve(func(ctx context.Context, req request) (string, error) {
		return a.DeviceFor(ctx, req.VolumeHandle, req.PodUID)
	}))
	mux.Handle("POST /unpublished", serve(func(ctx context.Context, req request) (string, error) {
		return "", a.Unpublished(ctx, req.VolumeHandle, req.PodUID)
	}))
	return mux
}
