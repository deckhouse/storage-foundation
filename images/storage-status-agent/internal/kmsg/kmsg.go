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

//go:generate go tool mockgen -write_source_comment -copyright_file=../../copyright.txt -destination=../mocks/mock_$GOFILE -source=$GOFILE -package=mocks

// cspell:words fsys

package kmsg

import (
	"bufio"
	"context"
	"regexp"
	"time"

	"github.com/deckhouse/sds-common-lib/fs"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

// cspell:ignore Mult PNFS Xprt dtsize namlen nfsv pseudoflavor wtmult xids

var (
	// Kernel messages often contain device names in various formats
	// Look for common patterns like /dev/sdX, /dev/dm-X, etc.
	devPatternRegex = regexp.MustCompile(`/dev/([a-zA-Z0-9/_-]+)`)

	// Look for device names without /dev/ prefix
	devNamePatternRegex = regexp.MustCompile(`\b(sd[a-z]+\d*|dm-\d+|nvme\d+n\d+|rbd\d+)\b`)

	// cspell:ignore bosd bmds -- word-boundary regex escapes below tokenize oddly
	// libceph/rbd kernel messages about a Ceph OSD or MDS session changing
	// state (e.g. "libceph: osd4 down", "ceph: mds0 caps stale") don't name
	// a local block device at all, so they can never be correlated to a
	// mount point the way devPatternRegex/devNamePatternRegex do -- but
	// they still mean something on this node's RBD-mapped/CephFS mounts
	// may have just gone bad, so they're tracked separately as "relevant
	// regardless of device".
	cephBackendEventRegex = regexp.MustCompile(`\bosd\d+\s+(down|up)\b|\bmds\d+\s+caps\s+stale\b`)
)

// KernelMessage represents a kernel message with device information
type KernelMessage struct {
	Device string
	// Relevant is true for storage-related kernel messages that don't name
	// a specific local device (so Device is empty) but still indicate a
	// backend-level event worth reacting to -- see cephBackendEventRegex.
	Relevant bool
	Message  string
	Time     time.Time
}

// StartKernelMessageStream starts a goroutine that continuously reads from /proc/kmsg
// and sends parsed messages to the returned channel. The goroutine is cancellable via context.
// It extracts device information from kernel messages and returns them as KernelMessage structs.
// The channel is closed when the context is cancelled or an error occurs.
// In production: pass real.GetOS()
// In tests: pass fakeFS
func StartKernelMessageStream(ctx context.Context, logger logger.Logger, fsys fs.OS) <-chan KernelMessage {
	messageChan := make(chan KernelMessage, 1)

	go func() {
		defer close(messageChan)

		// Open /proc/kmsg file
		path := "/proc/kmsg"
		file, err := fsys.Open(path)
		if err != nil {
			logger.Trace("/proc/kmsg not available for monitoring", "error", err)
			return
		}
		defer file.Close()

		logger.Info("Started kernel message stream from /proc/kmsg")

		// Create scanner for line-by-line reading
		scanner := bufio.NewScanner(file)

		for {
			select {
			case <-ctx.Done():
				logger.Info("Kernel message stream cancelled, stopping")
				return
			default:
				// Read next line from the stream
				if scanner.Scan() {
					line := scanner.Text()
					if line == "" {
						continue
					}

					// Extract device information from the kernel message
					device := extractDeviceFromKernelMessage(line)

					// Send message to channel (blocking to ensure no messages are lost)
					select {
					case messageChan <- KernelMessage{
						Device:   device,
						Relevant: cephBackendEventRegex.MatchString(line),
						Message:  line,
						Time:     time.Now(),
					}:
					case <-ctx.Done():
						return
					}
				} else {
					// Check for scanner error
					if err := scanner.Err(); err != nil {
						logger.Trace("Error reading from kernel message stream", "error", err)
						return
					}
					// No more data available, wait a bit before trying again
					time.Sleep(100 * time.Millisecond)
				}
			}
		}
	}()

	return messageChan
}

// extractDeviceFromKernelMessage extracts device information from kernel message
func extractDeviceFromKernelMessage(line string) string {
	matches := devPatternRegex.FindStringSubmatch(line)
	if len(matches) > 1 {
		return matches[0] // Return full device path
	}

	matches2 := devNamePatternRegex.FindStringSubmatch(line)
	if len(matches2) > 1 {
		return "/dev/" + matches2[1]
	}

	return "" // No device found
}
