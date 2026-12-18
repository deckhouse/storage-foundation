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

// Package mountinfo reads the agent's mount table from /proc/self/mountinfo.
//
// The agent sees the host's pod volume mounts because the host's
// /var/lib/kubelet is mounted into its container with HostToContainer
// propagation: mounts and unmounts kubelet and CSI drivers make there show
// up in the agent's own mount namespace, so no namespace switch or external
// mount binary is needed.
package mountinfo

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/deckhouse/sds-common-lib/fs"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

// deletedSuffix is what the kernel appends to the mount point (as the
// escaped `\040(deleted)`) when the host path was removed under the mount.
const deletedSuffix = " (deleted)"

// Path is the mount table of the reading process's mount namespace.
const Path = "/proc/self/mountinfo"

// Reader returns the current mount table.
type Reader interface {
	GetMountPoints() ([]cache.MountPoint, error)
}

// SourceResolver turns a mount source into the device path to report.
type SourceResolver func(source string) string

type reader struct {
	fsys    fs.OS
	resolve SourceResolver
}

// NewReader returns a Reader that parses Path through fsys and passes
// every source through resolve (nil keeps sources as the kernel shows them).
func NewReader(fsys fs.OS, resolve SourceResolver) Reader {
	return &reader{fsys: fsys, resolve: resolve}
}

func (r *reader) GetMountPoints() ([]cache.MountPoint, error) {
	f, err := r.fsys.Open(Path)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", Path, err)
	}
	defer f.Close()

	mountPoints, err := Parse(f, r.resolve)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", Path, err)
	}
	return mountPoints, nil
}

// Parse reads mountinfo lines (see proc_pid_mountinfo(5)) and converts each
// to a MountPoint the way mount(8) lists it: Device is the mount source,
// Options are the per-mount options merged with the superblock options
// (see mergeOptions). Lines that do not follow the format are skipped.
func Parse(r io.Reader, resolve SourceResolver) ([]cache.MountPoint, error) {
	var mountPoints []cache.MountPoint

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		mp, ok := parseLine(scanner.Text())
		if !ok {
			continue
		}
		if resolve != nil {
			mp.Device = resolve(mp.Device)
		}
		mountPoints = append(mountPoints, mp)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return mountPoints, nil
}

// parseLine parses one line:
//
//	36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue
//	(1)(2)(3)   (4)   (5)      (6)      (7)   (8) (9)   (10)         (11)
//
// Field 7 is zero or more optional fields terminated by the "-" separator.
func parseLine(line string) (cache.MountPoint, bool) {
	fields := strings.Split(line, " ")
	sep := slices.Index(fields, "-")
	if sep < 6 || len(fields) < sep+4 {
		return cache.MountPoint{}, false
	}

	mountPoint := strings.TrimSuffix(unescape(fields[4]), deletedSuffix)
	fsType := unescape(fields[sep+1])
	if mountPoint == "" || fsType == "" {
		return cache.MountPoint{}, false
	}

	mountID, err := strconv.Atoi(fields[0])
	if err != nil {
		return cache.MountPoint{}, false
	}

	return cache.MountPoint{
		MountID:    mountID,
		Device:     unescape(fields[sep+2]),
		MountPoint: mountPoint,
		FSType:     fsType,
		Options:    mergeOptions(fields[5], fields[sep+3]),
	}, true
}

// mergeOptions combines per-mount (VFS) options with superblock options the
// way libmount does for mount(8) output: one leading "ro" or "rw" -- "ro" if
// either side is read-only, so a filesystem the kernel switched to
// read-only after an error (errors=remount-ro) is reported as "ro" even
// though the mount itself is still "rw" -- followed by the remaining VFS
// options and then the remaining superblock options.
func mergeOptions(vfs, super string) []string {
	if vfs == super {
		return splitOptions(vfs)
	}

	readOnly := false
	rest := make([]string, 0, 8)
	for _, o := range append(splitOptions(vfs), splitOptions(super)...) {
		switch o {
		case "ro":
			readOnly = true
		case "rw":
		default:
			rest = append(rest, o)
		}
	}

	mode := "rw"
	if readOnly {
		mode = "ro"
	}
	return append([]string{mode}, rest...)
}

func splitOptions(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	for i := range parts {
		parts[i] = unescape(parts[i])
	}
	return parts
}

// unescape decodes the \ooo octal escapes the kernel uses for space, tab,
// newline and backslash in mountinfo fields.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool {
	return c >= '0' && c <= '7'
}

// CanonicalSource resolves an absolute mount source the way mount(8) prints
// it: symlinks are followed (a driver mounting /dev/disk/by-id/... is
// reported as the /dev/sdX it points to) and a device-mapper node /dev/dm-N
// becomes /dev/mapper/<name> when that link exists. Other sources (pseudo
// filesystems, "server:/export" network shares) and paths that do not
// resolve are returned unchanged. Loop devices stay /dev/loopN rather than
// being replaced by their backing file, so they keep matching
// /proc/diskstats and udev data.
func CanonicalSource(source string) string {
	return canonicalSource(source, filepath.EvalSymlinks, dmName, exists)
}

func canonicalSource(
	source string,
	evalSymlinks func(string) (string, error),
	dmName func(dev string) (string, error),
	exists func(path string) bool,
) string {
	if !strings.HasPrefix(source, "/") {
		return source
	}

	resolved, err := evalSymlinks(source)
	if err != nil {
		return source
	}

	if dev, ok := strings.CutPrefix(resolved, "/dev/"); ok && strings.HasPrefix(dev, "dm-") && !strings.Contains(dev, "/") {
		if name, err := dmName(dev); err == nil && name != "" {
			if mapper := "/dev/mapper/" + name; exists(mapper) {
				return mapper
			}
		}
	}
	return resolved
}

func dmName(dev string) (string, error) {
	data, err := os.ReadFile(filepath.Join("/sys/block", dev, "dm", "name"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
