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

// cspell:words fsys

package cgroupstat

import (
	"bufio"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/deckhouse/sds-common-lib/fs"
)

// ErrPodCgroupNotFound is returned when none of the candidate cgroup v2
// paths exist for a pod -- either it isn't running, or the node uses
// cgroup v1 (whose I/O accounting is a different controller, "blkio",
// with a different file format entirely; not covered here).
var ErrPodCgroupNotFound = errors.New("pod cgroup not found (cgroup v2 only; check for cgroup v1)")

const cgroupRoot = "/sys/fs/cgroup"

// IOStats is a pod's block I/O usage, summed across every device its
// cgroup reports in io.stat (typically just one, the CSI-backed volume;
// summing rather than keeping a per-device label avoids cardinality blowup
// for the rare multi-device case).
type IOStats struct {
	ReadBytes  uint64
	WriteBytes uint64
	ReadIOs    uint64
	WriteIOs   uint64
}

// candidatePodCgroupPaths returns every plausible cgroup v2 path for a pod:
// both cgroup drivers (systemd, cgroupfs) and all three QoS classes,
// since nothing in the agent tracks which driver a node uses or which QoS
// class a given pod belongs to. Stat-probing each one (see
// FindPodCgroupPath) decides which single path is real, rather than
// guessing.
//
// Naming verified against kubelet source, not assumed:
//   - pkg/kubelet/cm/pod_container_manager_linux.go: a pod's cgroup name
//     suffix is always "pod" + the pod's UID, regardless of driver.
//   - pkg/kubelet/cm/qos_container_manager_linux.go: only Burstable and
//     BestEffort get their own QoS-level cgroup; Guaranteed pods sit
//     directly under the "kubepods" root with no QoS segment.
//   - pkg/kubelet/cm/cgroup_manager_linux.go's CgroupName.ToSystemd():
//     path components are escaped (every "-" becomes "_"), joined with
//     "-", and ".slice" is appended at every level.
func candidatePodCgroupPaths(podUID string) []string {
	systemdUID := strings.ReplaceAll(podUID, "-", "_")

	return []string{
		// systemd driver
		filepath.Join(cgroupRoot, "kubepods.slice", "kubepods-pod"+systemdUID+".slice"),
		filepath.Join(cgroupRoot, "kubepods.slice", "kubepods-burstable.slice", "kubepods-burstable-pod"+systemdUID+".slice"),
		filepath.Join(cgroupRoot, "kubepods.slice", "kubepods-besteffort.slice", "kubepods-besteffort-pod"+systemdUID+".slice"),
		// cgroupfs driver
		filepath.Join(cgroupRoot, "kubepods", "pod"+podUID),
		filepath.Join(cgroupRoot, "kubepods", "burstable", "pod"+podUID),
		filepath.Join(cgroupRoot, "kubepods", "besteffort", "pod"+podUID),
	}
}

// FindPodCgroupPath returns the pod's actual cgroup v2 directory, whichever
// of the candidate paths exists on disk.
func FindPodCgroupPath(fileSystem fs.OS, podUID string) (string, bool) {
	for _, candidate := range candidatePodCgroupPaths(podUID) {
		if _, err := fileSystem.Stat(candidate); err == nil {
			return candidate, true
		}
	}
	return "", false
}

// ReadPodIOStats reads and sums a pod's cgroup v2 io.stat across every
// device it reports.
func ReadPodIOStats(fileSystem fs.OS, podUID string) (IOStats, error) {
	cgroupPath, found := FindPodCgroupPath(fileSystem, podUID)
	if !found {
		return IOStats{}, ErrPodCgroupNotFound
	}

	statPath := filepath.Join(cgroupPath, "io.stat")
	file, err := fileSystem.Open(statPath)
	if err != nil {
		return IOStats{}, fmt.Errorf("opening %q: %w", statPath, err)
	}
	defer file.Close()

	var stats IOStats
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		// Format (cgroup-v2.rst, "IO Interface Files"): one line per
		// device, e.g. "8:16 rbytes=1459200 wbytes=314773504 rios=192
		// wios=353 dbytes=0 dios=0". Fields are unordered nested keys;
		// the first ("MAJ:MIN") is the device identifier, not a key=value
		// pair, so it's skipped.
		fields := strings.Fields(scanner.Text())
		for _, field := range fields[1:] {
			key, value, ok := strings.Cut(field, "=")
			if !ok {
				continue
			}
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				continue
			}
			switch key {
			case "rbytes":
				stats.ReadBytes += n
			case "wbytes":
				stats.WriteBytes += n
			case "rios":
				stats.ReadIOs += n
			case "wios":
				stats.WriteIOs += n
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return IOStats{}, fmt.Errorf("reading %q: %w", statPath, err)
	}

	return stats, nil
}
