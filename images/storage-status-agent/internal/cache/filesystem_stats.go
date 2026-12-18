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

package cache

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// cspell:ignore Mult wtmult dtsize namlen pnfs

// FilesystemStats represents I/O statistics for a filesystem from /proc/self/mountstats
// This includes network filesystems like NFS and CephFS kernel client
type FilesystemStats struct {
	// Mount point path
	MountPoint string `json:"mountPoint"`

	// Filesystem type (nfs, ceph, etc.)
	FSType string `json:"fsType"`

	// Device identifier (e.g., server:/export for NFS)
	Device string `json:"device"`

	// Timestamp when these stats were collected
	Timestamp time.Time `json:"timestamp"`

	// NFS-specific statistics (if available)
	NFS *NFSStats `json:"nfs,omitempty"`

	// CephFS-specific statistics (if available)
	CephFS *CephFSStats `json:"cephFS,omitempty"`
}

// NFSStats represents NFS-specific statistics from mountstats
type NFSStats struct {
	// NFS version (3 or 4)
	Version string `json:"version"`

	// Protocol (tcp or udp)
	Protocol string `json:"protocol"`

	// Port number
	Port int `json:"port"`

	// Server address
	Server string `json:"server"`

	// Export path on server
	Export string `json:"export"`

	// Mount age in seconds
	Age int64 `json:"age"`

	// Mount options (from opts: line)
	MountOptions map[string]string `json:"mountOptions,omitempty"`

	// Implementation identifier
	ImplID *ImplID `json:"implID,omitempty"` // cspell:words ImplID

	// Capabilities (from caps: line)
	Caps *NFS4Caps `json:"caps,omitempty"` // cspell:words Caps

	// NFSv4 specific information
	NFSv4 *NFSv4Info `json:"nfsv4,omitempty"` // cspell:words nfsv4

	// Security information
	Security *NFSSecurity `json:"security,omitempty"`

	// Event counters (array of 27 values)
	// These are kernel-level NFS client event counters tracking various client-side operations:
	// Events[0]: inode revalidations
	// Events[1]: DENTRY revalidations
	// Events[2]: data invalidations
	// Events[3]: attribute cache hits
	// Events[4]: attribute cache misses
	// Events[5]: access cache hits
	// Events[6]: access cache misses
	// Events[7]: readdir cache hits
	// Events[8]: readdir cache misses
	// Events[9-26]: Additional kernel-specific event counters
	// The exact mapping may vary by kernel version. These are cumulative since mount.
	Events []uint64 `json:"events,omitempty"`

	// Byte counters (array of 8 values)
	// These track cumulative byte counts at the NFS client level:
	// Bytes[0]: normal read bytes
	// Bytes[1]: normal write bytes
	// Bytes[2]: directory read bytes
	// Bytes[3]: directory write bytes
	// Bytes[4-7]: Additional kernel-specific byte counters
	// The exact mapping may vary by kernel version. These are cumulative since mount.
	Bytes []uint64 `json:"bytes,omitempty"`

	// RPC iostats version information
	RPCVersion    string `json:"rpcVersion,omitempty"`    // cspell:words RPCVersion
	RPCProgram    uint32 `json:"rpcProgram,omitempty"`    // cspell:words RPCProgram
	RPCVersionNum uint32 `json:"rpcVersionNum,omitempty"` // cspell:words RPCVersionNum

	// RPC transport statistics
	Xprt *XprtStats `json:"xprt,omitempty"` // cspell:words Xprt

	// Per-operation statistics
	Operations map[string]*OperationStats `json:"operations,omitempty"`

	// Error counters
	Errors *NFSErrors `json:"errors,omitempty"`
}

// XprtStats represents RPC transport statistics (TCP/UDP)
// Format varies by protocol, but common fields are captured here
type XprtStats struct {
	Protocol          string    `json:"protocol"`          // tcp or udp
	Sends             uint64    `json:"sends"`             // Total sends
	Receives          uint64    `json:"receives"`          // Total receives
	BadTransactionIDs uint64    `json:"badTransactionIDs"` // Bad XIDs
	ImpliedConnects   uint64    `json:"impliedConnects"`   // Implied connects
	CongestionWindow  uint64    `json:"congestionWindow"`  // Congestion window (TCP only)
	Retransmissions   uint64    `json:"retransmissions"`   // Retransmissions
	BindConnect       uint64    `json:"bindConnect"`       // Bind/connect issues
	BacklogRequests   uint64    `json:"backlogRequests"`   // Backlog requests
	RTT               uint64    `json:"rtt"`               // Request RTT (microseconds)
	Execute           uint64    `json:"execute"`           // Request execute (microseconds)
	BadCallSlots      uint64    `json:"badCallSlots"`      // Bad call slots (UDP)
	WaitStuck         uint64    `json:"waitStuck"`         // Wait -stuck (UDP)
	Requests          uint64    `json:"requests"`          // Total requests (UDP)
	Timestamp         time.Time `json:"timestamp"`         // When stats were collected
}

// OperationStats represents per-operation statistics (READ, WRITE, etc.)
// Format: op_name: ops errors retries transmissions bytes_read bytes_written rtt execute [reserved]
type OperationStats struct {
	Name          string `json:"name"`          // Operation name (READ, WRITE, etc.)
	Ops           uint64 `json:"ops"`           // Total operations
	Errors        uint64 `json:"errors"`        // Operation errors
	Retries       uint64 `json:"retries"`       // Retries
	Transmissions uint64 `json:"transmissions"` // Transmissions
	BytesRead     uint64 `json:"bytesRead"`     // Bytes read
	BytesWritten  uint64 `json:"bytesWritten"`  // Bytes written
	RTT           uint64 `json:"rtt"`           // Round-trip time (microseconds)
	Execute       uint64 `json:"execute"`       // Execute time (microseconds)
}

// NFSErrors represents NFS-specific error counts
type NFSErrors struct {
	RetransErrors  uint64 `json:"retransErrors"`  // Retransmission errors
	ClientTimeouts uint64 `json:"clientTimeouts"` // Client timeouts
	ServerTimeouts uint64 `json:"serverTimeouts"` // Server timeouts
}

// ImplID represents implementation identifier
type ImplID struct {
	Name   string `json:"name,omitempty"`
	Domain string `json:"domain,omitempty"`
	Date   string `json:"date,omitempty"`
}

// NFS4Caps represents NFSv4 capabilities
type NFS4Caps struct {
	Caps    string `json:"caps,omitempty"`   // Hex capabilities flags
	WtMult  uint64 `json:"wtmult,omitempty"` // Write transfer multiple
	DtSize  uint64 `json:"dtsize,omitempty"` // Directory transfer size
	BSize   uint64 `json:"bsize,omitempty"`  // Block size
	NameLen uint64 `json:"namlen,omitempty"` // Maximum name length
}

// NFSv4Info represents NFSv4-specific information
type NFSv4Info struct {
	Bm0          string `json:"bm0,omitempty"`          // Bitmap 0
	Bm1          string `json:"bm1,omitempty"`          // Bitmap 1
	Bm2          string `json:"bm2,omitempty"`          // Bitmap 2
	ACL          string `json:"acl,omitempty"`          // ACL support
	Sessions     bool   `json:"sessions,omitempty"`     // Session support
	PNFS         string `json:"pnfs,omitempty"`         // pNFS status
	LeaseTime    uint64 `json:"leaseTime,omitempty"`    // Lease time in seconds
	LeaseExpired uint64 `json:"leaseExpired,omitempty"` // Lease expired flag
}

// NFSSecurity represents NFS security information
type NFSSecurity struct {
	Flavor       uint64 `json:"flavor,omitempty"`       // Security flavor
	PseudoFlavor uint64 `json:"pseudoFlavor,omitempty"` // Pseudo flavor
}

// CephFSStats represents CephFS kernel client statistics from mountstats
type CephFSStats struct {
	// Server address
	Server string `json:"server"`

	// Mount options
	Options string `json:"options"`

	// Various CephFS-specific counters
	MaxReadRequests  uint64 `json:"maxReadRequests"`
	MaxWriteRequests uint64 `json:"maxWriteRequests"`
	SessionState     string `json:"sessionState"` // "OPEN", "HUNG", etc.
}

// HasErrors returns true if the filesystem has potential issues
func (fs FilesystemStats) HasErrors() bool {
	if fs.NFS != nil {
		return fs.NFS.HasErrors()
	}
	if fs.CephFS != nil {
		return fs.CephFS.HasErrors()
	}
	return false
}

// GetErrorReason returns a description of filesystem issues if any
func (fs FilesystemStats) GetErrorReason() string {
	if fs.NFS != nil {
		if reason := fs.NFS.GetErrorReason(); reason != "" {
			return fmt.Sprintf("NFS: %s", reason)
		}
	}
	if fs.CephFS != nil {
		if reason := fs.CephFS.GetErrorReason(); reason != "" {
			return fmt.Sprintf("CephFS: %s", reason)
		}
	}
	return ""
}

// HasErrors returns true if NFS stats indicate issues
func (n NFSStats) HasErrors() bool {
	// Check for client timeouts upper bound threshold
	if n.Errors != nil && n.Errors.ClientTimeouts > 100 {
		return true
	}
	// Check for excessive retransmissions
	if n.Errors != nil && n.Errors.RetransErrors > 1000 {
		return true
	}
	return false
}

// GetErrorReason returns NFS error description if any
func (n NFSStats) GetErrorReason() string {
	if n.Errors == nil {
		return ""
	}

	issues := []string{}
	if n.Errors.ClientTimeouts > 0 {
		issues = append(issues, fmt.Sprintf("client timeouts=%d", n.Errors.ClientTimeouts))
	}
	if n.Errors.ServerTimeouts > 0 {
		issues = append(issues, fmt.Sprintf("server timeouts=%d", n.Errors.ServerTimeouts))
	}
	if n.Errors.RetransErrors > 0 {
		issues = append(issues, fmt.Sprintf("retrans errors=%d", n.Errors.RetransErrors))
	}

	if len(issues) == 0 {
		return ""
	}
	return strings.Join(issues, ", ")
}

// HasErrors returns true if CephFS stats indicate issues
func (c CephFSStats) HasErrors() bool {
	// Check for hung session
	return c.SessionState == "HUNG"
}

// GetErrorReason returns CephFS error description if any
func (c CephFSStats) GetErrorReason() string {
	if c.SessionState == "HUNG" {
		return "session hung"
	}
	return ""
}

// MarshalJSON implements json.Marshaler for FilesystemStats
func (fs FilesystemStats) MarshalJSON() ([]byte, error) {
	type FilesystemStatsJSON struct {
		MountPoint  string       `json:"mountPoint"`
		FSType      string       `json:"fsType"`
		Device      string       `json:"device"`
		Timestamp   time.Time    `json:"timestamp"`
		NFS         *NFSStats    `json:"nfs,omitempty"`
		CephFS      *CephFSStats `json:"cephFS,omitempty"`
		HasErrors   bool         `json:"hasErrors"`
		ErrorReason string       `json:"errorReason,omitempty"`
	}

	return json.Marshal(FilesystemStatsJSON{
		MountPoint:  fs.MountPoint,
		FSType:      fs.FSType,
		Device:      fs.Device,
		Timestamp:   fs.Timestamp,
		NFS:         fs.NFS,
		CephFS:      fs.CephFS,
		HasErrors:   fs.HasErrors(),
		ErrorReason: fs.GetErrorReason(),
	})
}
