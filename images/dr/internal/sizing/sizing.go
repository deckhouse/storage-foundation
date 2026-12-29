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

package sizing

const (
	SectorSize   = 512
	ChunkSectors = 8
	// maxPeers is the number of bitmap slots in the DRBD metadata.
	maxPeers = 1
)

// MetadataSizeBytes is the size of the external DRBD metadata.
func MetadataSizeBytes(dataBytes int64) int64 {
	sectors := uint64(dataBytes) / SectorSize
	bits := align(align(sectors, 8)/8, 64)
	bitmap := align(bits/8*maxPeers, 4096) / SectorSize
	const superblock, activityLog = 8, 64
	// DRBD refuses an external metadata device below 1 MiB.
	return int64(max(bitmap+superblock+activityLog, 2048) * SectorSize)
}

// SnapshotSizeBytes is the least size of the snapshot claim for a target claim.
func SnapshotSizeBytes(dataBytes int64) int64 {
	data := uint64(dataBytes) / SectorSize
	meta := uint64(MetadataSizeBytes(dataBytes)) / SectorSize
	return int64((CowSectors(data) + CowSectors(meta)) * SectorSize)
}

// CowSectors is the size of a store that holds every chunk of the origin.
func CowSectors(originSectors uint64) uint64 {
	chunks := (originSectors + ChunkSectors - 1) / ChunkSectors
	metaChunks := chunks/256 + 2
	return (chunks + metaChunks) * ChunkSectors
}

func align(x, a uint64) uint64 { return (x + a - 1) &^ (a - 1) }
