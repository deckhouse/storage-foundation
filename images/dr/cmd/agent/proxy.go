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
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/agentapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/csiproxy"
)

func runProxy(args []string) {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	var (
		listen  = fs.String("listen", "", "socket the registrar of the node plugin registers with kubelet")
		driver  = fs.String("driver", "", "socket of the node plugin")
		markers = fs.String("markers", csiproxy.DefaultMarkers, "directory of the markers of the replicated volumes")
		agentSo = fs.String("agent", agentapi.DefaultSocket, "socket of the DR agent of the node")
		records = fs.String("published", csiproxy.DefaultPublished, "directory of the records of the targets the proxy published")
		backing = fs.String("backings", csiproxy.DefaultBackings, "directory the driver publishes the volumes of the holder to")
	)
	opts := zap.Options{}
	opts.BindFlags(fs)
	must(fs.Parse(args))
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("replicator")
	if *listen == "" || *driver == "" {
		log.Error(nil, "the proxy needs --listen and --driver")
		os.Exit(1)
	}

	conn, err := csiproxy.Dial(*driver)
	if err != nil {
		log.Error(err, "connecting to the node plugin")
		os.Exit(1)
	}
	defer conn.Close()
	p := &csiproxy.Proxy{Driver: conn, Markers: csiproxy.Markers(*markers), Published: csiproxy.Records(*records), Backings: csiproxy.Backings(*backing),
		Agent: agentapi.NewClient(*agentSo), Log: log}
	ctx := ctrl.SetupSignalHandler()
	log.Info("serving the node plugin", "listen", *listen, "driver", *driver)
	for ctx.Err() == nil {
		if err := p.Serve(ctx, *listen); err != nil {
			log.Error(err, "serving the node plugin")
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}
