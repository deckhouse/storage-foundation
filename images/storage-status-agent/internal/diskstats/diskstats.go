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

package diskstats

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/deckhouse/sds-common-lib/fs"
	sdslogger "github.com/deckhouse/sds-common-lib/logger"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

// cspell:ignore Mult PNFS Xprt dtsize namlen nfsv pseudoflavor wtmult xids

// ParseDiskStats reads and parses /proc/diskstats from a filesystem into a map of device stats
// In production: pass real.GetOS()
// In tests: pass fakeFS
func ParseDiskStats(logger sdslogger.Logger, fsys fs.OS) (map[string]cache.DiskStats, error) {
	logger.Trace("Reading /proc/diskstats")

	// Open file from filesystem
	path := "/proc/diskstats"
	file, err := fsys.Open(path)
	if err != nil {
		logger.Error("Failed to open diskstats file", sdslogger.Err(err), "path", path)
		return nil, fmt.Errorf("failed to open diskstats file %q: %w", path, err)
	}
	defer file.Close()

	statsMap := make(map[string]cache.DiskStats)
	timestamp := time.Now()

	scanner := bufio.NewScanner(file)
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		line := scanner.Text()

		if line == "" {
			continue
		}

		fields := strings.Fields(line)
		fieldLogger := logger.With("device", fields[2], "fieldCount", len(fields))

		// Need at least 14 fields for basic stats (depends on kernel version)
		if len(fields) < 14 {
			fieldLogger.Trace("Skipping line with insufficient fields")
			continue
		}

		deviceName := fields[2] // Third field is device name (after major and minor)

		// Parse all fields with proper error handling
		stats := cache.DiskStats{
			DeviceName: deviceName,
			Timestamp:  timestamp,
		}

		// Parse fields based on /proc/diskstats format
		// Standard format: 0=major, 1=minor, 2=device, 3-14 are basic stats
		// Extended format (kernel 4.18+): fields 15-20 are discard and flush stats
		// Fields format:
		//  3: reads completed
		//  4: reads merged
		//  5: sectors read
		//  6: time spent reading (ms)
		//  7: writes completed
		//  8: writes merged
		//  9: sectors written
		// 10: time spent writing (ms)
		// 11: I/Os currently in progress
		// 12: time spent doing I/Os (ms)
		// 13: weighted time spent doing I/Os (ms)
		// 14+: extended fields (discard/flush stats)

		var parseErr error
		var val uint64
		if len(fields) > 3 {
			val, parseErr = strconv.ParseUint(fields[3], 10, 64)
			if parseErr == nil {
				stats.ReadIOs = val
			} else {
				fieldLogger.Error("Failed to parse read I/Os", sdslogger.Err(parseErr), "field", fields[3])
			}
		}
		if len(fields) > 4 {
			val, parseErr = strconv.ParseUint(fields[4], 10, 64)
			if parseErr == nil {
				stats.ReadsMerged = val
			} else {
				fieldLogger.Error("Failed to parse reads merged", sdslogger.Err(parseErr), "field", fields[4])
			}
		}
		if len(fields) > 5 {
			val, parseErr = strconv.ParseUint(fields[5], 10, 64)
			if parseErr == nil {
				stats.SectorsRead = val
			} else {
				fieldLogger.Error("Failed to parse sectors read", sdslogger.Err(parseErr), "field", fields[5])
			}
		}
		if len(fields) > 6 {
			val, parseErr = strconv.ParseUint(fields[6], 10, 64)
			if parseErr == nil {
				stats.TimeReadingMs = val
			} else {
				fieldLogger.Error("Failed to parse time reading", sdslogger.Err(parseErr), "field", fields[6])
			}
		}
		if len(fields) > 7 {
			val, parseErr = strconv.ParseUint(fields[7], 10, 64)
			if parseErr == nil {
				stats.WriteIOs = val
			} else {
				fieldLogger.Error("Failed to parse write I/Os", sdslogger.Err(parseErr), "field", fields[7])
			}
		}
		if len(fields) > 8 {
			val, parseErr = strconv.ParseUint(fields[8], 10, 64)
			if parseErr == nil {
				stats.WritesMerged = val
			} else {
				fieldLogger.Error("Failed to parse writes merged", sdslogger.Err(parseErr), "field", fields[8])
			}
		}
		if len(fields) > 9 {
			val, parseErr = strconv.ParseUint(fields[9], 10, 64)
			if parseErr == nil {
				stats.SectorsWritten = val
			} else {
				fieldLogger.Error("Failed to parse sectors written", sdslogger.Err(parseErr), "field", fields[9])
			}
		}
		if len(fields) > 10 {
			val, parseErr = strconv.ParseUint(fields[10], 10, 64)
			if parseErr == nil {
				stats.TimeWritingMs = val
			} else {
				fieldLogger.Error("Failed to parse time writing", sdslogger.Err(parseErr), "field", fields[10])
			}
		}
		if len(fields) > 11 {
			val, parseErr = strconv.ParseUint(fields[11], 10, 64)
			if parseErr == nil {
				stats.IOsInProgress = val
			} else {
				fieldLogger.Error("Failed to parse I/Os in progress", sdslogger.Err(parseErr), "field", fields[11])
			}
		}
		if len(fields) > 12 {
			val, parseErr = strconv.ParseUint(fields[12], 10, 64)
			if parseErr == nil {
				stats.TimeSpentIOMs = val
			} else {
				fieldLogger.Error("Failed to parse time spent I/O", sdslogger.Err(parseErr), "field", fields[12])
			}
		}
		if len(fields) > 13 {
			val, parseErr = strconv.ParseUint(fields[13], 10, 64)
			if parseErr == nil {
				stats.WeightedTimeSpentIOMs = val
			} else {
				fieldLogger.Error("Failed to parse weighted time spent", sdslogger.Err(parseErr), "field", fields[13])
			}
		}

		// Extended fields (kernel 4.18+)
		if len(fields) > 14 {
			val, parseErr = strconv.ParseUint(fields[14], 10, 64)
			if parseErr == nil {
				stats.DiscardsCompleted = val
			} else {
				fieldLogger.Error("Failed to parse discards completed", sdslogger.Err(parseErr), "field", fields[14])
			}
		}
		if len(fields) > 15 {
			val, parseErr = strconv.ParseUint(fields[15], 10, 64)
			if parseErr == nil {
				stats.DiscardsMerged = val
			} else {
				fieldLogger.Error("Failed to parse discards merged", sdslogger.Err(parseErr), "field", fields[15])
			}
		}
		if len(fields) > 16 {
			val, parseErr = strconv.ParseUint(fields[16], 10, 64)
			if parseErr == nil {
				stats.SectorsDiscarded = val
			} else {
				fieldLogger.Error("Failed to parse sectors discarded", sdslogger.Err(parseErr), "field", fields[16])
			}
		}
		if len(fields) > 17 {
			val, parseErr = strconv.ParseUint(fields[17], 10, 64)
			if parseErr == nil {
				stats.TimeDiscardingMs = val
			} else {
				fieldLogger.Error("Failed to parse time discarding", sdslogger.Err(parseErr), "field", fields[17])
			}
		}
		if len(fields) > 18 {
			val, parseErr = strconv.ParseUint(fields[18], 10, 64)
			if parseErr == nil {
				stats.FlushRequestsCompleted = val
			} else {
				fieldLogger.Error("Failed to parse flush requests", sdslogger.Err(parseErr), "field", fields[18])
			}
		}
		if len(fields) > 19 {
			val, parseErr = strconv.ParseUint(fields[19], 10, 64)
			if parseErr == nil {
				stats.TimeFlushingMs = val
			} else {
				fieldLogger.Error("Failed to parse time flushing", sdslogger.Err(parseErr), "field", fields[19])
			}
		}

		// Log potential issues detected in stats
		if stats.IOsInProgress > 50 {
			fieldLogger.Debug("High I/Os in progress detected, possible I/O queue buildup", "iosInProgress", stats.IOsInProgress)
		}

		statsMap[deviceName] = stats
	}

	if err := scanner.Err(); err != nil {
		logger.Error("Failed to read diskstats file", sdslogger.Err(err))
		return nil, fmt.Errorf("failed to read diskstats file: %w", err)
	}

	logger.Trace("Parsed disk stats", "deviceCount", len(statsMap))
	return statsMap, nil
}
