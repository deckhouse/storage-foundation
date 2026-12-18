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

//go:generate go tool mockgen -write_source_comment -copyright_file=../../copyright.txt -destination=../mocks/mock_$GOFILE -source=$GOFILE -package=mocks

package smart

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal"
)

// HealthChecker runs smartctl against a local block device and reports its
// SMART health. The device is read directly: the agent's container
// bind-mounts the host's /dev.
type HealthChecker interface {
	CheckHealth(ctx context.Context, devicePath string) (result HealthResult, err error)
}

// HealthResult is everything one smartctl invocation yields. NVMe is nil for
// a SATA/SAS disk (or any disk smartctl didn't report the NVMe log page
// for) -- there's no partial/zero-value struct to fall back to, since a
// real NVMe drive can legitimately report every field as zero.
type HealthResult struct {
	Passed bool
	NVMe   *v1alpha1.NVMeHealthInfo
}

type healthChecker struct{}

func NewHealthChecker() HealthChecker {
	return &healthChecker{}
}

// smartctlHealthOutput mirrors the fields of smartctl's JSON output this
// package cares about, verified against smartmontools' own source
// (RELEASE_7_5) rather than guessed:
//   - smart_status.passed: src/ataprint.cpp, `jglb["smart_status"]["passed"] =
//     !!passed;` -- the same field smartctl -H derives its human-readable
//     PASSED/FAILED verdict from. For an NVMe drive this is `!critical_warning`
//     (src/nvmeprint.cpp), the same bitmask nvme_smart_health_information_log
//     below reports piece by piece -- not a second, independent signal.
//   - nvme_smart_health_information_log: src/nvmeprint.cpp `print_smart_log()`,
//     only present at all for a drive smartctl identified as NVMe. Requires
//     -a/-A/-x; -H alone (the previous invocation) only ever populates
//     smart_status, never this object.
type smartctlHealthOutput struct {
	SmartStatus struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`
	NVMeSmartHealthInformationLog *nvmeSmartHealthInformationLog `json:"nvme_smart_health_information_log,omitempty"`
}

// nvmeSmartHealthInformationLog mirrors smartctl's JSON serialization of the
// NVMe SMART/Health Information Log Page. Field names/units verified against
// smartmontools' src/nvmeprint.cpp (RELEASE_7_5), not guessed.
//
// The NVMe spec's counter fields (data_units_read/written, host_reads/
// writes, power_on_hours, etc.) are 128-bit in the log page itself; smartctl
// only ever serializes a value smartctl itself computed, and every drive
// seen in practice fits these in a uint64 -- an actual 128-bit value (many
// millions of years of continuous operation, for power_on_hours) would fail
// to unmarshal here rather than silently truncate, which is an acceptable
// failure mode for a monitoring signal.
type nvmeSmartHealthInformationLog struct {
	CriticalWarning         uint8  `json:"critical_warning"`
	PercentageUsed          uint8  `json:"percentage_used"`
	AvailableSpare          uint8  `json:"available_spare"`
	AvailableSpareThreshold uint8  `json:"available_spare_threshold"`
	Temperature             *int32 `json:"temperature,omitempty"`
	MediaErrors             uint64 `json:"media_errors"`
	DataUnitsRead           uint64 `json:"data_units_read"`
	DataUnitsWritten        uint64 `json:"data_units_written"`
	PowerOnHours            uint64 `json:"power_on_hours"`
	PowerCycles             uint64 `json:"power_cycles"`
	UnsafeShutdowns         uint64 `json:"unsafe_shutdowns"`
}

// CheckHealth runs `smartctl -a -j <devicePath>` and returns the drive's
// overall SMART health self-assessment, plus its NVMe health log if it has
// one. -a (not just -H) is what makes smartctl populate the NVMe log page
// at all; it doesn't change anything about smart_status, so the existing
// pass/fail behavior for a SATA/SAS disk is unaffected.
//
// smartctl's own exit status is a bitmask (smartctl(8), EXIT STATUS): bit 3
// means "SMART status check returned DISK FAILING", a valid, expected
// result, not a command failure. So a non-zero exit code by itself is not
// treated as an error here -- only a failure to execute smartctl at all
// (e.g. the binary is missing) or a JSON output that doesn't parse (e.g.
// the device doesn't support SMART and printed nothing usable) is surfaced
// as an error.
func (h *healthChecker) CheckHealth(ctx context.Context, devicePath string) (HealthResult, error) {
	cmd := exec.CommandContext(ctx, internal.SmartctlCmd, "-a", "-j", devicePath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	var exitErr *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exitErr) {
		return HealthResult{}, fmt.Errorf("running smartctl on %q: %w (stderr=%s)", devicePath, runErr, stderr.String())
	}

	result, err := parseHealthOutput(stdout.Bytes())
	if err != nil {
		return HealthResult{}, fmt.Errorf("parsing smartctl output for %q: %w (stdout=%s, stderr=%s)", devicePath, err, stdout.String(), stderr.String())
	}
	return result, nil
}

// parseHealthOutput extracts smart_status.passed and, if present, the NVMe
// health log from smartctl's JSON output.
func parseHealthOutput(stdout []byte) (HealthResult, error) {
	var output smartctlHealthOutput
	if err := json.Unmarshal(stdout, &output); err != nil {
		return HealthResult{}, err
	}

	result := HealthResult{Passed: output.SmartStatus.Passed}
	if log := output.NVMeSmartHealthInformationLog; log != nil {
		result.NVMe = &v1alpha1.NVMeHealthInfo{
			// v1alpha1.NVMeHealthInfo's fields are all signed (Kubernetes API
			// convention -- see its own field comments) despite the log page
			// being unsigned in smartctl's JSON; every value here is well
			// within int32/int64 range in practice.
			CriticalWarning:                int32(log.CriticalWarning),
			PercentageUsed:                 int32(log.PercentageUsed),
			AvailableSparePercent:          int32(log.AvailableSpare),
			AvailableSpareThresholdPercent: int32(log.AvailableSpareThreshold),
			TemperatureCelsius:             log.Temperature,
			MediaErrors:                    int64(log.MediaErrors),
			DataUnitsRead:                  int64(log.DataUnitsRead),
			DataUnitsWritten:               int64(log.DataUnitsWritten),
			PowerOnHours:                   int64(log.PowerOnHours),
			PowerCycles:                    int64(log.PowerCycles),
			UnsafeShutdowns:                int64(log.UnsafeShutdowns),
		}
	}
	return result, nil
}
