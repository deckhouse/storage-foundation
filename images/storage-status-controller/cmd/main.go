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
	"errors"
	"fmt"
	stdlog "log" // cspell:words stdlog
	"os"

	virtapi "github.com/deckhouse/virtualization/api/core/v1alpha2" // cspell:ignore virtapi
	appsv1 "k8s.io/api/apps/v1"                                     // cspell:ignore appsv1
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1" // cspell:ignore networkingv1
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/runtime"
	_ "k8s.io/client-go/plugin/pkg/client/auth/oidc"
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
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/optionalkind"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/controller"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/deckhouse"
)

var (
	resourcesSchemeFuncs = []func(*runtime.Scheme) error{
		dev1alpha1.AddToScheme,
		corev1.AddToScheme,
		storagev1.AddToScheme,
		appsv1.AddToScheme,
		networkingv1.AddToScheme,
		virtapi.AddToScheme,
		lvmv1alpha1.AddToScheme,
		deckhouse.AddToScheme,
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
	log.Info(fmt.Sprintf("[main] %s = %s", config.DefaultHealthProbeBindAddressEnvName, cfg.HealthProbeBindAddress))
	log.Info(fmt.Sprintf("[main] %s = %s", config.ProbeInterval, cfg.ProbeInterval.String()))
	log.Info(fmt.Sprintf("[main] %s = %s", config.MaxProbeDuration, cfg.MaxProbeDuration.String()))
	log.Info(fmt.Sprintf("[main] %s = %s", config.ProbeImage, cfg.ProbeImage))
	log.Info(fmt.Sprintf("[main] %s = %s", config.ComponentPollInterval, cfg.ComponentPollInterval.String()))
	log.Info(fmt.Sprintf("[main] %s = %t", config.ActiveProbesEnabled, cfg.ActiveProbesEnabled))
	log.Info(fmt.Sprintf("[main] %s = %s", config.ControllerNamespace, cfg.ControllerNamespace))

	if cfg.ActiveProbesEnabled && cfg.ProbeImage == "" {
		stdlog.Fatal("required " + config.ProbeImage + " env variable is not specified")
	}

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

	managerOpts := manager.Options{
		Scheme:                 scheme,
		Logger:                 log.GetLogger().WithName("manager"),
		Metrics:                server.Options{BindAddress: cfg.MetricsPort},
		HealthProbeBindAddress: cfg.HealthProbeBindAddress,

		// One replica, but a rollout, a drain or an eviction can briefly run
		// two Pods; the reconcilers and the cleanup runnables (all of which
		// need the leader) must never work side by side. The optional-kind
		// watcher opts out and runs everywhere.
		LeaderElection:                true,
		LeaderElectionID:              "storage-status-controller.storage.deckhouse.io",
		LeaderElectionNamespace:       cfg.ControllerNamespace,
		LeaderElectionReleaseOnCancel: true,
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

	err = controller.AddActiveProbesToManager(mgr, cfg.ActiveProbesEnabled, controller.ActiveProbeOptions{
		ProbeInterval:          cfg.ProbeInterval,
		MaxProbeDuration:       cfg.MaxProbeDuration,
		ProbeImage:             cfg.ProbeImage,
		ProbeNamespace:         cfg.ControllerNamespace,
		ProbePVCPendingTimeout: cfg.ProbePVCPendingTimeout,
	})
	if err != nil {
		log.Error("could not add the active StorageClass checks to the manager", sdslogger.Err(err))
		os.Exit(1)
	}

	err = controller.AddVolumeAttachmentAvailabilityReconcilerToManager(mgr)
	if err != nil {
		log.Error("could not add VolumeAttachmentAvailability reconciler to the manager", sdslogger.Err(err))
		os.Exit(1)
	}

	err = controller.AddStorageModuleAvailabilityReconcilerToManager(mgr, cfg.ComponentPollInterval)
	if err != nil {
		log.Error("could not add StorageModuleAvailability reconciler to the manager", sdslogger.Err(err))
		os.Exit(1)
	}

	err = addOptionalKindReconcilers(mgr, log, cfg)
	if err != nil {
		log.Error("could not add the reconcilers of sds-node-configurator kinds to the manager", sdslogger.Err(err))
		os.Exit(1)
	}

	err = controller.AddLegacyFinalizerCleanupToManager(mgr)
	if err != nil {
		log.Error("could not add legacy finalizer cleanup to the manager", sdslogger.Err(err))
		os.Exit(1)
	}

	if err := mgr.Start(ctx); err != nil {
		if errors.Is(err, optionalkind.ErrKindAppeared) {
			log.Info("exiting to restart with the newly served API kinds")
			os.Exit(0)
		}
		log.Error("could not start manager", sdslogger.Err(err))
		os.Exit(1)
	}
}

// addOptionalKindReconcilers registers the reconcilers that watch kinds of
// sds-node-configurator, which is often not enabled. A reconciler whose kind
// is not served is left out, since its watch would never sync and would
// stop the manager; a watcher restarts the process once the kind appears.
func addOptionalKindReconcilers(mgr manager.Manager, log sdslogger.Logger, cfg *config.Config) error {
	absent, err := optionalkind.AddServed(mgr.GetRESTMapper(), log.GetLogger(),
		optionalkind.Controller{
			Kind: lvmv1alpha1.SchemeGroupVersion.WithKind("LVMVolumeGroup"),
			Add: func() error {
				return controller.AddVolumeGroupAvailabilityReconcilerToManager(mgr, cfg.SpaceWarningPercent, cfg.SpaceCriticalPercent)
			},
		},
		optionalkind.Controller{
			Kind: lvmv1alpha1.SchemeGroupVersion.WithKind("BlockDevice"),
			Add: func() error {
				return controller.AddDiskAvailabilityReconcilerToManager(mgr)
			},
		},
	)
	if err != nil {
		return err
	}
	if len(absent) == 0 {
		return nil
	}
	return mgr.Add(&optionalkind.Watcher{
		Mapper:   mgr.GetRESTMapper(),
		Kinds:    absent,
		Interval: optionalkind.DefaultInterval,
		Log:      log.GetLogger().WithName("optional-kinds"),
	})
}
