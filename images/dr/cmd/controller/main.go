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
	"flag"
	"os"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/controllers"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/peering"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/ports"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/provision"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/webhooks"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

func main() {
	var (
		cfg        provision.Config
		healthAddr = flag.String("health-probe-bind-address", ":8081", "address of the health probes")
		certDir    = flag.String("webhook-cert-dir", "/etc/webhook/certs", "directory of the serving certificate of the webhooks")
	)
	flag.StringVar(&cfg.Namespace, "namespace", os.Getenv("POD_NAMESPACE"), "namespace of the module")
	flag.StringVar(&cfg.HolderImage, "holder-image", os.Getenv("HOLDER_IMAGE"), "image of the holder pods")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	ctx := ctrl.SetupSignalHandler()
	scheme := runtime.NewScheme()
	must(clientgoscheme.AddToScheme(scheme))
	must(v1alpha1.AddToScheme(scheme))
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: *healthAddr,
		WebhookServer:          webhook.NewServer(webhook.Options{Port: 9443, CertDir: *certDir}),
		Cache: cache.Options{
			DefaultTransform: cache.TransformStripManagedFields(),
			ByObject: map[client.Object]cache.ByObject{
				&corev1.Secret{}: {
					Namespaces: map[string]cache.Config{cfg.Namespace: {}},
					Label:      labels.SelectorFromSet(kube.ModuleLabels()),
				},
			},
		},
		Client: client.Options{Cache: &client.CacheOptions{Unstructured: true}},
	})
	must(err)
	must(mgr.AddHealthzCheck("ping", healthz.Ping))
	cfg.APIReader = mgr.GetAPIReader()
	cfg.Ports = &ports.Allocator{}
	must(controllers.BuildAll(ctx, mgr, cfg, peering.NewPeer(mgr.GetClient(), mgr.GetClient(), cfg.Namespace)))
	must(webhooks.SetupWithManager(mgr))

	if err := mgr.Start(ctx); err != nil {
		ctrl.Log.Error(err, "running the controller")
		os.Exit(1)
	}
}

func must(err error) {
	if err != nil {
		ctrl.Log.Error(err, "starting the controller")
		os.Exit(1)
	}
}
