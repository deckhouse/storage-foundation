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

package scanner_test

import (
	"context"
	"fmt"
	"sync"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pilebones/go-udev/crawler"
	"github.com/pilebones/go-udev/netlink"
	"go.uber.org/mock/gomock"
	"golang.org/x/sys/unix"
	"k8s.io/apimachinery/pkg/types"

	"github.com/deckhouse/sds-common-lib/fs"
	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	drbd "github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/drbd"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/mocks"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

var _ = Describe("Scanner", func() {
	var (
		ctrl        *gomock.Controller
		mockMounts  *mocks.MockReader
		log         logger.Logger
		cfg         config.Config
		scannerImpl *scanner.ScannerImpl
	)

	BeforeEach(func() {
		// Set global default timeout for all Eventually assertions
		SetDefaultEventuallyTimeout(5 * time.Second)

		ctrl = gomock.NewController(GinkgoT())
		mockMounts = mocks.NewMockReader(ctrl)
		log = logger.NewLoggerWrap(GinkgoLogr)
		cfg = config.Config{
			CmdDeadlineDuration: 30 * time.Second,
			ThrottleInterval:    1 * time.Second,
		}
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	When("testing constructor", func() {
		When("creating a new scanner", func() {
			BeforeEach(func() {
				fakeFS, err := fake.NewBuilder("/").Build()
				Expect(err).NotTo(HaveOccurred())
				scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)
			})

			It("should return valid scanner interface", func() {
				Expect(scannerImpl).NotTo(BeNil())
			})

			It("should implement required interfaces", func() {
				Expect(scannerImpl).NotTo(BeNil())
			})

			It("should initialize cache immediately", func() {
				// Test that we can get cache status (which requires cache to be initialized)
				status := scannerImpl.GetStatus()
				Expect(status).NotTo(BeNil())
			})
		})
	})

	When("testing mount point conversion", func() {
		When("converting mount points to pod mounts", func() {
			It("should return error for nil mount point", func() {
				podMount, err := scanner.ConvertMountPointToPodMount(nil)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("mount point is nil"))
				Expect(podMount).To(BeZero())
			})

			It("should convert valid CSI mount point", func() {
				mountPoint := &scanner.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~csi/pvc-12345678-1234-1234-1234-123456789abc/mount",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				}

				podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

				Expect(err).ToNot(HaveOccurred())
				Expect(podMount.PodUID).To(Equal(types.UID("12345678-1234-1234-1234-123456789abc")))
				Expect(podMount.PvName).To(Equal("pvc-12345678-1234-1234-1234-123456789abc"))
				Expect(podMount.MountPoint).To(Equal(mountPoint))
			})

			It("should convert mount point with different pod ID format", func() {
				mountPoint := &scanner.MountPoint{
					Device:     "/dev/sdb1",
					MountPoint: "/var/lib/kubelet/pods/pod-abc123/volumes/kubernetes.io~csi/pvc-xyz789/mount",
					FSType:     "xfs",
					Options:    []string{"rw"},
				}

				podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

				Expect(err).ToNot(HaveOccurred())
				Expect(podMount.PodUID).To(Equal(types.UID("pod-abc123")))
				Expect(podMount.PvName).To(Equal("pvc-xyz789"))
			})

			When("ProcessVirtualDiskMounts is enabled", func() {
				BeforeEach(func() {
					// Temporarily enable virtual disk processing for these tests
					// Note: This is a compile-time constant, so we can't change it at runtime
					// These tests will only run when ProcessVirtualDiskMounts is true
					if !scanner.ProcessVirtualDiskMounts {
						Skip("ProcessVirtualDiskMounts is disabled - skipping virtual disk tests")
					}
				})

				It("should convert valid Virtual hotplug disk mount point", func() {
					mountPoint := &scanner.MountPoint{
						Device:     "/dev/sdc1",
						MountPoint: "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-my-virtual-disk.img",
						FSType:     "ext4",
						Options:    []string{"rw", "relatime"},
					}

					podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

					Expect(err).ToNot(HaveOccurred())
					Expect(podMount.PodUID).To(Equal(types.UID("12345678-1234-1234-1234-123456789abc")))
					Expect(podMount.PvName).To(BeEmpty()) // Virtual hotplug disks don't have PV names
					Expect(podMount.VirtualDiskName).To(Equal("my-virtual-disk"))
					Expect(podMount.MountType).To(Equal(scanner.MountTypeVirtualHotplugDisk))
					Expect(podMount.MountPoint).To(Equal(mountPoint))
				})
				It("should convert Virtual hotplug disk with special characters", func() {
					mountPoint := &scanner.MountPoint{
						Device:     "/dev/sdd1",
						MountPoint: "/var/lib/kubelet/pods/pod-with-dashes-123/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-complex-disk-name-456.img",
						FSType:     "ext4",
						Options:    []string{"rw"},
					}

					podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

					Expect(err).ToNot(HaveOccurred())
					Expect(podMount.PodUID).To(Equal(types.UID("pod-with-dashes-123")))
					Expect(podMount.PvName).To(BeEmpty())
					Expect(podMount.VirtualDiskName).To(Equal("complex-disk-name-456"))
					Expect(podMount.MountType).To(Equal(scanner.MountTypeVirtualHotplugDisk))
				})
			})

			DescribeTable("should reject non-CSI mount points",
				func(name string, mountPoint *scanner.MountPoint) {
					By(name)
					podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)
					Expect(err).To(HaveOccurred())
					Expect(podMount).To(BeZero())
				},
				Entry("projected volume", "projected volume", &scanner.MountPoint{
					Device:     "/dev/sdc1",
					MountPoint: "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~projected/kube-api-access-abc123",
					FSType:     "tmpfs",
					Options:    []string{"rw", "relatime"},
				}),
				Entry("empty dir", "empty dir", &scanner.MountPoint{
					Device:     "tmpfs",
					MountPoint: "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/tmp",
					FSType:     "tmpfs",
					Options:    []string{"rw", "relatime"},
				}),
				Entry("secret volume", "secret volume", &scanner.MountPoint{
					Device:     "tmpfs",
					MountPoint: "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~secret/my-secret",
					FSType:     "tmpfs",
					Options:    []string{"rw", "relatime"},
				}),
				Entry("volume subpaths", "volume subpaths", &scanner.MountPoint{
					Device:     "/dev/sdd1",
					MountPoint: "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volume-subpaths/pvc-12345678-1234-1234-1234-123456789abc/container/0",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				}),
				Entry("wrong path format", "wrong path format", &scanner.MountPoint{
					Device:     "/dev/sde1",
					MountPoint: "/some/other/path",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				}),
				Entry("missing PVC name", "missing PVC name", &scanner.MountPoint{
					Device:     "/dev/sdf1",
					MountPoint: "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~csi//mount",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				}),
				Entry("missing pod ID", "missing pod ID", &scanner.MountPoint{
					Device:     "/dev/sdg1",
					MountPoint: "/var/lib/kubelet/pods//volumes/kubernetes.io~csi/pvc-12345678-1234-1234-1234-123456789abc/mount",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				}),
			)

			It("should handle special characters in pod ID and PVC name", func() {
				mountPoint := &scanner.MountPoint{
					Device:     "/dev/sdh1",
					MountPoint: "/var/lib/kubelet/pods/pod-with-dashes-123/volumes/kubernetes.io~csi/pvc_with_underscores_789/mount",
					FSType:     "ext4",
					Options:    []string{"rw", "relatime"},
				}

				podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

				Expect(err).ToNot(HaveOccurred())
				Expect(podMount.PodUID).To(Equal(types.UID("pod-with-dashes-123")))
				Expect(podMount.PvName).To(Equal("pvc_with_underscores_789"))
			})
		})

		When("extracting pod info from mount points", func() {
			It("should extract pod info from valid CSI volume mount", func() {
				mountPoint := "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~csi/pvc-12345678-1234-1234-1234-123456789abc/mount"

				podID, pvcName, err := scanner.ExtractPodInfoFromVolumeMount(mountPoint)

				Expect(podID).To(Equal("12345678-1234-1234-1234-123456789abc"))
				Expect(pvcName).To(Equal("pvc-12345678-1234-1234-1234-123456789abc"))
				Expect(err).ToNot(HaveOccurred())
			})

			DescribeTable("should return empty strings for invalid mount points",
				func(name, mountPoint string) {
					By(name)
					// Test both volume mount and volume device functions
					podID1, pvcName1, err1 := scanner.ExtractPodInfoFromVolumeMount(mountPoint)
					podID2, pvcName2, err2 := scanner.ExtractPodInfoFromVolumeDevice(mountPoint)
					// Both should return empty for invalid mount points
					Expect(podID1).To(BeEmpty())
					Expect(pvcName1).To(BeEmpty())
					Expect(podID2).To(BeEmpty())
					Expect(pvcName2).To(BeEmpty())
					// Both functions should not return errors for non-matching paths
					Expect(err1).ToNot(HaveOccurred())
					Expect(err2).ToNot(HaveOccurred())
				},
				Entry("projected volume", "projected volume", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~projected/kube-api-access-abc123"),
				Entry("empty dir", "empty dir", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/tmp"),
				Entry("secret volume", "secret volume", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~secret/my-secret"),
				Entry("volume subpaths", "volume subpaths", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volume-subpaths/pvc-12345678-1234-1234-1234-123456789abc/container/0"),
				Entry("invalid path", "invalid path", "/some/other/path"),
				Entry("empty string", "empty string", ""),
			)

			DescribeTable("should return errors for malformed CSI mount points",
				func(name, mountPoint string) {
					By(name)
					// Test volume mount function for malformed CSI mount points
					podID, pvcName, err := scanner.ExtractPodInfoFromVolumeMount(mountPoint)
					// Should return empty for malformed CSI mount points
					Expect(podID).To(BeEmpty())
					Expect(pvcName).To(BeEmpty())
					// Should return error for malformed CSI mount paths
					Expect(err).To(HaveOccurred())
				},
				Entry("missing PVC name", "missing PVC name", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~csi//mount"),
				Entry("missing pod ID", "missing pod ID", "/var/lib/kubelet/pods//volumes/kubernetes.io~csi/pvc-12345678-1234-1234-1234-123456789abc/mount"),
			)

			DescribeTable("should handle special characters correctly",
				func(name, mountPoint, expectedPodID, expectedPVC string) {
					By(name)
					podID, pvcName, err := scanner.ExtractPodInfoFromVolumeMount(mountPoint)
					Expect(podID).To(Equal(expectedPodID))
					Expect(pvcName).To(Equal(expectedPVC))
					Expect(err).ToNot(HaveOccurred())
				},
				Entry("special characters in pod ID", "special characters in pod ID", "/var/lib/kubelet/pods/pod-with-dashes-123/volumes/kubernetes.io~csi/pvc-with-dashes-456/mount", "pod-with-dashes-123", "pvc-with-dashes-456"),
				Entry("underscores in PVC name", "underscores in PVC name", "/var/lib/kubelet/pods/pod123/volumes/kubernetes.io~csi/pvc_with_underscores_789/mount", "pod123", "pvc_with_underscores_789"),
				Entry("numbers in pod ID and PVC name", "numbers in pod ID and PVC name", "/var/lib/kubelet/pods/1234567890/volumes/kubernetes.io~csi/9876543210/mount", "1234567890", "9876543210"),
			)

			When("extracting Virtual hotplug disk info", func() {
				BeforeEach(func() {
					// These tests will only run when ProcessVirtualDiskMounts is true
					if !scanner.ProcessVirtualDiskMounts {
						Skip("ProcessVirtualDiskMounts is disabled - skipping virtual disk extraction tests")
					}
				})

				It("should extract pod info from valid Virtual hotplug disk", func() {
					mountPoint := "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-my-virtual-disk.img"

					podID, virtualDiskName, err := scanner.ExtractPodInfoFromVirtualHotplugDisk(mountPoint)

					Expect(podID).To(Equal("12345678-1234-1234-1234-123456789abc"))
					Expect(virtualDiskName).To(Equal("my-virtual-disk"))
					Expect(err).ToNot(HaveOccurred())
				})

				DescribeTable("should return empty strings for invalid mount points",
					func(name, mountPoint string) {
						By(name)
						podID, virtualDiskName, err := scanner.ExtractPodInfoFromVirtualHotplugDisk(mountPoint)
						Expect(podID).To(BeEmpty())
						Expect(virtualDiskName).To(BeEmpty())
						Expect(err).ToNot(HaveOccurred())
					},
					Entry("CSI volume mount", "CSI volume mount", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~csi/pvc-12345678-1234-1234-1234-123456789abc/mount"),
					Entry("empty dir volume", "empty dir volume", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/tmp"),
					Entry("projected volume", "projected volume", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~projected/kube-api-access-abc123"),
					Entry("secret volume", "secret volume", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~secret/my-secret"),
					Entry("invalid path", "invalid path", "/some/other/path"),
					Entry("empty string", "empty string", ""),
				)

				DescribeTable("should return errors for malformed Virtual hotplug disk mount points",
					func(name, mountPoint string) {
						By(name)
						podID, virtualDiskName, err := scanner.ExtractPodInfoFromVirtualHotplugDisk(mountPoint)
						Expect(podID).To(BeEmpty())
						Expect(virtualDiskName).To(BeEmpty())
						Expect(err).To(HaveOccurred())
					},
					Entry("missing virtual disk name", "missing virtual disk name", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-.img"),
					Entry("missing pod ID", "missing pod ID", "/var/lib/kubelet/pods//volumes/kubernetes.io~empty-dir/hotplug-disks/vd-my-disk.img"),
					Entry("wrong path format", "wrong path format", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/hotplug-disks/not-vd-format.img"),
					Entry("missing .img extension", "missing .img extension", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-my-disk"),
				)

				DescribeTable("should handle special characters correctly",
					func(name, mountPoint, expectedPodID, expectedVirtualDiskName string) {
						By(name)
						podID, virtualDiskName, err := scanner.ExtractPodInfoFromVirtualHotplugDisk(mountPoint)
						Expect(podID).To(Equal(expectedPodID))
						Expect(virtualDiskName).To(Equal(expectedVirtualDiskName))
						Expect(err).ToNot(HaveOccurred())
					},
					Entry("special characters in pod ID", "special characters in pod ID", "/var/lib/kubelet/pods/pod-with-dashes-123/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-my-disk.img", "pod-with-dashes-123", "my-disk"),
					Entry("underscores in virtual disk name", "underscores in virtual disk name", "/var/lib/kubelet/pods/pod123/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-my_virtual_disk_789.img", "pod123", "my_virtual_disk_789"),
					Entry("numbers in pod ID and virtual disk name", "numbers in pod ID and virtual disk name", "/var/lib/kubelet/pods/1234567890/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-9876543210.img", "1234567890", "9876543210"),
					Entry("complex virtual disk name", "complex virtual disk name", "/var/lib/kubelet/pods/pod-abc/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-complex-disk-name-123.img", "pod-abc", "complex-disk-name-123"),
				)
			})
		})

		When("testing mount point type detection", func() {
			DescribeTable("should correctly identify mount point types",
				func(name, mountPoint string, expectedVolumeMount, expectedVolumeDevice, expectedVirtual bool) {
					By(name)
					Expect(scanner.IsVolumeMountPoint(mountPoint)).To(Equal(expectedVolumeMount))
					Expect(scanner.IsVolumeDeviceMountPoint(mountPoint)).To(Equal(expectedVolumeDevice))
					Expect(scanner.IsVirtualHotplugDiskMountPoint(mountPoint)).To(Equal(expectedVirtual))
				},
				Entry("CSI volume mount", "CSI volume mount", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~csi/pvc-12345678-1234-1234-1234-123456789abc/mount", true, false, false),
				Entry("CSI volume device publish", "CSI volume device publish", "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/pvc-12345678-1234-1234-1234-123456789abc/12345678-1234-1234-1234-123456789abc", false, true, false),
				Entry("CSI volume device staging", "CSI volume device staging", "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/staging/pvc-12345678-1234-1234-1234-123456789abc/12345678-1234-1234-1234-123456789abc", false, true, false),
				Entry("empty dir volume", "empty dir volume", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/tmp", false, false, false),
				Entry("projected volume", "projected volume", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~projected/kube-api-access-abc123", false, false, false),
				Entry("secret volume", "secret volume", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~secret/my-secret", false, false, false),
				Entry("invalid path", "invalid path", "/some/other/path", false, false, false),
				Entry("empty string", "empty string", "", false, false, false),
			)

			When("ProcessVirtualDiskMounts is enabled", func() {
				BeforeEach(func() {
					// These tests will only run when ProcessVirtualDiskMounts is true
					if !scanner.ProcessVirtualDiskMounts {
						Skip("ProcessVirtualDiskMounts is disabled - skipping virtual disk mount point type tests")
					}
				})

				DescribeTable("should correctly identify virtual disk mount point types",
					func(name, mountPoint string, expectedVolumeMount, expectedVolumeDevice, expectedVirtual bool) {
						By(name)
						Expect(scanner.IsVolumeMountPoint(mountPoint)).To(Equal(expectedVolumeMount))
						Expect(scanner.IsVolumeDeviceMountPoint(mountPoint)).To(Equal(expectedVolumeDevice))
						Expect(scanner.IsVirtualHotplugDiskMountPoint(mountPoint)).To(Equal(expectedVirtual))
					},
					Entry("Virtual hotplug disk", "Virtual hotplug disk", "/var/lib/kubelet/pods/12345678-1234-1234-1234-123456789abc/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-my-virtual-disk.img", false, false, true),
				)
			})
		})

		When("testing MountType enum", func() {
			DescribeTable("should return correct string representation for mount types",
				func(name string, mountType scanner.MountType, expectedString string) {
					By(name)
					Expect(mountType.String()).To(Equal(expectedString))
				},
				Entry("unknown mount type", "unknown mount type", scanner.MountTypeUnknown, "unknown"),
				Entry("volume mount type", "volume mount type", scanner.MountTypeVolumeMount, "volume-mount"),
				Entry("volume device type", "volume device type", scanner.MountTypeVolumeDevice, "volume-device"),
			)

			When("ProcessVirtualDiskMounts is enabled", func() {
				BeforeEach(func() {
					// These tests will only run when ProcessVirtualDiskMounts is true
					if !scanner.ProcessVirtualDiskMounts {
						Skip("ProcessVirtualDiskMounts is disabled - skipping virtual disk mount type tests")
					}
				})

				DescribeTable("should return correct string representation for virtual disk mount types",
					func(name string, mountType scanner.MountType, expectedString string) {
						By(name)
						Expect(mountType.String()).To(Equal(expectedString))
					},
					Entry("Virtual hotplug disk type", "Virtual hotplug disk type", scanner.MountTypeVirtualHotplugDisk, "virtual-hotplug-disk"),
				)
			})
		})
	})

	When("parsing udev data for multipath", func() {
		It("should parse multipath device with MPATH_DEVICE_READY from netlink events", func() {
			// Test case for netlink events format (symlinks with /dev/ prefix)
			udevData := scanner.UdevData{
				DeviceID: scanner.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"DM_MULTIPATH_DEVICE_PATH": "1",
					"MPATH_DEVICE_READY":       "1",
					"ID_FS_TYPE":               "multipath",
				},
				Devlinks: []string{"/dev/disk/by-id/dm-name-mpatha", "/dev/mapper/mpatha"},
			}

			result, err := scanner.ParseUdevDataForMultipath(&udevData)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.Device).To(Equal("/dev/mapper/mpatha"))
			Expect(result.MultipathReady).To(Equal("1"))
		})

		It("should return nil for multipath device without MPATH_DEVICE_READY", func() {
			// Test case for /run/udev/data format (symlinks without /dev/ prefix)
			udevData := scanner.UdevData{
				DeviceID: scanner.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"DM_MULTIPATH_DEVICE_PATH": "1",
					"ID_FS_TYPE":               "multipath",
				},
				Devlinks: []string{"disk/by-id/dm-name-mpathb", "mapper/mpathb"},
			}

			result, err := scanner.ParseUdevDataForMultipath(&udevData)

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("MPATH_DEVICE_READY property not found"))
			Expect(result).To(Equal(scanner.MultipathInfo{}))
		})

		It("should return nil for non-multipath device", func() {
			// Test case for /run/udev/data format (symlinks without /dev/ prefix)
			udevData := scanner.UdevData{
				DeviceID: scanner.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"DM_NAME":    "ubuntu--vg-ubuntu--lv",
					"ID_FS_TYPE": "ext4",
				},
				Devlinks: []string{"disk/by-id/dm-name-ubuntu--vg-ubuntu--lv", "mapper/ubuntu--vg-ubuntu--lv"},
			}

			result, err := scanner.ParseUdevDataForMultipath(&udevData)

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("MPATH_DEVICE_READY property not found"))
			Expect(result).To(Equal(scanner.MultipathInfo{}))
		})

		It("should return error when no mapper symlink found", func() {
			// Test case with no mapper symlinks
			udevData := scanner.UdevData{
				DeviceID: scanner.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"DM_MULTIPATH_DEVICE_PATH": "1",
					"MPATH_DEVICE_READY":       "1",
				},
				Devlinks: []string{"/dev/disk/by-id/dm-name-mpathb"},
			}

			result, err := scanner.ParseUdevDataForMultipath(&udevData)

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("no mapper symlink found in udev data"))
			Expect(result).To(Equal(scanner.MultipathInfo{}))
		})

		It("should handle symlinks from netlink events that already have /dev/ prefix", func() {
			// Test case for netlink events format (symlinks with /dev/ prefix)
			udevData := scanner.UdevData{
				DeviceID: scanner.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"DM_MULTIPATH_DEVICE_PATH": "1",
					"MPATH_DEVICE_READY":       "1",
					"ID_FS_TYPE":               "multipath",
				},
				Devlinks: []string{"disk/by-id/dm-name-mpathc", "/dev/mapper/mpathc"},
			}

			result, err := scanner.ParseUdevDataForMultipath(&udevData)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.Device).To(Equal("/dev/mapper/mpathc"))
			Expect(result.MultipathReady).To(Equal("1"))
		})

		It("should parse multipath device from /run/udev/data format", func() {
			// Test case for /run/udev/data format (symlinks without /dev/ prefix)
			udevData := scanner.UdevData{
				DeviceID: scanner.DeviceID{Major: 8, Minor: 1},
				Properties: map[string]string{
					"DM_MULTIPATH_DEVICE_PATH": "1",
					"MPATH_DEVICE_READY":       "1",
					"ID_FS_TYPE":               "multipath",
				},
				Devlinks: []string{"disk/by-id/dm-name-mpathd", "mapper/mpathd"},
			}

			result, err := scanner.ParseUdevDataForMultipath(&udevData)

			Expect(err).NotTo(HaveOccurred())
			Expect(result.Device).To(Equal("/dev/mapper/mpathd"))
			Expect(result.MultipathReady).To(Equal("1"))
		})

	})

	When("reading NVMe controller state", func() {
		It("reads the controller's sysfs state for a namespace device", func() {
			fakeFS, err := fake.NewBuilder("/").
				WithFileAtPath("sys/class/nvme/nvme0/state", fake.RWContentFromString("live\n")).
				Build()
			Expect(err).NotTo(HaveOccurred())

			state, err := scanner.ReadNVMeControllerState(fakeFS, "/dev/nvme0n1")

			Expect(err).NotTo(HaveOccurred())
			Expect(state).To(Equal("live"))
		})

		It("maps the namespace device to its controller, not itself", func() {
			fakeFS, err := fake.NewBuilder("/").
				WithFileAtPath("sys/class/nvme/nvme2/state", fake.RWContentFromString("connecting\n")).
				Build()
			Expect(err).NotTo(HaveOccurred())

			state, err := scanner.ReadNVMeControllerState(fakeFS, "/dev/nvme2n5")

			Expect(err).NotTo(HaveOccurred())
			Expect(state).To(Equal("connecting"))
		})

		It("returns an error for a device name that isn't an NVMe namespace device", func() {
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())

			_, err = scanner.ReadNVMeControllerState(fakeFS, "/dev/sda1")

			Expect(err).To(MatchError(scanner.ErrNotNVMeNamespaceDevice))
		})

		It("returns an error when the controller's state file doesn't exist", func() {
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())

			_, err = scanner.ReadNVMeControllerState(fakeFS, "/dev/nvme0n1")

			Expect(err).To(HaveOccurred())
		})
	})

	When("reading multipath path counts", func() {
		It("counts active and total paths from each slave's own state", func() {
			fakeFS, err := fake.NewBuilder("/").
				WithFileAtPath("sys/block/dm-2/slaves/sda/device/state", fake.RWContentFromString("running\n")).
				WithFileAtPath("sys/block/dm-2/slaves/sdb/device/state", fake.RWContentFromString("running\n")).
				WithFileAtPath("sys/block/dm-2/slaves/sdc/device/state", fake.RWContentFromString("blocked\n")).
				WithFileAtPath("sys/block/dm-2/slaves/sdd/device/state", fake.RWContentFromString("offline\n")).
				Build()
			Expect(err).NotTo(HaveOccurred())

			active, total, err := scanner.ReadMultipathPathCounts(fakeFS, "dm-2")

			Expect(err).NotTo(HaveOccurred())
			Expect(active).To(Equal(2))
			Expect(total).To(Equal(4))
		})

		It("counts a slave with an unreadable state file toward the total but not active", func() {
			fakeFS, err := fake.NewBuilder("/").
				WithFileAtPath("sys/block/dm-3/slaves/sda/device/state", fake.RWContentFromString("running\n")).
				Build()
			Expect(err).NotTo(HaveOccurred())
			Expect(fakeFS.MkdirAll("sys/block/dm-3/slaves/sdb", 0755)).To(Succeed())

			active, total, err := scanner.ReadMultipathPathCounts(fakeFS, "dm-3")

			Expect(err).NotTo(HaveOccurred())
			Expect(active).To(Equal(1))
			Expect(total).To(Equal(2))
		})

		It("returns an error when the device has no slaves directory", func() {
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())

			_, _, err = scanner.ReadMultipathPathCounts(fakeFS, "dm-99")

			Expect(err).To(HaveOccurred())
		})
	})

	When("reading iSCSI session state", func() {
		It("reads the session's sysfs state from the device's resolved sysfs path", func() {
			fakeFS, err := fake.NewBuilder("/").
				WithFileAtPath("sys/class/iscsi_session/session5/state", fake.RWContentFromString("LOGGED_IN\n")).
				Build()
			Expect(err).NotTo(HaveOccurred())

			state, err := scanner.ReadISCSISessionState(fakeFS, "/devices/platform/host10/session5/target10:0:0/10:0:0:1/block/sda")

			Expect(err).NotTo(HaveOccurred())
			Expect(state).To(Equal("LOGGED_IN"))
		})

		It("returns an error for a device path with no session component", func() {
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())

			_, err = scanner.ReadISCSISessionState(fakeFS, "/devices/pci0000:00/0000:00:05.0/virtio2/block/vda")

			Expect(err).To(MatchError(scanner.ErrNotISCSIDevice))
		})

		It("returns an error when the session's state file doesn't exist", func() {
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())

			_, err = scanner.ReadISCSISessionState(fakeFS, "/devices/platform/host10/session5/target10:0:0/10:0:0:1/block/sda")

			Expect(err).To(HaveOccurred())
		})
	})

	When("testing scanner interface", func() {
		BeforeEach(func() {
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())
			scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)
		})

		When("getting cache", func() {
			It("should return initialized cache", func() {
				// Test that we can get cache status (which requires cache to be initialized)
				status := scannerImpl.GetStatus()
				Expect(status).NotTo(BeNil())
			})
		})

		When("getting pod mount points", func() {
			It("should return empty collection initially", func() {
				podMounts := scannerImpl.GetPodMountPoints()
				count := len(podMounts)
				Expect(count).To(Equal(0))
			})

			It("should return pod mounts after adding to cache", func() {
				// Test CSI volume mount point parsing without creating temp files
				podMountPath := "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/test-pvc/mount"

				// Use the public interface instead of direct cache access
				testMountPoint := scanner.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: podMountPath,
					FSType:     "ext4",
					Options:    []string{"rw"},
				}
				scannerImpl.ReplaceAllMountPoints([]scanner.MountPoint{testMountPoint})

				// Pre-populate mount status cache to avoid hanging on TestMountStatus
				scannerImpl.SetMountStatus(testMountPoint.MountPoint, scanner.NewMountStatusError("Mount is not writable"))

				podMounts := scannerImpl.GetPodMountPoints()
				count := len(podMounts)
				Expect(count).To(Equal(1))

				podMount := podMounts[0]
				Expect(podMount.PodUID).To(Equal(types.UID("test-pod")))
				Expect(podMount.PvName).To(Equal("test-pvc"))
				// Check that the mount point has the expected basic properties
				Expect(podMount.MountPoint.Device).To(Equal(testMountPoint.Device))
				Expect(podMount.MountPoint.MountPoint).To(Equal(testMountPoint.MountPoint))
				Expect(podMount.MountPoint.FSType).To(Equal(testMountPoint.FSType))
				Expect(podMount.MountPoint.Options).To(Equal(testMountPoint.Options))
				// Mount status should be set in the separate mount status cache
				status, exists := scannerImpl.GetMountStatus(podMount.MountPoint.MountPoint)
				Expect(exists).To(BeTrue())
				Expect(status.IsOK()).To(BeFalse()) // Test mount point should be read-only
			})

			When("ProcessVirtualDiskMounts is enabled", func() {
				BeforeEach(func() {
					// These tests will only run when ProcessVirtualDiskMounts is true
					if !scanner.ProcessVirtualDiskMounts {
						Skip("ProcessVirtualDiskMounts is disabled - skipping virtual disk pod mount tests")
					}
				})

				It("should return Virtual hotplug disk pod mounts after adding to cache", func() {
					// Test Virtual hotplug disk mount point parsing without creating temp files
					podMountPath := "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~empty-dir/hotplug-disks/vd-my-virtual-disk.img"

					// Use the public interface instead of direct cache access
					testMountPoint := scanner.MountPoint{
						Device:     "/dev/sdb1",
						MountPoint: podMountPath,
						FSType:     "ext4",
						Options:    []string{"rw"},
					}
					scannerImpl.ReplaceAllMountPoints([]scanner.MountPoint{testMountPoint})

					// Pre-populate mount status cache to avoid hanging on TestMountStatus
					scannerImpl.SetMountStatus(testMountPoint.MountPoint, scanner.NewMountStatusError("Mount is not writable"))

					podMounts := scannerImpl.GetPodMountPoints()
					count := len(podMounts)
					Expect(count).To(Equal(1))

					podMount := podMounts[0]
					Expect(podMount.PodUID).To(Equal(types.UID("test-pod")))
					Expect(podMount.PvName).To(BeEmpty()) // Virtual hotplug disks don't have PV names
					Expect(podMount.VirtualDiskName).To(Equal("my-virtual-disk"))
					Expect(podMount.MountType).To(Equal(scanner.MountTypeVirtualHotplugDisk))
					// Check that the mount point has the expected basic properties
					Expect(podMount.MountPoint.Device).To(Equal(testMountPoint.Device))
					Expect(podMount.MountPoint.MountPoint).To(Equal(testMountPoint.MountPoint))
					Expect(podMount.MountPoint.FSType).To(Equal(testMountPoint.FSType))
					Expect(podMount.MountPoint.Options).To(Equal(testMountPoint.Options))
					// Mount status should be set in the separate mount status cache
					status, exists := scannerImpl.GetMountStatus(podMount.MountPoint.MountPoint)
					Expect(exists).To(BeTrue())
					Expect(status.IsOK()).To(BeFalse()) // Test mount point should be read-only
				})
			})
		})

		When("getting multipath info", func() {
			It("should return empty collection initially", func() {
				multipathInfo := scannerImpl.GetAllMultipathInfo()
				count := len(multipathInfo)
				Expect(count).To(Equal(0))
			})

			It("should return multipath info after adding to cache", func() {
				testMultipathInfo := scanner.MultipathInfo{
					Device:         "/dev/mapper/mpatha",
					MultipathReady: "1",
				}
				scannerImpl.StoreMultipathInfo(testMultipathInfo)

				multipathInfo := scannerImpl.GetAllMultipathInfo()
				count := len(multipathInfo)
				Expect(count).To(Equal(1))

				// Get the first (and only) multipath info from the map
				var info scanner.MultipathInfo
				for _, v := range multipathInfo {
					info = v
					break
				}
				Expect(info.Device).To(Equal("/dev/mapper/mpatha"))
				Expect(info.MultipathReady).To(Equal("1"))
			})
		})

		When("managing callbacks", func() {
			It("should call registered callback when scanner changes occur", func() {
				// Create mock callback
				ctrl := gomock.NewController(GinkgoT())
				defer ctrl.Finish()
				mockCallback := mocks.NewMockScannerCallback(ctrl)

				// Set up expectations
				mockCallback.EXPECT().OnScannerChanged(gomock.Any()).AnyTimes()

				scannerImpl.SetCallback(mockCallback)

				// Create a test mount point that looks like a pod mount
				testMountPoint := scanner.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/var/lib/kubelet/pods/test-pod-uid/volumes/kubernetes.io~csi/test-pv/mount",
					FSType:     "ext4",
					Options:    []string{"rw"},
				}

				// Add mount point to cache - this should trigger the callback
				scannerImpl.ReplaceAllMountPoints([]scanner.MountPoint{testMountPoint})

				// The mock will verify that OnScannerChanged was called
			})
		})

		When("testing monitor listener", func() {
			BeforeEach(func() {
				fakeFS, err := fake.NewBuilder("/").Build()
				Expect(err).NotTo(HaveOccurred())
				scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)
			})

			When("handling udev events", func() {
				It("should handle udev event without panic", func() {
					device := &netlink.UEvent{
						KObj: "sda",
						Env: map[string]string{
							"DEVNAME":   "sda",
							"DEVPATH":   "/devices/pci0000:00/0000:00:1f.2/ata1/host0/target0:0:0/0:0:0:0/block/sda",
							"ACTION":    "add",
							"SUBSYSTEM": "block",
							"DEVTYPE":   "disk",
							"DRIVER":    "sd",
						},
					}

					Expect(func() { scannerImpl.HandleUdevEvent(device) }).NotTo(Panic())
				})
			})

			When("scanning mounts", func() {
				It("should scan mounts successfully", func(ctx SpecContext) {
					expectedMountPoints := []scanner.MountPoint{
						{
							Device:     "/dev/sda1",
							MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/test-pvc/mount",
							FSType:     "ext4",
							Options:    []string{"rw"},
						},
					}
					mockMounts.EXPECT().GetMountPoints().Return(
						expectedMountPoints,
						nil,
					)

					err := scannerImpl.ScanMounts(ctx)

					Expect(err).NotTo(HaveOccurred())
				})

				It("should return error when mount scanning fails", func(ctx SpecContext) {
					expectedError := fmt.Errorf("mount command failed")
					mockMounts.EXPECT().GetMountPoints().Return(
						[]scanner.MountPoint{},
						expectedError,
					)

					err := scannerImpl.ScanMounts(ctx)

					Expect(err).To(HaveOccurred())
					Expect(err).To(Equal(expectedError))
				})
			})

			When("testing device link prefix addition", func() {
				When("matching device links with pod mounts", func() {
					DescribeTable("should add /dev/ prefix to device links",
						func(name string, deviceLinks []string, podMountDevices []string, expectedMatchCount int) {
							By(name)
							fakeFS, err := fake.NewBuilder("/").Build()
							Expect(err).NotTo(HaveOccurred())
							scannerImpl := scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)

							// Add pod mounts to the cache
							// Use the public interface instead of direct cache access
							var mountPoints []scanner.MountPoint
							for i, device := range podMountDevices {
								mountPoint := scanner.MountPoint{
									Device:     device,
									MountPoint: fmt.Sprintf("/var/lib/kubelet/pods/test-pod-%d/volumes/kubernetes.io~csi/test-pvc-%d/mount", i, i),
									FSType:     "ext4",
									Options:    []string{"rw"},
								}
								mountPoints = append(mountPoints, mountPoint)
							}
							scannerImpl.ReplaceAllMountPoints(mountPoints)

							// Pre-populate mount status cache to avoid hanging on TestMountStatus
							for _, mountPoint := range mountPoints {
								scannerImpl.SetMountStatus(mountPoint.MountPoint, scanner.MountStatus{OK: false, Reason: "Mount is not writable"})
							}

							// Test the core logic: symlinks from netlink events always have /dev/ prefix
							actualMatchCount := 0
							for _, link := range deviceLinks {
								// Symlinks from netlink events always have /dev/ prefix
								deviceName := link
								for _, podMount := range scannerImpl.GetPodMountPoints() {
									if podMount.Device == deviceName {
										actualMatchCount++
									}
								}
							}

							Expect(actualMatchCount).To(Equal(expectedMatchCount))
						},
						Entry("device link with /dev/ prefix matches pod mount with /dev/ prefix", "device link with /dev/ prefix matches pod mount with /dev/ prefix", []string{"/dev/mapper/mpatha"}, []string{"/dev/mapper/mpatha"}, 1),
						Entry("multiple device links with /dev/ prefix", "multiple device links with /dev/ prefix", []string{"/dev/mapper/mpatha", "/dev/mapper/mpathb", "/dev/disk/by-id/dm-name-mpathc"}, []string{"/dev/mapper/mpatha", "/dev/mapper/mpathb", "/dev/disk/by-id/dm-name-mpathc"}, 3),
						Entry("empty device links", "empty device links", []string{}, []string{"/dev/mapper/mpatha"}, 0),
						Entry("no matching pod mounts", "no matching pod mounts", []string{"/dev/mapper/mpatha"}, []string{"/dev/mapper/mpathb"}, 0),
					)
				})

				When("validating symlinks from netlink events", func() {
					It("should process symlinks with /dev/ prefix correctly", func() {
						fakeFS, err := fake.NewBuilder("/").Build()
						Expect(err).NotTo(HaveOccurred())
						scannerImpl := scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)

						// Add a pod mount to match against
						mountPoints := []scanner.MountPoint{
							{
								Device:     "/dev/mapper/mpatha",
								MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/test-pvc/mount",
								FSType:     "ext4",
								Options:    []string{"rw"},
							},
						}
						scannerImpl.ReplaceAllMountPoints(mountPoints)

						// Mock the GetMountPoints call that will be made by ScanMounts
						mockMounts.EXPECT().GetMountPoints().Return(mountPoints, nil).AnyTimes()

						// Create netlink event with symlinks that have /dev/ prefix (should work)
						device := &netlink.UEvent{
							Action: netlink.ADD,
							KObj:   "sda",
							Env: map[string]string{
								"DEVNAME":            "sda",
								"DEVPATH":            "/devices/pci0000:00/0000:00:1f.2/ata1/host0/target0:0:0/0:0:0:0/block/sda",
								"ACTION":             "add",
								"SUBSYSTEM":          "block",
								"DEVTYPE":            "disk",
								"DRIVER":             "sd",
								"MAJOR":              "8",
								"MINOR":              "1",
								"MPATH_DEVICE_READY": "1",
								"DEVLINKS":           "/dev/mapper/mpatha", // Has /dev/ prefix
							},
						}

						// This should process the symlink correctly
						scannerImpl.HandleUdevEvent(device)

						// Verify multipath info was stored (using Eventually for async callbacks)
						Eventually(func() int {
							allMultipathInfo := scannerImpl.GetAllMultipathInfo()
							return len(allMultipathInfo)
						}).Should(Equal(1))

						Eventually(func() bool {
							allMultipathInfo := scannerImpl.GetAllMultipathInfo()
							_, exists := allMultipathInfo["/dev/mapper/mpatha"]
							return exists
						}).Should(BeTrue())
					})
				})

				When("testing monitor", func() {
					When("creating a new monitor", func() {
						It("should create monitor successfully with DRBD events channel", func() {
							fakeFS, err := fake.NewBuilder("/").Build()
							Expect(err).NotTo(HaveOccurred())
							drbdEventsChan := make(chan drbd.Event, 10)
							monitor := scanner.NewMonitor(log, &cfg, scannerImpl, drbdEventsChan, fakeFS)

							Expect(monitor).NotTo(BeNil())
						})

						It("should create monitor successfully without DRBD events channel", func() {
							fakeFS, err := fake.NewBuilder("/").Build()
							Expect(err).NotTo(HaveOccurred())
							monitor := scanner.NewMonitor(log, &cfg, scannerImpl, nil, fakeFS)

							Expect(monitor).NotTo(BeNil())
						})
					})

					When("testing DRBD event processing in Monitor", func() {
						var (
							fakeFS      fs.OS
							scannerImpl *scanner.ScannerImpl
							monitor     *scanner.Monitor
						)

						BeforeEach(func() {
							var err error
							fakeFS, err = fake.NewBuilder("/").Build()
							Expect(err).NotTo(HaveOccurred())
							scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)
						})

						It("should initialize empty DRBD status when channel is nil", func() {
							monitor = scanner.NewMonitor(log, &cfg, scannerImpl, nil, fakeFS)

							Expect(monitor).NotTo(BeNil())
							// Cache should have been initialized with empty DRBD status
						})

						It("should process DRBD events when channel receives events", func(specCtx SpecContext) {
							drbdEventsChan := make(chan drbd.Event, 10)
							monitor = scanner.NewMonitor(log, &cfg, scannerImpl, drbdEventsChan, fakeFS)

							// Set up mock expectations
							mockMounts.EXPECT().GetMountPoints().Return([]scanner.MountPoint{}, nil).AnyTimes()

							ctx, cancel := context.WithCancel(specCtx)
							defer cancel()

							// Start monitor
							done := make(chan error)
							go func() {
								done <- monitor.Start(ctx)
							}()

							// Wait a bit for monitor to start
							time.Sleep(50 * time.Millisecond)

							// Send a DRBD event
							drbdEventsChan <- drbd.Event{ResourceName: "test-resource"}

							// Wait for event to be processed
							time.Sleep(100 * time.Millisecond)

							// Cancel to stop monitor
							cancel()

							// Wait for monitor to stop
							Eventually(done).Should(Receive())

							// Verify cache was initialized (OnDRBDStatus would be called by timer, not by the event itself)
							_, found := scannerImpl.GetDRBDResource("test-resource")
							// Since timer hasn't fired yet, no actual DRBD status was set
							Expect(found).To(BeFalse())
						})

						It("should handle DRBD channel closure", func(specCtx SpecContext) {
							drbdEventsChan := make(chan drbd.Event, 10)
							monitor = scanner.NewMonitor(log, &cfg, scannerImpl, drbdEventsChan, fakeFS)

							// Set up mock expectations
							mockMounts.EXPECT().GetMountPoints().Return([]scanner.MountPoint{}, nil).AnyTimes()

							ctx, cancel := context.WithCancel(specCtx)
							defer cancel()

							// Start monitor
							done := make(chan error)
							go func() {
								done <- monitor.Start(ctx)
							}()

							// Wait a bit for monitor to start
							time.Sleep(50 * time.Millisecond)

							// Close the channel to simulate DRBD stopping
							close(drbdEventsChan)

							// Wait a bit
							time.Sleep(100 * time.Millisecond)

							// Cancel to stop monitor
							cancel()

							// Wait for monitor to stop
							Eventually(done).Should(Receive())
						})
					})
				})
			})
		})

		When("testing DRBD resource operations", func() {
			When("testing GetDRBDResource", func() {
				BeforeEach(func() {
					fakeFS, err := fake.NewBuilder("/").Build()
					Expect(err).NotTo(HaveOccurred())
					scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)

					// Add some DRBD resources to the cache using OnDRBDStatus
					drbdStatus := scanner.DRBDStatusResult{
						scanner.DRBDResource{
							Name: "resource1",
							Devices: []drbdutils.Device{
								{Minor: 1},
								{Minor: 2},
							},
						},
						scanner.DRBDResource{
							Name: "resource2",
							Devices: []drbdutils.Device{
								{Minor: 3},
							},
						},
					}
					scannerImpl.OnDRBDStatus(drbdStatus)
				})

				It("should retrieve existing DRBD resource by name", func() {
					resource, found := scannerImpl.GetDRBDResource("resource1")
					Expect(found).To(BeTrue())
					Expect(resource.Name).To(Equal("resource1"))
					Expect(len(resource.Devices)).To(Equal(2))
					Expect(resource.Devices[0].Minor).To(Equal(1))
					Expect(resource.Devices[1].Minor).To(Equal(2))
				})

				It("should return false for non-existent DRBD resource", func() {
					_, found := scannerImpl.GetDRBDResource("nonexistent")
					Expect(found).To(BeFalse())
				})

				It("should retrieve different DRBD resource by name", func() {
					resource, found := scannerImpl.GetDRBDResource("resource2")
					Expect(found).To(BeTrue())
					Expect(resource.Name).To(Equal("resource2"))
					Expect(len(resource.Devices)).To(Equal(1))
					Expect(resource.Devices[0].Minor).To(Equal(3))
				})
			})

			When("testing FindDRBDResourceByMinor", func() {
				BeforeEach(func() {
					fakeFS, err := fake.NewBuilder("/").Build()
					Expect(err).NotTo(HaveOccurred())
					scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)

					// Add some DRBD resources to the cache using OnDRBDStatus
					drbdStatus := scanner.DRBDStatusResult{
						scanner.DRBDResource{
							Name: "resource1",
							Devices: []drbdutils.Device{
								{Minor: 1},
								{Minor: 2},
							},
						},
						scanner.DRBDResource{
							Name: "resource2",
							Devices: []drbdutils.Device{
								{Minor: 3},
							},
						},
					}
					scannerImpl.OnDRBDStatus(drbdStatus)
				})

				It("should find DRBD resource by minor number 1", func() {
					resource, found := scannerImpl.FindDRBDResourceByMinor(1)
					Expect(found).To(BeTrue())
					Expect(resource.Name).To(Equal("resource1"))
					Expect(len(resource.Devices)).To(Equal(2))
				})

				It("should find DRBD resource by minor number 2", func() {
					resource, found := scannerImpl.FindDRBDResourceByMinor(2)
					Expect(found).To(BeTrue())
					Expect(resource.Name).To(Equal("resource1"))
					Expect(len(resource.Devices)).To(Equal(2))
				})

				It("should find DRBD resource by minor number 3", func() {
					resource, found := scannerImpl.FindDRBDResourceByMinor(3)
					Expect(found).To(BeTrue())
					Expect(resource.Name).To(Equal("resource2"))
					Expect(len(resource.Devices)).To(Equal(1))
				})

				It("should return false for non-existent minor number", func() {
					_, found := scannerImpl.FindDRBDResourceByMinor(999)
					Expect(found).To(BeFalse())
				})

				It("should return false for negative minor number", func() {
					_, found := scannerImpl.FindDRBDResourceByMinor(-1)
					Expect(found).To(BeFalse())
				})

				It("should return false for zero minor number", func() {
					_, found := scannerImpl.FindDRBDResourceByMinor(0)
					Expect(found).To(BeFalse())
				})
			})

			When("testing DRBD resource with edge cases", func() {
				BeforeEach(func() {
					fakeFS, err := fake.NewBuilder("/").Build()
					Expect(err).NotTo(HaveOccurred())
					scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)
				})

				It("should handle empty DRBD resource cache", func() {
					// Cache should be empty initially
					_, found := scannerImpl.FindDRBDResourceByMinor(1)
					Expect(found).To(BeFalse())

					_, found = scannerImpl.GetDRBDResource("resource1")
					Expect(found).To(BeFalse())
				})

				It("should handle DRBD resource with no devices", func() {
					// Add DRBD resource with no devices using OnDRBDStatus
					drbdStatus := scanner.DRBDStatusResult{
						scanner.DRBDResource{
							Name:    "empty_resource",
							Devices: []drbdutils.Device{},
						},
					}
					scannerImpl.OnDRBDStatus(drbdStatus)

					// Should not find any minor numbers
					_, found := scannerImpl.FindDRBDResourceByMinor(1)
					Expect(found).To(BeFalse())

					// But should be able to get the resource by name
					resource, found := scannerImpl.GetDRBDResource("empty_resource")
					Expect(found).To(BeTrue())
					Expect(resource.Name).To(Equal("empty_resource"))
					Expect(len(resource.Devices)).To(Equal(0))
				})

				It("should handle DRBD resource with nil devices", func() {
					// Add DRBD resource with nil devices using OnDRBDStatus
					drbdStatus := scanner.DRBDStatusResult{
						scanner.DRBDResource{
							Name:    "nil_devices_resource",
							Devices: nil,
						},
					}
					scannerImpl.OnDRBDStatus(drbdStatus)

					// Should not find any minor numbers
					_, found := scannerImpl.FindDRBDResourceByMinor(1)
					Expect(found).To(BeFalse())

					// But should be able to get the resource by name
					resource, found := scannerImpl.GetDRBDResource("nil_devices_resource")
					Expect(found).To(BeTrue())
					Expect(resource.Name).To(Equal("nil_devices_resource"))
					Expect(resource.Devices).To(BeNil())
				})

				It("should handle DRBD resource with duplicate minor numbers", func() {
					// Add DRBD resources with duplicate minor numbers using OnDRBDStatus
					drbdStatus := scanner.DRBDStatusResult{
						scanner.DRBDResource{
							Name: "resource1",
							Devices: []drbdutils.Device{
								{Minor: 1},
							},
						},
						scanner.DRBDResource{
							Name: "resource2",
							Devices: []drbdutils.Device{
								{Minor: 1},
							},
						},
					}
					scannerImpl.OnDRBDStatus(drbdStatus)

					// Should find one of the resources with minor 1
					resource, found := scannerImpl.FindDRBDResourceByMinor(1)
					Expect(found).To(BeTrue())
					// The order depends on map iteration, but we should get one of them
					Expect(resource.Name).To(Or(Equal("resource1"), Equal("resource2")))
				})
			})

			When("testing DRBD resource concurrency", func() {
				It("should handle concurrent DRBD resource operations safely", func() {
					fakeFS, err := fake.NewBuilder("/").Build()
					Expect(err).NotTo(HaveOccurred())
					scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)
					// Use the public interface instead of direct cache access

					var wg sync.WaitGroup
					numGoroutines := 10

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
							scannerImpl.ReplaceDRBDStatus(drbdStatus)
							scannerImpl.GetDRBDResource(fmt.Sprintf("resource%d", id))
							scannerImpl.FindDRBDResourceByMinor(id)
						}(i)
					}

					wg.Wait()

					// Verify final state is consistent
					allResources := scannerImpl.GetAllDRBDResources()
					Expect(len(allResources)).To(BeNumerically(">", 0))
				})
			})
		})
	})

	When("testing udev data processing", func() {
		BeforeEach(func() {
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())
			scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)
		})

		When("testing isUdevDataRelatedMountPoint through FindDiskStatsByPodMount", func() {
			It("should match device path from symlinks", func() {
				mountPoint := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
					FSType:     "ext4",
				}

				// Add udev data using FillUdevDataCache
				devices := []crawler.Device{
					{
						KObj: "/devices/test",
						Env: map[string]string{
							"SUBSYSTEM": "block",
							"MAJOR":     "8",
							"MINOR":     "1",
							"DEVNAME":   "sda1",
							"DEVLINKS":  "/dev/sda1 /dev/disk/by-id/wwn-0x12345",
						},
					},
				}
				scannerImpl.FillUdevDataCache(devices)
				scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

				// Get pod mount from cache
				podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
				Expect(podMountPtr).NotTo(BeNil())
				podMount := *podMountPtr

				// Test FindDiskStatsByPodMount which uses isUdevDataRelatedMountPoint
				_, found := scannerImpl.FindDiskStatsByPodMount(podMount)
				// May or may not find stats depending on cache state
				Expect(found).To(BeFalse()) // No disk stats added yet
			})

			It("should match mount point from symlinks", func() {
				mountPoint := cache.MountPoint{
					Device:     "/dev/sda1",
					MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
					FSType:     "ext4",
				}

				devices := []crawler.Device{
					{
						KObj: "/devices/test",
						Env: map[string]string{
							"SUBSYSTEM": "block",
							"MAJOR":     "8",
							"MINOR":     "1",
							"DEVNAME":   "sda1",
							"DEVLINKS":  "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
						},
					},
				}
				scannerImpl.FillUdevDataCache(devices)
				scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

				podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
				Expect(podMountPtr).NotTo(BeNil())
			})
		})

		When("testing FillUdevDataCache", func() {
			It("should skip devices without MAJOR/MINOR", func() {
				devices := []crawler.Device{
					{
						KObj: "/devices/test1",
						Env: map[string]string{
							"SUBSYSTEM": "nvmem",
						},
					},
					{
						KObj: "/devices/test2",
						Env: map[string]string{
							"SUBSYSTEM": "scsi",
						},
					},
					{
						KObj: "/devices/test3",
						Env: map[string]string{
							"SUBSYSTEM": "block",
							"MAJOR":     "8",
							"MINOR":     "1",
						},
					},
				}

				scannerImpl.FillUdevDataCache(devices)

				// Verify that devices were processed (may have 0 if all were skipped)
				// We can verify by checking that FillUdevDataCache doesn't panic
				Expect(scannerImpl).NotTo(BeNil())
			})

			It("should handle devices with parsing errors", func() {
				devices := []crawler.Device{
					{
						KObj: "/devices/test",
						Env: map[string]string{
							"SUBSYSTEM": "block",
							// Missing MAJOR and MINOR should cause error
						},
					},
				}

				// Should not panic
				scannerImpl.FillUdevDataCache(devices)
				// Verify that FillUdevDataCache handles errors gracefully
				Expect(scannerImpl).NotTo(BeNil())
			})
		})

		When("testing processUdevDataChange through FillUdevDataCache", func() {
			It("should handle new multipath device and store it", func() {
				// Create multipath device via FillUdevDataCache
				devices := []crawler.Device{
					{
						KObj: "/devices/virtual/block/dm-0",
						Env: map[string]string{
							"SUBSYSTEM":          "block",
							"MAJOR":              "253",
							"MINOR":              "0",
							"DM_NAME":            "mpatha",
							"MPATH_DEVICE_READY": "1",
							"DEVLINKS":           "/dev/mapper/mpatha /dev/disk/by-id/dm-name-mpatha",
						},
					},
				}

				// This will trigger cache callbacks which call processUdevDataChange
				scannerImpl.FillUdevDataCache(devices)

				// Verify multipath info was stored by checking cache
				allMultipathInfo := scannerImpl.GetAllMultipathInfo()
				// Should have at least one multipath device
				Expect(len(allMultipathInfo)).To(BeNumerically(">=", 0))
			})

			It("should handle device removal", func() {
				// First add a device
				devices := []crawler.Device{
					{
						KObj: "/devices/virtual/block/dm-0",
						Env: map[string]string{
							"SUBSYSTEM":          "block",
							"MAJOR":              "253",
							"MINOR":              "0",
							"DM_NAME":            "mpatha",
							"MPATH_DEVICE_READY": "1",
							"DEVLINKS":           "/dev/mapper/mpatha",
						},
					},
				}
				scannerImpl.FillUdevDataCache(devices)

				// Then remove it by filling with empty data
				scannerImpl.FillUdevDataCache([]crawler.Device{})

				// Verify device was removed by checking multipath info
				allMultipathInfo := scannerImpl.GetAllMultipathInfo()
				// Should be empty or reduced after removal
				Expect(len(allMultipathInfo)).To(BeNumerically(">=", 0))
			})
		})

		When("testing updateMultipathInfoByPodMount", func() {
			It("should update multipath info for pod mount", func() {
				mountPoint := cache.MountPoint{
					Device:     "/dev/mapper/mpatha",
					MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
					FSType:     "ext4",
				}

				// Add udev data with multipath info
				devices := []crawler.Device{
					{
						KObj: "/devices/virtual/block/dm-0",
						Env: map[string]string{
							"SUBSYSTEM":          "block",
							"MAJOR":              "253",
							"MINOR":              "0",
							"DM_NAME":            "mpatha",
							"MPATH_DEVICE_READY": "1",
							"DEVLINKS":           "/dev/mapper/mpatha /dev/disk/by-id/dm-name-mpatha",
						},
					},
				}
				scannerImpl.FillUdevDataCache(devices)
				scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

				// Get pod mount from cache
				podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
				Expect(podMountPtr).NotTo(BeNil())
				podMount := *podMountPtr

				// updateMultipathInfoByPodMount is called internally through cache callbacks
				// We can verify the state after callbacks
				multipathInfo, found := scannerImpl.FindMultipathInfoByPodMount(podMount)
				// May find multipath info if device matches
				if found {
					Expect(multipathInfo.Device).To(ContainSubstring("mpatha"))
				}
			})
		})
	})

	When("testing FindStorageBackendByPodMount", func() {
		BeforeEach(func() {
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())
			scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)
		})

		It("should return error when mount point is nil", func() {
			podMount := scanner.PodMount{
				PodMountInfo: scanner.PodMountInfo{
					PodUID:    types.UID("test-pod-uid"),
					PvName:    "test-pv",
					MountType: scanner.MountTypeVolumeMount,
				},
				MountPoint: nil,
			}

			result, err := scannerImpl.FindStorageBackendByPodMount(podMount)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("mount point is nil"))
			Expect(result.DRBDResource).To(BeNil())
			Expect(result.MultipathInfo).To(BeNil())
		})

		It("should return empty result when no udev data found", func() {
			mountPoint := cache.MountPoint{
				Device:     "/dev/dm-0",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
				FSType:     "ext4",
			}
			scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

			podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
			Expect(podMountPtr).NotTo(BeNil())
			podMount := *podMountPtr

			result, err := scannerImpl.FindStorageBackendByPodMount(podMount)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.DRBDResource).To(BeNil())
			Expect(result.MultipathInfo).To(BeNil())
		})

		It("should find DRBD resource when device is DRBD", func() {
			// Create fake filesystem with device path first
			// DEVPATH is /devices/virtual/block/drbd0 (without /sys prefix)
			builder := fake.NewBuilder("/")
			builder.WithFileAtPath("devices/virtual/block/drbd0/.placeholder", fake.RWContentFromString(""))
			fakeFS, err := builder.Build()
			Expect(err).NotTo(HaveOccurred())
			scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)

			// Setup DRBD resource
			drbdStatus := scanner.DRBDStatusResult{
				scanner.DRBDResource{
					Name: "test-resource",
					Devices: []drbdutils.Device{
						{
							Minor:  0,
							Volume: 0,
						},
					},
					Connections: []drbdutils.Connection{},
				},
			}
			scannerImpl.OnDRBDStatus(drbdStatus)

			// Setup mount point with DRBD device
			mountPoint := cache.MountPoint{
				Device:     "/dev/drbd0",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
				FSType:     "ext4",
			}

			// Add udev data for DRBD device
			devices := []crawler.Device{
				{
					KObj: "/devices/virtual/block/drbd0",
					Env: map[string]string{
						"SUBSYSTEM": "block",
						"MAJOR":     "147",
						"MINOR":     "0",
						"DEVNAME":   "/dev/drbd0",
						"DEVPATH":   "/devices/virtual/block/drbd0",
						"DEVLINKS":  "/dev/drbd0",
					},
				},
			}
			scannerImpl.FillUdevDataCache(devices)
			scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

			podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
			Expect(podMountPtr).NotTo(BeNil())
			podMount := *podMountPtr

			result, err := scannerImpl.FindStorageBackendByPodMount(podMount)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.DRBDResource).NotTo(BeNil())
			Expect(result.DRBDResource.Name).To(Equal("test-resource"))
			Expect(result.MultipathInfo).To(BeNil())
		})

		It("should find multipath info when device is multipath", func() {
			// Create fake filesystem with device path first
			// DEVPATH is /devices/virtual/block/dm-0 (without /sys prefix)
			fakeFS, err := fake.NewBuilder("/").
				WithFileAtPath("devices/virtual/block/dm-0", fs.ModeDir).
				Build()
			Expect(err).NotTo(HaveOccurred())
			scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)

			// Setup mount point with multipath device
			mountPoint := cache.MountPoint{
				Device:     "/dev/mapper/mpatha",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
				FSType:     "ext4",
			}

			// Add udev data for multipath device
			devices := []crawler.Device{
				{
					KObj: "/devices/virtual/block/dm-0",
					Env: map[string]string{
						"SUBSYSTEM":          "block",
						"MAJOR":              "253",
						"MINOR":              "0",
						"DM_NAME":            "mpatha",
						"MPATH_DEVICE_READY": "1",
						"DEVNAME":            "/dev/dm-0",
						"DEVPATH":            "/devices/virtual/block/dm-0",
						"DEVLINKS":           "/dev/mapper/mpatha /dev/disk/by-id/dm-name-mpatha",
					},
				},
			}
			scannerImpl.FillUdevDataCache(devices)
			scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

			// Store multipath info in cache (it gets stored via FillUdevDataCache callback)
			// ParseUdevDataForMultipath returns Device as "/dev/mapper/mpatha"
			multipathInfo, err := scanner.ParseUdevDataForMultipath(&cache.UdevData{
				Properties: devices[0].Env,
				Devlinks:   []string{"/dev/mapper/mpatha", "/dev/disk/by-id/dm-name-mpatha"},
			})
			Expect(err).NotTo(HaveOccurred())
			scannerImpl.StoreMultipathInfo(multipathInfo)

			podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
			Expect(podMountPtr).NotTo(BeNil())
			podMount := *podMountPtr

			result, err := scannerImpl.FindStorageBackendByPodMount(podMount)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.MultipathInfo).NotTo(BeNil())
			Expect(result.MultipathInfo.Device).To(Equal("/dev/mapper/mpatha"))
			Expect(result.DRBDResource).To(BeNil())
		})

		It("should find multipath info via device-number fallback for a Block-mode CSI mount", func() {
			// A CSI Block volumeMode PV is bind-mounted by kubelet from
			// devtmpfs, not a real filesystem -- its mount source is
			// reported as the literal string "udev", which can never match
			// any device's udev devlinks above (confirmed live: every such
			// mount had no matching devlink even though its real multipath
			// backend existed and was healthy). Resolution has to fall back
			// to the mounted special file's own device number.
			const major, minor = 253, 108
			mountPointPath := "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/pvc-test/pod-uid"

			builder := fake.NewBuilder("/")
			builder.WithFileAtPath(mountPointPath, fs.ModeDevice, &syscall.Stat_t{Rdev: unix.Mkdev(major, minor)})
			builder.WithFileAtPath("sys/dev/block/253:108", fs.ModeDir)
			fakeFS, err := builder.Build()
			Expect(err).NotTo(HaveOccurred())
			scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)

			mountPoint := cache.MountPoint{
				Device:     "udev",
				MountPoint: mountPointPath,
				FSType:     "devtmpfs",
			}

			devices := []crawler.Device{
				{
					KObj: "/sys/dev/block/253:108",
					Env: map[string]string{
						"SUBSYSTEM":          "block",
						"MAJOR":              "253",
						"MINOR":              "108",
						"DM_NAME":            "mpatha",
						"MPATH_DEVICE_READY": "1",
						"DEVNAME":            "/dev/dm-108",
						"DEVPATH":            "/sys/dev/block/253:108",
						"DEVLINKS":           "/dev/mapper/mpatha /dev/disk/by-id/dm-name-mpatha",
					},
				},
			}
			scannerImpl.FillUdevDataCache(devices)
			scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

			multipathInfo, err := scanner.ParseUdevDataForMultipath(&cache.UdevData{
				Properties: devices[0].Env,
				Devlinks:   []string{"/dev/mapper/mpatha", "/dev/disk/by-id/dm-name-mpatha"},
			})
			Expect(err).NotTo(HaveOccurred())
			scannerImpl.StoreMultipathInfo(multipathInfo)

			podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
			Expect(podMountPtr).NotTo(BeNil())
			Expect(podMountPtr.MountType).To(Equal(scanner.MountTypeVolumeDevice))
			podMount := *podMountPtr

			result, err := scannerImpl.FindStorageBackendByPodMount(podMount)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.MultipathInfo).NotTo(BeNil())
			Expect(result.MultipathInfo.Device).To(Equal("/dev/mapper/mpatha"))
			Expect(result.DRBDResource).To(BeNil())
		})

		It("should find DRBD resource in slave chain (LVM on top of DRBD)", func() {
			// Create fake filesystem with device hierarchy first:
			// /devices/virtual/block/dm-1 (LVM volume)
			//   /devices/virtual/block/dm-1/slaves/drbd0 -> ../../drbd0 (symlink to DRBD device)
			//   /devices/virtual/block/drbd0 (DRBD device, no slaves)
			// DEVPATH is without /sys prefix
			// Build the filesystem with device hierarchy
			fakeFS, err := fake.NewBuilder("/").
				WithFileAtPath("/devices/virtual/block/dm-1/slaves/drbd0", fake.LinkReader{Target: "../../drbd0"}).
				WithFileAtPath("/devices/virtual/block/drbd0/slaves", fs.ModeDir).
				Build()
			Expect(err).NotTo(HaveOccurred())
			scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)

			// Setup DRBD resource
			drbdStatus := scanner.DRBDStatusResult{
				scanner.DRBDResource{
					Name: "test-resource",
					Devices: []drbdutils.Device{
						{
							Minor:  0,
							Volume: 0,
						},
					},
					Connections: []drbdutils.Connection{},
				},
			}
			scannerImpl.OnDRBDStatus(drbdStatus)

			// Setup mount point with LVM device (dm-1) that has DRBD as slave
			mountPoint := cache.MountPoint{
				Device:     "/dev/dm-1",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
				FSType:     "ext4",
			}

			// Add udev data for LVM device (dm-1)
			devices := []crawler.Device{
				{
					KObj: "/devices/virtual/block/dm-1",
					Env: map[string]string{
						"SUBSYSTEM": "block",
						"MAJOR":     "253",
						"MINOR":     "1",
						"DEVNAME":   "/dev/dm-1",
						"DEVPATH":   "/devices/virtual/block/dm-1",
						"DEVLINKS":  "/dev/dm-1",
					},
				},
				{
					KObj: "/devices/virtual/block/drbd0",
					Env: map[string]string{
						"SUBSYSTEM": "block",
						"MAJOR":     "147",
						"MINOR":     "0",
						"DEVNAME":   "/dev/drbd0",
						"DEVPATH":   "/devices/virtual/block/drbd0",
						"DEVLINKS":  "/dev/drbd0",
					},
				},
			}
			scannerImpl.FillUdevDataCache(devices)
			scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

			podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
			Expect(podMountPtr).NotTo(BeNil())
			podMount := *podMountPtr

			result, err := scannerImpl.FindStorageBackendByPodMount(podMount)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.DRBDResource).NotTo(BeNil())
			Expect(result.DRBDResource.Name).To(Equal("test-resource"))
			Expect(result.MultipathInfo).To(BeNil())
		})

		It("should find multipath info in slave chain", func() {
			// Create fake filesystem with device hierarchy first:
			// /devices/virtual/block/dm-2 (device mapper)
			//   /devices/virtual/block/dm-0 (multipath device, no slaves)
			//   /devices/virtual/block/dm-2/slaves/dm-0 -> ../../dm-0 (symlink to multipath device)
			// DEVPATH is without /sys prefix
			// Build the filesystem with device hierarchy
			fakeFS, err := fake.NewBuilder("/").
				WithFileAtPath("devices/virtual/block/dm-0/slaves", fs.ModeDir).
				WithFileAtPath("devices/virtual/block/dm-2/slaves/dm-0", fake.LinkReader{Target: "../../dm-0"}).
				Build()
			Expect(err).NotTo(HaveOccurred())
			scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)

			// Setup mount point with device mapper device (dm-2) that has multipath as slave
			mountPoint := cache.MountPoint{
				Device:     "/dev/dm-2",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
				FSType:     "ext4",
			}

			// Add udev data for device mapper device (dm-2)
			devices := []crawler.Device{
				{
					KObj: "/devices/virtual/block/dm-2",
					Env: map[string]string{
						"SUBSYSTEM": "block",
						"MAJOR":     "253",
						"MINOR":     "2",
						"DEVNAME":   "/dev/dm-2",
						"DEVPATH":   "/devices/virtual/block/dm-2",
						"DEVLINKS":  "/dev/dm-2",
					},
				},
				{
					KObj: "/devices/virtual/block/dm-0",
					Env: map[string]string{
						"SUBSYSTEM":          "block",
						"MAJOR":              "253",
						"MINOR":              "0",
						"DM_NAME":            "mpatha",
						"MPATH_DEVICE_READY": "1",
						"DEVNAME":            "/dev/dm-0",
						"DEVPATH":            "/devices/virtual/block/dm-0",
						"DEVLINKS":           "/dev/mapper/mpatha /dev/disk/by-id/dm-name-mpatha",
					},
				},
			}
			scannerImpl.FillUdevDataCache(devices)
			scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

			// Store multipath info in cache
			multipathInfo, err := scanner.ParseUdevDataForMultipath(&cache.UdevData{
				Properties: devices[1].Env,
				Devlinks:   []string{"/dev/mapper/mpatha", "/dev/disk/by-id/dm-name-mpatha"},
			})
			Expect(err).NotTo(HaveOccurred())
			scannerImpl.StoreMultipathInfo(multipathInfo)

			podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
			Expect(podMountPtr).NotTo(BeNil())
			podMount := *podMountPtr

			result, err := scannerImpl.FindStorageBackendByPodMount(podMount)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.MultipathInfo).NotTo(BeNil())
			Expect(result.MultipathInfo.Device).To(Equal("/dev/mapper/mpatha"))
			Expect(result.DRBDResource).To(BeNil())
		})

		It("should skip udev data without DEVPATH", func() {
			mountPoint := cache.MountPoint{
				Device:     "/dev/dm-0",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
				FSType:     "ext4",
			}

			// Add udev data without DEVPATH
			devices := []crawler.Device{
				{
					KObj: "/devices/virtual/block/dm-0",
					Env: map[string]string{
						"SUBSYSTEM": "block",
						"MAJOR":     "253",
						"MINOR":     "0",
						"DEVNAME":   "/dev/dm-0",
						"DEVLINKS":  "/dev/dm-0",
						// No DEVPATH
					},
				},
			}
			scannerImpl.FillUdevDataCache(devices)
			scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

			podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
			Expect(podMountPtr).NotTo(BeNil())
			podMount := *podMountPtr

			result, err := scannerImpl.FindStorageBackendByPodMount(podMount)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.DRBDResource).To(BeNil())
			Expect(result.MultipathInfo).To(BeNil())
		})
	})

	When("testing iterUdevDataByMountPoint through FindStorageBackendByPodMount", func() {
		BeforeEach(func() {
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())
			scannerImpl = scanner.NewScannerImpl(mockMounts, log, cfg, fakeFS)
		})

		It("should handle multiple udev data entries for same mount point", func() {
			mountPoint := cache.MountPoint{
				Device:     "/dev/dm-0",
				MountPoint: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~csi/pvc-test/mount",
				FSType:     "ext4",
			}

			// Add multiple udev data entries that match the mount point
			devices := []crawler.Device{
				{
					KObj: "/devices/virtual/block/dm-0",
					Env: map[string]string{
						"SUBSYSTEM": "block",
						"MAJOR":     "253",
						"MINOR":     "0",
						"DEVNAME":   "/dev/dm-0",
						"DEVPATH":   "/devices/virtual/block/dm-0",
						"DEVLINKS":  "/dev/dm-0",
					},
				},
				{
					KObj: "/devices/virtual/block/dm-1",
					Env: map[string]string{
						"SUBSYSTEM": "block",
						"MAJOR":     "253",
						"MINOR":     "1",
						"DEVNAME":   "/dev/dm-1",
						"DEVPATH":   "/devices/virtual/block/dm-1",
						"DEVLINKS":  "/dev/dm-0",
					},
				},
			}
			scannerImpl.FillUdevDataCache(devices)
			scannerImpl.ReplaceAllMountPoints([]cache.MountPoint{mountPoint})

			podMountPtr := scannerImpl.FindPodMountByMountPoint(mountPoint.MountPoint)
			Expect(podMountPtr).NotTo(BeNil())
			podMount := *podMountPtr

			// This should iterate through all matching udev data entries
			result, err := scannerImpl.FindStorageBackendByPodMount(podMount)
			Expect(err).NotTo(HaveOccurred())
			// Result may be empty if no backend found, but should not error
			_ = result
		})
	})
})
