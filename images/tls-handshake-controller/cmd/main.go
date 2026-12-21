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
	"fmt"
	"os"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/deckhouse/sds-common-lib/logger"
	storagev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/tls-handshake-controller/internal/controller"
)

func main() {
	var metricsAddress, probeAddress string
	var moduleV2Enabled bool
	flag.StringVar(&metricsAddress, "metrics-bind-address", "127.0.0.1:8080", "metrics endpoint")
	flag.StringVar(&probeAddress, "health-probe-bind-address", ":8081", "health endpoint")
	flag.BoolVar(&moduleV2Enabled, "module-v2-enabled", false, "read Module v1beta1 and report TLS readiness in the controller log")
	flag.Parse()

	baseLog, err := logger.NewLoggerFromEnv(logger.InfoLevel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "unable to create the logger: %v\n", err)
		os.Exit(1)
	}
	ctrl.SetLogger(baseLog.GetLogger())

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := storagev1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: metricsAddress}, HealthProbeBindAddress: probeAddress, LeaderElection: true, LeaderElectionID: "tls-handshake-controller.storage-foundation.deckhouse.io", LeaderElectionNamespace: controller.ControllerNamespace, LeaderElectionReleaseOnCancel: true})
	if err != nil {
		panic(err)
	}
	reconciler := &controller.Reconciler{
		Client:          mgr.GetClient(),
		Reader:          mgr.GetAPIReader(),
		ModuleV2Enabled: moduleV2Enabled,
		TLSHDDebug:      controller.TLSHDDebugFor(logger.VerbosityFromEnv(logger.InfoLevel)),
	}
	if !moduleV2Enabled {
		reconciler.Publisher = &controller.ModuleStatusPublisher{Client: mgr.GetClient(), Reader: mgr.GetAPIReader()}
	}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		panic(err)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		panic(err)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		panic(err)
	}
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		os.Exit(1)
	}
}
