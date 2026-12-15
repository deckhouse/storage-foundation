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
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	runtimeSecret    = "tlshd-runtime"
	configDir        = "/etc/tlshd-runtime"
	lockPath         = "/run/lock/deckhouse-tlshd.lock"
	leasePrefix      = "tlshd-"
	leasePeriod      = 10 * time.Second
	leaseTimeFormat  = "2006-01-02T15:04:05.000000Z07:00"
	metricsAddress   = ":14219"
	statePassive     = "Passive"
	stateWaiting     = "WaitingForLock"
	stateActive      = "Active"
	stateFailed      = "ReloadFailed"
	unsupportedLabel = "storage.deckhouse.io/tls-handshake"
	snapshotPoll     = time.Second
)

var knownFiles = map[string]bool{
	"tlshd.conf": true, "ca-bundle.pem": true, "client.crt": true, "client.key": true,
}

type manifest struct {
	Version  int               `json:"version"`
	Checksum string            `json:"checksum"`
	Files    map[string]string `json:"files"`
}

type objectMeta struct {
	Name            string            `json:"name,omitempty"`
	Namespace       string            `json:"namespace,omitempty"`
	UID             string            `json:"uid,omitempty"`
	ResourceVersion string            `json:"resourceVersion,omitempty"`
	Annotations     map[string]string `json:"annotations,omitempty"`
	OwnerReferences []ownerReference  `json:"ownerReferences,omitempty"`
}

type ownerReference struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
}

type secret struct {
	Metadata objectMeta        `json:"metadata"`
	Data     map[string]string `json:"data"`
}

type node struct {
	Metadata objectMeta `json:"metadata"`
}

type lease struct {
	APIVersion string     `json:"apiVersion"`
	Kind       string     `json:"kind"`
	Metadata   objectMeta `json:"metadata"`
	Spec       leaseSpec  `json:"spec"`
}

type leaseSpec struct {
	HolderIdentity       string `json:"holderIdentity"`
	LeaseDurationSeconds int    `json:"leaseDurationSeconds"`
	RenewTime            string `json:"renewTime"`
}

type watcherEvent struct {
	Type   string `json:"type"`
	Object secret `json:"object"`
}

type apiClient struct {
	base, namespace, token string
	http                   *http.Client
}

type secretUpdate struct {
	secret *secret
	reason string
}

type runner struct {
	mu       sync.RWMutex
	ready    bool
	state    string
	reason   string
	checksum string
	config   string
	dir      string
	binary   string
	cmd      *exec.Cmd
	done     chan error
	api      *apiClient
	nodeUID  string
	nodeName string
	podName  string
	podUID   string
	lease    string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	api, err := newAPIClient()
	if err != nil {
		log.Fatalf("initialize Kubernetes client: %v", err)
	}
	r := &runner{
		api: api, state: stateWaiting, reason: "waiting-for-host-lock", dir: configDir, binary: "/usr/bin/tlshd",
		nodeName: requiredEnv("NODE_NAME"), podName: requiredEnv("POD_NAME"), podUID: requiredEnv("POD_UID"),
	}
	if r.nodeUID, err = api.nodeUID(ctx, r.nodeName); err != nil {
		log.Fatalf("read node UID: %v", err)
	}
	sum := sha256.Sum256([]byte(r.nodeUID))
	r.lease = leasePrefix + hex.EncodeToString(sum[:8])
	defer stop()

	go r.serve(ctx)
	go r.renewLease(ctx)
	if !r.waitForKernelSupport(ctx, hostKernelConfigPaths(), compatHandshakeModule, kernelRecheckInterval) {
		return
	}
	r.setState(false, stateWaiting, "waiting-for-host-lock", "")
	lock, err := waitForLock(ctx, lockPath, time.Second)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("acquire host lock: %v", err)
		}
		return
	}
	defer lock.Close()
	r.setState(false, statePassive, "waiting-for-runtime-secret", "")
	if err := r.reconcileLoop(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("reconcile loop stopped: %v", err)
	}
	r.stopChild()
}

// waitForKernelSupport keeps the node passive while its kernel cannot hand TLS handshakes over, and checks
// again: before 6.5 the handshake module comes with DRBD, which may load after tlshd starts.
func (r *runner) waitForKernelSupport(ctx context.Context, paths []string, module string, interval time.Duration) bool {
	passive := false
	for {
		supported, known, err := kernelHandshakeSupport(paths, module)
		if err != nil {
			log.Printf("inspect host kernel configuration: %v", err)
			return true
		}
		if !known || supported {
			if known {
				r.setNodeUnsupported(false)
			}
			return true
		}
		if !passive {
			r.setNodeUnsupported(true)
			r.setState(false, statePassive, "kernel-handshake-unsupported", "")
			passive = true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(interval):
		}
	}
}

func requiredEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("%s is required", name)
	}
	return v
}

func waitForLock(ctx context.Context, path string, retry time.Duration) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(retry):
		}
	}
}

func (r *runner) reconcileLoop(ctx context.Context) error {
	updates := make(chan secretUpdate)
	go r.watchRuntimeSecret(ctx, updates)
	var current secretUpdate
	var poll <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case current = <-updates:
		case <-poll:
		}
		poll = nil
		if current.secret == nil {
			r.deactivate(statePassive, current.reason)
			continue
		}
		if r.apply(current.secret) {
			poll = time.After(snapshotPoll)
		}
	}
}

func (r *runner) watchRuntimeSecret(ctx context.Context, updates chan<- secretUpdate) {
	send := func(u secretUpdate) {
		select {
		case updates <- u:
		case <-ctx.Done():
		}
	}
	for ctx.Err() == nil {
		s, err := r.api.getSecret(ctx)
		if err == nil {
			send(secretUpdate{secret: s})
		} else if errors.Is(err, os.ErrNotExist) {
			send(secretUpdate{reason: "runtime-secret-not-found"})
		} else {
			log.Printf("get runtime Secret: %v", err)
		}
		if err := r.api.watchSecret(ctx, func(e watcherEvent) {
			switch e.Type {
			case "ADDED", "MODIFIED":
				object := e.Object
				send(secretUpdate{secret: &object})
			case "DELETED":
				send(secretUpdate{reason: "runtime-secret-deleted"})
			}
		}); err != nil && ctx.Err() == nil {
			log.Printf("watch runtime Secret: %v", err)
			time.Sleep(time.Second)
		}
	}
}

func (r *runner) apply(s *secret) (waiting bool) {
	desired, err := manifestFromSecret(s)
	if err != nil {
		r.deactivate(stateFailed, "invalid-api-manifest")
		log.Printf("reject runtime Secret: %v", err)
		return false
	}
	r.mu.RLock()
	unchanged := r.ready && r.checksum == desired.Checksum
	running := r.cmd
	r.mu.RUnlock()
	if unchanged {
		return false
	}
	mounted, err := loadAndValidateSnapshot(r.dir)
	if err != nil || mounted.Checksum != desired.Checksum {
		if running == nil {
			r.setState(false, statePassive, "waiting-for-projected-snapshot", "")
		}
		return true
	}
	if running != nil && r.reload(running, mounted) {
		return false
	}
	r.start(mounted)
	return false
}

func (r *runner) reload(cmd *exec.Cmd, mounted *manifest) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cmd != cmd {
		return false
	}
	if config := mounted.Files["tlshd.conf"]; config != r.config {
		if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
			log.Printf("reload tlshd configuration: %v", err)
			return false
		}
		r.config = config
		log.Printf("tlshd reloads its configuration for checksum %s", mounted.Checksum)
	} else {
		log.Printf("tlshd serves checksum %s without a restart", mounted.Checksum)
	}
	r.checksum = mounted.Checksum
	return true
}

func (r *runner) start(mounted *manifest) {
	r.stopChild()
	cmd := exec.Command(r.binary, "-s", "-c", filepath.Join(r.dir, "tlshd.conf"))
	stderr := &tailBuffer{limit: stderrTailLimit}
	cmd.Stdout, cmd.Stderr = os.Stdout, io.MultiWriter(os.Stderr, stderr)
	if err := cmd.Start(); err != nil {
		r.setState(false, stateFailed, "start-failed", "")
		log.Printf("start tlshd: %v", err)
		return
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		reason := childExitReason(stderr.String())
		r.setState(false, stateFailed, reason, "")
		if reason == "kernel-handshake-unsupported" {
			r.setNodeUnsupported(true)
		}
		log.Printf("tlshd exited during startup: %v", err)
		return
	case <-time.After(250 * time.Millisecond):
	}
	r.mu.Lock()
	r.cmd, r.done, r.ready, r.state, r.reason, r.checksum, r.config = cmd, done, true, stateActive, "running", mounted.Checksum, mounted.Files["tlshd.conf"]
	r.mu.Unlock()
	r.setNodeUnsupported(false)
	log.Printf("tlshd started with checksum %s", mounted.Checksum)
	go func(stderr *tailBuffer) {
		err := <-done
		r.mu.Lock()
		if r.cmd == cmd {
			reason := childExitReason(stderr.String())
			r.cmd, r.done, r.ready, r.state, r.reason = nil, nil, false, stateFailed, reason
			if reason == "kernel-handshake-unsupported" {
				go r.setNodeUnsupported(true)
			}
		}
		r.mu.Unlock()
		log.Printf("tlshd exited: %v", err)
	}(stderr)
}

// stderrTailLimit bounds how much of the tlshd stderr stream the wrapper keeps
// to classify an exit. tlshd runs for the lifetime of the pod and its debug
// output is unbounded, while the exit reason is printed right before it exits.
const stderrTailLimit = 64 << 10

// tailBuffer is an io.Writer that keeps only the last limit bytes written.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(p)
	if n >= t.limit {
		t.buf = append(t.buf[:0], p[n-t.limit:]...)
		return n, nil
	}
	if drop := len(t.buf) + n - t.limit; drop > 0 {
		t.buf = append(t.buf[:0], t.buf[drop:]...)
	}
	t.buf = append(t.buf, p...)
	return n, nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

func childExitReason(stderr string) string {
	if strings.Contains(stderr, "Kernel handshake service is not available") {
		return "kernel-handshake-unsupported"
	}
	return "child-exited"
}

func hostKernelConfigPaths() []string {
	var uts syscall.Utsname
	if err := syscall.Uname(&uts); err != nil {
		return nil
	}
	releaseBytes := make([]byte, 0, len(uts.Release))
	for _, c := range uts.Release {
		if c == 0 {
			break
		}
		releaseBytes = append(releaseBytes, byte(c))
	}
	release := string(releaseBytes)
	return []string{filepath.Join("/host/boot", "config-"+release), filepath.Join("/host/lib/modules", release, "config")}
}

// compatHandshakeModule is the handshake service DRBD brings for its TLS transport on kernels without
// CONFIG_NET_HANDSHAKE (before 6.5): tlshd serves it all the same.
const compatHandshakeModule = "/sys/module/handshake"

const kernelRecheckInterval = 30 * time.Second

func kernelHandshakeSupport(paths []string, compatModule string) (supported, known bool, resultErr error) {
	_, err := os.Stat(compatModule)
	compat := err == nil
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("read %s: %w", path, err))
			continue
		}
		return kernelConfigSupportsHandshake(content, compat), true, resultErr
	}
	return false, false, resultErr
}

func kernelConfigSupportsHandshake(content []byte, compat bool) bool {
	options := map[string]bool{"CONFIG_NET_HANDSHAKE": false, "CONFIG_TLS": false}
	for _, line := range strings.Split(string(content), "\n") {
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if _, wanted := options[name]; wanted && (value == "y" || value == "m") {
			options[name] = true
		}
	}
	return (options["CONFIG_NET_HANDSHAKE"] || compat) && options["CONFIG_TLS"]
}

func (r *runner) deactivate(state, reason string) {
	r.stopChild()
	r.setState(false, state, reason, "")
}
func (r *runner) setState(ready bool, state, reason, checksum string) {
	r.mu.Lock()
	r.ready, r.state, r.reason, r.checksum = ready, state, reason, checksum
	r.mu.Unlock()
}

func (r *runner) stopChild() {
	r.mu.Lock()
	cmd := r.cmd
	r.cmd, r.done, r.ready = nil, nil, false
	if r.state == stateActive {
		r.state, r.reason, r.checksum = statePassive, "stopping-child", ""
	}
	r.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	go func() {
		time.Sleep(10 * time.Second)
		_ = cmd.Process.Kill()
	}()
}

func manifestFromSecret(s *secret) (*manifest, error) {
	b64, ok := s.Data["manifest.json"]
	if !ok {
		return nil, errors.New("manifest.json is absent")
	}
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	return parseManifest(b)
}

func parseManifest(b []byte) (*manifest, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var m manifest
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("manifest contains trailing JSON")
	}
	if m.Version != 1 {
		return nil, fmt.Errorf("unsupported version %d", m.Version)
	}
	if len(m.Checksum) != 64 {
		return nil, errors.New("invalid checksum")
	}
	if _, err := hex.DecodeString(m.Checksum); err != nil {
		return nil, errors.New("invalid checksum")
	}
	for _, required := range []string{"tlshd.conf", "ca-bundle.pem"} {
		if _, ok := m.Files[required]; !ok {
			return nil, fmt.Errorf("missing %s", required)
		}
	}
	for name, sum := range m.Files {
		if !knownFiles[name] {
			return nil, fmt.Errorf("unknown file %s", name)
		}
		if len(sum) != 64 {
			return nil, fmt.Errorf("invalid hash for %s", name)
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return nil, fmt.Errorf("invalid hash for %s", name)
		}
	}
	if (m.Files["client.crt"] == "") != (m.Files["client.key"] == "") {
		return nil, errors.New("client identity must contain both certificate and key")
	}
	return &m, nil
}

func loadAndValidateSnapshot(dir string) (*manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	m, err := parseManifest(b)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(m.Files))
	for name := range m.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		content, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		fileSum := sha256.Sum256(content)
		if hex.EncodeToString(fileSum[:]) != m.Files[name] {
			return nil, fmt.Errorf("hash mismatch for %s", name)
		}
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(content)
		h.Write([]byte{0})
	}
	if hex.EncodeToString(h.Sum(nil)) != m.Checksum {
		return nil, errors.New("snapshot checksum mismatch")
	}
	return m, nil
}

func newAPIClient() (*apiClient, error) {
	token, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/token")
	if err != nil {
		return nil, err
	}
	ca, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid service account CA")
	}
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS")
	if port == "" {
		port = "443"
	}
	return &apiClient{base: "https://" + host + ":" + port, namespace: requiredEnv("POD_NAMESPACE"), token: strings.TrimSpace(string(token)), http: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}}, nil
}

func (a *apiClient) do(ctx context.Context, method, path string, body any, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if body != nil {
		contentType := "application/json"
		if method == http.MethodPatch {
			contentType = "application/merge-patch+json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, fmt.Errorf("API %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	if out != nil {
		return resp.StatusCode, json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode, nil
}

func (a *apiClient) getSecret(ctx context.Context) (*secret, error) {
	var s secret
	status, err := a.do(ctx, http.MethodGet, "/api/v1/namespaces/"+a.namespace+"/secrets/"+runtimeSecret, nil, &s)
	if status == http.StatusNotFound {
		return nil, os.ErrNotExist
	}
	return &s, err
}

func (a *apiClient) watchSecret(ctx context.Context, apply func(watcherEvent)) error {
	path := "/api/v1/namespaces/" + a.namespace + "/secrets?watch=1&fieldSelector=metadata.name%3D" + runtimeSecret + "&timeoutSeconds=30"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.base+path, nil)
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("watch API: %s", resp.Status)
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 4096), 2<<20)
	for scanner.Scan() {
		var e watcherEvent
		if err := json.Unmarshal(scanner.Bytes(), &e); err != nil {
			return err
		}
		apply(e)
	}
	return scanner.Err()
}

func (a *apiClient) nodeUID(ctx context.Context, name string) (string, error) {
	var n node
	_, err := a.do(ctx, http.MethodGet, "/api/v1/nodes/"+name, nil, &n)
	return n.Metadata.UID, err
}

func (a *apiClient) setNodeUnsupported(ctx context.Context, name string, unsupported bool) error {
	value := any(nil)
	if unsupported {
		value = "unsupported"
	}
	patch := map[string]any{"metadata": map[string]any{"labels": map[string]any{unsupportedLabel: value}}}
	_, err := a.do(ctx, http.MethodPatch, "/api/v1/nodes/"+name, patch, nil)
	return err
}

func (r *runner) setNodeUnsupported(unsupported bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.api.setNodeUnsupported(ctx, r.nodeName, unsupported); err != nil {
		log.Printf("update unsupported Node label: %v", err)
	}
}

func (r *runner) renewLease(ctx context.Context) {
	r.publishLease(ctx)
	ticker := time.NewTicker(leasePeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.publishLease(ctx)
		}
	}
}

func (r *runner) publishLease(ctx context.Context) {
	r.mu.RLock()
	ready, state, checksum := r.ready, r.state, r.checksum
	r.mu.RUnlock()
	if !ready {
		checksum = ""
	}
	l := &lease{APIVersion: "coordination.k8s.io/v1", Kind: "Lease", Metadata: objectMeta{Name: r.lease, Namespace: r.api.namespace, Annotations: map[string]string{
		"storage.deckhouse.io/node-name": r.nodeName, "storage.deckhouse.io/pod-uid": r.podUID,
		"storage.deckhouse.io/applied-checksum": checksum, "storage.deckhouse.io/state": state,
	}, OwnerReferences: []ownerReference{{APIVersion: "v1", Kind: "Pod", Name: r.podName, UID: r.podUID}}}, Spec: leaseSpec{HolderIdentity: r.podUID, LeaseDurationSeconds: 30, RenewTime: leaseRenewTime(time.Now())}}
	path := "/apis/coordination.k8s.io/v1/namespaces/" + r.api.namespace + "/leases/" + r.lease
	var current lease
	status, err := r.api.do(ctx, http.MethodGet, path, nil, &current)
	if err == nil {
		l.Metadata.ResourceVersion = current.Metadata.ResourceVersion
		_, err = r.api.do(ctx, http.MethodPut, path, l, nil)
	} else if status == http.StatusNotFound {
		_, err = r.api.do(ctx, http.MethodPost, "/apis/coordination.k8s.io/v1/namespaces/"+r.api.namespace+"/leases", l, nil)
	}
	if err != nil {
		log.Printf("publish Lease: %v", err)
	}
}

func (r *runner) serve(ctx context.Context) {
	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		r.mu.RLock()
		defer r.mu.RUnlock()
		if !r.ready {
			http.Error(w, r.state, http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		r.mu.RLock()
		defer r.mu.RUnlock()
		value := 0
		if r.ready {
			value = 1
		}
		fmt.Fprintf(w, "# HELP storage_foundation_tlshd_ready Whether tlshd has applied the desired runtime snapshot.\n# TYPE storage_foundation_tlshd_ready gauge\nstorage_foundation_tlshd_ready{node=%q,state=%q,reason=%q} %d\n", r.nodeName, r.state, r.reason, value)
	})
	s := &http.Server{Addr: metricsAddress, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Shutdown(shutdown)
	}()
	if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("health server: %v", err)
	}
}

func leaseRenewTime(now time.Time) string {
	return now.UTC().Format(leaseTimeFormat)
}
