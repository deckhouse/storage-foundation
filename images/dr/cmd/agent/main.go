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
	"flag"
	"os"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/agentapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/controllers"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/controllers/source"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/csiproxy"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/drbdconverge"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/dmsetup"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/proxyservice"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/replica"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/sweeper"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/usermodehelper"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "holder" {
		hold()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "proxy" {
		runProxy(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "proxy-probe" {
		probeProxy(os.Args[2:])
		return
	}

	var (
		nodeName   = flag.String("node-name", os.Getenv("NODE_NAME"), "name of this node")
		namespace  = flag.String("namespace", os.Getenv("POD_NAMESPACE"), "namespace of the module, where the shared secrets live")
		healthAddr = flag.String("health-probe-bind-address", ":8081", "address of the health probes")
	)
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("replication-agent")

	ctx := ctrl.SetupSignalHandler()
	if *nodeName == "" {
		log.Error(nil, "the node name is not set")
		os.Exit(1)
	}
	// drbdsetup loads the DRBD module when it is not loaded.
	drbd := &drbdconverge.DRBD{Tool: drbdutils.New()}
	if _, err := drbd.ExecuteStatus(ctx, ""); err != nil {
		log.Error(err, "DRBD is not usable on this node")
		os.Exit(1)
	}
	helper := usermodehelper.NewHost()
	if err := helper.Install("/drbd-helper"); err != nil {
		log.Error(err, "installing the DRBD usermode helper")
		os.Exit(1)
	}

	scheme := runtime.NewScheme()
	must(clientgoscheme.AddToScheme(scheme))
	must(v1alpha1.AddToScheme(scheme))
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: *healthAddr,
		Cache: cache.Options{
			// The claims and the volumes of the cluster name the CSI volumes of the holders.
			DefaultTransform: cache.TransformStripManagedFields(),
			ByObject: map[client.Object]cache.ByObject{
				// The pods of the node: the holders, and the pods that ask for the replication.
				&corev1.Pod{}: {Field: fields.OneTermEqualSelector("spec.nodeName", *nodeName)},
				&corev1.Secret{}: {
					Namespaces: map[string]cache.Config{*namespace: {}},
					Label:      labels.SelectorFromSet(kube.ModuleLabels()),
				},
			},
		},
	})
	must(err)
	must(mgr.AddHealthzCheck("ping", healthz.Ping))

	dm := dmsetup.New()
	replicas := &replica.Node{DRBD: drbd, DM: dm, Helper: helper}
	kicks := source.NewKicks()
	must(mgr.GetFieldIndexer().IndexField(ctx, &corev1.Pod{}, holder.ClaimIndex, holder.MountedClaims))
	must(controllers.BuildAll(mgr, controllers.Options{
		Namespace: *namespace, NodeName: *nodeName, Backings: csiproxy.DefaultBackings, Replicas: replicas, Kicks: kicks,
		DRBD: drbd, DM: dm, Helper: helper,
	}))
	must(mgr.Add(&sweeper.Sweeper{Client: mgr.GetClient(), Replicas: replicas, DRBD: drbd}))
	must(mgr.Add(manager.RunnableFunc(helper.Keep)))
	must(mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		return usermodehelper.Serve(ctx, filepath.Join(usermodehelper.RunDir, usermodehelper.SocketName), replicas.HandleHelperRequest)
	})))
	svc := &proxyservice.Service{
		Client: mgr.GetClient(), NodeName: *nodeName,
		Markers: csiproxy.DefaultMarkers, Backings: csiproxy.DefaultBackings,
		Kick: kicks.Kick, DRBD: drbd,
	}
	must(svc.SetupWithManager(ctx, mgr, agentapi.DefaultSocket))

	if err := mgr.Start(ctx); err != nil {
		log.Error(err, "running the agent")
		os.Exit(1)
	}
}

func must(err error) {
	if err != nil {
		ctrl.Log.Error(err, "starting the agent")
		os.Exit(1)
	}
}
