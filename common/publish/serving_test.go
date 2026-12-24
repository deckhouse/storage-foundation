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
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/deckhouse/storage-foundation/common"
)

var servingIngressName = types.NamespacedName{Namespace: "d8-module", Name: "published"}

func dataServerAnswer(w http.ResponseWriter) {
	w.Header().Set(common.DataServerHeader, "true")
	w.WriteHeader(http.StatusUnauthorized)
}

// startIngress returns a client that knows the published Ingress at 127.0.0.1 and a public URL whose name
// does not resolve, so the test passes only if the address from the Ingress status is used.
func startIngress(t *testing.T, handler http.HandlerFunc) (client.Client, string) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	parsed, err := url.Parse(server.URL)
	require.NoError(t, err)

	scheme := runtime.NewScheme()
	require.NoError(t, networkingv1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Namespace: servingIngressName.Namespace, Name: servingIngressName.Name},
		Status: networkingv1.IngressStatus{LoadBalancer: networkingv1.IngressLoadBalancerStatus{
			Ingress: []networkingv1.IngressLoadBalancerIngress{{IP: "127.0.0.1"}},
		}},
	}).Build()
	return c, "https://api.example.invalid:" + parsed.Port() + "/user-ns/pvc/my-pvc/"
}

// TestWaitPublicURLServing_WaitsForTheServer goes through what a client sees while the ingress controller
// picks up a new Ingress: first the Kubernetes API, which owns the rest of the host, then 503, then the server.
func TestWaitPublicURLServing_WaitsForTheServer(t *testing.T) {
	var requests atomic.Int32
	c, publicURL := startIngress(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/user-ns/pvc/my-pvc/", r.URL.Path)
		assert.Empty(t, r.Header.Get("Authorization"))
		switch requests.Add(1) {
		case 1:
			w.Header().Set("Audit-Id", "some-id")
			w.WriteHeader(http.StatusUnauthorized)
		case 2, 4:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			dataServerAnswer(w)
		}
	})

	verification, err := WaitPublicURLServing(t.Context(), c, servingIngressName, publicURL)

	require.NoError(t, err)
	assert.True(t, verification.Verified)
	assert.Equal(t, common.ReasonServerReached, verification.Reason)

	assert.EqualValues(t, 7, requests.Load(), "the success before the second 503 must not count")
}

func TestProbePublicURL(t *testing.T) {
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		want    probeResult
	}{
		"server": {func(w http.ResponseWriter, _ *http.Request) { dataServerAnswer(w) }, probeServing},
		"kubernetes API": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Audit-Id", "some-id")
			w.WriteHeader(http.StatusUnauthorized)
		}, probeNotRouted},
		"server of an older version": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }, probeOther},
		"no endpoints":               {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, probeNotRouted},
		"redirect": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "https://login.example.invalid/")
			w.WriteHeader(http.StatusFound)
		}, probeOther},
	} {
		t.Run(name, func(t *testing.T) {
			_, publicURL := startIngress(t, tc.handler)
			parsed, err := url.Parse(publicURL)
			require.NoError(t, err)

			assert.Equal(t, tc.want, probePublicURL(t.Context(), parsed, []string{"127.0.0.1"}))
			assert.Equal(t, tc.want, probePublicURL(t.Context(), parsed, []string{"127.0.0.1", "unreachable.example.invalid"}),
				"an address that does not answer must not hide the one that does")
			assert.Equal(t, probeUnreachable, probePublicURL(t.Context(), parsed, nil))
		})
	}
}

func TestWaitServing_Timeout(t *testing.T) {
	for name, tc := range map[string]struct {
		result     probeResult
		wantReason common.ConditionReason
		wantErr    error
	}{
		"ingress is unreachable":     {result: probeUnreachable, wantReason: common.ReasonIngressUnreachable},
		"answer is not recognized":   {result: probeOther, wantReason: common.ReasonUnrecognizedResponse},
		"route leads somewhere else": {result: probeNotRouted, wantErr: ErrPublicURLNotServing},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				verification, err := waitServing(t.Context(), "https://example.invalid/", func(context.Context) (probeResult, error) {
					return tc.result, nil
				})

				assert.Equal(t, servingTimeout, time.Since(start))
				require.ErrorIs(t, err, tc.wantErr)
				assert.False(t, verification.Verified)
				assert.Equal(t, tc.wantReason, verification.Reason)
				assert.Equal(t, tc.wantErr == nil, verification.Message != "")
			})
		})
	}
}

func TestWaitServing_Aborted(t *testing.T) {
	errGet := errors.New("no access to the Ingress")
	_, err := waitServing(t.Context(), "", func(context.Context) (probeResult, error) { return probeUnreachable, errGet })
	require.ErrorIs(t, err, errGet)

	ctx, cancel := context.WithCancel(t.Context())
	_, err = waitServing(ctx, "", func(context.Context) (probeResult, error) {
		cancel()
		return probeServing, nil
	})
	require.ErrorIs(t, err, context.Canceled, "a stopped controller must not publish")
}
