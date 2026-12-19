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

package fsstats

import (
	"bufio"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/deckhouse/sds-common-lib/fs"
	sdslogger "github.com/deckhouse/sds-common-lib/logger"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

// cspell:ignore Mult PNFS Xprt dtsize namlen nfsv pseudoflavor wtmult xids

// ParseMountstats reads and parses /proc/self/mountstats into filesystem statistics
// Returns a map of mount point paths to their filesystem stats
// In production: pass real.GetOS()
// In tests: pass fakeFS
func ParseMountstats(logger sdslogger.Logger, fsys fs.OS) (map[string]*cache.FilesystemStats, error) {
	logger.Trace("Reading /proc/self/mountstats")

	path := "/proc/self/mountstats"
	file, err := fsys.Open(path)
	if err != nil {
		logger.Error("Failed to open mountstats file", sdslogger.Err(err), "path", path)
		return nil, fmt.Errorf("failed to open mountstats file %q: %w", path, err)
	}
	defer file.Close()

	statsMap := make(map[string]*cache.FilesystemStats)
	timestamp := time.Now()

	scanner := bufio.NewScanner(file)
	var currentStats *cache.FilesystemStats

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}

		// Check if this is a mount entry header line
		// Format: "device <device> mounted on <mountpoint> with fstype <fstype> ..."
		switch {
		case strings.HasPrefix(line, "device ") && strings.Contains(line, " mounted on "):
			// Save previous stats if we have them
			if currentStats != nil {
				statsMap[currentStats.MountPoint] = currentStats
			}

			// Parse the device line
			parts := strings.Fields(line)
			var device, mountPoint, fsType string

			for i := range parts {
				if parts[i] == "mounted" && i+1 < len(parts) && parts[i+1] == "on" {
					if i+2 < len(parts) {
						mountPoint = parts[i+2]
					}
				}
				if parts[i] == "with" && i+1 < len(parts) && parts[i+1] == "fstype" {
					if i+2 < len(parts) {
						fsType = parts[i+2]
					}
				}
				if i == 1 && parts[i] != "on" {
					device = parts[i]
				}
			}

			// Only track NFS and CephFS filesystems
			if fsType == "nfs" || fsType == "nfs4" || fsType == "ceph" {
				currentStats = &cache.FilesystemStats{
					MountPoint: mountPoint,
					FSType:     fsType,
					Device:     device,
					Timestamp:  timestamp,
				}

				// Parse NFS-specific stats
				if fsType == "nfs" || fsType == "nfs4" {
					currentStats.NFS = &cache.NFSStats{}
					// Extract server and export from device (format: server:/export)
					if parts := strings.Split(device, ":"); len(parts) == 2 {
						currentStats.NFS.Server = parts[0]
						currentStats.NFS.Export = parts[1]
					}
					currentStats.NFS.Version = fsType
				}

				// Parse CephFS-specific stats
				if fsType == "ceph" {
					currentStats.CephFS = &cache.CephFSStats{}
					// Extract server from device
					currentStats.CephFS.Server = device
				}
			} else {
				currentStats = nil
			}
		case currentStats != nil && strings.Contains(line, "opts:"):
			// Parse mount options: opts:	rw,vers=4.1,rsize=1048576,...
			if currentStats.NFS != nil {
				if currentStats.NFS.MountOptions == nil {
					currentStats.NFS.MountOptions = make(map[string]string)
				}
				// Extract the options part after "opts:"
				idx := strings.Index(line, "opts:")
				if idx >= 0 {
					optsPart := line[idx+len("opts:"):]
					optsPart = strings.TrimSpace(optsPart)
					// Parse comma-separated key=value pairs or flags
					for _, opt := range strings.Split(optsPart, ",") {
						opt = strings.TrimSpace(opt)
						if eqIdx := strings.Index(opt, "="); eqIdx != -1 {
							key := opt[:eqIdx]
							value := opt[eqIdx+1:]
							currentStats.NFS.MountOptions[key] = value
							// Extract protocol
							if key == "proto" {
								currentStats.NFS.Protocol = value
							}
						} else {
							// Flag without value
							currentStats.NFS.MountOptions[opt] = "true"
						}
					}
				}
			}
		case currentStats != nil && strings.Contains(line, "age:"):
			// Parse mount age: age:	360
			parts := strings.Fields(line)
			for i := 1; i < len(parts); i++ {
				if age, err := strconv.ParseInt(parts[i], 10, 64); err == nil {
					if currentStats.NFS != nil {
						currentStats.NFS.Age = age
					}
					break
				}
			}
		case currentStats != nil && strings.Contains(line, "impl_id:"):
			// Parse impl_id: name='',domain='',date='0,0'
			if currentStats.NFS != nil {
				currentStats.NFS.ImplID = &cache.ImplID{}
				// Extract name, domain, date from format: name='...',domain='...',date='...'
				re := regexp.MustCompile(`name='([^']*)'`)
				if matches := re.FindStringSubmatch(line); len(matches) > 1 {
					currentStats.NFS.ImplID.Name = matches[1]
				}
				re = regexp.MustCompile(`domain='([^']*)'`)
				if matches := re.FindStringSubmatch(line); len(matches) > 1 {
					currentStats.NFS.ImplID.Domain = matches[1]
				}
				re = regexp.MustCompile(`date='([^']*)'`)
				if matches := re.FindStringSubmatch(line); len(matches) > 1 {
					currentStats.NFS.ImplID.Date = matches[1]
				}
			}
		case currentStats != nil && strings.Contains(line, "caps:"):
			// Parse caps: caps=0xc003c03f,wtmult=512,dtsize=1048576,bsize=0,namlen=255
			if currentStats.NFS != nil {
				currentStats.NFS.Caps = &cache.NFS4Caps{}
				// Extract the caps part after "caps:"
				idx := strings.Index(line, "caps:")
				if idx >= 0 {
					capsPart := line[idx+len("caps:"):]
					capsPart = strings.TrimSpace(capsPart)
					// Parse key=value pairs
					for _, part := range strings.Split(capsPart, ",") {
						part = strings.TrimSpace(part)
						switch {
						case strings.HasPrefix(part, "caps="):
							currentStats.NFS.Caps.Caps = strings.TrimPrefix(part, "caps=")
						case strings.HasPrefix(part, "wtmult="):
							if val, err := strconv.ParseUint(strings.TrimPrefix(part, "wtmult="), 10, 64); err == nil {
								currentStats.NFS.Caps.WtMult = val
							}
						case strings.HasPrefix(part, "dtsize="):
							if val, err := strconv.ParseUint(strings.TrimPrefix(part, "dtsize="), 10, 64); err == nil {
								currentStats.NFS.Caps.DtSize = val
							}
						case strings.HasPrefix(part, "bsize="):
							if val, err := strconv.ParseUint(strings.TrimPrefix(part, "bsize="), 10, 64); err == nil {
								currentStats.NFS.Caps.BSize = val
							}
						case strings.HasPrefix(part, "namlen="):
							if val, err := strconv.ParseUint(strings.TrimPrefix(part, "namlen="), 10, 64); err == nil {
								currentStats.NFS.Caps.NameLen = val
							}
						}
					}
				}
			}
		case currentStats != nil && strings.Contains(line, "nfsv4:"):
			// Parse nfsv4: bm0=0xfdffbfff,bm1=0x40f9be3e,bm2=0x803,acl=0x3,sessions,pnfs=not configured,lease_time=90,lease_expired=0
			if currentStats.NFS != nil {
				currentStats.NFS.NFSv4 = &cache.NFSv4Info{}
				// Extract the nfsv4 part
				idx := strings.Index(line, "nfsv4:")
				if idx >= 0 {
					nfsv4Part := line[idx+len("nfsv4:"):]
					nfsv4Part = strings.TrimSpace(nfsv4Part)
					for _, part := range strings.Split(nfsv4Part, ",") {
						part = strings.TrimSpace(part)
						switch {
						case strings.HasPrefix(part, "bm0="):
							currentStats.NFS.NFSv4.Bm0 = strings.TrimPrefix(part, "bm0=")
						case strings.HasPrefix(part, "bm1="):
							currentStats.NFS.NFSv4.Bm1 = strings.TrimPrefix(part, "bm1=")
						case strings.HasPrefix(part, "bm2="):
							currentStats.NFS.NFSv4.Bm2 = strings.TrimPrefix(part, "bm2=")
						case strings.HasPrefix(part, "acl="):
							currentStats.NFS.NFSv4.ACL = strings.TrimPrefix(part, "acl=")
						case part == "sessions":
							currentStats.NFS.NFSv4.Sessions = true
						case strings.HasPrefix(part, "pnfs="):
							currentStats.NFS.NFSv4.PNFS = strings.TrimPrefix(part, "pnfs=")
						case strings.HasPrefix(part, "lease_time="):
							if val, err := strconv.ParseUint(strings.TrimPrefix(part, "lease_time="), 10, 64); err == nil {
								currentStats.NFS.NFSv4.LeaseTime = val
							}
						case strings.HasPrefix(part, "lease_expired="):
							if val, err := strconv.ParseUint(strings.TrimPrefix(part, "lease_expired="), 10, 64); err == nil {
								currentStats.NFS.NFSv4.LeaseExpired = val
							}
						}
					}
				}
			}
		case currentStats != nil && strings.Contains(line, "sec:") && !strings.Contains(line, "RPC iostats"):
			// Parse sec: flavor=1,pseudoflavor=1
			if currentStats.NFS != nil {
				currentStats.NFS.Security = &cache.NFSSecurity{}
				idx := strings.Index(line, "sec:")
				if idx >= 0 {
					secPart := line[idx+len("sec:"):]
					secPart = strings.TrimSpace(secPart)
					for _, part := range strings.Split(secPart, ",") {
						part = strings.TrimSpace(part)
						if strings.HasPrefix(part, "flavor=") {
							if val, err := strconv.ParseUint(strings.TrimPrefix(part, "flavor="), 10, 64); err == nil {
								currentStats.NFS.Security.Flavor = val
							}
						} else if strings.HasPrefix(part, "pseudoflavor=") {
							if val, err := strconv.ParseUint(strings.TrimPrefix(part, "pseudoflavor="), 10, 64); err == nil {
								currentStats.NFS.Security.PseudoFlavor = val
							}
						}
					}
				}
			}
		case currentStats != nil && strings.Contains(line, "events:") && !strings.Contains(line, "RPC iostats"):
			// Parse events: 1 0 0 0 0 1 2 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0
			if currentStats.NFS != nil {
				idx := strings.Index(line, "events:")
				if idx >= 0 {
					eventsPart := line[idx+len("events:"):]
					eventsPart = strings.TrimSpace(eventsPart)
					fields := strings.Fields(eventsPart)
					currentStats.NFS.Events = make([]uint64, 0, len(fields))
					for _, field := range fields {
						if val, err := strconv.ParseUint(field, 10, 64); err == nil {
							currentStats.NFS.Events = append(currentStats.NFS.Events, val)
						}
					}
				}
			}
		case currentStats != nil && strings.Contains(line, "bytes:") && !strings.Contains(line, "bytesRead") && !strings.Contains(line, "bytesWritten"):
			// Parse bytes: 0 0 0 0 0 0 0 0
			if currentStats.NFS != nil {
				idx := strings.Index(line, "bytes:")
				if idx >= 0 {
					bytesPart := line[idx+len("bytes:"):]
					bytesPart = strings.TrimSpace(bytesPart)
					fields := strings.Fields(bytesPart)
					currentStats.NFS.Bytes = make([]uint64, 0, len(fields))
					for _, field := range fields {
						if val, err := strconv.ParseUint(field, 10, 64); err == nil {
							currentStats.NFS.Bytes = append(currentStats.NFS.Bytes, val)
						}
					}
				}
			}
		case currentStats != nil && strings.Contains(line, "RPC iostats version:"):
			// Parse RPC iostats version: 1.1  p/v: 100003/4 (nfs)
			if currentStats.NFS != nil {
				// Extract version
				re := regexp.MustCompile(`version:\s+([\d.]+)`)
				if matches := re.FindStringSubmatch(line); len(matches) > 1 {
					currentStats.NFS.RPCVersion = matches[1]
				}
				// Extract p/v: program/version
				re = regexp.MustCompile(`p/v:\s+(\d+)/(\d+)`)
				if matches := re.FindStringSubmatch(line); len(matches) > 2 {
					if val, err := strconv.ParseUint(matches[1], 10, 32); err == nil {
						currentStats.NFS.RPCProgram = uint32(val)
					}
					if val, err := strconv.ParseUint(matches[2], 10, 32); err == nil {
						currentStats.NFS.RPCVersionNum = uint32(val)
					}
				}
			}
		case currentStats != nil && strings.Contains(line, "xprt:"):
			// Parse xprt: tcp 0 0 2 0 54 24 24 0 24 0 2 0 0
			if currentStats.NFS != nil {
				idx := strings.Index(line, "xprt:")
				if idx >= 0 {
					xprtPart := line[idx+len("xprt:"):]
					xprtPart = strings.TrimSpace(xprtPart)
					fields := strings.Fields(xprtPart)
					if len(fields) > 0 {
						xprt := &cache.XprtStats{
							Protocol:  fields[0],
							Timestamp: timestamp,
						}
						// TCP format: tcp send receive bad_xids bad_xprt conn_usage missing_reqs max_reqs backlog rtt execute [more fields]
						if xprt.Protocol == "tcp" && len(fields) >= 13 {
							if val, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
								xprt.Sends = val
							}
							if val, err := strconv.ParseUint(fields[2], 10, 64); err == nil {
								xprt.Receives = val
							}
							if val, err := strconv.ParseUint(fields[3], 10, 64); err == nil {
								xprt.BadTransactionIDs = val
							}
							if val, err := strconv.ParseUint(fields[4], 10, 64); err == nil {
								xprt.ImpliedConnects = val
							}
							if val, err := strconv.ParseUint(fields[5], 10, 64); err == nil {
								xprt.CongestionWindow = val
							}
							if val, err := strconv.ParseUint(fields[6], 10, 64); err == nil {
								xprt.Retransmissions = val
							}
							if val, err := strconv.ParseUint(fields[7], 10, 64); err == nil {
								xprt.BindConnect = val
							}
							if val, err := strconv.ParseUint(fields[8], 10, 64); err == nil {
								xprt.BacklogRequests = val
							}
							if val, err := strconv.ParseUint(fields[9], 10, 64); err == nil {
								xprt.RTT = val
							}
							if val, err := strconv.ParseUint(fields[10], 10, 64); err == nil {
								xprt.Execute = val
							}
						} else if xprt.Protocol == "udp" && len(fields) >= 12 {
							// UDP format might differ
							if val, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
								xprt.Sends = val
							}
							if val, err := strconv.ParseUint(fields[2], 10, 64); err == nil {
								xprt.Receives = val
							}
							if val, err := strconv.ParseUint(fields[3], 10, 64); err == nil {
								xprt.BadTransactionIDs = val
							}
							if val, err := strconv.ParseUint(fields[4], 10, 64); err == nil {
								xprt.ImpliedConnects = val
							}
							if val, err := strconv.ParseUint(fields[5], 10, 64); err == nil {
								xprt.BadCallSlots = val
							}
							if val, err := strconv.ParseUint(fields[6], 10, 64); err == nil {
								xprt.WaitStuck = val
							}
							if val, err := strconv.ParseUint(fields[7], 10, 64); err == nil {
								xprt.Requests = val
							}
						}
						currentStats.NFS.Xprt = xprt
					}
				}
			}
		case currentStats != nil && strings.Contains(line, "per-op statistics"):
			// Start of per-operation statistics
			if currentStats.NFS != nil {
				if currentStats.NFS.Operations == nil {
					currentStats.NFS.Operations = make(map[string]*cache.OperationStats)
				}
			}
		case currentStats != nil && strings.TrimSpace(line) != "" && strings.Contains(line, ":") && !strings.Contains(line, "opts:") && !strings.Contains(line, "age:") && !strings.Contains(line, "impl_id:") && !strings.Contains(line, "caps:") && !strings.Contains(line, "nfsv4:") && !strings.Contains(line, "sec:") && !strings.Contains(line, "events:") && !strings.Contains(line, "bytes:") && !strings.Contains(line, "xprt:") && !strings.Contains(line, "per-op") && !strings.Contains(line, "RPC iostats") && (strings.HasPrefix(line, "\t") || strings.HasPrefix(line, " ")):
			// Parse per-operation statistics (indented lines with spaces or tabs)
			// Format:         NULL: 1 1 0 44 24 0 0 0 0
			// ops errors retries transmissions bytes_read bytes_written rtt execute [reserved]
			parts := strings.Fields(line)
			if len(parts) >= 9 && currentStats.NFS != nil {
				opName := strings.TrimSuffix(parts[0], ":")
				if currentStats.NFS.Operations == nil {
					currentStats.NFS.Operations = make(map[string]*cache.OperationStats)
				}
				op := &cache.OperationStats{
					Name: opName,
				}
				// Parse all 9 fields
				if val, err := strconv.ParseUint(parts[1], 10, 64); err == nil {
					op.Ops = val
				}
				if val, err := strconv.ParseUint(parts[2], 10, 64); err == nil {
					op.Errors = val
				}
				if val, err := strconv.ParseUint(parts[3], 10, 64); err == nil {
					op.Retries = val
				}
				if val, err := strconv.ParseUint(parts[4], 10, 64); err == nil {
					op.Transmissions = val
				}
				if val, err := strconv.ParseUint(parts[5], 10, 64); err == nil {
					op.BytesRead = val
				}
				if val, err := strconv.ParseUint(parts[6], 10, 64); err == nil {
					op.BytesWritten = val
				}
				if val, err := strconv.ParseUint(parts[7], 10, 64); err == nil {
					op.RTT = val
				}
				if val, err := strconv.ParseUint(parts[8], 10, 64); err == nil {
					op.Execute = val
				}
				currentStats.NFS.Operations[opName] = op
			}
		default:
			// Line didn't match any known pattern - log it immediately
			if strings.TrimSpace(line) != "" {
				logger := logger
				if currentStats != nil {
					logger.With(
						"mountPoint", currentStats.MountPoint)
				}
				logger.Trace("Unparsed mountstats line",
					"line", line)
			}
		}
	}

	// Save last stats if we have them
	if currentStats != nil {
		statsMap[currentStats.MountPoint] = currentStats
	}

	if err := scanner.Err(); err != nil {
		logger.Error("Failed to read mountstats file", sdslogger.Err(err))
		return nil, fmt.Errorf("failed to read mountstats file: %w", err)
	}

	logger.Trace("Parsed mountstats", "mountCount", len(statsMap))
	return statsMap, nil
}
