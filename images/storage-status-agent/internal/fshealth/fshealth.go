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

package fshealth

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	sdslogger "github.com/deckhouse/sds-common-lib/logger"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

// cspell:ignore Mult PNFS Xprt dtsize namlen nfsv pseudoflavor wtmult xids

// parseFileMode converts numeric file mode to human-readable string (e.g., "drwxr-xr-x") // cspell:disable-line
func parseFileMode(mode uint32) string {
	// File type
	var fileType string
	switch mode & unix.S_IFMT {
	case unix.S_IFDIR:
		fileType = "d"
	case unix.S_IFREG:
		fileType = "-"
	case unix.S_IFLNK:
		fileType = "l"
	case unix.S_IFBLK:
		fileType = "b"
	case unix.S_IFCHR:
		fileType = "c"
	case unix.S_IFIFO:
		fileType = "p"
	case unix.S_IFSOCK:
		fileType = "s"
	default:
		fileType = "?"
	}

	// Permissions
	perms := ""
	// Owner permissions
	if mode&unix.S_IRUSR != 0 {
		perms += "r"
	} else {
		perms += "-"
	}
	if mode&unix.S_IWUSR != 0 {
		perms += "w"
	} else {
		perms += "-"
	}
	if mode&unix.S_IXUSR != 0 {
		perms += "x"
	} else {
		perms += "-"
	}

	// Group permissions
	if mode&unix.S_IRGRP != 0 {
		perms += "r"
	} else {
		perms += "-"
	}
	if mode&unix.S_IWGRP != 0 {
		perms += "w"
	} else {
		perms += "-"
	}
	if mode&unix.S_IXGRP != 0 {
		perms += "x"
	} else {
		perms += "-"
	}

	// Other permissions
	if mode&unix.S_IROTH != 0 {
		perms += "r"
	} else {
		perms += "-"
	}
	if mode&unix.S_IWOTH != 0 {
		perms += "w"
	} else {
		perms += "-"
	}
	if mode&unix.S_IXOTH != 0 {
		perms += "x"
	} else {
		perms += "-"
	}

	return fileType + perms
}

// TestMountWritableFile tests if a mount point is actually writable by creating and removing a test file.
// It generates a random test file name to avoid conflicts and attempts to create and remove the file.
// Returns true if the mount point is writable, false otherwise.
// System mounts like /proc, /sys, /dev, and / are skipped and assumed to be writable.
func TestMountWritableFile(mountPoint string, logger sdslogger.Logger) bool {
	// Skip testing for system mounts that we shouldn't write to
	if strings.HasPrefix(mountPoint, "/proc/") ||
		strings.HasPrefix(mountPoint, "/sys/") ||
		strings.HasPrefix(mountPoint, "/dev/") ||
		mountPoint == "/" {
		logger.Trace("Skipping file writability test for system mount", "mountPoint", mountPoint)
		return true // Assume writable for system mounts
	}

	// Generate a random filename to avoid conflicts
	randomBytes := make([]byte, 8)
	_, err := rand.Read(randomBytes)
	var testFile string
	if err != nil {
		logger.Trace("Failed to generate random bytes for test file", "error", err)
		// Fallback to a simple timestamp-based name
		randomName := fmt.Sprintf(".storage-status-writable-test-%d", time.Now().UnixNano())
		testFile = filepath.Join(mountPoint, randomName)
	} else {
		randomName := fmt.Sprintf(".storage-status-writable-test-%s", hex.EncodeToString(randomBytes))
		testFile = filepath.Join(mountPoint, randomName)
	}
	logger.Trace("Testing file writability for mount point using test file", "mountPoint", mountPoint, "testFile", testFile)

	// Try to create the test file
	file, err := os.Create(testFile)
	if err != nil {
		logger.Trace("Failed to create test file - mount point is NOT writable", "testFile", testFile, "error", err, "mountPoint", mountPoint)
		return false // Cannot create file, not writable
	}
	file.Close()
	logger.Trace("Successfully created test file - mount point is writable", "testFile", testFile, "mountPoint", mountPoint)

	// Try to remove the test file
	err = os.Remove(testFile)
	if err != nil {
		// If we can't remove it, it's still writable (we could create it)
		// but log the cleanup failure
		logger.Trace("Warning: Failed to remove test file - but mount point is still writable", "testFile", testFile, "error", err, "mountPoint", mountPoint)
		return true
	}

	logger.Trace("Successfully removed test file - mount point file writability test completed", "testFile", testFile, "mountPoint", mountPoint)
	return true // Successfully created and removed test file
}

// ReadMountSpace reads free bytes/inodes for a mount point via statfs(2).
// It never writes anything -- this is a plain read of information the
// kernel already tracks, independent of the ext-specific health checks
// elsewhere in this file.
//
// statfs(2) on a hung network or FUSE mount can block indefinitely and
// cannot be cancelled, so the call is made synchronously: the caller decides
// how long to wait for it and how many such calls may be in flight.
func ReadMountSpace(mountPoint string, logger sdslogger.Logger) (cache.MountSpace, error) {
	var buf unix.Statfs_t
	if err := unix.Statfs(mountPoint, &buf); err != nil {
		logger.Trace("statfs failed", "mountPoint", mountPoint, "error", err)
		return cache.MountSpace{}, fmt.Errorf("statfs %q: %w", mountPoint, err)
	}

	space := mountSpaceFromStatfs(&buf)
	logger.Trace("Read mount space", "mountPoint", mountPoint,
		"totalBytes", space.TotalBytes, "freeBytes", space.FreeBytes,
		"totalInodes", space.TotalInodes, "freeInodes", space.FreeInodes)

	return space, nil
}

func mountSpaceFromStatfs(statfs *unix.Statfs_t) cache.MountSpace {
	blockSize := uint64(statfs.Bsize)
	return cache.MountSpace{
		TotalBytes:  statfs.Blocks * blockSize,
		FreeBytes:   statfs.Bavail * blockSize,
		TotalInodes: statfs.Files,
		FreeInodes:  statfs.Ffree,
	}
}

// DiagnoseFilesystemHealth performs comprehensive filesystem diagnostics without creating files.
// It checks filesystem health by examining mount point accessibility, permissions, and filesystem-specific health indicators.
// Returns true if the filesystem is healthy, false otherwise along with a reason for the failure.
// System mounts are skipped and assumed to be healthy.
func DiagnoseFilesystemHealth(mountPoint, device, fsType string, logger sdslogger.Logger) (healthy bool, reason string) {
	logger = logger.With(
		"mountPoint", mountPoint,
		"device", device,
		"fsType", fsType)

	// Skip testing for system mounts that we shouldn't write to
	if strings.HasPrefix(mountPoint, "/proc/") ||
		strings.HasPrefix(mountPoint, "/sys/") ||
		strings.HasPrefix(mountPoint, "/dev/") ||
		mountPoint == "/" {
		logger.Trace("Skipping filesystem health check for system mount", "mountPoint", mountPoint)
		return true, "system mount" // Assume healthy for system mounts
	}

	logger.Trace("Starting filesystem health diagnosis for mount point", "mountPoint", mountPoint)

	// Step 1: Check if mount point exists and is accessible
	var stat unix.Stat_t
	err := unix.Stat(mountPoint, &stat)
	if err != nil {
		logger.Trace("Failed to stat mount point", "mountPoint", mountPoint, "error", err)
		return false, fmt.Sprintf("stat failed: %v", err)
	}

	logger.Trace("Mount point stat info",
		"mode", parseFileMode(stat.Mode),
		"uid", stat.Uid,
		"gid", stat.Gid,
		"size", stat.Size,
		"blocks", stat.Blocks,
		"atime", time.Unix(stat.Atim.Sec, stat.Atim.Nsec), // cspell:disable-line
		"mtime", time.Unix(stat.Mtim.Sec, stat.Mtim.Nsec), // cspell:disable-line
		"ctime", time.Unix(stat.Ctim.Sec, stat.Ctim.Nsec), // cspell:disable-line
		"nlink", stat.Nlink, // cspell:disable-line
		"dev", stat.Dev,
		"ino", stat.Ino,
		"rdev", stat.Rdev) // cspell:disable-line

	// Step 2: Check filesystem mount flags using /proc/mounts
	// NOTE: Removed /proc/mounts check as it causes false negatives due to race conditions
	// between mount event detection and mount point visibility in /proc/mounts.
	// The mount point may be valid and writable but not yet visible in /proc/mounts
	// when the writability test runs immediately after mount event detection.
	// Instead, we rely on the subsequent syscall.Access and file creation tests
	// which are more reliable indicators of actual writability.

	// Step 3: Check if we have write permissions to the mount point
	if err := unix.Access(mountPoint, unix.W_OK); err != nil {
		logger.Trace("No write permission to mount point", "mountPoint", mountPoint, "error", err)
		return false, fmt.Sprintf("no write permission: %v", err)
	}
	logger.Trace("Write permission check passed", "mountPoint", mountPoint)

	// Step 4: Check filesystem type and specific health indicators
	// For ext* filesystems, check for journal issues
	healthy, reason = checkExtFilesystemHealth(mountPoint, logger)
	if !healthy {
		return false, reason
	}

	// NOTE: Removed device-specific health checks (checkDiskHealth, checkFilesystemErrors)
	// as they require device information that was obtained from /proc/mounts parsing.
	// These checks were causing false negatives due to race conditions and are not
	// essential for basic writability determination.

	// Check for errors in ext* filesystems (ext2, ext3, ext4)
	if fsType == "ext2" || fsType == "ext3" || fsType == "ext4" {
		hasErrors, reason, err := checkExtFilesystemErrors(device, fsType, logger)
		if err != nil {
			logger.Error("failed to check ext filesystem errors", sdslogger.Err(err), "fsType", fsType)
		} else if hasErrors {
			return false, reason
		}

		// Advisory-only: logged, not a pass/fail signal (see journalCommitStats).
		if summary, ok := journalCommitStats(device, logger); ok {
			logger.Trace("ext journal commit stats", "device", device, "stats", summary)
		}
	}

	// Check for errors in XFS filesystems
	if fsType == "xfs" {
		hasErrors, reason, err := CheckXfsFilesystemErrors(device, logger)
		if err != nil {
			logger.Error("failed to check xfs filesystem errors", sdslogger.Err(err), "fsType", fsType)
		} else if hasErrors {
			return false, reason
		}
	}

	logger.Trace("Filesystem health check passed", "mountPoint", mountPoint)
	return true, "healthy"
}

// checkExtFilesystemHealth checks for ext* filesystem specific issues using only syscalls
func checkExtFilesystemHealth(mountPoint string, logger sdslogger.Logger) (bool, string) {
	logger.Trace("Checking ext* filesystem health", "mountPoint", mountPoint)

	// For distroless containers, we can't use dumpe2fs, so we'll use alternative methods:
	// 1. Check if we can read the filesystem superblock directly
	// 2. Check for filesystem errors using statfs
	// 3. Check for I/O errors using /proc/diskstats (which we can read)

	// Check filesystem status using statfs (already done in main function, but double-check)
	var statfs unix.Statfs_t
	err := unix.Statfs(mountPoint, &statfs)
	if err != nil {
		logger.Trace("statfs failed", "mountPoint", mountPoint, "error", err)
		return false, fmt.Sprintf("statfs failed: %v", err)
	}

	// Check if filesystem is in a bad state
	flagNames := parseStatfsFlags(statfs.Flags)
	logger.Trace("Filesystem statfs info", "mountPoint", mountPoint, "type", statfs.Type, "flags", flagNames, "blocks", statfs.Blocks, "bfree", statfs.Bfree)

	// Check for read-only filesystem flags
	if statfs.Flags&unix.ST_RDONLY != 0 {
		logger.Trace("Filesystem is read-only according to statfs", "mountPoint", mountPoint)
		return false, "filesystem is read-only (statfs)"
	}

	// Check for other problematic flags
	// ST_NOSUID - no setuid/setgid allowed (usually fine)
	// ST_NODEV - no device files allowed (usually fine)
	// ST_NOEXEC - no execution allowed (usually fine)
	// ST_SYNCHRONOUS - synchronous writes (usually fine)
	// ST_NOATIME - no access time updates (usually fine)
	// ST_NODIRATIME - no directory access time updates (usually fine)

	logger.Trace("ext* filesystem health check passed", "mountPoint", mountPoint)
	return true, "healthy"
}

// TestMountWritable tests if a mount point is writable using a comprehensive three-step approach:
// 1. First try filesystem health diagnosis (detects read-only remounts, journal issues, etc.)
// 2. Then try syscall.Access (fast permission check)
// If these steps don't show any problems returning error. Step 3 is invasive, se we don't use it
// TestMountStatus tests the mount status and returns a MountStatus with detailed reason.
// It performs comprehensive mount point testing including filesystem health checks and disk I/O error detection.
// Returns a MountStatus indicating whether the mount is working correctly along with a reason.
// System mounts are skipped and assumed to be OK.
// diskStats parameter can be nil if disk stats are not available.
func TestMountStatus(podMount *cache.MountPoint, diskStats map[string]*cache.DiskStatsCache, filesystemStats map[string]*cache.FilesystemStats, logger sdslogger.Logger) (cache.MountStatus, error) {
	// Skip testing for system mounts that we shouldn't write to
	if strings.HasPrefix(podMount.MountPoint, "/proc/") ||
		strings.HasPrefix(podMount.MountPoint, "/sys/") ||
		strings.HasPrefix(podMount.MountPoint, "/dev/") ||
		podMount.MountPoint == "/" {
		logger.Trace("Skipping mount status test for system mount", "mountPoint", podMount.MountPoint)
		return cache.NewMountStatusOK(), nil // Assume OK for system mounts
	}

	if diskStats != nil || filesystemStats != nil {
		statsOk, statsReason := checkHealthFromStats(podMount.MountPoint, podMount.Device, diskStats, filesystemStats, logger)
		if !statsOk {
			logger.Debug("Stats check failed", "reason", statsReason)
		}
	}

	logger.Trace("Starting comprehensive mount status test for mount point", "mountPoint", podMount.MountPoint)

	// Step 1: Check if mount options indicate expected writability
	expectedWritable := podMount.HasWritableOption()
	logger.Trace("Mount options analysis", "mountPoint", podMount.MountPoint, "options", podMount.Options, "expectedWritable", expectedWritable)

	// If not expected to be writable, just return OK (read-only mounts are always OK)
	if !expectedWritable {
		logger.Trace("Mount is expected to be read-only, returning OK status", "mountPoint", podMount.MountPoint)
		return cache.NewMountStatusOK(), nil
	}

	// Step 2: Check filesystem health (detects read-only remounts, journal issues, I/O errors)
	// Only check filesystem health for writable mounts
	logger.Trace("Step 2: Checking filesystem health for mount point", "mountPoint", podMount.MountPoint)
	healthy, reason := DiagnoseFilesystemHealth(podMount.MountPoint, podMount.Device, podMount.FSType, logger)
	if !healthy {
		logger.Trace("Filesystem health check failed - mount point is NOT OK", "mountPoint", podMount.MountPoint, "reason", reason)
		return cache.NewMountStatusError(fmt.Sprintf("Filesystem health check failed: %s", reason)), nil
	}
	logger.Trace("Filesystem health check passed", "mountPoint", podMount.MountPoint, "reason", reason)

	// Filesystem health check already includes writability test, so we're done
	logger.Trace("Filesystem health check passed, mount is writable as expected", "mountPoint", podMount.MountPoint)
	return cache.NewMountStatusOK(), nil
}

// checkExtFilesystemErrors checks for errors in ext2/ext3/ext4 filesystems
func checkExtFilesystemErrors(device string, fsType string, logger sdslogger.Logger) (hasErrors bool, reason string, err error) {
	// Force filesystem sync first
	file, err := os.OpenFile(device, os.O_RDONLY|unix.O_DIRECT, 0)
	if err != nil {
		return false, "", fmt.Errorf("opening device: %w", err)
	}
	defer file.Close()

	// Read superblock
	superblock := make([]byte, 1024)
	n, err := file.ReadAt(superblock, 1024)
	if err != nil {
		return false, "", fmt.Errorf("reading superblock: %w", err)
	}
	superblock = superblock[:n]
	logger.Trace("Superblock raw", "len", n, "superblock", fmt.Sprintf("%x", superblock))

	const extMagic = 0xEF53 // Same magic number for ext2, ext3, and ext4

	// Check magic number
	if len(superblock) < 58 {
		return false, "", fmt.Errorf("superblock too small for magic number: got %d bytes, need at least 58", len(superblock))
	}
	magic := binary.LittleEndian.Uint16(superblock[56:58])
	if magic != extMagic {
		return false, "", fmt.Errorf("not ext filesystem: magic is 0x%04x but 0x%04x expected", magic, extMagic)
	}

	// Check state (bytes 58-60) - the state field is right after the magic number
	if len(superblock) < 60 {
		return false, "", fmt.Errorf("superblock too small for state field: got %d bytes, need at least 60", len(superblock))
	}
	state := binary.LittleEndian.Uint16(superblock[58:60])
	logger.Trace("Read ext superblock", "fsType", fsType, "state", state)

	// Trace superblock structure to analyze field offsets
	logger.Trace("Superblock analysis", "fsType", fsType,
		"magic", fmt.Sprintf("0x%04x", magic),
		"state", fmt.Sprintf("0x%04x", state),
		"state_flags", map[string]bool{
			"VALID_FS":         state&0x01 != 0,
			"ERROR_FS":         state&0x02 != 0,
			"ORPHAN_FS":        state&0x04 != 0,
			"UNCLEAN_SHUTDOWN": state&0x1000 != 0,
		},
		"inode_count", safeReadUint32(superblock, 0),
		"block_count", safeReadUint32(superblock, 4),
		"free_blocks", safeReadUint32(superblock, 12),
		"free_inodes", safeReadUint32(superblock, 16),
		"first_data_block", safeReadUint32(superblock, 20),
		"log_block_size", safeReadUint8(superblock, 24),
		"log_frag_size", safeReadUint8(superblock, 25),
		"blocks_per_group", safeReadUint32(superblock, 32),
		"frags_per_group", safeReadUint32(superblock, 36),
		"inodes_per_group", safeReadUint32(superblock, 40),
		"mtime", safeReadUint32(superblock, 44),
		"wtime", safeReadUint32(superblock, 48), // cspell: ignore wtime
		"mnt_count", safeReadUint16(superblock, 20),
		"max_mnt_count", safeReadUint16(superblock, 22),
		"ext4_error_count", safeReadUint32(superblock, 404),
	)

	// Check state flags first (more reliable than error count offset)
	// State flags are consistent across ext2/ext3/ext4:
	// 0x0001 (EXT2_VALID_FS): Filesystem is clean
	// 0x0002 (EXT2_ERROR_FS): Filesystem has errors
	// 0x0004 (EXT2_ORPHAN_FS): Orphan inodes are being recovered (normal recovery process)
	// 0x1000 (EXT4_UNCLEAN_SHUTDOWN): Filesystem was not cleanly unmounted (not necessarily an error)
	// Only ERROR_FS (0x02) indicates actual filesystem errors
	if state&0x02 != 0 {
		reason := fmt.Sprintf("Filesystem has errors detected via state flags (state=0x%04x)", state)
		logger.Debug("Filesystem has errors detected via state flags", "fsType", fsType, "state", state)
		return true, reason, nil // Filesystem has errors
	}

	if fsType == "ext4" && len(superblock) >= 408 {
		errorCount := binary.LittleEndian.Uint32(superblock[404:408])
		logger.Trace("Error count", "fsType", fsType, "errorCount", errorCount)

		if errorCount > 0 {
			reason := fmt.Sprintf("Filesystem has %d errors recorded in superblock", errorCount)
			return true, reason, nil // Filesystem has errors
		}
	}

	return false, "", nil // No errors detected
}

// cspell:ignore jbd

var (
	jbd2TransactionCountRegex = regexp.MustCompile(`^(\d+) transactions`)
	jbd2CommitTimeRegex       = regexp.MustCompile(`([\d.]+)(us|ms|s) average transaction commit time`)
)

// journalCommitStats reads /proc/fs/jbd2/<device>-*/info for the ext journal
// backing device and returns a short diagnostic summary (transaction count,
// average commit time) if available.
//
// This is advisory only: it is not folded into checkExtFilesystemErrors'
// healthy/unhealthy verdict because there is no principled baseline for "the
// journal commit time is too high" -- a DRBD- or NFS-backed ext4 filesystem
// can have a much higher, still perfectly healthy, commit time than a local
// NVMe one. Surfacing the numbers in the condition message lets an operator
// judge a specific device against its own history instead of a fixed
// threshold guessed here.
func journalCommitStats(device string, logger sdslogger.Logger) (summary string, ok bool) {
	base := filepath.Base(device)
	matches, err := filepath.Glob(fmt.Sprintf("/proc/fs/jbd2/%s-*/info", base))
	if err != nil || len(matches) == 0 {
		logger.Trace("No jbd2 journal info found", "device", device, "error", err)
		return "", false
	}

	data, err := os.ReadFile(matches[0])
	if err != nil {
		logger.Trace("Failed to read jbd2 journal info", "path", matches[0], "error", err)
		return "", false
	}

	transactionCount, commitTime, ok := parseJournalCommitStats(data)
	if !ok {
		logger.Trace("jbd2 journal info present but unparsed", "path", matches[0])
		return "", false
	}

	logger.Trace("Journal commit stats", "path", matches[0], "transactions", transactionCount, "avgCommitTime", commitTime)
	return fmt.Sprintf("transactions=%s avgCommitTime=%s", transactionCount, commitTime), true
}

// parseJournalCommitStats extracts the transaction count and average commit
// time from the contents of a /proc/fs/jbd2/<device>-*/info file.
func parseJournalCommitStats(data []byte) (transactionCount, commitTime string, ok bool) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if m := jbd2TransactionCountRegex.FindStringSubmatch(line); m != nil {
			transactionCount = m[1]
		}
		if m := jbd2CommitTimeRegex.FindStringSubmatch(line); m != nil {
			commitTime = m[1] + m[2]
		}
	}

	return transactionCount, commitTime, transactionCount != "" || commitTime != ""
}

// CheckXfsFilesystemErrors checks for errors in XFS filesystems
func CheckXfsFilesystemErrors(device string, logger sdslogger.Logger) (hasErrors bool, reason string, err error) {
	file, err := os.OpenFile(device, os.O_RDONLY|unix.O_DIRECT, 0)
	if err != nil {
		return false, "", fmt.Errorf("opening device: %w", err)
	}
	defer file.Close()

	// Read XFS superblock (located at sector 0, 512 bytes)
	superblock := make([]byte, 512)
	n, err := file.ReadAt(superblock, 0)
	if err != nil {
		return false, "", fmt.Errorf("reading superblock: %w", err)
	}
	superblock = superblock[:n]
	logger.Trace("Superblock raw", "fsType", "xfs", "len", n, "superblock", fmt.Sprintf("%x", superblock))

	// cspell:words INPROGRESS XFSB dirblklog fdblocks frextents gquotino ifree incompat inoalignmt logsectlog logsectsize logsunit pquotino qflags spino uquotino

	// XFS magic number is "XFSB" (0x42534658 in little-endian)
	const xfsMagic = 0x42534658

	// Check magic number (bytes 0-4)
	if len(superblock) < 4 {
		return false, "", fmt.Errorf("superblock too small for magic number: got %d bytes, need at least 4", len(superblock))
	}
	magic := binary.LittleEndian.Uint32(superblock[0:4])
	if magic != xfsMagic {
		return false, "", fmt.Errorf("not XFS filesystem: magic is 0x%08x but 0x%08x expected", magic, xfsMagic)
	}

	// Check filesystem state (byte 4)
	if len(superblock) < 5 {
		return false, "", fmt.Errorf("superblock too small for state field: got %d bytes, need at least 5", len(superblock))
	}
	state := superblock[4]
	logger.Trace("Read XFS superblock", "fsType", "xfs", "state", state)

	// Trace superblock structure to analyze field offsets
	logger.Trace("XFS Superblock analysis", "fsType", "xfs",
		"magic", fmt.Sprintf("0x%08x", magic),
		"state", fmt.Sprintf("0x%02x", state),
		"state_flags", map[string]bool{
			"UNKNOWN": state&0x01 != 0, // XFS_SB_UNKNOWN
			"V2":      state&0x02 != 0, // XFS_SB_VERSION_2
			"V3":      state&0x04 != 0, // XFS_SB_VERSION_3
			"V4":      state&0x08 != 0, // XFS_SB_VERSION_4
			"V5":      state&0x10 != 0, // XFS_SB_VERSION_5
		},
		"block_size", safeReadUint32(superblock, 4),
		"data_blocks", safeReadUint64(superblock, 8),
		"real_time_blocks", safeReadUint64(superblock, 16),
		"real_time_extents", safeReadUint64(superblock, 24),
		"uuid", fmt.Sprintf("%x", superblock[32:48]),
		"log_start", safeReadUint64(superblock, 48),
		"root_inode", safeReadUint64(superblock, 56),
		"real_time_bitmap", safeReadUint64(superblock, 64),
		"real_time_summary", safeReadUint64(superblock, 72),
		"real_time_extent_bitmap", safeReadUint64(superblock, 80),
		"next_unlinked", safeReadUint32(superblock, 88),
		"uuid_hash", safeReadUint32(superblock, 92),
		"chunk_size", safeReadUint32(superblock, 96),
		"block_log", safeReadUint8(superblock, 100),
		"sector_log", safeReadUint8(superblock, 101),
		"inode_log", safeReadUint8(superblock, 102),
		"inode_blocks_log", safeReadUint8(superblock, 103),
		"ag_blocks_log", safeReadUint8(superblock, 104),
		"realtime_extents_log", safeReadUint8(superblock, 105),
		"in_progress", safeReadUint8(superblock, 106),
		"imax_pct", safeReadUint8(superblock, 107),
		"icount", safeReadUint64(superblock, 108),
		"ifree", safeReadUint64(superblock, 116),
		"fdblocks", safeReadUint64(superblock, 124),
		"frextents", safeReadUint64(superblock, 132),
		"uquotino", safeReadUint64(superblock, 140),
		"gquotino", safeReadUint64(superblock, 148),
		"qflags", safeReadUint16(superblock, 156),
		"flags", safeReadUint8(superblock, 158),
		"shared_vn", safeReadUint8(superblock, 159),
		"inoalignmt", safeReadUint32(superblock, 160),
		"unit", safeReadUint32(superblock, 164),
		"width", safeReadUint32(superblock, 168),
		"dirblklog", safeReadUint8(superblock, 172),
		"logsectlog", safeReadUint8(superblock, 173),
		"logsectsize", safeReadUint16(superblock, 174),
		"logsunit", safeReadUint32(superblock, 176),
		"features2", safeReadUint32(superblock, 180),
		"bad_features2", safeReadUint32(superblock, 184),
		"features_compat", safeReadUint32(superblock, 188),
		"features_ro_compat", safeReadUint32(superblock, 192),
		"features_incompat", safeReadUint32(superblock, 196),
		"features_log_incompat", safeReadUint32(superblock, 200),
		"crc", safeReadUint32(superblock, 204),
		"spino_align", safeReadUint32(superblock, 208),
		"pquotino", safeReadUint64(superblock, 212),
		"lsn", safeReadUint64(superblock, 220),
		"meta_uuid", fmt.Sprintf("%x", superblock[228:244]),
	)

	// XFS doesn't have a simple error flag like ext filesystems.
	// We check for basic consistency and accessibility instead.

	// Check if filesystem is in progress (being mounted/unmounted)
	if state&0x80 != 0 { // XFS_SB_INPROGRESS
		reason := "XFS filesystem is in progress (mounting/unmounting)"
		logger.Debug("XFS filesystem is in progress", "state", state)
		return true, reason, nil
	}

	// Check for basic consistency - ensure we have valid block size
	blockSizeRaw := safeReadUint32(superblock, 4)
	if blockSizeRaw == "N/A" {
		reason := "XFS filesystem superblock too small to read block size"
		logger.Debug("XFS filesystem superblock too small to read block size")
		return true, reason, nil
	}
	blockSize := blockSizeRaw.(uint32)
	if blockSize == 0 || blockSize > 65536 {
		reason := fmt.Sprintf("XFS filesystem has invalid block size: %d", blockSize)
		logger.Debug("XFS filesystem has invalid block size", "blockSize", blockSize)
		return true, reason, nil
	}

	// Check for valid data blocks count
	dataBlocksRaw := safeReadUint64(superblock, 8)
	if dataBlocksRaw == "N/A" {
		reason := "XFS filesystem superblock too small to read data blocks"
		logger.Debug("XFS filesystem superblock too small to read data blocks")
		return true, reason, nil
	}
	dataBlocks := dataBlocksRaw.(uint64)
	if dataBlocks == 0 {
		reason := "XFS filesystem has zero data blocks"
		logger.Debug("XFS filesystem has zero data blocks")
		return true, reason, nil
	}

	// Check for valid inode count
	icountRaw := safeReadUint64(superblock, 108)
	ifreeRaw := safeReadUint64(superblock, 116)
	if icountRaw == "N/A" || ifreeRaw == "N/A" {
		reason := "XFS filesystem superblock too small to read inode counts"
		logger.Debug("XFS filesystem superblock too small to read inode counts")
		return true, reason, nil
	}
	icount := icountRaw.(uint64)
	ifree := ifreeRaw.(uint64)
	if icount > 0 && ifree > icount {
		reason := fmt.Sprintf("XFS filesystem has more free inodes (%d) than total inodes (%d)", ifree, icount)
		logger.Debug("XFS filesystem has invalid inode counts", "icount", icount, "ifree", ifree)
		return true, reason, nil
	}

	logger.Trace("XFS filesystem health check passed")
	return false, "", nil // No errors detected
}

// parseStatfsFlags converts statfs flags to human-readable names
func parseStatfsFlags(flags int64) []string {
	var flagNames []string
	var knownFlags int64

	// Common statfs flags (only include those that exist in golang.org/x/sys/unix)
	flagMap := map[int64]string{
		unix.ST_RDONLY:      "RDONLY",      // Read-only filesystem
		unix.ST_NOSUID:      "NOSUID",      // No setuid/setgid allowed
		unix.ST_NODEV:       "NODEV",       // No device files allowed
		unix.ST_NOEXEC:      "NOEXEC",      // No execution allowed
		unix.ST_SYNCHRONOUS: "SYNCHRONOUS", // Synchronous writes
		unix.ST_MANDLOCK:    "MANDLOCK",    // Mandatory locking // cspell:disable-line
		unix.ST_NOATIME:     "NOATIME",     // No access time updates
		unix.ST_NODIRATIME:  "NODIRATIME",  // No directory access time updates
		unix.ST_RELATIME:    "RELATIME",    // Relative access time updates
		0x20:                "VALID",       // f_flags field is valid and contains meaningful information
	}

	// Check each known flag
	for flag, name := range flagMap {
		if flags&flag != 0 {
			flagNames = append(flagNames, name)
			knownFlags |= flag
		}
	}

	// Check for unknown flags
	unknownFlags := flags &^ knownFlags
	if unknownFlags != 0 {
		flagNames = append(flagNames, fmt.Sprintf("UNKNOWN(0x%x)", unknownFlags))
	}

	// If no flags are set, return "NONE"
	if len(flagNames) == 0 {
		flagNames = append(flagNames, "NONE")
	}

	return flagNames
}

// checkHealthFromStats checks for I/O errors using cached disk stats or filesystem stats
func checkHealthFromStats(mountPoint, device string, diskStats map[string]*cache.DiskStatsCache, filesystemStats map[string]*cache.FilesystemStats, logger sdslogger.Logger) (healthy bool, reason string) {
	logger.Trace("Checking health for device", "device", device, "mountPoint", mountPoint)

	// First try disk stats for block devices
	for deviceName, stats := range diskStats {
		// Check if the device path contains the device name or vice versa
		if strings.Contains(device, deviceName) || strings.Contains(deviceName, device) {
			if stats.HasErrors() {
				logger.Trace("Device I/O errors", "deviceName", deviceName,
					"error", stats.GetErrorReason())
				return false, stats.GetErrorReason()
			}
			logger.Trace("No I/O errors found for device", "device", deviceName)
			return true, "healthy"
		}
	}

	// If no disk stats found, try filesystem stats (for NFS, CephFS, etc.)
	for fsMountPoint, stats := range filesystemStats {
		if fsMountPoint == mountPoint && stats != nil {
			if stats.HasErrors() {
				logger.Trace("Filesystem errors detected", "mountPoint", fsMountPoint,
					"error", stats.GetErrorReason())
				return false, stats.GetErrorReason()
			}
			logger.Trace("No filesystem errors found", "mountPoint", fsMountPoint)
			return true, "healthy"
		}
	}

	logger.Trace("No stats found for mount point or device", "device", device, "mountPoint", mountPoint)
	return true, "no stats available"
}

// Helper functions for safe superblock field reading
func safeReadUint32(data []byte, offset int) any {
	if len(data) < offset+4 {
		return "N/A"
	}
	return binary.LittleEndian.Uint32(data[offset : offset+4])
}

func safeReadUint16(data []byte, offset int) any {
	if len(data) < offset+2 {
		return "N/A"
	}
	return binary.LittleEndian.Uint16(data[offset : offset+2])
}

func safeReadUint8(data []byte, offset int) any {
	if len(data) < offset+1 {
		return "N/A"
	}
	return data[offset]
}

func safeReadUint64(data []byte, offset int) any {
	if len(data) < offset+8 {
		return "N/A"
	}
	return binary.LittleEndian.Uint64(data[offset : offset+8])
}
