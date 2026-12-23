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

package metricsauth

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"

	kuberbacauth "github.com/deckhouse/deckhouse/pkg/kube-rbac-auth"
	"github.com/go-logr/logr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

const (
	NamespaceEnvName = "METRICS_AUTHORIZATION_NAMESPACE"
	DaemonSetEnvName = "METRICS_AUTHORIZATION_DAEMONSET"
)

type Target struct {
	Namespace string
	DaemonSet string
}

// TargetFromEnv fails when a variable is missing: the metrics listen on the
// node address, so they must never be served without authorization.
func TargetFromEnv() (Target, error) {
	target := Target{Namespace: os.Getenv(NamespaceEnvName), DaemonSet: os.Getenv(DaemonSetEnvName)}
	if target.Namespace == "" || target.DaemonSet == "" {
		return Target{}, fmt.Errorf("both %s and %s must be set", NamespaceEnvName, DaemonSetEnvName)
	}
	return target, nil
}

func (t Target) rule() kuberbacauth.Rule {
	return kuberbacauth.Rule{
		Path: "/",
		ResourceAttributes: kuberbacauth.ResourceAttributes{
			Namespace:   t.Namespace,
			APIGroup:    "apps",
			APIVersion:  "v1",
			Resource:    "daemonsets",
			Subresource: "prometheus-metrics",
			Name:        t.DaemonSet,
		},
	}
}

func Apply(opts metricsserver.Options, target Target) metricsserver.Options {
	opts.SecureServing = true
	opts.FilterProvider = FilterProvider(target)
	return opts
}

func FilterProvider(target Target) func(*rest.Config, *http.Client) (metricsserver.Filter, error) {
	return func(cfg *rest.Config, httpClient *http.Client) (metricsserver.Filter, error) {
		cs, err := kubernetes.NewForConfigAndClient(cfg, httpClient)
		if err != nil {
			return nil, err
		}
		return NewFilter(cs, target), nil
	}
}

func NewFilter(client kuberbacauth.Client, target Target) metricsserver.Filter {
	return newFilter(client, kuberbacauth.Config{Rules: []kuberbacauth.Rule{target.rule()}})
}

func newFilter(client kuberbacauth.Client, cfg kuberbacauth.Config) metricsserver.Filter {
	var (
		once       sync.Once
		middleware *kuberbacauth.Middleware
		err        error
	)
	return func(log logr.Logger, next http.Handler) (http.Handler, error) {
		once.Do(func() {
			cfg.Logger = slog.New(logr.ToSlogHandler(log))
			middleware, err = kuberbacauth.New(client, cfg)
		})
		if err != nil {
			return nil, err
		}
		return middleware.Handler(next), nil
	}
}
