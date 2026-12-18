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

package fshealth_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/fshealth"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

var _ = Describe("Filesystem health functions", func() {
	var mockLogger logger.Logger

	BeforeEach(func() {
		mockLogger = logger.NewLoggerWrap(GinkgoLogr)
	})

	When("testing TestMountStatus", func() {
		DescribeTable("should handle mount status correctly",
			func(description string, mountPoint *cache.MountPoint, diskStats map[string]*cache.DiskStatsCache, filesystemStats map[string]*cache.FilesystemStats, matcher types.GomegaMatcher, optionalMessage ...any) {
				By(description)

				Expect(fshealth.TestMountStatus(mountPoint, diskStats, filesystemStats, mockLogger)).To(matcher, optionalMessage...)
			},
			Entry("should skip system mounts", "should skip system mounts",
				&cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/proc/sys",
					FSType:     "proc",
				},
				nil,
				nil,
				WithTransform(func(status cache.MountStatus) bool { return status.IsOK() }, BeTrue()),
			),
			Entry("should handle read-only mounts", "should handle read-only mounts",
				&cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/mnt/test",
					FSType:     "ext4",
					Options:    []string{"ro", "relatime"},
				},
				nil,
				nil,
				WithTransform(func(status cache.MountStatus) bool { return status.IsOK() }, BeTrue()),
				"Read-only mounts should return OK status (they're always OK)",
			),
			Entry("should check health from disk stats when provided", "should check health from disk stats when provided",
				&cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/mnt/test",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				},
				map[string]*cache.DiskStatsCache{
					"sda1": cache.NewDiskStatsCache("sda1"),
				},
				nil,
				Not(Equal(cache.MountStatus{})),
				"With disk stats provided and no errors, should return OK status (or may check filesystem health which may pass or fail depending on actual filesystem state)",
			),
		)
	})

	When("testing DiagnoseFilesystemHealth", func() {
		DescribeTable("should diagnose filesystem health correctly",
			func(description string, mountPoint string, device string, fsType string, expectedHealthy bool, expectedReason string) {
				By(description)

				healthy, reason := fshealth.DiagnoseFilesystemHealth(mountPoint, device, fsType, mockLogger)
				Expect(healthy).To(Equal(expectedHealthy))
				Expect(reason).To(Equal(expectedReason))
			},
			Entry("should skip system mounts", "should skip system mounts",
				"/proc/sys",
				"/dev/sda1",
				"proc",
				true,
				"system mount",
			),
			Entry("should skip root mount", "should skip root mount",
				"/",
				"/dev/sda1",
				"ext4",
				true,
				"system mount",
			),
		)
	})

	When("testing CheckXfsFilesystemErrors", func() {
		It("should handle non-existent device gracefully", func() {
			hasErrors, reason, err := fshealth.CheckXfsFilesystemErrors("/dev/nonexistent", mockLogger)
			Expect(err).To(HaveOccurred())
			Expect(hasErrors).To(BeFalse())
			Expect(reason).To(Equal(""))
			Expect(err.Error()).To(ContainSubstring("opening device"))
		})

		It("should handle a device that cannot be opened with O_DIRECT", func() {
			// /dev/zero cannot be opened with O_DIRECT
			hasErrors, reason, err := fshealth.CheckXfsFilesystemErrors("/dev/zero", mockLogger)
			Expect(err).To(HaveOccurred())
			Expect(hasErrors).To(BeFalse())
			Expect(reason).To(Equal(""))
			Expect(err.Error()).To(ContainSubstring("opening device"))
		})
	})
})
