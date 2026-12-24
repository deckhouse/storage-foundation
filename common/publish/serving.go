/*
Copyright 2025 Flant JSC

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

package publish

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/common"
)

const (
	servingPollInterval = 500 * time.Millisecond
	servingTimeout      = 30 * time.Second
	servingProbeTimeout = 3 * time.Second
	// servingProbesInRow is how many consecutive rounds must reach the server. An ingress controller applies
	// a new Ingress and its endpoints by reloading, so a single answer may come from just one of its workers.
	servingProbesInRow = 3
)

// ErrPublicURLNotServing means the ingress answers for the public URL, but does not route it to the server.
var ErrPublicURLNotServing = errors.New("public URL does not reach the server yet")

type probeResult int

const (
	probeUnreachable probeResult = iota // no HTTP answer at all
	probeNotRouted                      // no backend behind the ingress, or an answer of the Kubernetes API
	probeOther                          // any other answer without the header of the server
	probeServing                        // the answer came from the server
)

// Verification is the outcome of the check of a public URL that may be published.
type Verification struct {
	// Verified is false when the check itself was impossible, so it is unknown whether the URL works.
	Verified bool
	Reason   common.ConditionReason
	Message  string
}

// WaitPublicURLServing waits until a request to publicURL reaches the data server through the Ingress. The
// address in the status of an Ingress does not tell that: the ingress controller starts to route to a new
// Ingress and to its endpoints later, and until then a client gets 503 or an answer of the Kubernetes API,
// which shares the host.
//
// ErrPublicURLNotServing is returned when the URL is known to lead elsewhere after the timeout. If the check
// itself is impossible, for example the controller cannot reach the ingress, or a proxy in front of it drops
// the header of the server, there is no error: publishing must not depend on such a cluster. The result then
// tells why the URL is not verified.
func WaitPublicURLServing(ctx context.Context, cl client.Client, ingressName types.NamespacedName, publicURL string) (Verification, error) {
	parsed, err := url.Parse(publicURL)
	if err != nil {
		return Verification{}, fmt.Errorf("failed to parse public URL %q: %w", publicURL, err)
	}
	return waitServing(ctx, publicURL, func(ctx context.Context) (probeResult, error) {
		addresses, err := ingressAddresses(ctx, cl, ingressName)
		if err != nil {
			return probeUnreachable, err
		}
		return probePublicURL(ctx, parsed, addresses), nil
	})
}

func waitServing(ctx context.Context, publicURL string, probe func(context.Context) (probeResult, error)) (Verification, error) {
	inRow, last := 0, probeUnreachable
	err := wait.PollUntilContextTimeout(ctx, servingPollInterval, servingTimeout, true, func(ctx context.Context) (bool, error) {
		result, err := probe(ctx)
		if ctx.Err() != nil {
			// The attempt was cut off by the overall timeout and says nothing about the URL.
			return false, nil
		}
		if err != nil {
			return false, err
		}
		last = result
		if last != probeServing {
			inRow = 0
			return false, nil
		}
		inRow++
		return inRow >= servingProbesInRow, nil
	})
	switch {
	case err == nil:
		return Verification{Verified: true, Reason: common.ReasonServerReached, Message: "A request to the public URL reached the server"}, nil
	case ctx.Err() != nil:
		return Verification{}, ctx.Err()
	case !wait.Interrupted(err):
		return Verification{}, err
	case last == probeUnreachable:
		return Verification{
			Reason:  common.ReasonIngressUnreachable,
			Message: "The controller got no answer from the Ingress controller, so the public URL is published without a check and may not work yet",
		}, nil
	case last == probeOther:
		return Verification{
			Reason:  common.ReasonUnrecognizedResponse,
			Message: "The public URL answers, but the controller cannot tell whether it is the server, so the URL is published without a check and may not work yet",
		}, nil
	default:
		return Verification{}, fmt.Errorf("%w: %s", ErrPublicURLNotServing, publicURL)
	}
}

func ingressAddresses(ctx context.Context, cl client.Client, name types.NamespacedName) ([]string, error) {
	ingress, err := GetIngress(ctx, cl, name)
	if err != nil {
		return nil, fmt.Errorf("failed to get Ingress resource %s: %w", name, err)
	}
	if ingress == nil {
		return nil, nil
	}
	var addresses []string
	for _, lb := range ingress.Status.LoadBalancer.Ingress {
		switch {
		case lb.IP != "":
			addresses = append(addresses, lb.IP)
		case lb.Hostname != "":
			addresses = append(addresses, lb.Hostname)
		}
	}
	return addresses, nil
}

// probePublicURL asks every address of the ingress, since each may be served by its own ingress controller.
// Unreachable addresses are ignored as long as another one answers. The name from the URL is resolved only
// when no address answers: inside the cluster it may lead elsewhere.
func probePublicURL(ctx context.Context, publicURL *url.URL, addresses []string) probeResult {
	results := make([]probeResult, len(addresses))
	var wg sync.WaitGroup
	for i, address := range addresses {
		wg.Go(func() {
			results[i] = probeAddress(ctx, publicURL, address)
		})
	}
	wg.Wait()

	worst := probeUnreachable
	for _, result := range results {
		if result != probeUnreachable && (worst == probeUnreachable || result < worst) {
			worst = result
		}
	}
	if worst == probeUnreachable {
		return probeAddress(ctx, publicURL, publicURL.Hostname())
	}
	return worst
}

// probeAddress sends one anonymous request for publicURL to the given address. The server refuses it, and the
// refusal carries the header of the server.
func probeAddress(ctx context.Context, publicURL *url.URL, address string) probeResult {
	ctx, cancel := context.WithTimeout(ctx, servingProbeTimeout)
	defer cancel()

	port := publicURL.Port()
	if port == "" {
		port = "443"
	}
	transport := &http.Transport{
		// A new connection each time, so that a reloaded ingress controller answers and not its old worker.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(address, port))
		},
		// The certificate of the ingress may be signed by a CA the controller does not know. The request
		// carries no credentials, and the answer is only used to see whether the route works.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
	}
	httpClient := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, publicURL.String(), nil)
	if err != nil {
		return probeUnreachable
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return probeUnreachable
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.Header.Get(common.DataServerHeader) != "" {
		return probeServing
	}
	// The Kubernetes API owns the rest of the host and gets the request until the Ingress is picked up. It
	// marks its responses, refusals included, with this header.
	if resp.Header.Get("Audit-Id") != "" {
		return probeNotRouted
	}
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return probeNotRouted
	default:
		return probeOther
	}
}
