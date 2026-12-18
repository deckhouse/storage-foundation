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

package cache

// MountSpace is a snapshot of a mount point's free capacity, read via
// statfs(2). It carries both blocks and inodes: a filesystem can run out of
// either independently (many small files exhaust inodes long before they
// exhaust blocks), and reporting only bytes would miss that case entirely.
type MountSpace struct {
	// TotalBytes and FreeBytes come from statfs(2)'s Blocks/Bavail, scaled by
	// the block size (Bsize). Bavail (not Bfree) is used for FreeBytes --
	// it excludes the blocks the filesystem reserves for root, which matches
	// what an ordinary workload can actually still write, the same number
	// `df` reports.
	TotalBytes uint64
	FreeBytes  uint64

	// TotalInodes and FreeInodes come from statfs(2)'s Files/Ffree. Some
	// filesystem types (e.g. some NFS/FUSE backends) report 0 for both,
	// meaning inode exhaustion is meaningless to check for that mount --
	// callers must treat TotalInodes == 0 as "not applicable", not as
	// "0 free".
	TotalInodes uint64
	FreeInodes  uint64
}

// FreePercent returns the fraction of free bytes as a percentage in
// [0, 100]. Returns 100 for a zero-sized filesystem (nothing to fill).
func (s MountSpace) FreePercent() float64 {
	if s.TotalBytes == 0 {
		return 100
	}
	return float64(s.FreeBytes) / float64(s.TotalBytes) * 100
}

// FreeInodePercent returns the fraction of free inodes as a percentage in
// [0, 100]. Returns 100 when the filesystem doesn't report inode counts.
func (s MountSpace) FreeInodePercent() float64 {
	if s.TotalInodes == 0 {
		return 100
	}
	return float64(s.FreeInodes) / float64(s.TotalInodes) * 100
}
