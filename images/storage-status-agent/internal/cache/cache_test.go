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

package cache_test

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pilebones/go-udev/netlink"
	"go.uber.org/mock/gomock"

	"github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/mocks"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

// TODO: Figure out why they are not failed when we totally change the callback interface. Don't forget to remove mock_callbacks.go

var _ = Describe("Cache", func() {
	var (
		c             *cache.Cache
		ctrl          *gomock.Controller
		mockCallbacks *mocks.MockCacheCallback
	)

	// Helper functions for status change expectations
	var (
		firstMountPointsCall = true
		firstUdevDataCall    = true
		firstDRBDStatusCall  = true
	)

	replaceAllMountPoints := func(mountPoints []cache.MountPoint) {
		if firstMountPointsCall {
			firstMountPointsCall = false
			oldStatus := c.GetStatus()
			Expect(oldStatus.MountPointsScanned).To(BeFalse())
			newStatus := oldStatus
			newStatus.MountPointsScanned = true
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{
					StatusChange: cache.StatusChange{
						Old: oldStatus,
						New: newStatus,
					},
				})
		}
		c.ReplaceAllMountPoints(mountPoints)
	}

	replaceUdevData := func(udevData map[cache.DeviceID]cache.UdevData) {
		if firstUdevDataCall {
			firstUdevDataCall = false
			oldStatus := c.GetStatus()
			Expect(oldStatus.UdevDataScanned).To(BeFalse())
			newStatus := oldStatus
			newStatus.UdevDataScanned = true
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{
					StatusChange: cache.StatusChange{
						Old: oldStatus,
						New: newStatus,
					},
				})
		}
		c.ReplaceUdevData(udevData)
	}

	replaceDRBDStatus := func(drbdStatus map[string]drbdutils.Resource) {
		if firstDRBDStatusCall {
			firstDRBDStatusCall = false
			oldStatus := c.GetStatus()
			Expect(oldStatus.DRBDStatusScanned).To(BeFalse())
			newStatus := oldStatus
			newStatus.DRBDStatusScanned = true
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{
					StatusChange: cache.StatusChange{
						Old: oldStatus,
						New: newStatus,
					},
				})
		}
		c.ReplaceDRBDStatus(drbdStatus)
	}

	BeforeEach(func() {
		c = cache.New()
		ctrl = gomock.NewController(GinkgoT())
		mockCallbacks = mocks.NewMockCacheCallback(ctrl)
		c.SetCallback(mockCallbacks)

		// Reset helper function flags
		firstMountPointsCall = true
		firstUdevDataCall = true
		firstDRBDStatusCall = true
	})

	When("testing mount points", func() {
		When("cache is initially created", func() {
			It("should be empty", func() {
				mountPoints := c.GetMountPoints()
				count := len(mountPoints)
				Expect(count).To(Equal(0))
			})
		})

		When("storing mount points", func() {
			BeforeEach(func() {
				// Set up expectations for mount point callbacks
				expectedMountPoint1 := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				}
				expectedMountPoint2 := cache.MountPoint{
					Device:     "/dev/sda2",
					MountPoint: "/home",
					FSType:     "ext4",
					Options:    []string{"rw", "noatime"},
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{
						MountPointChange: cache.MountPointChange{New: &expectedMountPoint1},
					})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{
						MountPointChange: cache.MountPointChange{New: &expectedMountPoint2},
					})

				devices := []cache.MountPoint{
					{
						Device:     "/dev/sda1",
						MountPoint: "/",
						FSType:     "ext4",
						Options:    []string{"rw", "relatime"},
					},
					{
						Device:     "/dev/sda2",
						MountPoint: "/home",
						FSType:     "ext4",
						Options:    []string{"rw", "noatime"},
					},
				}
				replaceAllMountPoints(devices)
			})

			It("should store and retrieve mount points correctly", func() {
				mountPointsMap := c.GetMountPoints()

				Expect(len(mountPointsMap)).To(Equal(2))

				rootMount, exists := mountPointsMap["/"]
				Expect(exists).To(BeTrue())
				Expect(rootMount.Device).To(Equal("/dev/sda1"))

				homeMount, exists := mountPointsMap["/home"]
				Expect(exists).To(BeTrue())
				Expect(homeMount.Device).To(Equal("/dev/sda2"))
			})

			It("should return correct count as slice", func() {
				mountPointsMap := c.GetMountPoints()
				Expect(len(mountPointsMap)).To(Equal(2))
			})
		})
	})

	It("should trigger mount point callbacks when replacing mount points", func() {
		// First, add initial mount points
		initialDevices := []cache.MountPoint{
			{Device: "/dev/sda1", MountPoint: "/mnt/disk1", FSType: "ext4", Options: []string{"rw"}},
		}

		// Set up expectations for initial mount point addition
		mockCallbacks.EXPECT().
			OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &initialDevices[0]}})

		replaceAllMountPoints(initialDevices)

		// Verify initial mount point was added
		mountPoints := c.GetMountPoints()
		Expect(len(mountPoints)).To(Equal(1))
		Expect(mountPoints["/mnt/disk1"].Device).To(Equal("/dev/sda1"))

		// Now replace with different mount points
		updatedDevices := []cache.MountPoint{
			{Device: "/dev/sda2", MountPoint: "/mnt/disk2", FSType: "ext4", Options: []string{"rw"}},
		}

		// Set up expectations for mount point replacement
		mockCallbacks.EXPECT().
			OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{Old: &initialDevices[0]}}) // old mount point removed
		mockCallbacks.EXPECT().
			OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &updatedDevices[0]}}) // new mount point added

		replaceAllMountPoints(updatedDevices)

		// Verify mount point was replaced
		mountPoints = c.GetMountPoints()
		Expect(len(mountPoints)).To(Equal(1))
		Expect(mountPoints["/mnt/disk2"].Device).To(Equal("/dev/sda2"))
	})

	It("should trigger mount point callbacks when modifying existing mount points", func() {
		// Add initial mount point
		initialDevices := []cache.MountPoint{
			{Device: "/dev/sda1", MountPoint: "/mnt/disk1", FSType: "ext4", Options: []string{"rw"}},
		}

		// Set up expectations for initial mount point addition
		mockCallbacks.EXPECT().
			OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &initialDevices[0]}})

		replaceAllMountPoints(initialDevices)

		// Verify the mount point was added
		mountPoints := c.GetMountPoints()
		Expect(len(mountPoints)).To(Equal(1))
		Expect(mountPoints["/mnt/disk1"].Options).To(Equal([]string{"rw"}))

		// Modify the same mount point
		modifiedDevices := []cache.MountPoint{
			{Device: "/dev/sda1", MountPoint: "/mnt/disk1", FSType: "ext4", Options: []string{"ro"}}, // Changed from rw to ro
		}

		// Set up expectations for mount point modification
		mockCallbacks.EXPECT().
			OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{Old: &initialDevices[0], New: &modifiedDevices[0]}})

		replaceAllMountPoints(modifiedDevices)

		// Verify the mount point was modified
		mountPoints = c.GetMountPoints()
		Expect(len(mountPoints)).To(Equal(1))
		Expect(mountPoints["/mnt/disk1"].Options).To(Equal([]string{"ro"}))
	})

	When("testing multipath info", func() {
		When("storing multipath info", func() {
			BeforeEach(func() {
				// Set up expectations for multipath info callbacks
				info := cache.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "1",
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MultipathInfoChange: cache.MultipathInfoChange{New: &info}})

				c.StoreMultipathInfo(info)
			})

			It("should store and retrieve multipath info", func() {
				retrievedInfo, exists := c.GetMultipathInfo("/dev/mapper/mpath1")
				Expect(exists).To(BeTrue())
				Expect(retrievedInfo.Device).To(Equal("/dev/mapper/mpath1"))
				Expect(retrievedInfo.MultipathReady).To(Equal("1"))
			})

			It("should return false for non-existent multipath info", func() {
				_, exists := c.GetMultipathInfo("/dev/mapper/nonexistent")
				Expect(exists).To(BeFalse())
			})

			It("should return all multipath info", func() {
				allInfo := c.GetAllMultipathInfo()
				Expect(len(allInfo)).To(Equal(1))
				Expect(allInfo["/dev/mapper/mpath1"].Device).To(Equal("/dev/mapper/mpath1"))
			})
		})

		When("storing multiple multipath info", func() {
			BeforeEach(func() {
				info1 := cache.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "1",
				}
				info2 := cache.MultipathInfo{
					Device:         "/dev/mapper/mpath2",
					MultipathReady: "0",
				}

				// Set up expectations for multipath info callbacks
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MultipathInfoChange: cache.MultipathInfoChange{New: &info1}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MultipathInfoChange: cache.MultipathInfoChange{New: &info2}})

				c.StoreMultipathInfo(info1)
				c.StoreMultipathInfo(info2)
			})

			It("should store multiple multipath info", func() {
				allInfo := c.GetAllMultipathInfo()
				Expect(len(allInfo)).To(Equal(2))
			})
		})

		When("removing multipath info", func() {
			BeforeEach(func() {
				info := cache.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "1",
				}

				// Set up expectations for multipath info callbacks
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MultipathInfoChange: cache.MultipathInfoChange{New: &info}}) // initial addition
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MultipathInfoChange: cache.MultipathInfoChange{Old: &info}}) // removal

				c.StoreMultipathInfo(info)
				c.RemoveMultipathInfo("/dev/mapper/mpath1")
			})

			It("should remove multipath info", func() {
				_, exists := c.GetMultipathInfo("/dev/mapper/mpath1")
				Expect(exists).To(BeFalse())
			})

			It("should not panic when removing non-existent info", func() {
				Expect(func() { c.RemoveMultipathInfo("/dev/mapper/nonexistent") }).NotTo(Panic())
			})
		})

		When("finding multipath info by mount point", func() {
			BeforeEach(func() {
				// Set up a mount point and corresponding multipath info
				mountPoint := cache.MountPoint{
					Device:     "/dev/mapper/mpath1",
					MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/test-pv/mount",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				}

				multipathInfo := cache.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "1",
				}

				// Set up expectations for mount point and multipath info callbacks
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &mountPoint}}).
					Times(1)
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MultipathInfoChange: cache.MultipathInfoChange{New: &multipathInfo}}).
					Times(1)

				// Store mount point and multipath info
				replaceAllMountPoints([]cache.MountPoint{mountPoint})
				c.StoreMultipathInfo(multipathInfo)
			})

			It("should find multipath info by mount point", func() {
				mountPoint := "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/test-pv/mount"
				info, found := c.FindMultipathInfoByMountPoint(mountPoint)

				Expect(found).To(BeTrue())
				Expect(info.Device).To(Equal("/dev/mapper/mpath1"))
				Expect(info.MultipathReady).To(Equal("1"))
			})

			It("should return false for non-existent mount point", func() {
				_, found := c.FindMultipathInfoByMountPoint("/nonexistent/mount/point")
				Expect(found).To(BeFalse())
			})

			It("should return false when mount point exists but no multipath info", func() {
				// Add a mount point without corresponding multipath info
				mountPoint2 := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/var/lib/kubelet/pods/test-pod2/volumes/kubernetes.io~csi/test-pv2/mount",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				}

				// Set up expectations for both removal of old mount point and addition of new one
				mockCallbacks.EXPECT().
					OnCacheChanged(gomock.Any()).
					Times(2) // One for removal, one for addition

				replaceAllMountPoints([]cache.MountPoint{mountPoint2})

				_, found := c.FindMultipathInfoByMountPoint("/var/lib/kubelet/pods/test-pod2/volumes/kubernetes.io~csi/test-pv2/mount")
				Expect(found).To(BeFalse())
			})
		})
	})

	When("testing multipath info callbacks", func() {
		var (
			appeared, disappeared, modified []string
			mu                              sync.Mutex
		)

		BeforeEach(func() {
			appeared = []string{}
			disappeared = []string{}
			modified = []string{}

			// Set up mock expectations that also track calls
			mockCallbacks.EXPECT().
				OnCacheChanged(gomock.Any()).
				AnyTimes().
				Do(func(change cache.CacheChange) {
					oldInfo := change.MultipathInfoChange.Old
					newInfo := change.MultipathInfoChange.New
					mu.Lock()
					defer mu.Unlock()
					var deviceName string
					if oldInfo != nil {
						deviceName = oldInfo.Device
					} else if newInfo != nil {
						deviceName = newInfo.Device
					}
					switch {
					case oldInfo == nil:
						appeared = append(appeared, deviceName)
					case newInfo == nil:
						disappeared = append(disappeared, deviceName)
					default:
						modified = append(modified, deviceName)
					}
				})
		})

		DescribeTable("should trigger appropriate callbacks",
			func(setupFunc func(), expectedAppeared, expectedDisappeared, expectedModified int, expectedDeviceName string) {
				setupFunc()

				mu.Lock()
				appearedCount := len(appeared)
				disappearedCount := len(disappeared)
				modifiedCount := len(modified)
				mu.Unlock()

				Expect(appearedCount).To(Equal(expectedAppeared))
				Expect(disappearedCount).To(Equal(expectedDisappeared))
				Expect(modifiedCount).To(Equal(expectedModified))

				if expectedDeviceName != "" {
					mu.Lock()
					if expectedAppeared > 0 && len(appeared) > 0 {
						Expect(appeared[0]).To(Equal(expectedDeviceName))
					}
					if expectedDisappeared > 0 && len(disappeared) > 0 {
						Expect(disappeared[0]).To(Equal(expectedDeviceName))
					}
					if expectedModified > 0 && len(modified) > 0 {
						Expect(modified[0]).To(Equal(expectedDeviceName))
					}
					mu.Unlock()
				}
			},
			Entry("adding multipath info",
				func() {
					info := cache.MultipathInfo{
						Device:         "/dev/mapper/mpath1",
						MultipathReady: "1",
					}
					c.StoreMultipathInfo(info)
				},
				1, 0, 0, "/dev/mapper/mpath1",
			),
			Entry("modifying multipath info",
				func() {
					// Add initial info
					info1 := cache.MultipathInfo{
						Device:         "/dev/mapper/mpath1",
						MultipathReady: "1",
					}
					c.StoreMultipathInfo(info1)

					// Reset callbacks
					mu.Lock()
					appeared = appeared[:0]
					mu.Unlock()

					// Modify info
					info1Modified := cache.MultipathInfo{
						Device:         "/dev/mapper/mpath1",
						MultipathReady: "0", // Changed from "1" to "0"
					}
					c.StoreMultipathInfo(info1Modified)
				},
				0, 0, 1, "/dev/mapper/mpath1",
			),
			Entry("removing multipath info",
				func() {
					info := cache.MultipathInfo{
						Device:         "/dev/mapper/mpath1",
						MultipathReady: "1",
					}
					c.StoreMultipathInfo(info)

					// Reset callbacks
					mu.Lock()
					appeared = appeared[:0]
					mu.Unlock()

					c.RemoveMultipathInfo("/dev/mapper/mpath1")
				},
				0, 1, 0, "/dev/mapper/mpath1",
			),
		)
	})

	When("testing udev data", func() {
		When("storing udev data", func() {
			BeforeEach(func() {
				// Set up expectations for udev data callbacks
				expectedUdevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
					},
					Devlinks: []string{"/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc"},
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &expectedUdevData}})

				udevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
					},
					Devlinks: []string{"/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc"},
				}

				udevDataMap := map[cache.DeviceID]cache.UdevData{
					{Major: 8, Minor: 1}: udevData,
				}
				replaceUdevData(udevDataMap)
			})

			It("should store and retrieve udev data", func() {
				retrievedData, exists := c.GetUdevData(cache.DeviceID{Major: 8, Minor: 1})
				Expect(exists).To(BeTrue())
				// DeviceName field has been removed - device identification is done via cache key
				Expect(retrievedData.Properties["ID_FS_TYPE"]).To(Equal("ext4"))
				Expect(len(retrievedData.Devlinks)).To(Equal(1))
				Expect(retrievedData.Devlinks[0]).To(Equal("/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc"))
			})

			It("should return false for non-existent udev data", func() {
				_, exists := c.GetUdevData(cache.DeviceID{Major: 999, Minor: 999})
				Expect(exists).To(BeFalse())
			})

			It("should return all udev data", func() {
				allData := c.GetAllUdevData()
				Expect(len(allData)).To(Equal(1))
				// DeviceName field has been removed - device identification is done via cache key
			})
		})

		When("storing multiple udev data", func() {
			BeforeEach(func() {
				udevData1 := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
					},
					Devlinks: []string{"/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc"},
				}
				udevData2 := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 2},
					Properties: map[string]string{
						"ID_FS_TYPE": "xfs",
						"ID_FS_UUID": "87654321-4321-4321-4321-cba987654321",
					},
					Devlinks: []string{"/dev/disk/by-uuid/87654321-4321-4321-4321-cba987654321"},
				}

				// Set up expectations for udev data callbacks
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &udevData1}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &udevData2}})

				udevDataMap := map[cache.DeviceID]cache.UdevData{
					{Major: 8, Minor: 1}: udevData1,
					{Major: 8, Minor: 2}: udevData2,
				}
				replaceUdevData(udevDataMap)
			})

			It("should store multiple udev data", func() {
				allData := c.GetAllUdevData()
				Expect(len(allData)).To(Equal(2))
			})
		})

		When("clearing udev data", func() {
			BeforeEach(func() {
				udevData := cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{"ID_FS_TYPE": "ext4"},
					Devlinks:   []string{"/dev/disk/by-uuid/test"},
				}

				// Set up expectations for udev data callbacks
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &udevData}}) // initial addition
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{Old: &udevData}}) // removal

				udevDataMap := map[cache.DeviceID]cache.UdevData{
					{Major: 8, Minor: 1}: udevData,
				}
				replaceUdevData(udevDataMap)
				replaceUdevData(map[cache.DeviceID]cache.UdevData{})
			})

			It("should clear all udev data", func() {
				allData := c.GetAllUdevData()
				Expect(len(allData)).To(Equal(0))
			})
		})
	})

	When("testing udev event processing", func() {
		When("processing udev event without MAJOR:MINOR", func() {
			It("should return error for event without MAJOR:MINOR", func() {
				event := &netlink.UEvent{
					Action: netlink.ADD,
					KObj:   "sda1",
					Env: map[string]string{
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
						"DEVLINKS":   "/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc",
					},
				}

				err := c.ProcessUdevEvent(event)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("MAJOR property not found"))

				allData := c.GetAllUdevData()
				Expect(len(allData)).To(Equal(0))
			})
		})
		When("processing udev event with DEVLINKS", func() {
			BeforeEach(func() {
				event := &netlink.UEvent{
					Action: netlink.ADD,
					KObj:   "sda1",
					Env: map[string]string{
						"MAJOR":      "8",
						"MINOR":      "1",
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
						"DEVLINKS":   "/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc /dev/disk/by-label/test",
					},
				}

				// Set up expectations for udev data callback
				expectedUdevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"DEVLINKS":   "/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc /dev/disk/by-label/test",
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
						"MAJOR":      "8",
						"MINOR":      "1",
					},
					Devlinks: []string{"/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc", "/dev/disk/by-label/test"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &expectedUdevData}})

				err := c.ProcessUdevEvent(event)
				Expect(err).NotTo(HaveOccurred())
			})

			It("should process and store udev event", func() {
				retrievedData, exists := c.GetUdevData(cache.DeviceID{Major: 8, Minor: 1})
				Expect(exists).To(BeTrue())
				// DeviceName field has been removed - device identification is done via cache key
				Expect(retrievedData.Properties["ID_FS_TYPE"]).To(Equal("ext4"))
				Expect(len(retrievedData.Devlinks)).To(Equal(2))
			})
		})

		When("processing udev event without DEVLINKS", func() {
			BeforeEach(func() {
				event := &netlink.UEvent{
					Action: netlink.ADD,
					KObj:   "sdb1",
					Env: map[string]string{
						"MAJOR":      "8",
						"MINOR":      "2",
						"ID_FS_TYPE": "xfs",
					},
				}

				// Set up expectations for udev data callback
				mockCallbacks.EXPECT().
					OnCacheChanged(gomock.Any()).
					Do(func(change cache.CacheChange) {
						Expect(change.UdevDataChange.New).NotTo(BeNil())
						newData := change.UdevDataChange.New
						Expect(newData.DeviceID).To(Equal(cache.DeviceID{Major: 8, Minor: 2}))
						Expect(newData.Properties).To(HaveKeyWithValue("MAJOR", "8"))
						Expect(newData.Properties).To(HaveKeyWithValue("MINOR", "2"))
						Expect(newData.Properties).To(HaveKeyWithValue("ID_FS_TYPE", "xfs"))
						Expect(newData.Devlinks).To(BeEmpty())
					})

				err := c.ProcessUdevEvent(event)
				Expect(err).NotTo(HaveOccurred())
			})

			It("should process event with empty symlinks", func() {
				retrievedData, exists := c.GetUdevData(cache.DeviceID{Major: 8, Minor: 2})
				Expect(exists).To(BeTrue())
				Expect(len(retrievedData.Devlinks)).To(Equal(0))
			})
		})

		When("processing udev remove events", func() {
			BeforeEach(func() {
				// First add a device to the cache
				addEvent := &netlink.UEvent{
					Action: netlink.ADD,
					KObj:   "sda1",
					Env: map[string]string{
						"MAJOR":      "8",
						"MINOR":      "1",
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
						"DEVLINKS":   "/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc",
					},
				}

				// Set up expectations for udev data callback
				expectedUdevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"DEVLINKS":   "/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc",
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
						"MAJOR":      "8",
						"MINOR":      "1",
					},
					Devlinks: []string{"/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &expectedUdevData}})

				err := c.ProcessUdevEvent(addEvent)
				Expect(err).NotTo(HaveOccurred())

				// Verify device exists
				_, exists := c.GetUdevData(cache.DeviceID{Major: 8, Minor: 1})
				Expect(exists).To(BeTrue())
			})

			It("should remove device data on REMOVE action", func() {
				removeEvent := &netlink.UEvent{
					Action: netlink.REMOVE,
					KObj:   "sda1",
					Env: map[string]string{
						"MAJOR": "8",
						"MINOR": "1",
					},
				}

				// Set up expectations for udev data removal callback
				expectedOldUdevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"DEVLINKS":   "/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc",
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
						"MAJOR":      "8",
						"MINOR":      "1",
					},
					Devlinks: []string{"/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{Old: &expectedOldUdevData}})

				err := c.ProcessUdevEvent(removeEvent)
				Expect(err).NotTo(HaveOccurred())

				// Verify device no longer exists
				_, exists := c.GetUdevData(cache.DeviceID{Major: 8, Minor: 1})
				Expect(exists).To(BeFalse())

				// Verify cache is empty
				allData := c.GetAllUdevData()
				Expect(len(allData)).To(Equal(0))
			})

			It("should handle remove event for non-existent device gracefully", func() {
				removeEvent := &netlink.UEvent{
					Action: netlink.REMOVE,
					KObj:   "nonexistent",
					Env: map[string]string{
						"MAJOR": "9",
						"MINOR": "9",
					},
				}

				err := c.ProcessUdevEvent(removeEvent)
				Expect(err).NotTo(HaveOccurred())

				// Original device should still exist
				_, exists := c.GetUdevData(cache.DeviceID{Major: 8, Minor: 1})
				Expect(exists).To(BeTrue())
			})

			It("should return error for remove event without MAJOR:MINOR", func() {
				removeEvent := &netlink.UEvent{
					Action: netlink.REMOVE,
					KObj:   "sda1",
					Env: map[string]string{
						"ID_FS_TYPE": "ext4",
					},
				}

				err := c.ProcessUdevEvent(removeEvent)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("MAJOR property not found"))
			})

			It("should trigger disappeared callback on REMOVE action", func() {
				removeEvent := &netlink.UEvent{
					Action: netlink.REMOVE,
					KObj:   "sda1",
					Env: map[string]string{
						"MAJOR": "8",
						"MINOR": "1",
					},
				}

				// Set up expectations for udev data removal callback
				expectedOldUdevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"DEVLINKS":   "/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc",
						"ID_FS_TYPE": "ext4",
						"ID_FS_UUID": "12345678-1234-1234-1234-123456789abc",
						"MAJOR":      "8",
						"MINOR":      "1",
					},
					Devlinks: []string{"/dev/disk/by-uuid/12345678-1234-1234-1234-123456789abc"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{Old: &expectedOldUdevData}})

				err := c.ProcessUdevEvent(removeEvent)
				Expect(err).NotTo(HaveOccurred())
			})
		})
	})

	When("testing udev data callbacks", func() {

		It("should trigger udev data callbacks when adding new udev data", func() {
			deviceID := cache.DeviceID{Major: 8, Minor: 1}
			udevData := cache.UdevData{
				DeviceID:   deviceID,
				Properties: map[string]string{"ID_FS_TYPE": "ext4"},
				Devlinks:   []string{"/dev/disk/by-uuid/test"},
			}

			// Set up expectations for udev data callback
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &udevData}})

			replaceUdevData(map[cache.DeviceID]cache.UdevData{deviceID: udevData})

			// Verify the udev data was added
			retrievedData, exists := c.GetUdevData(deviceID)
			Expect(exists).To(BeTrue())
			Expect(retrievedData.Properties["ID_FS_TYPE"]).To(Equal("ext4"))
			Expect(retrievedData.Devlinks).To(Equal([]string{"/dev/disk/by-uuid/test"}))
		})

		It("should trigger udev data callbacks when modifying existing udev data", func() {
			// First add some udev data
			deviceID := cache.DeviceID{Major: 8, Minor: 1}
			initialUdevData := cache.UdevData{
				DeviceID:   deviceID,
				Properties: map[string]string{"ID_FS_TYPE": "ext4"},
				Devlinks:   []string{"/dev/disk/by-uuid/test"},
			}

			// Set up expectations for initial udev data addition
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &initialUdevData}})

			replaceUdevData(map[cache.DeviceID]cache.UdevData{deviceID: initialUdevData})

			// Verify initial data was added
			retrievedData, exists := c.GetUdevData(deviceID)
			Expect(exists).To(BeTrue())
			Expect(retrievedData.Properties["ID_FS_TYPE"]).To(Equal("ext4"))

			// Modify the udev data
			modifiedUdevData := cache.UdevData{
				DeviceID:   deviceID,
				Properties: map[string]string{"ID_FS_TYPE": "xfs"}, // Changed from ext4 to xfs
				Devlinks:   []string{"/dev/disk/by-uuid/test"},
			}

			// Set up expectations for udev data modification
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{Old: &initialUdevData, New: &modifiedUdevData}})

			replaceUdevData(map[cache.DeviceID]cache.UdevData{deviceID: modifiedUdevData})

			// Verify data was modified
			retrievedData, exists = c.GetUdevData(deviceID)
			Expect(exists).To(BeTrue())
			Expect(retrievedData.Properties["ID_FS_TYPE"]).To(Equal("xfs"))
		})

		It("should trigger udev data callbacks when removing udev data", func() {
			// First add some udev data
			deviceID := cache.DeviceID{Major: 8, Minor: 1}
			udevData := cache.UdevData{
				DeviceID:   deviceID,
				Properties: map[string]string{"ID_FS_TYPE": "ext4"},
				Devlinks:   []string{"/dev/disk/by-uuid/test"},
			}

			// Set up expectations for udev data callbacks
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &udevData}}) // initial addition
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{Old: &udevData}}) // removal

			replaceUdevData(map[cache.DeviceID]cache.UdevData{deviceID: udevData})

			// Remove the udev data
			replaceUdevData(map[cache.DeviceID]cache.UdevData{})

			// Verify data was removed
			_, exists := c.GetUdevData(deviceID)
			Expect(exists).To(BeFalse())
		})
	})

	When("testing print cache", func() {
		When("printing empty cache", func() {
			It("should not panic", func() {
				log := logger.NewLoggerWrap(GinkgoLogr)

				Expect(func() { c.PrintTheCache(log) }).NotTo(Panic())
			})
		})

		When("printing cache with data", func() {
			BeforeEach(func() {
				devices := []cache.MountPoint{
					{
						Device:     "/dev/sda1",
						MountPoint: "/",
						FSType:     "ext4",
						Options:    []string{"rw", "relatime"},
					},
				}

				// Set up expectations for mount point callback
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &devices[0]}})

				replaceAllMountPoints(devices)
			})

			It("should not panic and complete successfully", func() {
				log := logger.NewLoggerWrap(GinkgoLogr)

				Expect(func() { c.PrintTheCache(log) }).NotTo(Panic())
			})
		})
	})

	When("testing equality checks", func() {
		DescribeTable("should handle mount point equality correctly",
			func(initialMP, updatedMP cache.MountPoint, expectedModifiedCount int) {
				var modifiedCount int64

				// Set up mock expectations that also track calls
				mockCallbacks.EXPECT().
					OnCacheChanged(gomock.Any()).
					AnyTimes().
					Do(func(change cache.CacheChange) {
						oldMP := change.MountPointChange.Old
						newMP := change.MountPointChange.New
						if oldMP != nil && newMP != nil {
							atomic.AddInt64(&modifiedCount, 1)
						}
					})

				// Add initial mount point
				c.ReplaceAllMountPoints([]cache.MountPoint{initialMP})

				// Add updated mount point
				c.ReplaceAllMountPoints([]cache.MountPoint{updatedMP})

				count := atomic.LoadInt64(&modifiedCount)

				Expect(count).To(Equal(int64(expectedModifiedCount)))
			},
			Entry("identical mount points should not trigger modified callback",
				cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				},
				cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				},
				0,
			),
			Entry("different mount points should trigger modified callback",
				cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				},
				cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/",
					FSType:     "ext4",
					Options:    []string{"rw", "noatime"}, // Different options
				},
				1,
			),
		)

		DescribeTable("should handle multipath info equality correctly",
			func(initialInfo, updatedInfo cache.MultipathInfo, expectedModifiedCount int) {
				var modifiedCount int64

				// Set up mock expectations that also track calls
				mockCallbacks.EXPECT().
					OnCacheChanged(gomock.Any()).
					AnyTimes().
					Do(func(change cache.CacheChange) {
						oldInfo := change.MultipathInfoChange.Old
						newInfo := change.MultipathInfoChange.New
						if oldInfo != nil && newInfo != nil {
							atomic.AddInt64(&modifiedCount, 1)
						}
					})

				// Add initial multipath info
				c.StoreMultipathInfo(initialInfo)

				// Add updated multipath info
				c.StoreMultipathInfo(updatedInfo)

				count := atomic.LoadInt64(&modifiedCount)

				Expect(count).To(Equal(int64(expectedModifiedCount)))
			},
			Entry("identical multipath info should not trigger modified callback",
				cache.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "1",
				},
				cache.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "1",
				},
				0,
			),
			Entry("different multipath info should trigger modified callback",
				cache.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "1",
				},
				cache.MultipathInfo{
					Device:         "/dev/mapper/mpath1",
					MultipathReady: "0", // Different value
				},
				1,
			),
		)
	})

	When("testing edge cases", func() {
		When("setting nil callbacks", func() {
			It("should not panic and should call callbacks when operations are performed", func() {
				// Set up expectations for both initial setup and removal
				mockCallbacks.EXPECT().
					OnCacheChanged(gomock.Any()).
					MinTimes(2) // At least 2 calls: one for setup, one for removal

				// First set up some data so there are changes to detect
				initialMountPoint := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/mnt/test",
					FSType:     "ext4",
					Options:    []string{"rw"},
				}
				c.ReplaceAllMountPoints([]cache.MountPoint{initialMountPoint})

				Expect(func() {
					c.ReplaceAllMountPoints([]cache.MountPoint{}) // This should trigger callbacks for removal
					c.RemoveMultipathInfo("nonexistent")
					c.ReplaceUdevData(map[cache.DeviceID]cache.UdevData{})
					err := c.ProcessUdevEvent(&netlink.UEvent{Action: netlink.ADD})
					Expect(err).To(HaveOccurred()) // Should return error for empty event
				}).NotTo(Panic())
			})
		})

		When("working with empty collections", func() {
			It("should handle empty slices and maps and call callbacks", func() {
				// Set up expectations for both initial setup and removal
				mockCallbacks.EXPECT().
					OnCacheChanged(gomock.Any()).
					MinTimes(2) // At least 2 calls: one for setup, one for removal

				// First set up some data so there are changes to detect
				initialMountPoint := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/mnt/test",
					FSType:     "ext4",
					Options:    []string{"rw"},
				}
				c.ReplaceAllMountPoints([]cache.MountPoint{initialMountPoint})

				devices := []cache.MountPoint{}
				c.ReplaceAllMountPoints(devices)

				mountPoints := c.GetMountPoints()
				count := len(mountPoints)
				Expect(count).To(Equal(0))

				allInfo := c.GetAllMultipathInfo()
				Expect(len(allInfo)).To(Equal(0))

				allData := c.GetAllUdevData()
				Expect(len(allData)).To(Equal(0))
			})
		})
	})

	When("testing concurrent access", func() {
		When("accessing cache concurrently", func() {
			It("should handle concurrent operations safely", func() {
				var wg sync.WaitGroup
				numGoroutines := 10

				// Set up basic expectations for concurrent operations
				// We can't predict exact timing but we know callbacks will be called
				mockCallbacks.EXPECT().
					OnCacheChanged(gomock.Any()).
					AnyTimes()

				// Concurrent mount point operations
				wg.Add(numGoroutines)
				for i := range numGoroutines {
					go func(id int) {
						defer wg.Done()
						devices := []cache.MountPoint{
							{
								Device:     fmt.Sprintf("/dev/sda%d", id),
								MountPoint: fmt.Sprintf("/mnt%d", id),
								FSType:     "ext4",
								Options:    []string{"rw"},
							},
						}
						c.ReplaceAllMountPoints(devices)
						c.GetMountPoints()
					}(i)
				}

				// Concurrent multipath info operations
				wg.Add(numGoroutines)
				for i := range numGoroutines {
					go func(id int) {
						defer wg.Done()
						info := cache.MultipathInfo{
							Device:         fmt.Sprintf("/dev/mapper/mpath%d", id),
							MultipathReady: "1",
						}
						c.StoreMultipathInfo(info)
						c.GetMultipathInfo(fmt.Sprintf("/dev/mapper/mpath%d", id))
						c.GetAllMultipathInfo()
					}(i)
				}

				// Concurrent udev data operations
				wg.Add(numGoroutines)
				for i := 0; i < numGoroutines; i++ {
					go func(id int) {
						defer wg.Done()
						udevData := cache.UdevData{
							DeviceID:   cache.DeviceID{Major: 8, Minor: id},
							Properties: map[string]string{"ID_FS_TYPE": "ext4"},
							Devlinks:   []string{fmt.Sprintf("/dev/disk/by-uuid/test%d", id)},
						}
						udevDataMap := map[cache.DeviceID]cache.UdevData{{Major: 8, Minor: id}: udevData}
						c.ReplaceUdevData(udevDataMap)
						c.GetUdevData(cache.DeviceID{Major: 8, Minor: id})
						c.GetAllUdevData()
					}(i)
				}

				wg.Wait()

				// Verify final state is consistent
				allInfo := c.GetAllMultipathInfo()
				allData := c.GetAllUdevData()
				mountPoints := c.GetMountPoints()
				mountPointCount := len(mountPoints)

				// Should have some data from concurrent operations
				Expect(len(allInfo) + len(allData) + mountPointCount).To(BeNumerically(">", 0))
			})
		})
	})

	When("testing mount point change callbacks", func() {
		var (
			mountPointCallbackCalled bool
			lastOldMP, lastNewMP     *cache.MountPoint
			initialMountPoint        cache.MountPoint
		)

		BeforeEach(func() {
			mountPointCallbackCalled = false
			lastOldMP = nil
			lastNewMP = nil

			// Set up mock expectations that also track calls
			mockCallbacks.EXPECT().
				OnCacheChanged(gomock.Any()).
				AnyTimes().
				Do(func(change cache.CacheChange) {
					mountPointCallbackCalled = true
					lastOldMP = change.MountPointChange.Old
					lastNewMP = change.MountPointChange.New
				})

			// Add an initial mount point for tests that need it
			initialMountPoint = cache.MountPoint{
				Device:     "/dev/sda1",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/test-pvc/mount",
				FSType:     "ext4",
				Options:    []string{"rw"},
			}
			c.ReplaceAllMountPoints([]cache.MountPoint{initialMountPoint})
		})

		It("should call mount point change callbacks when mount points are added", func() {
			// Reset callback flag since BeforeEach already added a mount point
			mountPointCallbackCalled = false

			// Add a new mount point (different from the initial one)
			newMountPoint := cache.MountPoint{
				Device:     "/dev/sda2",
				MountPoint: "/var/lib/kubelet/pods/test-pod2/volumes/kubernetes.io~csi/test-pvc2/mount",
				FSType:     "xfs",
				Options:    []string{"rw", "noatime"},
			}

			c.ReplaceAllMountPoints([]cache.MountPoint{initialMountPoint, newMountPoint})

			// Verify that mount point callback was called
			Expect(mountPointCallbackCalled).To(BeTrue(), "Mount point callback should have been called")
			Expect(lastOldMP).To(BeNil(), "Old mount point should be nil for new mount")
			Expect(lastNewMP).NotTo(BeNil(), "New mount point should not be nil")
			Expect(lastNewMP.Device).To(Equal("/dev/sda2"))
			Expect(lastNewMP.MountPoint).To(Equal("/var/lib/kubelet/pods/test-pod2/volumes/kubernetes.io~csi/test-pvc2/mount"))
		})

		It("should call mount point change callbacks when mount points are modified", func() {
			// Reset callback flag
			mountPointCallbackCalled = false

			// Modify the mount point
			modifiedMountPoint := cache.MountPoint{
				Device:     "/dev/sda1",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/test-pvc/mount",
				FSType:     "ext4",
				Options:    []string{"rw", "noatime"}, // Modified options
			}
			c.ReplaceAllMountPoints([]cache.MountPoint{modifiedMountPoint})

			// Verify that mount point callback was called for modification
			Expect(mountPointCallbackCalled).To(BeTrue(), "Mount point callback should have been called for modification")
			Expect(lastOldMP).NotTo(BeNil(), "Old mount point should not be nil for modification")
			Expect(lastNewMP).NotTo(BeNil(), "New mount point should not be nil for modification")
			Expect(lastOldMP.Options).To(Equal([]string{"rw"}))
			Expect(lastNewMP.Options).To(Equal([]string{"rw", "noatime"}))
		})

		It("should call mount point change callbacks when mount points are removed", func() {
			// Reset callback flag
			mountPointCallbackCalled = false

			// Remove the mount point by replacing with empty list
			c.ReplaceAllMountPoints([]cache.MountPoint{})

			// Verify that mount point callback was called for removal
			Expect(mountPointCallbackCalled).To(BeTrue(), "Mount point callback should have been called for removal")
			Expect(lastOldMP).NotTo(BeNil(), "Old mount point should not be nil for removal")
			Expect(lastNewMP).To(BeNil(), "New mount point should be nil for removal")
			Expect(lastOldMP.Device).To(Equal("/dev/sda1"))
		})

		It("should not call callbacks when mount points are identical", func() {
			// Reset callback flag
			mountPointCallbackCalled = false

			// Replace with identical mount point
			identicalMountPoint := cache.MountPoint{
				Device:     "/dev/sda1",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/test-pvc/mount",
				FSType:     "ext4",
				Options:    []string{"rw"},
			}
			c.ReplaceAllMountPoints([]cache.MountPoint{identicalMountPoint})

			// Verify that mount point callback was NOT called for identical mount points
			Expect(mountPointCallbackCalled).To(BeFalse(), "Mount point callback should not have been called for identical mount points")
		})
	})

	When("testing mount status callbacks", func() {
		It("should call mount status changed callback when mount status is added", func() {
			// Set up expectations for mount status callback
			expectedStatus := cache.NewMountStatusOK()
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{MountStatusChange: cache.MountStatusChange{Key: "/mnt/test", New: &expectedStatus}})

			// Add mount status
			c.SetMountStatus("/mnt/test", expectedStatus)

			// Verify mount status was set
			status, exists := c.GetMountStatus("/mnt/test")
			Expect(exists).To(BeTrue())
			Expect(status.IsOK()).To(BeTrue())
		})

		It("should call mount status changed callback when mount status is modified", func() {
			// Set up expectations for initial mount status
			expectedInitialStatus := cache.NewMountStatusOK()
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{MountStatusChange: cache.MountStatusChange{Key: "/mnt/test", New: &expectedInitialStatus}})

			// First set initial mount status
			c.SetMountStatus("/mnt/test", expectedInitialStatus)

			// Set up expectations for modification
			expectedOldStatus := cache.NewMountStatusOK()
			expectedNewStatus := cache.NewMountStatusError("Mount is not writable")
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{MountStatusChange: cache.MountStatusChange{Key: "/mnt/test", Old: &expectedOldStatus, New: &expectedNewStatus}})

			// Modify mount status
			c.SetMountStatus("/mnt/test", expectedNewStatus)

			// Verify mount status was modified
			status, exists := c.GetMountStatus("/mnt/test")
			Expect(exists).To(BeTrue())
			Expect(status.IsOK()).To(BeFalse())
			Expect(status.GetReason()).To(Equal("Mount is not writable"))
		})

		It("should call mount status changed callback when mount status is removed", func() {
			// Set up expectations for initial mount status
			expectedInitialStatus := cache.NewMountStatusOK()
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{MountStatusChange: cache.MountStatusChange{Key: "/mnt/test", New: &expectedInitialStatus}})

			// First set initial mount status
			c.SetMountStatus("/mnt/test", expectedInitialStatus)

			// Set up expectations for removal
			expectedOldStatus := cache.NewMountStatusOK()
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{MountStatusChange: cache.MountStatusChange{Key: "/mnt/test", Old: &expectedOldStatus}})

			// Remove mount status
			err := c.RemoveMountStatus("/mnt/test")
			Expect(err).NotTo(HaveOccurred())

			// Verify mount status was removed
			_, exists := c.GetMountStatus("/mnt/test")
			Expect(exists).To(BeFalse())
		})

		It("should not call callback when setting same mount status", func() {
			// Set up expectations for initial mount status
			expectedInitialStatus := cache.NewMountStatusOK()
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{MountStatusChange: cache.MountStatusChange{Key: "/mnt/test", New: &expectedInitialStatus}})

			// First set initial mount status
			c.SetMountStatus("/mnt/test", expectedInitialStatus)

			// Set up expectations - should not be called for same value
			// No expectations set, so any call would fail the test

			// Set same mount status
			c.SetMountStatus("/mnt/test", expectedInitialStatus)

			// Verify mount status is still set
			status, exists := c.GetMountStatus("/mnt/test")
			Expect(exists).To(BeTrue())
			Expect(status.IsOK()).To(BeTrue())
		})
	})

	When("testing error handling scenarios", func() {
		It("should handle nil mount point gracefully", func() {
			// This should not panic
			Expect(func() {
				replaceAllMountPoints(nil)
			}).NotTo(Panic())
		})

		It("should handle nil udev data gracefully", func() {
			// This should not panic
			Expect(func() {
				replaceUdevData(nil)
			}).NotTo(Panic())
		})

		It("should handle empty device ID gracefully", func() {
			// This should not panic
			Expect(func() {
				replaceUdevData(map[cache.DeviceID]cache.UdevData{})
			}).NotTo(Panic())
		})

		It("should handle empty device name gracefully", func() {
			// This should not panic
			Expect(func() {
				c.RemoveMultipathInfo("")
			}).NotTo(Panic())
		})

		It("should handle empty mount point path gracefully", func() {
			// This should not panic
			Expect(func() {
				_ = c.RemoveMountStatus("")
			}).NotTo(Panic())
		})

		It("should call callbacks when removing existing data", func() {
			// Set up expectations for both initial setup and removal
			mockCallbacks.EXPECT().
				OnCacheChanged(gomock.Any()).
				MinTimes(2) // At least 2 calls: one for setup, one for removal

			// Set up some initial data
			initialMountPoint := cache.MountPoint{
				Device:     "/dev/sda1",
				MountPoint: "/mnt/test",
				FSType:     "ext4",
				Options:    []string{"rw"},
			}
			c.ReplaceAllMountPoints([]cache.MountPoint{initialMountPoint})

			// This should trigger callbacks for removal
			c.ReplaceAllMountPoints([]cache.MountPoint{})
		})
	})

	When("testing boundary conditions", func() {
		It("should handle very long mount point paths", func() {
			longPath := strings.Repeat("/very/long/path/", 100) + "end"
			mountPoint := cache.MountPoint{
				Device:     "/dev/sda1",
				MountPoint: longPath,
				FSType:     "ext4",
				Options:    []string{"rw"},
			}

			// Set up expectations
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &mountPoint}})

			replaceAllMountPoints([]cache.MountPoint{mountPoint})

			// Verify mount point was stored
			retrieved := c.GetMountPoint(longPath)
			Expect(retrieved).NotTo(BeNil())
			Expect(retrieved.MountPoint).To(Equal(longPath))
		})

		It("should handle mount points with special characters", func() {
			specialPath := "/mnt/test with spaces & symbols!@#$%^&*()"
			mountPoint := cache.MountPoint{
				Device:     "/dev/sda1",
				MountPoint: specialPath,
				FSType:     "ext4",
				Options:    []string{"rw", "noatime"},
			}

			// Set up expectations
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &mountPoint}})

			replaceAllMountPoints([]cache.MountPoint{mountPoint})

			// Verify mount point was stored
			retrieved := c.GetMountPoint(specialPath)
			Expect(retrieved).NotTo(BeNil())
			Expect(retrieved.MountPoint).To(Equal(specialPath))
		})

		It("should handle udev data with many properties", func() {
			// Create udev data with many properties
			properties := make(map[string]string)
			for i := 0; i < 100; i++ {
				properties[fmt.Sprintf("PROP_%d", i)] = fmt.Sprintf("value_%d", i)
			}

			udevData := cache.UdevData{
				DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
				Properties: properties,
				Devlinks:   []string{"/dev/disk/by-id/test1", "/dev/disk/by-id/test2"},
			}

			// Set up expectations
			mockCallbacks.EXPECT().
				OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &udevData}})

			replaceUdevData(map[cache.DeviceID]cache.UdevData{udevData.DeviceID: udevData})

			// Verify udev data was stored
			retrieved, exists := c.GetUdevData(cache.DeviceID{Major: 8, Minor: 1})
			Expect(exists).To(BeTrue())
			Expect(len(retrieved.Properties)).To(Equal(100))
		})
	})

	When("testing DRBD resources", func() {
		When("storing DRBD resources", func() {
			BeforeEach(func() {
				// Set up expectations for DRBD resource callbacks
				expectedResource1 := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
						{Minor: 2},
					},
				}
				expectedResource2 := drbdutils.Resource{
					Name: "resource2",
					Devices: []drbdutils.Device{
						{Minor: 3},
					},
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &expectedResource1}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &expectedResource2}})

				drbdStatus := map[string]drbdutils.Resource{
					"resource1": expectedResource1,
					"resource2": expectedResource2,
				}
				replaceDRBDStatus(drbdStatus)
			})

			It("should store and retrieve DRBD resources", func() {
				resource1, exists := c.GetDRBDResource("resource1")
				Expect(exists).To(BeTrue())
				Expect(resource1.Name).To(Equal("resource1"))
				Expect(len(resource1.Devices)).To(Equal(2))
				Expect(resource1.Devices[0].Minor).To(Equal(1))
				Expect(resource1.Devices[1].Minor).To(Equal(2))

				resource2, exists := c.GetDRBDResource("resource2")
				Expect(exists).To(BeTrue())
				Expect(resource2.Name).To(Equal("resource2"))
				Expect(len(resource2.Devices)).To(Equal(1))
				Expect(resource2.Devices[0].Minor).To(Equal(3))
			})

			It("should return false for non-existent DRBD resource", func() {
				_, exists := c.GetDRBDResource("nonexistent")
				Expect(exists).To(BeFalse())
			})

			It("should return all DRBD resources", func() {
				allResources := c.GetAllDRBDResources()
				Expect(len(allResources)).To(Equal(2))
				Expect(allResources["resource1"].Name).To(Equal("resource1"))
				Expect(allResources["resource2"].Name).To(Equal("resource2"))
			})

			It("should find DRBD resource by minor number", func() {
				// Test finding resource by minor number 1
				resource, found := c.FindDRBDResourceByMinor(1)
				Expect(found).To(BeTrue())
				Expect(resource.Name).To(Equal("resource1"))
				Expect(len(resource.Devices)).To(Equal(2))

				// Test finding resource by minor number 3
				resource, found = c.FindDRBDResourceByMinor(3)
				Expect(found).To(BeTrue())
				Expect(resource.Name).To(Equal("resource2"))
				Expect(len(resource.Devices)).To(Equal(1))

				// Test finding resource by minor number 2 (second device in resource1)
				resource, found = c.FindDRBDResourceByMinor(2)
				Expect(found).To(BeTrue())
				Expect(resource.Name).To(Equal("resource1"))
			})

			It("should return false when minor number not found", func() {
				_, found := c.FindDRBDResourceByMinor(999)
				Expect(found).To(BeFalse())
			})

			It("should return first matching resource when multiple resources have same minor", func() {
				// Add another resource with the same minor number
				duplicateResource := drbdutils.Resource{
					Name: "duplicate",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}

				// Set up expectations for the new resource and resource removal
				// resource1 is identical, so no callback expected for it
				expectedOldResource2 := drbdutils.Resource{
					Name: "resource2",
					Devices: []drbdutils.Device{
						{Minor: 3},
					},
				}
				expectedNewDuplicate := drbdutils.Resource{
					Name: "duplicate",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}

				// Expect callbacks for resource removal and new resource
				// resource1 is identical, so no callback expected
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{Old: &expectedOldResource2}}) // resource2 is removed
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &expectedNewDuplicate}})

				drbdStatus := map[string]drbdutils.Resource{
					"resource1": {
						Name: "resource1",
						Devices: []drbdutils.Device{
							{Minor: 1},
							{Minor: 2},
						},
					},
					"duplicate": duplicateResource,
				}
				replaceDRBDStatus(drbdStatus)

				// Should find the first resource with minor 1
				resource, found := c.FindDRBDResourceByMinor(1)
				Expect(found).To(BeTrue())
				// The order depends on map iteration, but we should get one of them
				Expect(resource.Name).To(Or(Equal("resource1"), Equal("duplicate")))
			})
		})

		When("modifying DRBD resources", func() {
			BeforeEach(func() {
				// Add initial resource
				initialResource := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &initialResource}})

				drbdStatus := map[string]drbdutils.Resource{
					"resource1": initialResource,
				}
				replaceDRBDStatus(drbdStatus)
			})

			It("should trigger callbacks when modifying existing DRBD resource", func() {
				// Modify the resource
				modifiedResource := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
						{Minor: 2}, // Added new device
					},
				}

				// Set up expectations for modification
				expectedOldResource := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{Old: &expectedOldResource, New: &modifiedResource}})

				drbdStatus := map[string]drbdutils.Resource{
					"resource1": modifiedResource,
				}
				replaceDRBDStatus(drbdStatus)

				// Verify resource was modified
				resource, exists := c.GetDRBDResource("resource1")
				Expect(exists).To(BeTrue())
				Expect(len(resource.Devices)).To(Equal(2))
			})

			It("should trigger callbacks when removing DRBD resource", func() {
				// Set up expectations for removal
				expectedOldResource := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{Old: &expectedOldResource}})

				// Remove the resource
				replaceDRBDStatus(map[string]drbdutils.Resource{})

				// Verify resource was removed
				_, exists := c.GetDRBDResource("resource1")
				Expect(exists).To(BeFalse())
			})

			It("should handle empty DRBD status gracefully", func() {
				// Set up expectations for removal
				expectedOldResource := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{Old: &expectedOldResource}})

				// Replace with empty status
				replaceDRBDStatus(map[string]drbdutils.Resource{})

				// Verify all resources were removed
				allResources := c.GetAllDRBDResources()
				Expect(len(allResources)).To(Equal(0))
			})
		})

		When("testing DRBD resource edge cases", func() {
			It("should handle DRBD resource with no devices", func() {
				resource := drbdutils.Resource{
					Name:    "empty_resource",
					Devices: []drbdutils.Device{},
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &resource}})

				drbdStatus := map[string]drbdutils.Resource{
					"empty_resource": resource,
				}
				replaceDRBDStatus(drbdStatus)

				// Should not find any minor numbers
				_, found := c.FindDRBDResourceByMinor(1)
				Expect(found).To(BeFalse())

				// But should be able to get the resource by name
				retrievedResource, exists := c.GetDRBDResource("empty_resource")
				Expect(exists).To(BeTrue())
				Expect(retrievedResource.Name).To(Equal("empty_resource"))
				Expect(len(retrievedResource.Devices)).To(Equal(0))
			})

			It("should handle DRBD resource with nil devices", func() {
				resource := drbdutils.Resource{
					Name:    "nil_devices_resource",
					Devices: nil,
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &resource}})

				drbdStatus := map[string]drbdutils.Resource{
					"nil_devices_resource": resource,
				}
				replaceDRBDStatus(drbdStatus)

				// Should not find any minor numbers
				_, found := c.FindDRBDResourceByMinor(1)
				Expect(found).To(BeFalse())

				// But should be able to get the resource by name
				retrievedResource, exists := c.GetDRBDResource("nil_devices_resource")
				Expect(exists).To(BeTrue())
				Expect(retrievedResource.Name).To(Equal("nil_devices_resource"))
				Expect(retrievedResource.Devices).To(BeNil())
			})

			It("should handle edge case minor numbers", func() {
				resource := drbdutils.Resource{
					Name: "edge_case_minor",
					Devices: []drbdutils.Device{
						{Minor: 0},
						{Minor: 1},
						{Minor: 255},
					},
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &resource}})

				drbdStatus := map[string]drbdutils.Resource{
					"edge_case_minor": resource,
				}
				replaceDRBDStatus(drbdStatus)

				// Should find valid minor numbers
				_, found := c.FindDRBDResourceByMinor(0)
				Expect(found).To(BeTrue())

				_, found = c.FindDRBDResourceByMinor(1)
				Expect(found).To(BeTrue())

				_, found = c.FindDRBDResourceByMinor(255)
				Expect(found).To(BeTrue())

				// Should not find non-existent minor numbers
				_, found = c.FindDRBDResourceByMinor(999)
				Expect(found).To(BeFalse())
			})

			It("should handle very large minor numbers", func() {
				resource := drbdutils.Resource{
					Name: "large_minor",
					Devices: []drbdutils.Device{
						{Minor: 999999},
					},
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &resource}})

				drbdStatus := map[string]drbdutils.Resource{
					"large_minor": resource,
				}
				replaceDRBDStatus(drbdStatus)

				// Should find the large minor number
				resource, found := c.FindDRBDResourceByMinor(999999)
				Expect(found).To(BeTrue())
				Expect(resource.Name).To(Equal("large_minor"))
			})
		})

		When("testing DRBD resource concurrency", func() {
			It("should handle concurrent DRBD resource operations safely", func() {
				var wg sync.WaitGroup
				numGoroutines := 10

				// Set up basic expectations for concurrent operations
				mockCallbacks.EXPECT().
					OnCacheChanged(gomock.Any()).
					AnyTimes()

				// Concurrent DRBD resource operations
				wg.Add(numGoroutines)
				for i := 0; i < numGoroutines; i++ {
					go func(id int) {
						defer wg.Done()
						resource := drbdutils.Resource{
							Name: fmt.Sprintf("resource%d", id),
							Devices: []drbdutils.Device{
								{Minor: id},
							},
						}
						drbdStatus := map[string]drbdutils.Resource{
							fmt.Sprintf("resource%d", id): resource,
						}
						c.ReplaceDRBDStatus(drbdStatus)
						c.GetDRBDResource(fmt.Sprintf("resource%d", id))
						c.GetAllDRBDResources()
						c.FindDRBDResourceByMinor(id)
					}(i)
				}

				wg.Wait()

				// Verify final state is consistent
				allResources := c.GetAllDRBDResources()
				Expect(len(allResources)).To(BeNumerically(">", 0))
			})
		})
	})

	When("testing UdevData methods", func() {
		When("testing GetSequenceNumber", func() {
			It("should return sequence number when SEQNUM property exists and is valid", func() {
				udevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"SEQNUM": "12345",
						"MAJOR":  "8",
						"MINOR":  "1",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				seqNum, err := udevData.GetSequenceNumber()
				Expect(err).ToNot(HaveOccurred())
				Expect(seqNum).To(Equal(uint64(12345)))
			})

			It("should return error when SEQNUM property is missing", func() {
				udevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"MAJOR": "8",
						"MINOR": "1",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				seqNum, err := udevData.GetSequenceNumber()
				Expect(err).To(HaveOccurred())
				Expect(err).To(Equal(cache.ErrSequenceNumberNotFound))
				Expect(seqNum).To(Equal(uint64(0)))
			})

			It("should return error when SEQNUM property is empty", func() {
				udevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"SEQNUM": "",
						"MAJOR":  "8",
						"MINOR":  "1",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				seqNum, err := udevData.GetSequenceNumber()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to parse SEQNUM"))
				Expect(seqNum).To(Equal(uint64(0)))
			})

			It("should return error when SEQNUM property contains invalid value", func() {
				udevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"SEQNUM": "invalid",
						"MAJOR":  "8",
						"MINOR":  "1",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				seqNum, err := udevData.GetSequenceNumber()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to parse SEQNUM 'invalid'"))
				Expect(seqNum).To(Equal(uint64(0)))
			})

			It("should handle large sequence numbers", func() {
				udevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"SEQNUM": "18446744073709551615", // max uint64
						"MAJOR":  "8",
						"MINOR":  "1",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				seqNum, err := udevData.GetSequenceNumber()
				Expect(err).ToNot(HaveOccurred())
				Expect(seqNum).To(Equal(uint64(18446744073709551615)))
			})

			It("should handle zero sequence number", func() {
				udevData := cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"SEQNUM": "0",
						"MAJOR":  "8",
						"MINOR":  "1",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				seqNum, err := udevData.GetSequenceNumber()
				Expect(err).ToNot(HaveOccurred())
				Expect(seqNum).To(Equal(uint64(0)))
			})
		})

		When("testing Equals method", func() {
			It("should return true when both UdevData objects are nil", func() {
				var udevData1 *cache.UdevData
				var udevData2 *cache.UdevData

				result := udevData1.Equals(udevData2)
				Expect(result).To(BeTrue())
			})

			It("should return false when one UdevData object is nil and the other is not", func() {
				var udevData1 *cache.UdevData
				udevData2 := &cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"MAJOR": "8",
						"MINOR": "1",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				result1 := udevData1.Equals(udevData2)
				Expect(result1).To(BeFalse())

				result2 := udevData2.Equals(udevData1)
				Expect(result2).To(BeFalse())
			})

			It("should return true when both UdevData objects are identical", func() {
				udevData1 := &cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"MAJOR":  "8",
						"MINOR":  "1",
						"SEQNUM": "12345",
					},
					Devlinks: []string{"/dev/sda1", "/dev/disk/by-uuid/test"},
				}

				udevData2 := &cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"MAJOR":  "8",
						"MINOR":  "1",
						"SEQNUM": "12345",
					},
					Devlinks: []string{"/dev/sda1", "/dev/disk/by-uuid/test"},
				}

				result := udevData1.Equals(udevData2)
				Expect(result).To(BeTrue())
			})

			It("should return false when DeviceID differs", func() {
				udevData1 := &cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"MAJOR": "8",
						"MINOR": "1",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				udevData2 := &cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 2},
					Properties: map[string]string{
						"MAJOR": "8",
						"MINOR": "2",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				result := udevData1.Equals(udevData2)
				Expect(result).To(BeFalse())
			})

			It("should return false when Properties differ", func() {
				udevData1 := &cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"MAJOR":  "8",
						"MINOR":  "1",
						"SEQNUM": "12345",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				udevData2 := &cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"MAJOR":  "8",
						"MINOR":  "1",
						"SEQNUM": "54321",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				result := udevData1.Equals(udevData2)
				Expect(result).To(BeFalse())
			})

			It("should return false when Symlinks differ", func() {
				udevData1 := &cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"MAJOR": "8",
						"MINOR": "1",
					},
					Devlinks: []string{"/dev/sda1"},
				}

				udevData2 := &cache.UdevData{
					DeviceID: cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{
						"MAJOR": "8",
						"MINOR": "1",
					},
					Devlinks: []string{"/dev/sda1", "/dev/disk/by-uuid/test"},
				}

				result := udevData1.Equals(udevData2)
				Expect(result).To(BeFalse())
			})

			It("should return true when both objects have empty Properties and Symlinks", func() {
				udevData1 := &cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{},
					Devlinks:   []string{},
				}

				udevData2 := &cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{},
					Devlinks:   []string{},
				}

				result := udevData1.Equals(udevData2)
				Expect(result).To(BeTrue())
			})

			It("should handle nil Properties and Symlinks", func() {
				udevData1 := &cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: nil,
					Devlinks:   nil,
				}

				udevData2 := &cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: nil,
					Devlinks:   nil,
				}

				result := udevData1.Equals(udevData2)
				Expect(result).To(BeTrue())
			})

			It("should return true when one has nil Properties and other has empty Properties (maps.Equal treats them as equal)", func() {
				udevData1 := &cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: nil,
					Devlinks:   []string{},
				}

				udevData2 := &cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{},
					Devlinks:   []string{},
				}

				result := udevData1.Equals(udevData2)
				Expect(result).To(BeTrue())
			})
		})
	})

	When("testing GetStatus functionality", func() {
		When("cache is initially created", func() {
			It("should return status with all flags false", func() {
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeFalse())
			})
		})

		When("mount points are scanned", func() {
			It("should set MountPointsScanned flag to true when ReplaceAllMountPoints is called", func() {
				// Initially all flags should be false
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())

				// Set up expectations for mount point callback
				expectedMountPoint := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/mnt/test",
					FSType:     "ext4",
					Options:    []string{"rw"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &expectedMountPoint}})

				// Replace mount points
				devices := []cache.MountPoint{expectedMountPoint}
				replaceAllMountPoints(devices)

				// Verify MountPointsScanned flag is set to true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeFalse())
			})

			It("should keep MountPointsScanned flag true on subsequent ReplaceAllMountPoints calls", func() {
				// First call to set the flag
				expectedMountPoint1 := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/mnt/test1",
					FSType:     "ext4",
					Options:    []string{"rw"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &expectedMountPoint1}})

				replaceAllMountPoints([]cache.MountPoint{expectedMountPoint1})

				// Verify flag is set
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())

				// Second call should keep the flag true
				expectedMountPoint2 := cache.MountPoint{
					Device:     "/dev/sda2",
					MountPoint: "/mnt/test2",
					FSType:     "xfs",
					Options:    []string{"rw"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{Old: &expectedMountPoint1}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &expectedMountPoint2}})

				replaceAllMountPoints([]cache.MountPoint{expectedMountPoint2})

				// Verify flag remains true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
			})
		})

		When("udev data is scanned", func() {
			It("should set UdevDataScanned flag to true when ReplaceUdevData is called", func() {
				// Initially all flags should be false
				status := c.GetStatus()
				Expect(status.UdevDataScanned).To(BeFalse())

				// Set up expectations for udev data callback
				expectedUdevData := cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{"ID_FS_TYPE": "ext4"},
					Devlinks:   []string{"/dev/disk/by-uuid/test"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &expectedUdevData}})

				// Replace udev data
				udevDataMap := map[cache.DeviceID]cache.UdevData{
					{Major: 8, Minor: 1}: expectedUdevData,
				}
				replaceUdevData(udevDataMap)

				// Verify UdevDataScanned flag is set to true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeFalse())
			})

			It("should keep UdevDataScanned flag true on subsequent ReplaceUdevData calls", func() {
				// First call to set the flag
				expectedUdevData1 := cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{"ID_FS_TYPE": "ext4"},
					Devlinks:   []string{"/dev/disk/by-uuid/test1"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &expectedUdevData1}})

				replaceUdevData(map[cache.DeviceID]cache.UdevData{
					{Major: 8, Minor: 1}: expectedUdevData1,
				})

				// Verify flag is set
				status := c.GetStatus()
				Expect(status.UdevDataScanned).To(BeTrue())

				// Second call should keep the flag true
				expectedUdevData2 := cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 2},
					Properties: map[string]string{"ID_FS_TYPE": "xfs"},
					Devlinks:   []string{"/dev/disk/by-uuid/test2"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{Old: &expectedUdevData1}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &expectedUdevData2}})

				replaceUdevData(map[cache.DeviceID]cache.UdevData{
					{Major: 8, Minor: 2}: expectedUdevData2,
				})

				// Verify flag remains true
				status = c.GetStatus()
				Expect(status.UdevDataScanned).To(BeTrue())
			})
		})

		When("DRBD status is scanned", func() {
			It("should set DRBDStatusScanned flag to true when ReplaceDRBDStatus is called", func() {
				// Initially all flags should be false
				status := c.GetStatus()
				Expect(status.DRBDStatusScanned).To(BeFalse())

				// Set up expectations for DRBD resource callback
				expectedResource := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &expectedResource}})

				// Replace DRBD status
				drbdStatus := map[string]drbdutils.Resource{
					"resource1": expectedResource,
				}
				replaceDRBDStatus(drbdStatus)

				// Verify DRBDStatusScanned flag is set to true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeTrue())
			})

			It("should keep DRBDStatusScanned flag true on subsequent ReplaceDRBDStatus calls", func() {
				// First call to set the flag
				expectedResource1 := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &expectedResource1}})

				replaceDRBDStatus(map[string]drbdutils.Resource{
					"resource1": expectedResource1,
				})

				// Verify flag is set
				status := c.GetStatus()
				Expect(status.DRBDStatusScanned).To(BeTrue())

				// Second call should keep the flag true
				expectedResource2 := drbdutils.Resource{
					Name: "resource2",
					Devices: []drbdutils.Device{
						{Minor: 2},
					},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{Old: &expectedResource1}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &expectedResource2}})

				replaceDRBDStatus(map[string]drbdutils.Resource{
					"resource2": expectedResource2,
				})

				// Verify flag remains true
				status = c.GetStatus()
				Expect(status.DRBDStatusScanned).To(BeTrue())
			})
		})

		When("multiple scanning operations are performed", func() {
			It("should set multiple flags to true independently", func() {
				// Initially all flags should be false
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeFalse())

				// Set up expectations for mount points
				expectedMountPoint := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/mnt/test",
					FSType:     "ext4",
					Options:    []string{"rw"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &expectedMountPoint}})

				// Scan mount points
				replaceAllMountPoints([]cache.MountPoint{expectedMountPoint})

				// Verify only MountPointsScanned is true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeFalse())

				// Set up expectations for udev data
				expectedUdevData := cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{"ID_FS_TYPE": "ext4"},
					Devlinks:   []string{"/dev/disk/by-uuid/test"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &expectedUdevData}})

				// Scan udev data
				replaceUdevData(map[cache.DeviceID]cache.UdevData{
					{Major: 8, Minor: 1}: expectedUdevData,
				})

				// Verify both MountPointsScanned and UdevDataScanned are true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeFalse())

				// Set up expectations for DRBD status
				expectedResource := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &expectedResource}})

				// Scan DRBD status
				replaceDRBDStatus(map[string]drbdutils.Resource{
					"resource1": expectedResource,
				})

				// Verify all flags are true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeTrue())
			})
		})

		When("testing GetStatus thread safety", func() {
			It("should handle concurrent GetStatus calls safely", func() {
				var wg sync.WaitGroup
				numGoroutines := 10

				// Set up some data to make the cache non-empty
				expectedMountPoint := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/mnt/test",
					FSType:     "ext4",
					Options:    []string{"rw"},
				}
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &expectedMountPoint}})

				replaceAllMountPoints([]cache.MountPoint{expectedMountPoint})

				// Concurrent GetStatus calls
				wg.Add(numGoroutines)
				for i := 0; i < numGoroutines; i++ {
					go func() {
						defer wg.Done()
						status := c.GetStatus()
						// Verify the status is consistent
						Expect(status.MountPointsScanned).To(BeTrue())
					}()
				}

				wg.Wait()
			})

			It("should handle concurrent GetStatus calls with concurrent modifications", func() {
				var wg sync.WaitGroup
				numGoroutines := 10

				// Set up expectations for concurrent operations
				mockCallbacks.EXPECT().
					OnCacheChanged(gomock.Any()).
					AnyTimes()

				// Concurrent GetStatus calls and modifications
				wg.Add(numGoroutines * 2)
				for i := 0; i < numGoroutines; i++ {
					// GetStatus goroutines
					go func() {
						defer wg.Done()
						status := c.GetStatus()
						// Status should be valid (no panic)
						_ = status
					}()

					// Modification goroutines
					go func(id int) {
						defer wg.Done()
						// Modify mount points
						devices := []cache.MountPoint{
							{
								Device:     fmt.Sprintf("/dev/sda%d", id),
								MountPoint: fmt.Sprintf("/mnt%d", id),
								FSType:     "ext4",
								Options:    []string{"rw"},
							},
						}
						c.ReplaceAllMountPoints(devices)

						// Modify udev data
						udevData := cache.UdevData{
							DeviceID:   cache.DeviceID{Major: 8, Minor: id},
							Properties: map[string]string{"ID_FS_TYPE": "ext4"},
							Devlinks:   []string{fmt.Sprintf("/dev/disk/by-uuid/test%d", id)},
						}
						c.ReplaceUdevData(map[cache.DeviceID]cache.UdevData{
							{Major: 8, Minor: id}: udevData,
						})

						// Modify DRBD status
						resource := drbdutils.Resource{
							Name: fmt.Sprintf("resource%d", id),
							Devices: []drbdutils.Device{
								{Minor: id},
							},
						}
						c.ReplaceDRBDStatus(map[string]drbdutils.Resource{
							fmt.Sprintf("resource%d", id): resource,
						})
					}(i)
				}

				wg.Wait()

				// Verify final state is consistent
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeTrue())
			})
		})

		When("testing empty operations", func() {
			It("should set MountPointsScanned flag when ReplaceAllMountPoints is called with empty slice", func() {
				// Initially all flags should be false
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())

				// Replace with empty mount points should still set the flag
				replaceAllMountPoints([]cache.MountPoint{})

				// Verify MountPointsScanned flag is set to true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeFalse())
			})

			It("should trigger status change callback when MountPointsScanned changes from false to true", func() {
				// Set up expectations for status change callback
				expectedOldStatus := cache.Status{
					MountPointsScanned: false,
					UdevDataScanned:    false,
					DRBDStatusScanned:  false,
				}
				expectedNewStatus := cache.Status{
					MountPointsScanned: true,
					UdevDataScanned:    false,
					DRBDStatusScanned:  false,
				}

				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{
						StatusChange: cache.StatusChange{
							Old: expectedOldStatus,
							New: expectedNewStatus,
						},
					})

				// Initially all flags should be false
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())

				// Replace with empty mount points should trigger status change callback
				c.ReplaceAllMountPoints([]cache.MountPoint{})

				// Verify MountPointsScanned flag is set to true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
			})

			It("should not trigger status change callback when status does not change", func() {
				// First call to set MountPointsScanned to true
				replaceAllMountPoints([]cache.MountPoint{})

				// Second call with empty mount points should not trigger callback since status is already true
				// No expectations set, so any callback would cause test failure
				c.ReplaceAllMountPoints([]cache.MountPoint{})

				// Verify MountPointsScanned flag is still true
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
			})

			It("should test StatusChange structure functionality", func() {
				// Test StatusChange with no change
				noChange := cache.StatusChange{
					Old: cache.Status{false, false, false},
					New: cache.Status{false, false, false},
				}
				Expect(noChange.HasChange()).To(BeFalse())

				// Test StatusChange with change
				withChange := cache.StatusChange{
					Old: cache.Status{false, false, false},
					New: cache.Status{true, false, false},
				}
				Expect(withChange.HasChange()).To(BeTrue())

				// Test StatusChange with same values (no change)
				sameValues := cache.StatusChange{
					Old: cache.Status{true, false, false},
					New: cache.Status{true, false, false},
				}
				Expect(sameValues.HasChange()).To(BeFalse())
			})

			It("should set UdevDataScanned flag when ReplaceUdevData is called with empty map", func() {
				// Initially all flags should be false
				status := c.GetStatus()
				Expect(status.UdevDataScanned).To(BeFalse())

				// Replace with empty udev data should still set the flag
				replaceUdevData(map[cache.DeviceID]cache.UdevData{})

				// Verify UdevDataScanned flag is set to true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeFalse())
			})

			It("should set DRBDStatusScanned flag when ReplaceDRBDStatus is called with empty map", func() {
				// Initially all flags should be false
				status := c.GetStatus()
				Expect(status.DRBDStatusScanned).To(BeFalse())

				// Replace with empty DRBD status should still set the flag
				replaceDRBDStatus(map[string]drbdutils.Resource{})

				// Verify DRBDStatusScanned flag is set to true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeTrue())
			})

			It("should set all flags when all empty operations are called", func() {
				// Initially all flags should be false
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeFalse())

				// Use helper functions which will set up the correct expectations

				// Call all empty operations
				replaceAllMountPoints([]cache.MountPoint{})
				replaceUdevData(map[cache.DeviceID]cache.UdevData{})
				replaceDRBDStatus(map[string]drbdutils.Resource{})

				// Verify all flags are set to true
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeTrue())
			})

			It("should keep flags true when replacing data with empty after having data", func() {
				// First add some data to set flags
				expectedMountPoint := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/mnt/test",
					FSType:     "ext4",
					Options:    []string{"rw"},
				}
				expectedUdevData := cache.UdevData{
					DeviceID:   cache.DeviceID{Major: 8, Minor: 1},
					Properties: map[string]string{"ID_FS_TYPE": "ext4"},
					Devlinks:   []string{"/dev/disk/by-uuid/test"},
				}
				expectedResource := drbdutils.Resource{
					Name: "resource1",
					Devices: []drbdutils.Device{
						{Minor: 1},
					},
				}

				// Set up expectations for mount point change
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{New: &expectedMountPoint}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{New: &expectedUdevData}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{New: &expectedResource}})

				// Add initial data
				replaceAllMountPoints([]cache.MountPoint{expectedMountPoint})
				replaceUdevData(map[cache.DeviceID]cache.UdevData{
					{Major: 8, Minor: 1}: expectedUdevData,
				})
				replaceDRBDStatus(map[string]drbdutils.Resource{
					"resource1": expectedResource,
				})

				// Verify all flags are true
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeTrue())

				// Now replace with empty data
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{MountPointChange: cache.MountPointChange{Old: &expectedMountPoint}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{UdevDataChange: cache.UdevDataChange{Old: &expectedUdevData}})
				mockCallbacks.EXPECT().
					OnCacheChanged(cache.CacheChange{DRBDResourceChange: cache.DRBDResourceChange{Old: &expectedResource}})

				replaceAllMountPoints([]cache.MountPoint{})
				replaceUdevData(map[cache.DeviceID]cache.UdevData{})
				replaceDRBDStatus(map[string]drbdutils.Resource{})

				// Verify all flags remain true (they should not be reset)
				status = c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeTrue())
			})
		})

		When("testing empty and nil operations", func() {
			It("should set MountPointsScanned flag when ReplaceAllMountPoints is called with empty slice", func() {
				// Replace with empty mount points should set the flag (proper functionality)
				// Empty mount points
				replaceAllMountPoints([]cache.MountPoint{})
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeFalse())
			})

			It("should set UdevDataScanned flag when ReplaceUdevData is called with empty map", func() {
				// Replace with empty udev data should set the flag (proper functionality)
				// Empty udev data
				replaceUdevData(map[cache.DeviceID]cache.UdevData{})
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeFalse())
			})

			It("should set DRBDStatusScanned flag when ReplaceDRBDStatus is called with empty map", func() {
				// Replace with empty DRBD status should set the flag (proper functionality)
				// Empty DRBD status
				replaceDRBDStatus(map[string]drbdutils.Resource{})
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeTrue())
			})

			It("should set MountPointsScanned flag when ReplaceAllMountPoints is called with nil", func() {
				// Replace with nil should set the flag (proper functionality)
				Expect(func() {
					replaceAllMountPoints(nil)
				}).NotTo(Panic())

				// Verify MountPointsScanned flag is set even with nil input
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeTrue())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeFalse())
			})

			It("should set UdevDataScanned flag when ReplaceUdevData is called with nil", func() {
				// Replace with nil should set the flag (proper functionality)
				Expect(func() {
					replaceUdevData(nil)
				}).NotTo(Panic())

				// Verify UdevDataScanned flag is set even with nil input
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeTrue())
				Expect(status.DRBDStatusScanned).To(BeFalse())
			})

			It("should set DRBDStatusScanned flag when ReplaceDRBDStatus is called with nil", func() {
				// Replace with nil should set the flag (proper functionality)
				Expect(func() {
					replaceDRBDStatus(nil)
				}).NotTo(Panic())

				// Verify DRBDStatusScanned flag is set even with nil input
				status := c.GetStatus()
				Expect(status.MountPointsScanned).To(BeFalse())
				Expect(status.UdevDataScanned).To(BeFalse())
				Expect(status.DRBDStatusScanned).To(BeTrue())
			})
		})
	})
})
