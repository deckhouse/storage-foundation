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

// Tests for cache methods and operations
package cache_test

import (
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"

	"github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

func makeUdevData(deviceID cache.DeviceID, devname string, devlinks []string) cache.UdevData {
	properties := map[string]string{
		"MAJOR": strconv.Itoa(deviceID.Major),
		"MINOR": strconv.Itoa(deviceID.Minor),
	}
	if devname != "" {
		properties["DEVNAME"] = devname
	}
	return cache.UdevData{
		DeviceID:   deviceID,
		Properties: properties,
		Devlinks:   devlinks,
	}
}

func makeUdevDataMap(udevDataList ...cache.UdevData) map[cache.DeviceID]cache.UdevData {
	result := make(map[cache.DeviceID]cache.UdevData)
	for _, udevData := range udevDataList {
		result[udevData.DeviceID] = udevData
	}
	return result
}

var _ = Describe("Cache methods with 0% coverage", func() {
	var c *cache.Cache

	BeforeEach(func() {
		c = cache.New()
	})

	When("cache is empty", func() {
		It("GetMountStatuses should return empty map", func() {
			Expect(c.GetMountStatuses()).To(BeEmpty())
		})

		It("GetAllDiskStats should return empty map", func() {
			Expect(c.GetAllDiskStats()).To(BeEmpty())
		})

		It("GetAllFilesystemStats should return empty map", func() {
			Expect(c.GetAllFilesystemStats()).To(BeEmpty())
		})

		It("GetDiskStats should return error for non-existent device", func() {
			Expect(c.GetDiskStats("nonexistent")).Error().To(HaveOccurred())
		})

		It("GetFilesystemStats should return error for non-existent mount point", func() {
			Expect(c.GetFilesystemStats("/mnt/nonexistent")).Error().To(HaveOccurred())
		})

		It("FindMountPointsByDevice should return empty slice", func() {
			Expect(c.FindMountPointsByDevice("/dev/sda1")).To(BeEmpty())
		})

		It("FindMountPointsByDeviceName should return empty slice", func() {
			Expect(c.FindMountPointsByDeviceName("sda1")).To(BeEmpty())
		})

		It("FindMountPointsForDRBDResource should return empty slice for nil DRBD resource", func() {
			Expect(c.FindMountPointsForDRBDResource(nil)).To(BeEmpty())
		})
	})

	When("mount statuses are set", func() {
		BeforeEach(func() {
			c.SetMountStatus("/mnt/test1", cache.NewMountStatusOK())
			c.SetMountStatus("/mnt/test2", cache.NewMountStatusError("test error"))
		})

		It("GetMountStatuses should return all mount statuses", func() {
			Expect(c.GetMountStatuses()).To(MatchAllKeys(Keys{
				"/mnt/test1": MatchFields(IgnoreExtras, Fields{
					"OK": BeTrue(),
				}),
				"/mnt/test2": MatchFields(IgnoreExtras, Fields{
					"OK":     BeFalse(),
					"Reason": Equal("test error"),
				}),
			}))
		})

		It("GetMountStatuses should return a copy that doesn't affect internal state", func() {
			statuses := c.GetMountStatuses()
			delete(statuses, "/mnt/test1")

			// Internal state should not be affected
			statuses2 := c.GetMountStatuses()
			Expect(statuses2).To(HaveKey("/mnt/test1"))
		})
	})

	When("testing mount points", func() {
		var mountPoints []cache.MountPoint

		JustBeforeEach(func() {
			c.ReplaceAllMountPoints(mountPoints)
		})

		When("mount points with sda1 and sdb1 are set up", func() {
			BeforeEach(func() {
				mountPoints = []cache.MountPoint{
					{
						Device:     "/dev/sda1",
						MountPoint: "/mnt/sda1-1",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
					{
						Device:     "/dev/sda1",
						MountPoint: "/mnt/sda1-2",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
					{
						Device:     "/dev/sdb1",
						MountPoint: "/mnt/sdb1",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
				}
			})

			It("FindMountPointsByDevice should find mount points by device", func() {
				Expect(c.FindMountPointsByDevice("/dev/sda1")).To(SatisfyAll(
					HaveLen(2),
					ContainElement(HaveField("Device", Equal("/dev/sda1"))),
				))
			})

			It("FindMountPointsByDeviceName should find mount points by direct device name match", func() {
				Expect(c.FindMountPointsByDeviceName("sda1")).To(SatisfyAll(
					HaveLen(2),
					ContainElement(HaveField("Device", Equal("/dev/sda1"))),
				))
			})
		})

		When("DRBD mount points are set up", func() {
			BeforeEach(func() {
				mountPoints = []cache.MountPoint{
					{
						Device:     "/dev/drbd0",
						MountPoint: "/mnt/drbd0",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
					{
						Device:     "/dev/drbd1",
						MountPoint: "/mnt/drbd1",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
					{
						Device:     "/dev/sda1",
						MountPoint: "/mnt/local",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
				}
			})

			It("FindMountPointsForDRBDResource should find mount points for DRBD resource", func() {
				drbdResource := &drbdutils.Resource{
					Name: "test-resource",
					Devices: []drbdutils.Device{
						{Minor: 0},
					},
				}

				Expect(c.FindMountPointsForDRBDResource(drbdResource)).To(SatisfyAll(
					HaveLen(1),
					ContainElement(SatisfyAll(
						HaveField("Device", Equal("/dev/drbd0")),
						HaveField("MountPoint", Equal("/mnt/drbd0")),
					)),
				))
			})
		})

		When("multiple mount points for same DRBD minor are set up", func() {
			BeforeEach(func() {
				mountPoints = []cache.MountPoint{
					{
						Device:     "/dev/drbd0",
						MountPoint: "/mnt/drbd0-1",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
					{
						Device:     "/dev/drbd0",
						MountPoint: "/mnt/drbd0-2",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
				}
			})

			It("FindMountPointsForDRBDResource should find multiple mount points for same DRBD minor", func() {
				drbdResource := &drbdutils.Resource{
					Name: "test-resource",
					Devices: []drbdutils.Device{
						{Minor: 0},
					},
				}

				Expect(c.FindMountPointsForDRBDResource(drbdResource)).To(SatisfyAll(
					HaveLen(2),
					ContainElement(HaveField("Device", Equal("/dev/drbd0"))),
				))
			})
		})

		When("non-DRBD mount points are set up", func() {
			BeforeEach(func() {
				mountPoints = []cache.MountPoint{
					{
						Device:     "/dev/sda1",
						MountPoint: "/mnt/local",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
				}
			})

			It("FindMountPointsForDRBDResource should return empty slice when no matching DRBD mount points", func() {
				drbdResource := &drbdutils.Resource{
					Name: "test-resource",
					Devices: []drbdutils.Device{
						{Minor: 0},
					},
				}

				Expect(c.FindMountPointsForDRBDResource(drbdResource)).To(BeEmpty())
			})

			It("FindMountPointsByDevice should return empty slice when device not found", func() {
				Expect(c.FindMountPointsByDevice("/dev/nonexistent")).To(BeEmpty())
			})
		})

		When("mount points with devlinks but no udev data are set up", func() {
			BeforeEach(func() {
				mountPoints = []cache.MountPoint{
					{
						Device:     "/dev/disk/by-uuid/test-uuid",
						MountPoint: "/mnt/by-uuid",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
				}
			})

			It("FindMountPointsByDeviceName should return empty slice when no udev data for device", func() {
				Expect(c.FindMountPointsByDeviceName("sda1")).To(BeEmpty(), "No udev data set up")
			})
		})

		When("mount point with device name without /dev/ prefix is set up", func() {
			BeforeEach(func() {
				mountPoints = []cache.MountPoint{
					{
						Device:     "sda1",
						MountPoint: "/mnt/sda1",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
				}
			})

			It("FindMountPointsByDeviceName should handle device name without /dev/ prefix in mount point", func() {
				Expect(c.FindMountPointsByDeviceName("sda1")).To(SatisfyAll(
					HaveLen(1),
					ContainElement(HaveField("Device", Equal("sda1"))),
				))
			})
		})

		When("mount point is set up", func() {
			BeforeEach(func() {
				mountPoints = []cache.MountPoint{
					{
						Device:     "/dev/sda1",
						MountPoint: "/mnt/sda1",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
				}
			})

			It("FindMountPointsByDeviceName should return empty slice when device name not found", func() {
				Expect(c.FindMountPointsByDeviceName("nonexistent")).To(BeEmpty())
			})

			It("FindMountPointsByDeviceName should handle empty device name", func() {
				Expect(c.FindMountPointsByDeviceName("")).To(BeEmpty())
			})
		})

		When("mount points with device names with partitions are set up", func() {
			BeforeEach(func() {
				mountPoints = []cache.MountPoint{
					{
						Device:     "/dev/sda1",
						MountPoint: "/mnt/sda1",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
					{
						Device:     "/dev/sda2",
						MountPoint: "/mnt/sda2",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
				}
			})

			It("FindMountPointsByDeviceName should handle device names with partitions", func() {
				Expect(c.FindMountPointsByDeviceName("sda1")).To(SatisfyAll(
					HaveLen(1),
					ContainElement(HaveField("Device", Equal("/dev/sda1"))),
				), "Should only find sda1, not sda2")
			})
		})

		When("dm device mount point is set up", func() {
			BeforeEach(func() {
				mountPoints = []cache.MountPoint{
					{
						Device:     "/dev/dm-0",
						MountPoint: "/mnt/dm-0",
						FSType:     "ext4",
						Options:    []string{"rw"},
					},
				}
			})

			It("FindMountPointsByDeviceName should handle dm devices", func() {
				Expect(c.FindMountPointsByDeviceName("dm-0")).To(SatisfyAll(
					HaveLen(1),
					ContainElement(HaveField("Device", Equal("/dev/dm-0"))),
				))
			})
		})

		When("testing mount points with udev data", func() {
			var udevData map[cache.DeviceID]cache.UdevData

			JustBeforeEach(func() {
				c.ReplaceUdevData(udevData)
			})

			When("mount points using devlinks are set up with udev data", func() {
				BeforeEach(func() {
					mountPoints = []cache.MountPoint{
						{
							Device:     "/dev/disk/by-uuid/test-uuid-123",
							MountPoint: "/mnt/by-uuid",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
						{
							Device:     "/dev/disk/by-label/test-label",
							MountPoint: "/mnt/by-label",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
						{
							Device:     "/dev/sdb1",
							MountPoint: "/mnt/sdb1",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
					}

					// Set up udev data with devlinks for sda1
					udevData = makeUdevDataMap(makeUdevData(cache.DeviceID{Major: 8, Minor: 1}, "/dev/sda1", []string{
						"/dev/disk/by-uuid/test-uuid-123",
						"/dev/disk/by-label/test-label",
					}))
				})

				It("FindMountPointsByDeviceName should find mount points by devlinks from udev data", func() {
					Expect(c.FindMountPointsByDeviceName("sda1")).To(SatisfyAll(
						HaveLen(2),
						ContainElement(HaveField("Device", Equal("/dev/disk/by-uuid/test-uuid-123"))),
						ContainElement(HaveField("Device", Equal("/dev/disk/by-label/test-label"))),
					), "Should find mount points that use the devlinks")
				})
			})

			When("mount points with both direct device and devlinks are set up", func() {
				BeforeEach(func() {
					mountPoints = []cache.MountPoint{
						{
							Device:     "/dev/sda1",
							MountPoint: "/mnt/direct",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
						{
							Device:     "/dev/disk/by-uuid/test-uuid",
							MountPoint: "/mnt/by-uuid",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
						{
							Device:     "/dev/sdb1",
							MountPoint: "/mnt/sdb1",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
					}

					// Set up udev data with devlinks for sda1
					udevData = makeUdevDataMap(makeUdevData(cache.DeviceID{Major: 8, Minor: 1}, "/dev/sda1", []string{"/dev/disk/by-uuid/test-uuid"}))
				})

				It("FindMountPointsByDeviceName should find mount points by both direct match and devlinks", func() {
					Expect(c.FindMountPointsByDeviceName("sda1")).To(SatisfyAll(
						HaveLen(2),
						ContainElement(HaveField("Device", Equal("/dev/sda1"))),
						ContainElement(HaveField("Device", Equal("/dev/disk/by-uuid/test-uuid"))),
					), "Should find both the direct device mount and the devLink mount")
				})
			})

			When("mount point with udev data having empty devlinks is set up", func() {
				BeforeEach(func() {
					mountPoints = []cache.MountPoint{
						{
							Device:     "/dev/sda1",
							MountPoint: "/mnt/sda1",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
					}

					// Set up udev data with empty devlinks
					udevData = makeUdevDataMap(makeUdevData(cache.DeviceID{Major: 8, Minor: 1}, "/dev/sda1", []string{}))
				})

				It("FindMountPointsByDeviceName should handle udev data with empty devlinks", func() {
					Expect(c.FindMountPointsByDeviceName("sda1")).To(SatisfyAll(
						HaveLen(1),
						ContainElement(HaveField("Device", Equal("/dev/sda1"))),
					))
				})
			})

			When("mount points with multiple udev data entries are set up", func() {
				BeforeEach(func() {
					mountPoints = []cache.MountPoint{
						{
							Device:     "/dev/disk/by-uuid/uuid1",
							MountPoint: "/mnt/uuid1",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
						{
							Device:     "/dev/disk/by-uuid/uuid2",
							MountPoint: "/mnt/uuid2",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
					}

					// Set up multiple udev data entries, but only one matches sda1
					udevData = makeUdevDataMap(
						makeUdevData(cache.DeviceID{Major: 8, Minor: 1}, "/dev/sda1", []string{"/dev/disk/by-uuid/uuid1"}),
						makeUdevData(cache.DeviceID{Major: 8, Minor: 2}, "/dev/sda2", []string{"/dev/disk/by-uuid/uuid2"}),
					)
				})

				It("FindMountPointsByDeviceName should handle multiple udev data entries with same device name", func() {
					Expect(c.FindMountPointsByDeviceName("sda1")).To(SatisfyAll(
						HaveLen(1),
						ContainElement(HaveField("Device", Equal("/dev/disk/by-uuid/uuid1"))),
					))
				})
			})

			When("mount point with udev data missing DEVNAME property is set up", func() {
				BeforeEach(func() {
					mountPoints = []cache.MountPoint{
						{
							Device:     "/dev/sda1",
							MountPoint: "/mnt/sda1",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
					}

					// Set up udev data without DEVNAME
					udevData = makeUdevDataMap(makeUdevData(cache.DeviceID{Major: 8, Minor: 1}, "", []string{}))
				})

				It("FindMountPointsByDeviceName should handle udev data with missing DEVNAME property", func() {
					Expect(c.FindMountPointsByDeviceName("sda1")).To(SatisfyAll(
						HaveLen(1),
						ContainElement(HaveField("Device", Equal("/dev/sda1"))),
					), "Should still find by direct device name match")
				})
			})
		})
	})

	When("disk stats are initially set", func() {
		var stats map[string]cache.DiskStats

		JustBeforeEach(func() {
			c.ReplaceAllDiskStats(stats)
		})

		When("initial stats are not empty", func() {
			BeforeEach(func() {
				stats = map[string]cache.DiskStats{
					"sda": {
						DeviceName: "sda",
						Timestamp:  time.Now(),
						ReadIOs:    1000,
						WriteIOs:   2000,
					},
					"sdb": {
						DeviceName: "sdb",
						Timestamp:  time.Now(),
						ReadIOs:    500,
						WriteIOs:   1000,
					},
				}
			})

			It("GetDiskStats should return disk stats for existing device", func() {
				Expect(c.GetDiskStats("sda")).To(SatisfyAll(
					Not(BeNil()),
					HaveField("DeviceName", Equal("sda")),
				))
			})

			It("GetAllDiskStats should return all disk stats", func() {
				Expect(c.GetAllDiskStats()).To(MatchAllKeys(Keys{
					"sda": Not(BeNil()),
					"sdb": Not(BeNil()),
				}))
			})

			It("GetAllDiskStats should return a copy that doesn't affect internal state", func() {
				allStats := c.GetAllDiskStats()
				delete(allStats, "sda")

				// Internal state should not be affected
				allStats2 := c.GetAllDiskStats()
				Expect(allStats2).To(HaveKey("sda"))
			})
		})

		When("disk stats are replaced", func() {
			var updatedStats map[string]cache.DiskStats

			BeforeEach(func() {
				updatedStats = map[string]cache.DiskStats{
					"sda": {
						DeviceName: "sda",
						Timestamp:  time.Now(),
						ReadIOs:    1000,
						WriteIOs:   2000,
					},
					"sdb": {
						DeviceName: "sdb",
						Timestamp:  time.Now(),
						ReadIOs:    500,
						WriteIOs:   1000,
					},
				}
			})

			JustBeforeEach(func() {
				Expect(updatedStats).ToNot(BeNil())
				c.ReplaceAllDiskStats(updatedStats)
			})

			It("ReplaceAllDiskStats should replace all disk stats", func() {
				Expect(c.GetDiskStats("sda")).To(PointTo(MatchFields(IgnoreExtras, Fields{
					"DeviceName": Equal("sda"),
					"ReadIOs":    HaveField("Value()", Equal(uint64(1000))),
					"WriteIOs":   HaveField("Value()", Equal(uint64(2000))),
				})), "Verify stats were stored for sda")

				Expect(c.GetDiskStats("sdb")).To(PointTo(MatchFields(IgnoreExtras, Fields{
					"DeviceName": Equal("sdb"),
					"ReadIOs":    HaveField("Value()", Equal(uint64(500))),
					"WriteIOs":   HaveField("Value()", Equal(uint64(1000))),
				})), "Verify stats were stored for sdb")
			})

			When("replacing disk stats with empty map", func() {
				BeforeEach(func() {
					updatedStats = map[string]cache.DiskStats{}
				})

				It("ReplaceAllDiskStats should handle empty stats map", func() {
					Expect(c.GetAllDiskStats()).To(BeEmpty())
				})
			})

			When("updating existing disk stats", func() {
				BeforeEach(func() {
					updatedStats = map[string]cache.DiskStats{
						"sda": {
							DeviceName: "sda",
							Timestamp:  time.Now().Add(time.Second),
							ReadIOs:    1500,
							WriteIOs:   2500,
						},
					}
				})

				It("ReplaceAllDiskStats should update existing disk stats", func() {
					// Verify stats were updated
					Expect(c.GetDiskStats("sda")).To(SatisfyAll(
						Not(BeNil()),
						HaveField("ReadIOs", SatisfyAll(
							Not(BeNil()),
							HaveField("Value()", Equal(uint64(1500))),
						)),
						HaveField("WriteIOs", SatisfyAll(
							Not(BeNil()),
							HaveField("Value()", Equal(uint64(2500))),
						)),
					))
				})
			})
		})
	})

	When("filesystem stats are set up", func() {
		var stats map[string]*cache.FilesystemStats

		BeforeEach(func() {
			stats = map[string]*cache.FilesystemStats{
				"/mnt/nfs": {
					MountPoint: "/mnt/nfs",
					FSType:     "nfs",
					Device:     "server:/export",
					Timestamp:  time.Now(),
				},
				"/mnt/ceph": {
					MountPoint: "/mnt/ceph",
					FSType:     "ceph",
					Device:     "cephfs",
					Timestamp:  time.Now(),
				},
			}
		})

		JustBeforeEach(func() {
			c.ReplaceAllFilesystemStats(stats)
		})

		It("GetFilesystemStats should return filesystem stats for existing mount point", func() {
			Expect(c.GetFilesystemStats("/mnt/nfs")).To(SatisfyAll(
				Not(BeNil()),
				HaveField("MountPoint", Equal("/mnt/nfs")),
			))
		})

		It("GetAllFilesystemStats should return all filesystem stats", func() {
			Expect(c.GetAllFilesystemStats()).To(MatchAllKeys(Keys{
				"/mnt/nfs":  Not(BeNil()),
				"/mnt/ceph": Not(BeNil()),
			}))
		})

		It("GetAllFilesystemStats should return a copy that doesn't affect internal state", func() {
			allStats := c.GetAllFilesystemStats()
			delete(allStats, "/mnt/nfs")

			// Internal state should not be affected
			allStats2 := c.GetAllFilesystemStats()
			Expect(allStats2).To(HaveKey("/mnt/nfs"))
		})

		When("filesystem stats are replaced", func() {
			var updatedStats map[string]*cache.FilesystemStats

			JustBeforeEach(func() {
				Expect(updatedStats).ToNot(BeNil())
				c.ReplaceAllFilesystemStats(updatedStats)
			})

			When("replacement is the same", func() {
				BeforeEach(func() {
					updatedStats = map[string]*cache.FilesystemStats{
						"/mnt/nfs": {
							MountPoint: "/mnt/nfs",
							FSType:     "nfs",
							Device:     "server:/export",
							Timestamp:  time.Now(),
						},
						"/mnt/ceph": {
							MountPoint: "/mnt/ceph",
							FSType:     "ceph",
							Device:     "cephfs",
							Timestamp:  time.Now(),
						},
					}
				})

				It("ReplaceAllFilesystemStats should replace all filesystem stats", func() {
					Expect(c.GetFilesystemStats("/mnt/nfs")).To(PointTo(MatchFields(IgnoreExtras, Fields{
						"MountPoint": Equal("/mnt/nfs"),
						"FSType":     Equal("nfs"),
					})), "Verify stats were stored for /mnt/nfs")

					Expect(c.GetFilesystemStats("/mnt/ceph")).To(PointTo(MatchFields(IgnoreExtras, Fields{
						"MountPoint": Equal("/mnt/ceph"),
						"FSType":     Equal("ceph"),
					})), "Verify stats were stored for /mnt/ceph")
				})
			})

			When("updating existing filesystem stats", func() {
				BeforeEach(func() {
					updatedStats = map[string]*cache.FilesystemStats{
						"/mnt/nfs": {
							MountPoint: "/mnt/nfs",
							FSType:     "nfs",
							Device:     "server:/export",
							Timestamp:  time.Now().Add(time.Second),
						},
					}
				})

				It("ReplaceAllFilesystemStats should update existing filesystem stats", func() {
					Expect(c.GetFilesystemStats("/mnt/nfs")).To(PointTo(MatchFields(IgnoreExtras, Fields{
						"Timestamp": Equal(updatedStats["/mnt/nfs"].Timestamp),
					})), "Verify stats were updated")
				})
			})

			When("replacing filesystem stats with empty map", func() {
				BeforeEach(func() {
					updatedStats = map[string]*cache.FilesystemStats{}
				})

				It("ReplaceAllFilesystemStats should handle empty stats map", func() {
					Expect(c.GetAllFilesystemStats()).To(BeEmpty())
				})
			})
		})
	})

})

var _ = Describe("IsMountUnexpectedlyReadOnly", func() {
	var c *cache.Cache

	BeforeEach(func() {
		c = cache.New()
	})

	When("a mount point has never been observed", func() {
		It("reports known=false", func() {
			unexpected, known := c.IsMountUnexpectedlyReadOnly("/mnt/never-seen")
			Expect(known).To(BeFalse())
			Expect(unexpected).To(BeFalse())
		})
	})

	When("a mount was first observed writable and stays writable", func() {
		BeforeEach(func() {
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{Device: "/dev/sda1", MountPoint: "/mnt/rw", FSType: "ext4", Options: []string{"rw"}},
			})
		})

		It("is not unexpectedly read-only", func() {
			unexpected, known := c.IsMountUnexpectedlyReadOnly("/mnt/rw")
			Expect(known).To(BeTrue())
			Expect(unexpected).To(BeFalse())
		})
	})

	When("a mount was first observed read-only and stays read-only", func() {
		BeforeEach(func() {
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{Device: "/dev/sda1", MountPoint: "/mnt/ro", FSType: "ext4", Options: []string{"ro"}},
			})
		})

		It("is not unexpectedly read-only -- it was always read-only", func() {
			unexpected, known := c.IsMountUnexpectedlyReadOnly("/mnt/ro")
			Expect(known).To(BeTrue())
			Expect(unexpected).To(BeFalse())
		})
	})

	When("a mount was first observed writable and is later remounted read-only", func() {
		BeforeEach(func() {
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{Device: "/dev/sda1", MountPoint: "/mnt/remounted", FSType: "ext4", Options: []string{"rw"}},
			})
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{Device: "/dev/sda1", MountPoint: "/mnt/remounted", FSType: "ext4", Options: []string{"ro"}},
			})
		})

		It("is flagged as unexpectedly read-only", func() {
			unexpected, known := c.IsMountUnexpectedlyReadOnly("/mnt/remounted")
			Expect(known).To(BeTrue())
			Expect(unexpected).To(BeTrue())
		})
	})

	When("a mount remounted read-only later recovers back to writable", func() {
		BeforeEach(func() {
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{Device: "/dev/sda1", MountPoint: "/mnt/recovered", FSType: "ext4", Options: []string{"rw"}},
			})
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{Device: "/dev/sda1", MountPoint: "/mnt/recovered", FSType: "ext4", Options: []string{"ro"}},
			})
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{Device: "/dev/sda1", MountPoint: "/mnt/recovered", FSType: "ext4", Options: []string{"rw"}},
			})
		})

		It("is no longer flagged once writable again", func() {
			unexpected, known := c.IsMountUnexpectedlyReadOnly("/mnt/recovered")
			Expect(known).To(BeTrue())
			Expect(unexpected).To(BeFalse())
		})
	})

	When("the same mount, by mount ID, is remounted read-only", func() {
		BeforeEach(func() {
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{MountID: 41, Device: "/dev/sda1", MountPoint: "/mnt/same", FSType: "ext4", Options: []string{"rw"}},
			})
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{MountID: 41, Device: "/dev/sda1", MountPoint: "/mnt/same", FSType: "ext4", Options: []string{"ro"}},
			})
		})

		It("keeps the writable baseline and flags it", func() {
			unexpected, known := c.IsMountUnexpectedlyReadOnly("/mnt/same")
			Expect(known).To(BeTrue())
			Expect(unexpected).To(BeTrue())
		})
	})

	When("another mount replaces a writable one at the same path between scans", func() {
		DescribeTable("starts a new baseline from the new mount",
			func(replacement cache.MountPoint) {
				c.ReplaceAllMountPoints([]cache.MountPoint{
					{MountID: 41, Device: "/dev/sda1", MountPoint: "/mnt/replaced", FSType: "ext4", Options: []string{"rw"}},
				})
				c.ReplaceAllMountPoints([]cache.MountPoint{replacement})

				unexpected, known := c.IsMountUnexpectedlyReadOnly("/mnt/replaced")
				Expect(known).To(BeTrue())
				Expect(unexpected).To(BeFalse(), "an intentionally read-only mount is not a failed writable one")

				By("and that new baseline is kept for its own later remount")
				rw := replacement
				rw.Options = []string{"rw"}
				c.ReplaceAllMountPoints([]cache.MountPoint{rw})
				unexpected, _ = c.IsMountUnexpectedlyReadOnly("/mnt/replaced")
				Expect(unexpected).To(BeFalse())
			},
			Entry("other mount ID", cache.MountPoint{MountID: 42, Device: "/dev/sda1", MountPoint: "/mnt/replaced", FSType: "ext4", Options: []string{"ro"}}),
			Entry("other source", cache.MountPoint{MountID: 41, Device: "/dev/sdb1", MountPoint: "/mnt/replaced", FSType: "ext4", Options: []string{"ro"}}),
			Entry("other filesystem type", cache.MountPoint{MountID: 41, Device: "/dev/sda1", MountPoint: "/mnt/replaced", FSType: "xfs", Options: []string{"ro"}}),
		)
	})

	When("a remounted-read-only mount then disappears", func() {
		BeforeEach(func() {
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{Device: "/dev/sda1", MountPoint: "/mnt/gone", FSType: "ext4", Options: []string{"rw"}},
			})
			c.ReplaceAllMountPoints([]cache.MountPoint{
				{Device: "/dev/sda1", MountPoint: "/mnt/gone", FSType: "ext4", Options: []string{"ro"}},
			})
			c.ReplaceAllMountPoints([]cache.MountPoint{})
		})

		It("forgets the baseline -- a later reappearance starts fresh", func() {
			unexpected, known := c.IsMountUnexpectedlyReadOnly("/mnt/gone")
			Expect(known).To(BeFalse())
			Expect(unexpected).To(BeFalse())
		})
	})
})
