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

package main

import (
	"fmt"
	stdlog "log" // cspell:words stdlog
	"os"

	appsv1 "k8s.io/api/apps/v1" // cspell:ignore appsv1
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1" // cspell:ignore networkingv1
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	_ "k8s.io/client-go/plugin/pkg/client/auth/oidc"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	cconfig "sigs.k8s.io/controller-runtime/pkg/client/config" // cspell:ignore cconfig
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log" // cspell:ignore ctrllog
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/manager/signals"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/deckhouse/sds-common-lib/fs/real"
	sdslogger "github.com/deckhouse/sds-common-lib/logger"
	lvmv1alpha1 "github.com/deckhouse/sds-node-configurator/api/v1alpha1" // cspell:ignore lvmv
	dev1alpha1 "github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/drbd"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/metricsauth"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/mountinfo"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/smart"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/pkg/controller"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/optionalkind"
)

var (
	resourcesSchemeFuncs = []func(*runtime.Scheme) error{
		dev1alpha1.AddToScheme,
		corev1.AddToScheme,
		storagev1.AddToScheme,
		appsv1.AddToScheme,
		networkingv1.AddToScheme,
		lvmv1alpha1.AddToScheme,
	}
)

func main() {
	// Initialize standard logger for fatal errors
	stdlog.SetFlags(stdlog.LstdFlags | stdlog.Lshortfile)
	stdlog.SetOutput(os.Stderr)

	// Create config first
	cfg, err := config.NewConfig(real.GetOS())
	if err != nil {
		stdlog.Fatal("unable to create NewConfig " + err.Error())
	}

	// Create logger
	log, err := sdslogger.NewLogger(cfg.LogLevel)
	if err != nil {
		stdlog.Fatal("unable to create logger " + err.Error())
	}

	// Set logger for controller-runtime
	ctrllog.SetLogger(log.GetLogger())

	log.Info("[main] CfgParams has been successfully created")
	log.Info(fmt.Sprintf("[main] %s = %s", config.LogLevel, cfg.LogLevel))
	log.Info(fmt.Sprintf("[main] %s = %s", config.NodeName, cfg.NodeName))
	log.Info(fmt.Sprintf("[main] %s = %s", config.MachineID, cfg.MachineID))
	log.Info(fmt.Sprintf("[main] %s = %s", config.ScanInterval, cfg.BlockDeviceScanInterval.String()))
	log.Info(fmt.Sprintf("[main] %s = %s", config.ThrottleInterval, cfg.ThrottleInterval.String()))
	log.Info(fmt.Sprintf("[main] %s = %s", config.CmdDeadlineDuration, cfg.CmdDeadlineDuration.String()))
	log.Info(fmt.Sprintf("[main] %s = %d", config.SpaceWarningPercent, cfg.SpaceWarningPercent))
	log.Info(fmt.Sprintf("[main] %s = %d", config.SpaceCriticalPercent, cfg.SpaceCriticalPercent))

	kConfig, err := cconfig.GetConfig()
	if err != nil {
		log.Error("unable to get config", sdslogger.Err(err))
		os.Exit(1)
	}
	// log.Info("[main] kubernetes config has been successfully created.")

	// graceful shutdown
	ctx := signals.SetupSignalHandler()

	// scheme
	scheme := runtime.NewScheme()
	for _, f := range resourcesSchemeFuncs {
		err := f(scheme)
		if err != nil {
			log.Error("could not register schema", sdslogger.Err(err))
			os.Exit(1)
		}
	}

	metricsTarget, err := metricsauth.TargetFromEnv()
	if err != nil {
		log.Error("unable to configure the metrics authorization", sdslogger.Err(err))
		os.Exit(1)
	}

	managerOpts := manager.Options{
		Scheme: scheme,
		Logger: log.GetLogger().WithName("manager"),
		NewCache: func(config *rest.Config, opts cache.Options) (cache.Cache, error) {
			// Use truncated value to match label storage format
			truncatedNodeName := dev1alpha1.TruncateLabelValue(cfg.NodeName)
			opts.ByObject = map[client.Object]cache.ByObject{
				&dev1alpha1.VolumeAttachmentAvailability{}: {
					Label: labels.SelectorFromSet(labels.Set{dev1alpha1.NodeNameLabel: truncatedNodeName}),
				},
				&dev1alpha1.DiskAvailability{}: {
					Label: labels.SelectorFromSet(labels.Set{dev1alpha1.NodeNameLabel: truncatedNodeName}),
				},
			}
			return cache.New(config, opts)
		},
		Metrics:                metricsauth.Apply(server.Options{BindAddress: cfg.MetricsPort}, metricsTarget),
		HealthProbeBindAddress: cfg.HealthProbeBindAddress,
	}

	mgr, err := manager.New(kConfig, managerOpts)
	if err != nil {
		log.Error("could not create a manager", sdslogger.Err(err))
		os.Exit(1)
	}

	// Add health check endpoints
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		log.Error("unable to set up health check", sdslogger.Err(err))
		os.Exit(1)
	}

	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		log.Error("unable to set up ready check", sdslogger.Err(err))
		os.Exit(1)
	}

	// Create scanner instance using the same logger
	scannerInstance, listener := scanner.NewScanner(mountinfo.NewReader(real.GetOS(), mountinfo.CanonicalSource), log, *cfg)

	err = controller.AddVolumeAttachmentAvailabilityReconcilerToManager(mgr, scannerInstance, cfg)
	if err != nil {
		log.Error("could not add VolumeAttachmentAvailability reconciler to the manager", sdslogger.Err(err))
		os.Exit(1)
	}

	blockDeviceKind := lvmv1alpha1.SchemeGroupVersion.WithKind("BlockDevice")
	if served, err := optionalkind.Available(mgr.GetRESTMapper(), blockDeviceKind); err != nil {
		log.Error("could not check whether the BlockDevice kind is served", sdslogger.Err(err))
	} else if !served {
		log.Info("BlockDevice kind is not served (sds-node-configurator is not enabled): disk health checks stay idle until it is")
	}

	err = controller.AddDiskAvailabilityReconcilerToManager(mgr, smart.NewHealthChecker(), real.GetOS(), cfg)
	if err != nil {
		log.Error("could not add DiskAvailability reconciler to the manager", sdslogger.Err(err))
		os.Exit(1)
	}

	// Create DRBD scanner instance (only if DRBD is available)
	drbdScanner, drbdEventsChan := drbd.NewScanner(log.Named("drbd-scanner"), real.GetOS())

	// Add monitor with DRBD events channel if available
	monitor := scanner.NewMonitor(log, cfg, listener, drbdEventsChan, real.GetOS())

	err = mgr.Add(monitor)
	if err != nil {
		log.Error("could not add monitor to the manager", sdslogger.Err(err))
		os.Exit(1)
	}

	if drbdScanner != nil {
		err = mgr.Add(drbdScanner)
		if err != nil {
			log.Error("could not add DRBD scanner to the manager", sdslogger.Err(err))
			os.Exit(1)
		}
		log.Info("DRBD scanner added to manager")
	} else {
		log.Info("DRBD not available, skipping DRBD scanner")
	}

	if err := mgr.Start(ctx); err != nil {
		log.Error("could not start manager", sdslogger.Err(err))
		os.Exit(1)
	}
}
