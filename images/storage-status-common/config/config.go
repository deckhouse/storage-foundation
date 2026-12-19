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

package config

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/deckhouse/sds-common-lib/fs"
	sdslogger "github.com/deckhouse/sds-common-lib/logger"
	"github.com/deckhouse/sds-common-lib/monitoring"
)

const (
	ControllerNamespace                  = "CONTROLLER_NAMESPACE"
	ScanInterval                         = "SCAN_INTERVAL"
	NodeName                             = "NODE_NAME"
	LogLevel                             = "LOG_LEVEL"
	MetricsPort                          = "METRICS_PORT"
	MachineID                            = "MACHINE_ID"
	ThrottleInterval                     = "THROTTLER_INTERVAL"
	CmdDeadlineDuration                  = "CMD_DEADLINE_DURATION"
	ProbeInterval                        = "PROBE_INTERVAL"
	MaxProbeDuration                     = "MAX_PROBE_DURATION"
	ProbeImage                           = "PROBE_IMAGE"
	ProbePVCPendingTimeout               = "PROBE_PVC_PENDING_TIMEOUT"
	ComponentPollInterval                = "COMPONENT_POLL_INTERVAL"
	ActiveProbesEnabled                  = "ACTIVE_PROBES_ENABLED"
	SpaceWarningPercent                  = "SPACE_WARNING_PERCENT"
	SpaceCriticalPercent                 = "SPACE_CRITICAL_PERCENT"
	SmartCheckInterval                   = "SMART_CHECK_INTERVAL"
	NVMeEnduranceWarningPercent          = "NVME_ENDURANCE_WARNING_PERCENT"
	DefaultHealthProbeBindAddressEnvName = "HEALTH_PROBE_BIND_ADDRESS"
	DefaultHealthProbeBindAddress        = ":4239"
)

type Config struct {
	ControllerNamespace     string
	MachineID               string
	NodeName                string
	LogLevel                sdslogger.Verbosity
	MetricsPort             string
	BlockDeviceScanInterval time.Duration
	VolumeGroupScanInterval time.Duration
	ThrottleInterval        time.Duration
	CmdDeadlineDuration     time.Duration
	HealthProbeBindAddress  string

	// ProbeInterval and MaxProbeDuration configure the
	// StorageClassNodeAvailability producer (controller-only). ProbeImage is
	// left empty if unset rather than failing NewConfig -- it's meaningless
	// for the agent, which shares this Config type; the controller checks
	// it itself at startup since it's the only consumer that needs it.
	ProbeInterval    time.Duration
	MaxProbeDuration time.Duration
	ProbeImage       string

	// ProbePVCPendingTimeout (controller-only) bounds how long a probe PVC
	// may sit unbound before ensureProbePVC deletes and recreates it. The
	// PVC is otherwise never recreated between cycles (see its own
	// comment), which normally is exactly right for a
	// WaitForFirstConsumer StorageClass -- but leaves no recovery path if
	// a single create-volume request is lost to a transient CSI-driver
	// crash or apiserver blip (seen live: an external-provisioner that
	// crashed on an apiserver connection failure left its in-flight PVC
	// Pending for 15+ hours after the provisioner itself recovered).
	// Recreating is safe either way: a StorageClass whose backend is
	// genuinely still broken just fails the same way again.
	ProbePVCPendingTimeout time.Duration

	// ComponentPollInterval configures the StorageModuleAvailability
	// reconciler (controller-only): how often each storage module's
	// components are rechecked for a ready pod.
	ComponentPollInterval time.Duration

	// ActiveProbesEnabled turns on the active StorageClass checks
	// (controller-only): the per-node probe volumes behind
	// StorageClassNodeAvailability and the create/delete volume-lifecycle
	// check behind StorageClassAvailability. Off by default: unlike every
	// other check in this module, they provision volumes on storage the
	// module doesn't own.
	ActiveProbesEnabled bool

	// SpaceWarningPercent and SpaceCriticalPercent are module-wide
	// thresholds, as a percentage of capacity used, behind both the agent's
	// VolumeSpaceAvailableCondition (a volume's own free space) and the
	// controller's VolumeGroupSpaceAvailableCondition (an LVM Volume Group's
	// free space): at or above SpaceWarningPercent used the condition stays
	// True with reason NearFull; at or above SpaceCriticalPercent used it
	// goes False.
	SpaceWarningPercent  int
	SpaceCriticalPercent int

	// SmartCheckInterval (agent-only) is how often the agent re-runs
	// smartctl against a disk it's already checked, behind
	// DiskSMARTHealthyCondition. SMART attributes change slowly, so this
	// defaults far longer than the module's other poll intervals.
	SmartCheckInterval time.Duration

	// NVMeEnduranceWarningPercent (agent-only) is the percentage_used
	// threshold behind NVMeMediaHealthyCondition going NearFull -- mirrors
	// SpaceWarningPercent's role, but there is no matching "critical"
	// counterpart: the NVMe spec's own >=100 boundary (rated endurance
	// exceeded) is what NVMeMediaHealthyCondition treats as critical, not a
	// second configurable threshold.
	NVMeEnduranceWarningPercent int
}

// NewConfig creates a new Config instance by reading configuration from environment variables.
// It validates required environment variables and sets default values for optional ones.
// Returns an error if required configuration is missing or invalid.
func NewConfig(fileSystem fs.OS) (*Config, error) {
	var cfg Config

	cfg.NodeName = os.Getenv(NodeName)
	if cfg.NodeName == "" {
		return nil, fmt.Errorf("[NewConfig] required %s env variable is not specified", NodeName)
	}

	logLevel := os.Getenv(LogLevel)
	if logLevel == "" {
		cfg.LogLevel = sdslogger.DebugLevel
	} else {
		cfg.LogLevel = sdslogger.Verbosity(logLevel)
	}

	machID, err := getMachineID(fileSystem)
	if err != nil {
		return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", MachineID, err)
	}
	cfg.MachineID = machID

	// Keep accepting METRICS_PORT for deployments using the previous configuration.
	legacyMetricsAddress := os.Getenv(MetricsPort)
	if legacyMetricsAddress == "" {
		legacyMetricsAddress = ":4202"
	}
	cfg.MetricsPort = monitoring.BindAddressFromEnvOr(legacyMetricsAddress)

	cfg.HealthProbeBindAddress = os.Getenv(DefaultHealthProbeBindAddressEnvName)
	if cfg.HealthProbeBindAddress == "" {
		cfg.HealthProbeBindAddress = DefaultHealthProbeBindAddress
	}

	scanInt := os.Getenv(ScanInterval)
	if scanInt == "" {
		cfg.BlockDeviceScanInterval = 5 * time.Second
		cfg.VolumeGroupScanInterval = 5 * time.Second
	} else {
		interval, err := strconv.Atoi(scanInt)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", ScanInterval, err)
		}
		cfg.BlockDeviceScanInterval = time.Duration(interval) * time.Second
		cfg.VolumeGroupScanInterval = time.Duration(interval) * time.Second
	}

	thrInt := os.Getenv(ThrottleInterval)
	if thrInt == "" {
		cfg.ThrottleInterval = 3 * time.Second
	} else {
		interval, err := strconv.Atoi(thrInt)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", ThrottleInterval, err)
		}

		cfg.ThrottleInterval = time.Duration(interval) * time.Second
	}

	cmdDur := os.Getenv(CmdDeadlineDuration)
	if cmdDur == "" {
		cfg.CmdDeadlineDuration = 30 * time.Second
	} else {
		duration, err := strconv.Atoi(cmdDur)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", CmdDeadlineDuration, err)
		}

		cfg.CmdDeadlineDuration = time.Duration(duration) * time.Second
	}

	probeInt := os.Getenv(ProbeInterval)
	if probeInt == "" {
		cfg.ProbeInterval = 10 * time.Minute
	} else {
		interval, err := strconv.Atoi(probeInt)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", ProbeInterval, err)
		}

		cfg.ProbeInterval = time.Duration(interval) * time.Second
	}

	maxProbeDur := os.Getenv(MaxProbeDuration)
	if maxProbeDur == "" {
		cfg.MaxProbeDuration = 2 * time.Minute
	} else {
		duration, err := strconv.Atoi(maxProbeDur)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", MaxProbeDuration, err)
		}

		cfg.MaxProbeDuration = time.Duration(duration) * time.Second
	}

	probePVCPendingTimeout := os.Getenv(ProbePVCPendingTimeout)
	if probePVCPendingTimeout == "" {
		cfg.ProbePVCPendingTimeout = time.Hour
	} else {
		duration, err := strconv.Atoi(probePVCPendingTimeout)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", ProbePVCPendingTimeout, err)
		}

		cfg.ProbePVCPendingTimeout = time.Duration(duration) * time.Second
	}

	cfg.ControllerNamespace = os.Getenv(ControllerNamespace)
	if cfg.ControllerNamespace == "" {
		cfg.ControllerNamespace = "d8-storage-foundation"
	}
	cfg.ProbeImage = os.Getenv(ProbeImage)

	componentPollInt := os.Getenv(ComponentPollInterval)
	if componentPollInt == "" {
		cfg.ComponentPollInterval = 10 * time.Second
	} else {
		interval, err := strconv.Atoi(componentPollInt)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", ComponentPollInterval, err)
		}

		cfg.ComponentPollInterval = time.Duration(interval) * time.Second
	}

	activeProbesEnabled := os.Getenv(ActiveProbesEnabled)
	if activeProbesEnabled != "" {
		enabled, err := strconv.ParseBool(activeProbesEnabled)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", ActiveProbesEnabled, err)
		}
		cfg.ActiveProbesEnabled = enabled
	}

	spaceWarningPercent := os.Getenv(SpaceWarningPercent)
	if spaceWarningPercent == "" {
		cfg.SpaceWarningPercent = 85
	} else {
		percent, err := strconv.Atoi(spaceWarningPercent)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", SpaceWarningPercent, err)
		}
		cfg.SpaceWarningPercent = percent
	}

	spaceCriticalPercent := os.Getenv(SpaceCriticalPercent)
	if spaceCriticalPercent == "" {
		cfg.SpaceCriticalPercent = 95
	} else {
		percent, err := strconv.Atoi(spaceCriticalPercent)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", SpaceCriticalPercent, err)
		}
		cfg.SpaceCriticalPercent = percent
	}

	smartCheckInterval := os.Getenv(SmartCheckInterval)
	if smartCheckInterval == "" {
		cfg.SmartCheckInterval = time.Hour
	} else {
		interval, err := strconv.Atoi(smartCheckInterval)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", SmartCheckInterval, err)
		}
		cfg.SmartCheckInterval = time.Duration(interval) * time.Second
	}

	nvmeEnduranceWarningPercent := os.Getenv(NVMeEnduranceWarningPercent)
	if nvmeEnduranceWarningPercent == "" {
		cfg.NVMeEnduranceWarningPercent = 90
	} else {
		percent, err := strconv.Atoi(nvmeEnduranceWarningPercent)
		if err != nil {
			return nil, fmt.Errorf("[NewConfig] unable to get %s, error: %w", NVMeEnduranceWarningPercent, err)
		}
		cfg.NVMeEnduranceWarningPercent = percent
	}

	return &cfg, nil
}

func getMachineID(fileSystem fs.OS) (string, error) {
	id := os.Getenv(MachineID)
	if id != "" {
		return id, nil
	}

	// Read machine ID directly from mounted /etc/machine-id file
	file, err := fileSystem.Open("/etc/machine-id")
	if err != nil {
		return "", fmt.Errorf("failed to read machine ID from /etc/machine-id: %w", err)
	}
	defer file.Close()

	content, err := io.ReadAll(file)
	if err != nil {
		return "", fmt.Errorf("failed to read machine ID from /etc/machine-id: %w", err)
	}

	return strings.TrimSpace(string(content)), nil
}
