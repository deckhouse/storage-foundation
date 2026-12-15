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

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoadAndValidateSnapshot(t *testing.T) {
	dir := t.TempDir()
	files := map[string][]byte{"ca-bundle.pem": []byte("ca"), "tlshd.conf": []byte("config")}
	m := manifest{Version: 1, Files: map[string]string{}}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		content := files[name]
		sum := sha256.Sum256(content)
		m.Files[name] = hex.EncodeToString(sum[:])
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(content)
		h.Write([]byte{0})
		if err := os.WriteFile(filepath.Join(dir, name), content, 0644); err != nil {
			t.Fatal(err)
		}
	}
	m.Checksum = hex.EncodeToString(h.Sum(nil))
	b, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0644); err != nil {
		t.Fatal(err)
	}
	got, err := loadAndValidateSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Checksum != m.Checksum {
		t.Fatalf("checksum = %s", got.Checksum)
	}
	if err := os.WriteFile(filepath.Join(dir, "ca-bundle.pem"), []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAndValidateSnapshot(dir); err == nil {
		t.Fatal("expected changed file to be rejected")
	}
}

func TestParseManifestRejectsIncompleteIdentityAndUnknownFiles(t *testing.T) {
	valid := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for name, files := range map[string]map[string]string{
		"half identity": {"tlshd.conf": valid, "ca-bundle.pem": valid, "client.crt": valid},
		"unknown file":  {"tlshd.conf": valid, "ca-bundle.pem": valid, "other": valid},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := json.Marshal(manifest{Version: 1, Checksum: valid, Files: files})
			if _, err := parseManifest(b); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}

func TestChildExitReason(t *testing.T) {
	if got := childExitReason("tlshd: Kernel handshake service is not available"); got != "kernel-handshake-unsupported" {
		t.Fatalf("state = %q", got)
	}
	if got := childExitReason("other failure"); got != "child-exited" {
		t.Fatalf("state = %q", got)
	}
}

func TestTailBufferKeepsOnlyTheTail(t *testing.T) {
	tb := &tailBuffer{limit: 16}
	for i := 0; i < 1000; i++ {
		if n, err := tb.Write([]byte("debug line\n")); err != nil || n != 11 {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if _, err := tb.Write([]byte("0123456789abcdefTAIL")); err != nil {
		t.Fatal(err)
	}
	if got := tb.String(); got != "456789abcdefTAIL" {
		t.Fatalf("tail = %q", got)
	}
	if _, err := tb.Write([]byte("xy")); err != nil {
		t.Fatal(err)
	}
	if got := tb.String(); got != "6789abcdefTAILxy" {
		t.Fatalf("tail = %q", got)
	}
	if cap(tb.buf) > 2*tb.limit {
		t.Fatalf("capacity = %d, limit = %d", cap(tb.buf), tb.limit)
	}
}

func TestTailBufferClassifiesExitAfterLongDebugOutput(t *testing.T) {
	tb := &tailBuffer{limit: stderrTailLimit}
	line := []byte(strings.Repeat("d", 1023) + "\n")
	for written := 0; written < 4*stderrTailLimit; written += len(line) {
		if _, err := tb.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tb.Write([]byte("tlshd: Kernel handshake service is not available\n")); err != nil {
		t.Fatal(err)
	}
	if len(tb.String()) != stderrTailLimit {
		t.Fatalf("kept %d bytes, limit %d", len(tb.String()), stderrTailLimit)
	}
	if got := childExitReason(tb.String()); got != "kernel-handshake-unsupported" {
		t.Fatalf("state = %q", got)
	}
}

func TestWaitForLockRetriesUntilReleased(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tlshd.lock")
	holder, err := waitForLock(context.Background(), path, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := waitForLock(ctx, path, time.Millisecond); err == nil {
		t.Fatal("expected cancellation while lock is held")
	}
	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	acquired, err := waitForLock(context.Background(), path, time.Millisecond)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	acquired.Close()
}

func TestLeaseRenewTimeUsesKubernetesMicroTime(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 34, 56, 123456789, time.FixedZone("test", 3*60*60))
	got := leaseRenewTime(now)
	if got != "2026-11-07T09:34:56.123456Z" {
		t.Fatalf("renewTime = %q", got)
	}
	if _, err := time.Parse(leaseTimeFormat, got); err != nil {
		t.Fatalf("renewTime is not a MicroTime value: %v", err)
	}
}

func TestKernelHandshakeSupport(t *testing.T) {
	dir := t.TempDir()
	supported := filepath.Join(dir, "supported")
	unsupported := filepath.Join(dir, "unsupported")
	if err := os.WriteFile(supported, []byte("CONFIG_NET_HANDSHAKE=y\nCONFIG_TLS=m\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unsupported, []byte("CONFIG_NET_HANDSHAKE=y\n# CONFIG_TLS is not set\n"), 0644); err != nil {
		t.Fatal(err)
	}
	noModule := filepath.Join(dir, "no-module")
	if got, known, err := kernelHandshakeSupport([]string{supported}, noModule); err != nil || !known || !got {
		t.Fatalf("supported = %v, known = %v, err = %v", got, known, err)
	}
	if got, known, err := kernelHandshakeSupport([]string{unsupported}, noModule); err != nil || !known || got {
		t.Fatalf("supported = %v, known = %v, err = %v", got, known, err)
	}
	if _, known, err := kernelHandshakeSupport([]string{filepath.Join(dir, "missing")}, noModule); err != nil || known {
		t.Fatalf("known = %v, err = %v", known, err)
	}
}

func TestSetNodeUnsupportedPatch(t *testing.T) {
	var bodies [][]byte
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPatch || req.URL.Path != "/api/v1/nodes/node-a" {
			t.Errorf("request = %s %s", req.Method, req.URL.Path)
		}
		if got := req.Header.Get("Content-Type"); got != "application/merge-patch+json" {
			t.Errorf("content type = %q", got)
		}
		body, _ := io.ReadAll(req.Body)
		bodies = append(bodies, body)
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	api := &apiClient{base: "https://kubernetes.test", http: client}
	if err := api.setNodeUnsupported(context.Background(), "node-a", true); err != nil {
		t.Fatal(err)
	}
	if err := api.setNodeUnsupported(context.Background(), "node-a", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bodies[0]), `"storage.deckhouse.io/tls-handshake":"unsupported"`) {
		t.Fatalf("set patch = %s", bodies[0])
	}
	if !strings.Contains(string(bodies[1]), `"storage.deckhouse.io/tls-handshake":null`) {
		t.Fatalf("remove patch = %s", bodies[1])
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestKernelHandshakeSupportOfDRBDCompatModule(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config")
	module := filepath.Join(dir, "handshake")
	if err := os.WriteFile(config, []byte("CONFIG_TLS=m\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := kernelHandshakeSupport([]string{config}, module); got {
		t.Fatal("supported without CONFIG_NET_HANDSHAKE and the module")
	}
	if err := os.Mkdir(module, 0755); err != nil {
		t.Fatal(err)
	}
	if got, known, err := kernelHandshakeSupport([]string{config}, module); err != nil || !known || !got {
		t.Fatalf("supported = %v, known = %v, err = %v", got, known, err)
	}
}

type testSnapshot struct {
	files    map[string][]byte
	checksum string
	secret   *secret
}

func newTestSnapshot(t *testing.T, bundle string, identity bool) testSnapshot {
	t.Helper()
	return newTestSnapshotWithDebug(t, bundle, identity, "")
}

func newTestSnapshotWithDebug(t *testing.T, bundle string, identity bool, debug string) testSnapshot {
	t.Helper()
	config := "[authenticate.client]\nx509.truststore=ca-bundle.pem\n"
	files := map[string][]byte{"ca-bundle.pem": []byte(bundle)}
	if identity {
		config += "x509.certificate=client.crt\nx509.private_key=client.key\n"
		files["client.crt"], files["client.key"] = []byte("crt"), []byte("key")
	}
	config += debug
	files["tlshd.conf"] = []byte(config)
	m := manifest{Version: 1, Files: map[string]string{}}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		sum := sha256.Sum256(files[name])
		m.Files[name] = hex.EncodeToString(sum[:])
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(files[name])
		h.Write([]byte{0})
	}
	m.Checksum = hex.EncodeToString(h.Sum(nil))
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	files["manifest.json"] = b
	s := &secret{Data: map[string]string{}}
	for name, content := range files {
		s.Data[name] = base64.StdEncoding.EncodeToString(content)
	}
	return testSnapshot{files: files, checksum: m.Checksum, secret: s}
}

var projections int

func project(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	projections++
	version := fmt.Sprintf("..%d", projections)
	if err := os.Mkdir(filepath.Join(dir, version), 0755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, version, name), content, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(version, filepath.Join(dir, "..data_tmp")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	for name := range files {
		link := filepath.Join(dir, name)
		if _, err := os.Lstat(link); err == nil {
			continue
		}
		if err := os.Symlink(filepath.Join("..data", name), link); err != nil {
			t.Fatal(err)
		}
	}
}

func fakeTlshd(t *testing.T) (binary, events string) {
	t.Helper()
	dir := t.TempDir()
	binary, events = filepath.Join(dir, "tlshd"), filepath.Join(dir, "events")
	script := fmt.Sprintf("#!/bin/sh\necho start >> %q\ntrap 'echo hup >> %q' HUP\ntrap 'exit 0' TERM\nwhile :; do sleep 0.01; done\n", events, events)
	if err := os.WriteFile(binary, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return binary, events
}

func okAPI(base string, client *http.Client) *apiClient {
	if client == nil {
		client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(""))}, nil
		})}
	}
	return &apiClient{base: base, namespace: "d8-storage-foundation", http: client}
}

func newTestRunner(t *testing.T) (*runner, string) {
	t.Helper()
	binary, events := fakeTlshd(t)
	r := &runner{api: okAPI("https://kubernetes.test", nil), nodeName: "node-a", dir: t.TempDir(), binary: binary}
	t.Cleanup(r.stopChild)
	return r, events
}

func (r *runner) snapshot() (ready bool, state, checksum string, cmd *exec.Cmd) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.ready, r.state, r.checksum, r.cmd
}

func (r *runner) child() *exec.Cmd {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cmd
}

func eventsOf(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

func eventually(t *testing.T, timeout time.Duration, condition func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return condition()
}

func TestApplyServesNewSnapshotsWithoutRestartingTlshd(t *testing.T) {
	r, events := newTestRunner(t)
	a := newTestSnapshot(t, "ca-a", false)
	project(t, r.dir, a.files)
	if r.apply(a.secret) {
		t.Fatal("waiting for a snapshot that is already projected")
	}
	ready, state, checksum, first := r.snapshot()
	if !ready || state != stateActive || checksum != a.checksum || first == nil {
		t.Fatalf("ready = %v, state = %s, checksum = %s", ready, state, checksum)
	}
	if !eventually(t, 2*time.Second, func() bool { return len(eventsOf(t, events)) == 1 }) {
		t.Fatalf("events = %v", eventsOf(t, events))
	}

	b := newTestSnapshot(t, "ca-a\nca-b", false)
	if !r.apply(b.secret) {
		t.Fatal("not waiting for a snapshot the kubelet has not projected yet")
	}
	if ready, state, checksum, cmd := r.snapshot(); !ready || state != stateActive || checksum != a.checksum || cmd != first {
		t.Fatalf("while the snapshot lags: ready = %v, state = %s, checksum = %s, restarted = %v", ready, state, checksum, cmd != first)
	}
	project(t, r.dir, b.files)
	if r.apply(b.secret) {
		t.Fatal("waiting after the snapshot was projected")
	}
	if ready, state, checksum, cmd := r.snapshot(); !ready || state != stateActive || checksum != b.checksum || cmd != first {
		t.Fatalf("bundle change: ready = %v, state = %s, checksum = %s, restarted = %v", ready, state, checksum, cmd != first)
	}

	c := newTestSnapshot(t, "ca-b", true)
	project(t, r.dir, c.files)
	if r.apply(c.secret) {
		t.Fatal("waiting after the snapshot was projected")
	}
	if ready, state, checksum, cmd := r.snapshot(); !ready || state != stateActive || checksum != c.checksum || cmd != first {
		t.Fatalf("configuration change: ready = %v, state = %s, checksum = %s, restarted = %v", ready, state, checksum, cmd != first)
	}
	if !eventually(t, 2*time.Second, func() bool { return strings.Join(eventsOf(t, events), " ") == "start hup" }) {
		t.Fatalf("events = %v, want one start and one reload", eventsOf(t, events))
	}
}

// TestApplyReloadsTlshdWhenTheDebugSectionToggles covers a module logLevel change: only the [debug]
// section of tlshd.conf moves, and tlshd rereads it on SIGHUP, so it must be reloaded in place both ways.
func TestApplyReloadsTlshdWhenTheDebugSectionToggles(t *testing.T) {
	r, events := newTestRunner(t)
	quiet := newTestSnapshot(t, "ca-a", true)
	project(t, r.dir, quiet.files)
	r.apply(quiet.secret)
	first := r.child()
	if first == nil || !eventually(t, 2*time.Second, func() bool { return len(eventsOf(t, events)) == 1 }) {
		t.Fatalf("tlshd did not start: events = %v", eventsOf(t, events))
	}
	for i, s := range []testSnapshot{
		newTestSnapshotWithDebug(t, "ca-a", true, "\n[debug]\nloglevel=1\ntls=0\n"),
		quiet,
	} {
		project(t, r.dir, s.files)
		if r.apply(s.secret) {
			t.Fatalf("step %d: waiting after the snapshot was projected", i)
		}
		if ready, state, checksum, cmd := r.snapshot(); !ready || state != stateActive || checksum != s.checksum || cmd != first {
			t.Fatalf("step %d: ready = %v, state = %s, checksum = %s, restarted = %v", i, ready, state, checksum, cmd != first)
		}
		want := "start" + strings.Repeat(" hup", i+1)
		if !eventually(t, 2*time.Second, func() bool { return strings.Join(eventsOf(t, events), " ") == want }) {
			t.Fatalf("step %d: events = %v, want %q", i, eventsOf(t, events), want)
		}
	}
}

func TestApplyRestartsTlshdThatExited(t *testing.T) {
	r, events := newTestRunner(t)
	a := newTestSnapshot(t, "ca-a", false)
	project(t, r.dir, a.files)
	r.apply(a.secret)
	first := r.child()
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if !eventually(t, 2*time.Second, func() bool { ready, state, _, _ := r.snapshot(); return !ready && state == stateFailed }) {
		t.Fatal("the exit of tlshd was not noticed")
	}
	b := newTestSnapshot(t, "ca-b", false)
	project(t, r.dir, b.files)
	r.apply(b.secret)
	if ready, state, checksum, cmd := r.snapshot(); !ready || state != stateActive || checksum != b.checksum || cmd == first {
		t.Fatalf("ready = %v, state = %s, checksum = %s, restarted = %v", ready, state, checksum, cmd != first)
	}
	if !eventually(t, 2*time.Second, func() bool { return strings.Join(eventsOf(t, events), " ") == "start start" }) {
		t.Fatalf("events = %v", eventsOf(t, events))
	}
}

func TestReconcileLoopKeepsTlshdReadyWhileTheSnapshotIsProjected(t *testing.T) {
	r, events := newTestRunner(t)
	a := newTestSnapshot(t, "ca-a", false)
	b := newTestSnapshot(t, "ca-a\nca-b", false)
	project(t, r.dir, a.files)
	r.apply(a.secret)
	first := r.child()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/api/v1/namespaces/d8-storage-foundation/secrets/"+runtimeSecret:
			_ = json.NewEncoder(w).Encode(b.secret)
		case req.URL.Path == "/api/v1/namespaces/d8-storage-foundation/secrets" && req.URL.Query().Get("watch") == "1":
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-req.Context().Done()
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()
	r.api = okAPI(server.URL, server.Client())

	ctx, cancel := context.WithCancel(context.Background())
	loop := make(chan struct{})
	go func() {
		defer close(loop)
		_ = r.reconcileLoop(ctx)
	}()
	defer func() {
		cancel()
		<-loop
	}()

	lag := time.Now().Add(300 * time.Millisecond)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if !lag.IsZero() && time.Now().After(lag) {
			project(t, r.dir, b.files)
			lag = time.Time{}
		}
		ready, state, checksum, cmd := r.snapshot()
		if !ready || state != stateActive || cmd != first {
			t.Fatalf("tlshd left service: ready = %v, state = %s, restarted = %v", ready, state, cmd != first)
		}
		if checksum == b.checksum {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("checksum = %s, want %s once projected", checksum, b.checksum)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := eventsOf(t, events); len(got) != 1 {
		t.Fatalf("events = %v", got)
	}
}

func TestWaitForKernelSupportLeavesPassiveOnceTheHandshakeModuleLoads(t *testing.T) {
	dir := t.TempDir()
	config, module := filepath.Join(dir, "config"), filepath.Join(dir, "handshake")
	if err := os.WriteFile(config, []byte("CONFIG_TLS=m\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var patches []string
	r := &runner{nodeName: "node-a", api: okAPI("https://kubernetes.test", &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(req.Body)
		mu.Lock()
		patches = append(patches, string(body))
		mu.Unlock()
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(""))}, nil
	})})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan bool, 1)
	go func() { done <- r.waitForKernelSupport(ctx, []string{config}, module, 10*time.Millisecond) }()
	if !eventually(t, 2*time.Second, func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return r.state == statePassive && r.reason == "kernel-handshake-unsupported"
	}) {
		t.Fatal("not passive while the kernel cannot hand handshakes over")
	}
	if err := os.Mkdir(module, 0755); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("reported cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("still passive after the handshake module loaded")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(patches) != 2 || !strings.Contains(patches[0], `"unsupported"`) || !strings.Contains(patches[1], "null") {
		t.Fatalf("Node label patches = %v", patches)
	}
}
