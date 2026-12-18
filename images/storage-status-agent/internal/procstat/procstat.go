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

package procstat

import (
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/deckhouse/sds-common-lib/fs"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

// blockedState is the /proc/[pid]/stat state character for a process in
// uninterruptible sleep -- almost always waiting on I/O the kernel can't
// interrupt, which makes it a much stronger "storage is stuck" signal than
// a merely slow mount: a process here cannot even be killed until the I/O
// it's waiting on returns.
const blockedState = 'D'

// CountBlockedProcesses scans /proc for processes in uninterruptible sleep
// (D state) and returns how many there are. Purely a node-wide count for
// now -- attributing a specific blocked process to the volume it's stuck
// on would mean walking every process's open file descriptors
// (/proc/[pid]/fd), which is real additional cost left for later.
// Read-only throughout: it only ever opens and reads /proc entries, never
// writes to them or signals a process.
func CountBlockedProcesses(fileSystem fs.OS, log logger.Logger) (int, error) {
	entries, err := fileSystem.ReadDir("/proc")
	if err != nil {
		return 0, fmt.Errorf("reading /proc: %w", err)
	}

	count := 0
	for _, entry := range entries {
		pid := entry.Name()
		if _, err := strconv.Atoi(pid); err != nil {
			// Not a PID directory (net, sys, self, etc.)
			continue
		}

		state, err := readProcessState(fileSystem, pid)
		if err != nil {
			// The process may have already exited between ReadDir and
			// Open (normal, not worth logging), or /proc/[pid]/stat may
			// be in an unexpected format (worth a trace to investigate,
			// but not worth failing the whole scan over one process).
			log.Trace("failed to read process state, skipping", "pid", pid, "error", err)
			continue
		}

		if state == blockedState {
			count++
		}
	}

	return count, nil
}

// readProcessState reads the state character (field 3) from
// /proc/[pid]/stat. Fields 1-2 are "pid (comm)" -- comm is the process
// name, wrapped in parentheses, and can itself contain spaces and
// parentheses (e.g. a process renamed via prctl(PR_SET_NAME)), so the
// state field can't be found by simply splitting on whitespace. The
// kernel always writes the LAST ")" in the line as the end of comm, so
// finding that and taking the first field after it is the only actually
// reliable way to parse this -- see proc(5) and fs/proc/array.c's
// get_task_comm() escaping in the exposed kernel documentation.
func readProcessState(fileSystem fs.OS, pid string) (byte, error) {
	path := filepath.Join("/proc", pid, "stat")
	file, err := fileSystem.Open(path)
	if err != nil {
		return 0, fmt.Errorf("opening %q: %w", path, err)
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		return 0, fmt.Errorf("reading %q: %w", path, err)
	}

	content := string(data)
	closeParen := strings.LastIndexByte(content, ')')
	if closeParen == -1 {
		return 0, fmt.Errorf("unexpected format in %q: no closing paren for comm field", path)
	}

	rest := strings.TrimLeft(content[closeParen+1:], " ")
	if rest == "" {
		return 0, fmt.Errorf("unexpected format in %q: nothing after comm field", path)
	}

	return rest[0], nil
}
