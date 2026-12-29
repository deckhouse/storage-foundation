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

// Package usermodehelper connects the DRBD usermode helper with the agent.
//
// The kernel runs the helper as "<helper> <event> <resource>" for every DRBD
// event on the node, and waits for it: before-resync-target blocks the start
// of a resync until the helper exits, and a non-zero exit drops the connection
// instead of resyncing. Disaster recovery replicas use that window to take the
// resync snapshot.
//
// Only resources with a marker file in RunDir are protected; for every other
// resource and event the helper exits 0 at once, as if the helper were
// disabled, so regular volumes never depend on the agent being up. For a
// protected resource the helper asks the agent over a unix socket and fails
// (refusing the resync) when the agent does not answer in time.
package usermodehelper

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	RunDir       = "/run/storage-foundation/replication"
	SocketName   = "agent.sock"
	protectedDir = "protected"

	eventBeforeResyncTarget = "before-resync-target"
	EventDisconnected       = "disconnected"

	// ExitNotReconciled refuses a resync of a replica the agent has not set up yet.
	ExitNotReconciled = 3
	// ExitArmFailed refuses a resync the agent could not snapshot the replica for.
	ExitArmFailed = 4
	// exitAgentUnavailable is returned when the agent does not answer in time.
	exitAgentUnavailable = 20
)

// Request is what the helper sends to the agent.
type Request struct {
	Event    string `json:"event"`
	Resource string `json:"resource"`
	Minor    string `json:"minor,omitempty"`
}

// Response is what the agent answers.
type Response struct {
	ExitCode int    `json:"exitCode"`
	Message  string `json:"message,omitempty"`
}

type Handler func(ctx context.Context, req Request) Response

func Run(ctx context.Context, dir string, args []string, getenv func(string) string, timeout time.Duration) int {
	if len(args) < 2 {
		return 0
	}
	event, resource := args[0], args[1]
	if !interested(event) || !isProtected(dir, resource) {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := call(ctx, filepath.Join(dir, SocketName), Request{
		Event:    event,
		Resource: resource,
		Minor:    getenv("DRBD_MINOR"),
	})
	if err != nil {
		if event != eventBeforeResyncTarget {
			return 0
		}
		fmt.Fprintf(os.Stderr, "drbd-helper: %s %s: %v\n", event, resource, err)
		return exitAgentUnavailable
	}
	if resp.ExitCode != 0 && resp.Message != "" {
		fmt.Fprintf(os.Stderr, "drbd-helper: %s %s: %s\n", event, resource, resp.Message)
	}
	return resp.ExitCode
}

func Serve(ctx context.Context, socket string, handle Handler) error {
	_ = os.Remove(socket)
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		return err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go serveConn(ctx, conn, handle)
	}
}

// isProtected reports whether a resource has a marker.
func isProtected(dir, resource string) bool {
	_, err := os.Stat(markerPath(dir, resource))
	return err == nil
}

func markerPath(dir, resource string) string {
	return filepath.Join(dir, protectedDir, resource)
}

// interested reports whether the agent must decide on the event.
func interested(event string) bool {
	switch event {
	case eventBeforeResyncTarget, EventDisconnected:
		return true
	}
	return false
}

// call sends req to the agent socket and returns its answer.
func call(ctx context.Context, socket string, req Request) (Response, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return Response{}, fmt.Errorf("dialing agent: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Response{}, fmt.Errorf("sending request: %w", err)
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return Response{}, fmt.Errorf("reading response: %w", err)
	}
	return resp, nil
}

func serveConn(ctx context.Context, conn net.Conn, handle Handler) {
	defer conn.Close()
	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	if err := json.NewEncoder(conn).Encode(handle(ctx, req)); err != nil {
		log.FromContext(ctx).Error(err, "answering the usermode helper")
	}
}
