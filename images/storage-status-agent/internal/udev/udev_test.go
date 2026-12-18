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

package udev_test

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pilebones/go-udev/crawler"

	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/udev"
)

var _ = Describe("Udev", func() {
	When("testing parseUdevDataInline", func() {
		When("parsing udev data content", func() {
			It("should correctly parse devlinks without /dev/ prefix", func() {
				content := `S:disk/by-id/dm-name-mpatha
S:mapper/mpatha
E:DM_MULTIPATH_DEVICE_PATH=1
E:MPATH_DEVICE_READY=1
E:ID_FS_TYPE=multipath`

				result, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "253", "MINOR": "1"}, content)
				Expect(err).NotTo(HaveOccurred())

				// Check device ID extraction
				Expect(result.DeviceID.Major).To(Equal(253))
				Expect(result.DeviceID.Minor).To(Equal(1))
				Expect(result.Properties["DM_MULTIPATH_DEVICE_PATH"]).To(Equal("1"))
				Expect(result.Properties["MPATH_DEVICE_READY"]).To(Equal("1"))
				Expect(result.Properties["ID_FS_TYPE"]).To(Equal("multipath"))
				Expect(len(result.Devlinks)).To(Equal(2))
				Expect(result.Devlinks).To(ContainElement("/dev/disk/by-id/dm-name-mpatha"))
				Expect(result.Devlinks).To(ContainElement("/dev/mapper/mpatha"))
				// Ensure devlinks have /dev/ prefix
				for _, symlink := range result.Devlinks {
					Expect(symlink).To(HavePrefix("/dev/"))
				}
			})

			It("should handle empty content", func() {
				content := ""

				result, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "253", "MINOR": "1"}, content)
				Expect(err).NotTo(HaveOccurred())

				// Check device ID extraction
				Expect(result.DeviceID.Major).To(Equal(253))
				Expect(result.DeviceID.Minor).To(Equal(1))
				Expect(len(result.Properties)).To(Equal(2))
				Expect(len(result.Devlinks)).To(Equal(0))
			})

			It("should handle content with only properties", func() {
				content := `E:DM_MULTIPATH_DEVICE_PATH=1
E:MPATH_DEVICE_READY=1`

				result, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "253", "MINOR": "1"}, content)
				Expect(err).NotTo(HaveOccurred())

				// Check device ID extraction
				Expect(result.DeviceID.Major).To(Equal(253))
				Expect(result.DeviceID.Minor).To(Equal(1))
				Expect(result.Properties["DM_MULTIPATH_DEVICE_PATH"]).To(Equal("1"))
				Expect(result.Properties["MPATH_DEVICE_READY"]).To(Equal("1"))
				Expect(len(result.Devlinks)).To(Equal(0))
			})

			It("should return error for invalid device name format", func() {
				content := `E:DM_MULTIPATH_DEVICE_PATH=1`

				_, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "invalid", "MINOR": "format"}, content)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to extract device ID from udev device"))
			})

			It("should return error for device name without colon", func() {
				content := `E:DM_MULTIPATH_DEVICE_PATH=1`

				_, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "253"}, content)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to extract device ID from udev device"))
			})

			It("should return error for non-numeric major device number", func() {
				content := `E:DM_MULTIPATH_DEVICE_PATH=1`

				// cspell:ignore babc
				_, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "abc", "MINOR": "1"}, content)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to extract device ID from udev device"))
			})

			It("should return error for non-numeric minor device number", func() {
				content := `E:DM_MULTIPATH_DEVICE_PATH=1`

				_, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "253", "MINOR": "xyz"}, content)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to extract device ID from udev device"))
			})

			It("should handle device name without 'b' prefix", func() {
				content := `E:DM_MULTIPATH_DEVICE_PATH=1`

				result, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "253", "MINOR": "1"}, content)
				Expect(err).NotTo(HaveOccurred())

				// Check device ID extraction
				Expect(result.DeviceID.Major).To(Equal(253))
				Expect(result.DeviceID.Minor).To(Equal(1))
			})

			It("should parse I: lines for USEC_INITIALIZED property", func() {
				content := `E:DM_MULTIPATH_DEVICE_PATH=1
I:1234567890`

				result, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "253", "MINOR": "1"}, content)
				Expect(err).NotTo(HaveOccurred())

				// Check device ID extraction
				Expect(result.DeviceID.Major).To(Equal(253))
				Expect(result.DeviceID.Minor).To(Equal(1))
				// Check that USEC_INITIALIZED is set from I: line
				Expect(result.Properties["USEC_INITIALIZED"]).To(Equal("1234567890"))
				Expect(result.Properties["DM_MULTIPATH_DEVICE_PATH"]).To(Equal("1"))
			})

			It("should handle devlinks that already have /dev/ prefix", func() {
				content := `S:/dev/disk/by-id/dm-name-mpatha
S:/dev/mapper/mpatha
E:DM_MULTIPATH_DEVICE_PATH=1`

				result, err := udev.ParseUdevDataInline(map[string]string{"MAJOR": "253", "MINOR": "1"}, content)
				Expect(err).NotTo(HaveOccurred())

				// Check device ID extraction
				Expect(result.DeviceID.Major).To(Equal(253))
				Expect(result.DeviceID.Minor).To(Equal(1))
				Expect(len(result.Devlinks)).To(Equal(2))
				Expect(result.Devlinks).To(ContainElement("/dev/disk/by-id/dm-name-mpatha"))
				Expect(result.Devlinks).To(ContainElement("/dev/mapper/mpatha"))
				// Ensure devlinks have /dev/ prefix
				for _, symlink := range result.Devlinks {
					Expect(symlink).To(HavePrefix("/dev/"))
				}
			})
		})
	})

	When("testing JSON marshaling", func() {
		When("marshaling UdevData", func() {
			It("should marshal DeviceID as string in major:minor format", func() {
				data := udev.UdevData{
					DeviceID:   udev.DeviceID{Major: 253, Minor: 1},
					Properties: map[string]string{"MAJOR": "253", "MINOR": "1"},
					Devlinks:   []string{"/dev/disk/by-id/dm-name-mpatha"},
				}

				jsonBytes, err := json.Marshal(data)
				Expect(err).NotTo(HaveOccurred())

				var result map[string]any
				err = json.Unmarshal(jsonBytes, &result)
				Expect(err).NotTo(HaveOccurred())

				// DeviceID should be a string, not an object
				Expect(result["deviceID"]).To(BeAssignableToTypeOf(""))
				Expect(result["deviceID"]).To(Equal("253:1"))
			})

			It("should marshal complete UdevData structure correctly", func() {
				data := udev.UdevData{
					DeviceID: udev.DeviceID{Major: 8, Minor: 0},
					Properties: map[string]string{
						"MAJOR":                    "8",
						"MINOR":                    "0",
						"DM_MULTIPATH_DEVICE_PATH": "1",
						"ID_FS_TYPE":               "ext4",
					},
					Devlinks: []string{
						"/dev/disk/by-id/dm-name-sda",
						"/dev/mapper/sda",
					},
				}

				jsonBytes, err := json.Marshal(data)
				Expect(err).NotTo(HaveOccurred())

				var result map[string]any
				err = json.Unmarshal(jsonBytes, &result)
				Expect(err).NotTo(HaveOccurred())

				// Check DeviceID
				Expect(result["deviceID"]).To(Equal("8:0"))

				// Check Properties
				properties, ok := result["properties"].(map[string]any)
				Expect(ok).To(BeTrue())
				Expect(properties["MAJOR"]).To(Equal("8"))
				Expect(properties["MINOR"]).To(Equal("0"))
				Expect(properties["DM_MULTIPATH_DEVICE_PATH"]).To(Equal("1"))
				Expect(properties["ID_FS_TYPE"]).To(Equal("ext4"))

				// Check Symlinks
				devlinks, ok := result["devlinks"].([]any)
				Expect(ok).To(BeTrue())
				Expect(len(devlinks)).To(Equal(2))
				Expect(devlinks).To(ContainElement("/dev/disk/by-id/dm-name-sda"))
				Expect(devlinks).To(ContainElement("/dev/mapper/sda"))
			})

			It("should handle empty properties and devlinks", func() {
				data := udev.UdevData{
					DeviceID:   udev.DeviceID{Major: 253, Minor: 1},
					Properties: map[string]string{"MAJOR": "253", "MINOR": "1"},
					Devlinks:   []string{},
				}

				jsonBytes, err := json.Marshal(data)
				Expect(err).NotTo(HaveOccurred())

				var result map[string]any
				err = json.Unmarshal(jsonBytes, &result)
				Expect(err).NotTo(HaveOccurred())

				Expect(result["deviceID"]).To(Equal("253:1"))
				properties, ok := result["properties"].(map[string]any)
				Expect(ok).To(BeTrue())
				Expect(len(properties)).To(Equal(2))

				devlinks, ok := result["devlinks"].([]any)
				Expect(ok).To(BeTrue())
				Expect(len(devlinks)).To(Equal(0))
			})

			It("should marshal DeviceID standalone correctly", func() {
				deviceID := udev.DeviceID{Major: 253, Minor: 1}

				jsonBytes, err := json.Marshal(deviceID)
				Expect(err).NotTo(HaveOccurred())

				// DeviceID should be marshaled as a string
				Expect(jsonBytes).To(Equal([]byte(`"253:1"`)))
			})
		})
	})

	When("testing NewUdevDataByUdevEnv", func() {
		It("should extract devlinks from DEVLINKS", func() {
			env := map[string]string{
				"MAJOR":    "8",
				"MINOR":    "1",
				"DEVLINKS": "/dev/disk/by-uuid/test-uuid /dev/disk/by-label/test-label",
			}

			result, err := udev.NewUdevDataByUdevEnv(env)
			Expect(err).NotTo(HaveOccurred())

			Expect(result.DeviceID.Major).To(Equal(8))
			Expect(result.DeviceID.Minor).To(Equal(1))
			Expect(len(result.Devlinks)).To(Equal(2))
			Expect(result.Devlinks).To(ContainElement("/dev/disk/by-uuid/test-uuid"))
			Expect(result.Devlinks).To(ContainElement("/dev/disk/by-label/test-label"))
			// Note: properties is cloned before DEVLINKS is deleted from env,
			// so DEVLINKS will still be in properties, but devlinks are correctly extracted
		})

		It("should handle empty DEVLINKS", func() {
			env := map[string]string{
				"MAJOR":    "8",
				"MINOR":    "1",
				"DEVLINKS": "",
			}

			result, err := udev.NewUdevDataByUdevEnv(env)
			Expect(err).NotTo(HaveOccurred())

			Expect(result.DeviceID.Major).To(Equal(8))
			Expect(result.DeviceID.Minor).To(Equal(1))
			Expect(len(result.Devlinks)).To(Equal(0))
		})

		It("should handle missing DEVLINKS", func() {
			env := map[string]string{
				"MAJOR": "8",
				"MINOR": "1",
			}

			result, err := udev.NewUdevDataByUdevEnv(env)
			Expect(err).NotTo(HaveOccurred())

			Expect(result.DeviceID.Major).To(Equal(8))
			Expect(result.DeviceID.Minor).To(Equal(1))
			Expect(len(result.Devlinks)).To(Equal(0))
		})
	})

	When("testing GetDeviceID", func() {
		It("should return error when MAJOR property is missing", func() {
			properties := map[string]string{
				"MINOR": "1",
			}

			_, err := udev.GetDeviceID(properties)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("MAJOR property not found"))
		})

		It("should return error when MINOR property is missing", func() {
			properties := map[string]string{
				"MAJOR": "8",
			}

			_, err := udev.GetDeviceID(properties)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("MINOR property not found"))
		})
	})

	When("testing GetSequenceNumber", func() {
		It("should return sequence number when SEQNUM exists", func() {
			data := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR":  "8",
					"MINOR":  "1",
					"SEQNUM": "123456",
				},
				Devlinks: []string{},
			}

			seqNum, err := data.GetSequenceNumber()
			Expect(err).NotTo(HaveOccurred())
			Expect(seqNum).To(Equal(uint64(123456)))
		})

		It("should return error when SEQNUM is missing", func() {
			data := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR": "8",
					"MINOR": "1",
				},
				Devlinks: []string{},
			}

			_, err := data.GetSequenceNumber()
			Expect(err).To(HaveOccurred())
			Expect(err).To(Equal(udev.ErrSequenceNumberNotFound))
		})

		It("should return error when SEQNUM is invalid", func() {
			data := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR":  "8",
					"MINOR":  "1",
					"SEQNUM": "invalid",
				},
				Devlinks: []string{},
			}

			_, err := data.GetSequenceNumber()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to parse SEQNUM"))
		})
	})

	When("testing Equals", func() {
		It("should return true for equal UdevData", func() {
			data1 := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR": "8",
					"MINOR": "1",
				},
				Devlinks: []string{"/dev/disk/by-uuid/test"},
			}

			data2 := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR": "8",
					"MINOR": "1",
				},
				Devlinks: []string{"/dev/disk/by-uuid/test"},
			}

			Expect(data1.Equals(&data2)).To(BeTrue())
			Expect(data2.Equals(&data1)).To(BeTrue())
		})

		It("should return false for different DeviceID", func() {
			data1 := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR": "8",
					"MINOR": "1",
				},
				Devlinks: []string{},
			}

			data2 := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 2},
				Properties: map[string]string{
					"MAJOR": "8",
					"MINOR": "2",
				},
				Devlinks: []string{},
			}

			Expect(data1.Equals(&data2)).To(BeFalse())
		})

		It("should return false for different Properties", func() {
			data1 := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR": "8",
					"MINOR": "1",
				},
				Devlinks: []string{},
			}

			data2 := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR":      "8",
					"MINOR":      "1",
					"ID_FS_TYPE": "ext4",
				},
				Devlinks: []string{},
			}

			Expect(data1.Equals(&data2)).To(BeFalse())
		})

		It("should return false for different Symlinks", func() {
			data1 := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR": "8",
					"MINOR": "1",
				},
				Devlinks: []string{"/dev/disk/by-uuid/test1"},
			}

			data2 := udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR": "8",
					"MINOR": "1",
				},
				Devlinks: []string{"/dev/disk/by-uuid/test2"},
			}

			Expect(data1.Equals(&data2)).To(BeFalse())
		})

		It("should return true when both are nil", func() {
			var data1 *udev.UdevData = nil
			var data2 *udev.UdevData = nil

			Expect(data1.Equals(data2)).To(BeTrue())
		})

		It("should return false when one is nil", func() {
			data1 := &udev.UdevData{
				DeviceID: udev.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"MAJOR": "8",
					"MINOR": "1",
				},
				Devlinks: []string{},
			}

			var data2 *udev.UdevData = nil

			Expect(data1.Equals(data2)).To(BeFalse())
			Expect(data2.Equals(data1)).To(BeFalse())
		})
	})

	When("testing NewUdevDataFromCrawlerDevice", func() {
		It("should handle non-block device", func() {
			device := &crawler.Device{
				KObj: "/devices/test",
				Env: map[string]string{
					"MAJOR":     "8",
					"MINOR":     "1",
					"SUBSYSTEM": "net",
				},
			}

			builder := fake.NewBuilder("/")
			fakeFS, err := builder.Build()
			Expect(err).NotTo(HaveOccurred())

			result, err := udev.NewUdevDataFromCrawlerDevice(fakeFS, device)
			Expect(err).NotTo(HaveOccurred())

			Expect(result.DeviceID.Major).To(Equal(8))
			Expect(result.DeviceID.Minor).To(Equal(1))
		})

		It("should handle block device with successful sysfs read", func() {
			device := &crawler.Device{
				KObj: "/devices/test",
				Env: map[string]string{
					"MAJOR":     "8",
					"MINOR":     "1",
					"SUBSYSTEM": "block",
				},
			}

			sysfsContent := `E:DM_MULTIPATH_DEVICE_PATH=1
S:disk/by-id/dm-name-test
E:ID_FS_TYPE=ext4`

			builder := fake.NewBuilder("/")
			builder.WithFileAtPath("run/udev/data/b8:1", fake.RWContentFromString(sysfsContent))
			fakeFS, err := builder.Build()
			Expect(err).NotTo(HaveOccurred())

			result, err := udev.NewUdevDataFromCrawlerDevice(fakeFS, device)
			Expect(err).NotTo(HaveOccurred())

			Expect(result.DeviceID.Major).To(Equal(8))
			Expect(result.DeviceID.Minor).To(Equal(1))
			Expect(result.Properties["DM_MULTIPATH_DEVICE_PATH"]).To(Equal("1"))
			Expect(result.Properties["ID_FS_TYPE"]).To(Equal("ext4"))
			Expect(len(result.Devlinks)).To(Equal(1))
			Expect(result.Devlinks).To(ContainElement("/dev/disk/by-id/dm-name-test"))
		})

		It("should handle block device with failed sysfs read and fallback", func() {
			device := &crawler.Device{
				KObj: "/devices/test",
				Env: map[string]string{
					"MAJOR":     "8",
					"MINOR":     "1",
					"SUBSYSTEM": "block",
				},
			}

			builder := fake.NewBuilder("/")
			fakeFS, err := builder.Build()
			Expect(err).NotTo(HaveOccurred())
			// Don't create the file, so Open will fail

			result, err := udev.NewUdevDataFromCrawlerDevice(fakeFS, device)
			Expect(err).NotTo(HaveOccurred())

			Expect(result.DeviceID.Major).To(Equal(8))
			Expect(result.DeviceID.Minor).To(Equal(1))
		})

		It("should unify DEVNAME and DEVPATH", func() {
			device := &crawler.Device{
				KObj: "/devices/test",
				Env: map[string]string{
					"MAJOR":     "8",
					"MINOR":     "1",
					"SUBSYSTEM": "block",
					"DEVNAME":   "sda",  // Missing /dev/ prefix
					"DEVPATH":   "test", // Missing /devices/virtual/block/ prefix
				},
			}

			builder := fake.NewBuilder("/")
			fakeFS, err := builder.Build()
			Expect(err).NotTo(HaveOccurred())

			result, err := udev.NewUdevDataFromCrawlerDevice(fakeFS, device)
			Expect(err).NotTo(HaveOccurred())

			Expect(result.DeviceID.Major).To(Equal(8))
			Expect(result.DeviceID.Minor).To(Equal(1))
			// DEVNAME should be unified to include /dev/ prefix
			Expect(result.Properties["DEVNAME"]).To(Equal("/dev/sda"))
			// DEVPATH: unifyUdevEnv would convert "test" to "/devices/virtual/block/test",
			// but KObj="/devices/test" overwrites it, so final value is "/devices/test"
			Expect(result.Properties["DEVPATH"]).To(Equal("/devices/test"))
		})

		It("should set DEVPATH from KObj", func() {
			device := &crawler.Device{
				KObj: "/devices/custom/path",
				Env: map[string]string{
					"MAJOR":     "8",
					"MINOR":     "1",
					"SUBSYSTEM": "net",
				},
			}

			builder := fake.NewBuilder("/")
			fakeFS, err := builder.Build()
			Expect(err).NotTo(HaveOccurred())

			result, err := udev.NewUdevDataFromCrawlerDevice(fakeFS, device)
			Expect(err).NotTo(HaveOccurred())

			Expect(result.DeviceID.Major).To(Equal(8))
			Expect(result.DeviceID.Minor).To(Equal(1))
			Expect(result.Properties["DEVPATH"]).To(Equal("/devices/custom/path"))
		})
	})
})
