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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"

	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/mountinfo"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

// scanner.ConvertMountPointToPodMount is a regression test for the scanner.ConvertMountPointToPodMount function
// This test is integrated into the existing Ginkgo test suite

// cspell: ignore netdev

var _ = Describe("scanner.ConvertMountPointToPodMount", func() {
	Context("when given a valid Kubernetes CSI mount point", func() {
		It("should correctly extract pod ID and PV name", func() {
			// Test case from the actual logs
			mountPoint := &cache.MountPoint{
				Device:     "/dev/mapper/mpathc",
				MountPoint: "/var/lib/kubelet/pods/1ed07b97-6f64-4688-80f5-d11d9e6be0d2/volumes/kubernetes.io~csi/pvc-514b0abd-6d60-420f-b76f-e098b9fefe9a/mount",
				FSType:     "ext4",
				Options:    []string{"rw", "relatime", "stripe=2048"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).ToNot(HaveOccurred(), "Should successfully convert mount point to pod mount")
			Expect(podMount.MountPoint).To(Equal(mountPoint))
			Expect(podMount.PodUID).To(Equal(types.UID("1ed07b97-6f64-4688-80f5-d11d9e6be0d2")))
			Expect(podMount.PvName).To(Equal("pvc-514b0abd-6d60-420f-b76f-e098b9fefe9a"))
		})

		It("should handle another valid CSI mount point", func() {
			mountPoint := &cache.MountPoint{
				Device:     "/dev/mapper/mpathd",
				MountPoint: "/var/lib/kubelet/pods/276ae6b3-0be8-4a97-ac43-9e148da8b22c/volumes/kubernetes.io~csi/pvc-6ba85f80-aaac-45fe-bc6c-31aa6fc26bb0/mount",
				FSType:     "ext4",
				Options:    []string{"rw", "relatime", "stripe=2048"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).ToNot(HaveOccurred(), "Should successfully convert mount point to pod mount")
			Expect(podMount.MountPoint).To(Equal(mountPoint))
			Expect(podMount.PodUID).To(Equal(types.UID("276ae6b3-0be8-4a97-ac43-9e148da8b22c")))
			Expect(podMount.PvName).To(Equal("pvc-6ba85f80-aaac-45fe-bc6c-31aa6fc26bb0"))
		})

		It("should handle CSI volume device mount points", func() {
			mountPoint := &cache.MountPoint{
				Device:     "devtmpfs",
				MountPoint: "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/staging/pvc-bb2b5186-3109-43af-85f9-bd1295175eb4/0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c",
				FSType:     "devtmpfs",
				Options:    []string{"rw", "size=4096k", "nr_inodes=131072", "mode=755", "inode64", "_netdev"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).ToNot(HaveOccurred(), "Should successfully convert CSI volume device mount point to pod mount")
			Expect(podMount.MountPoint).To(Equal(mountPoint))
			Expect(podMount.PodUID).To(Equal(types.UID("0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c")))
			Expect(podMount.PvName).To(Equal("pvc-bb2b5186-3109-43af-85f9-bd1295175eb4"))
		})

		It("should handle CSI volume device publish mount points", func() {
			mountPoint := &cache.MountPoint{
				Device:     "devtmpfs",
				MountPoint: "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/pvc-bb2b5186-3109-43af-85f9-bd1295175eb4/44b871c4-5026-4b17-9b8b-fef99cc269a9",
				FSType:     "devtmpfs",
				Options:    []string{"rw", "size=4096k", "nr_inodes=131072", "mode=755", "inode64", "_netdev"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).ToNot(HaveOccurred(), "Should successfully convert CSI volume device publish mount point to pod mount")
			Expect(podMount.MountPoint).To(Equal(mountPoint))
			Expect(podMount.PodUID).To(Equal(types.UID("44b871c4-5026-4b17-9b8b-fef99cc269a9")))
			Expect(podMount.PvName).To(Equal("pvc-bb2b5186-3109-43af-85f9-bd1295175eb4"))
		})

		It("should handle CSI volume device dev mount points", func() {
			mountPoint := &cache.MountPoint{
				Device:     "devtmpfs",
				MountPoint: "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/pvc-bb2b5186-3109-43af-85f9-bd1295175eb4/dev/44b871c4-5026-4b17-9b8b-fef99cc269a9",
				FSType:     "devtmpfs",
				Options:    []string{"rw", "size=4096k", "nr_inodes=131072", "mode=755", "inode64"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).ToNot(HaveOccurred(), "Should successfully convert CSI volume device dev mount point to pod mount")
			Expect(podMount.MountPoint).To(Equal(mountPoint))
			Expect(podMount.PodUID).To(Equal(types.UID("44b871c4-5026-4b17-9b8b-fef99cc269a9")))
			Expect(podMount.PvName).To(Equal("pvc-bb2b5186-3109-43af-85f9-bd1295175eb4"))
		})

		It("should handle CSI volume device mount points without pvc- prefix", func() {
			mountPoint := &cache.MountPoint{
				Device:     "devtmpfs",
				MountPoint: "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/staging/my-pv-123/0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c",
				FSType:     "devtmpfs",
				Options:    []string{"rw", "size=4096k", "nr_inodes=131072", "mode=755", "inode64", "_netdev"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).ToNot(HaveOccurred(), "Should successfully convert CSI volume device mount point without pvc- prefix to pod mount")
			Expect(podMount.MountPoint).To(Equal(mountPoint))
			Expect(podMount.PodUID).To(Equal(types.UID("0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c")))
			Expect(podMount.PvName).To(Equal("my-pv-123"))
		})

		It("should handle CSI volume device publish mount points without pvc- prefix", func() {
			mountPoint := &cache.MountPoint{
				Device:     "devtmpfs",
				MountPoint: "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/test-volume-456/44b871c4-5026-4b17-9b8b-fef99cc269a9",
				FSType:     "devtmpfs",
				Options:    []string{"rw", "size=4096k", "nr_inodes=131072", "mode=755", "inode64", "_netdev"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).ToNot(HaveOccurred(), "Should successfully convert CSI volume device publish mount point without pvc- prefix to pod mount")
			Expect(podMount.MountPoint).To(Equal(mountPoint))
			Expect(podMount.PodUID).To(Equal(types.UID("44b871c4-5026-4b17-9b8b-fef99cc269a9")))
			Expect(podMount.PvName).To(Equal("test-volume-456"))
		})

		It("should handle CSI volume device dev mount points without pvc- prefix", func() {
			mountPoint := &cache.MountPoint{
				Device:     "devtmpfs",
				MountPoint: "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/storage-pv-789/dev/44b871c4-5026-4b17-9b8b-fef99cc269a9",
				FSType:     "devtmpfs",
				Options:    []string{"rw", "size=4096k", "nr_inodes=131072", "mode=755", "inode64"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).ToNot(HaveOccurred(), "Should successfully convert CSI volume device dev mount point without pvc- prefix to pod mount")
			Expect(podMount.MountPoint).To(Equal(mountPoint))
			Expect(podMount.PodUID).To(Equal(types.UID("44b871c4-5026-4b17-9b8b-fef99cc269a9")))
			Expect(podMount.PvName).To(Equal("storage-pv-789"))
		})
	})

	Context("when given an invalid mount point", func() {
		It("should return false for non-CSI mount points", func() {
			mountPoint := &cache.MountPoint{
				Device:     "overlay",
				MountPoint: "/run/containerd/io.containerd.runtime.v2.task/k8s.io/9b6dbc83c8d280da777eb2a4ea26e05346e66dbd9dade1a8fab0c81b21e20da5/rootfs",
				FSType:     "overlay",
				Options:    []string{"rw", "relatime"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).To(HaveOccurred(), "Should not convert non-CSI mount point to pod mount")
			Expect(podMount).To(Equal(scanner.PodMount{}))
		})

		It("should return false for kubelet paths that are not CSI volumes", func() {
			mountPoint := &cache.MountPoint{
				Device:     "tmpfs",
				MountPoint: "/var/lib/kubelet/pods/c0a95cb6-ca9e-45bc-92b4-145de5fa74df/volumes/kubernetes.io~projected/kube-api-access-clqzc",
				FSType:     "tmpfs",
				Options:    []string{"rw", "relatime", "size=7469676k", "inode64"},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).To(HaveOccurred(), "Should not convert projected volume to pod mount")
			Expect(podMount).To(Equal(scanner.PodMount{}))
		})

		It("should return error for nil mount point", func() {
			podMount, err := scanner.ConvertMountPointToPodMount(nil)

			Expect(err).To(HaveOccurred(), "Should not convert nil mount point")
			Expect(err.Error()).To(ContainSubstring("mount point is nil"))
			Expect(podMount).To(Equal(scanner.PodMount{}))
		})

		It("should return error for empty mount point", func() {
			mountPoint := &cache.MountPoint{
				Device:     "",
				MountPoint: "",
				FSType:     "",
				Options:    []string{},
			}

			podMount, err := scanner.ConvertMountPointToPodMount(mountPoint)

			Expect(err).To(HaveOccurred(), "Should not convert empty mount point")
			Expect(podMount).To(Equal(scanner.PodMount{}))
		})
	})
})

var _ = Describe("ExtractPodInfoFromVolumeMount and ExtractPodInfoFromVolumeDevice", func() {
	Context("when given valid Kubernetes CSI mount point paths", func() {
		It("should extract pod ID and PV name correctly", func() {
			testCases := []struct {
				mountPoint     string
				expectedPodID  string
				expectedPvName string
				expectError    bool
			}{
				{
					mountPoint:     "/var/lib/kubelet/pods/1ed07b97-6f64-4688-80f5-d11d9e6be0d2/volumes/kubernetes.io~csi/pvc-514b0abd-6d60-420f-b76f-e098b9fefe9a/mount",
					expectedPodID:  "1ed07b97-6f64-4688-80f5-d11d9e6be0d2",
					expectedPvName: "pvc-514b0abd-6d60-420f-b76f-e098b9fefe9a",
					expectError:    false,
				},
				{
					mountPoint:     "/var/lib/kubelet/pods/276ae6b3-0be8-4a97-ac43-9e148da8b22c/volumes/kubernetes.io~csi/pvc-6ba85f80-aaac-45fe-bc6c-31aa6fc26bb0/mount",
					expectedPodID:  "276ae6b3-0be8-4a97-ac43-9e148da8b22c",
					expectedPvName: "pvc-6ba85f80-aaac-45fe-bc6c-31aa6fc26bb0",
					expectError:    false,
				},
				{
					mountPoint:     "/var/lib/kubelet/pods/test-pod-123/volumes/kubernetes.io~csi/test-pv-456/mount",
					expectedPodID:  "test-pod-123",
					expectedPvName: "test-pv-456",
					expectError:    false,
				},
			}

			for _, tc := range testCases {
				podID, pvName, err := scanner.ExtractPodInfoFromVolumeMount(tc.mountPoint)
				Expect(podID).To(Equal(tc.expectedPodID), "Pod ID should match for mount point: %s", tc.mountPoint)
				Expect(pvName).To(Equal(tc.expectedPvName), "PV name should match for mount point: %s", tc.mountPoint)
				if tc.expectError {
					Expect(err).To(HaveOccurred(), "Should have error for mount point: %s", tc.mountPoint)
				} else {
					Expect(err).ToNot(HaveOccurred(), "Should not have error for mount point: %s", tc.mountPoint)
				}
			}
		})

		It("should extract pod ID and PV name correctly for CSI volume devices with pvc- prefix", func() {
			testCases := []struct {
				mountPoint     string
				expectedPodID  string
				expectedPvName string
				expectError    bool
			}{
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/staging/pvc-bb2b5186-3109-43af-85f9-bd1295175eb4/0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c",
					expectedPodID:  "0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c",
					expectedPvName: "pvc-bb2b5186-3109-43af-85f9-bd1295175eb4",
					expectError:    false,
				},
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/pvc-bb2b5186-3109-43af-85f9-bd1295175eb4/44b871c4-5026-4b17-9b8b-fef99cc269a9",
					expectedPodID:  "44b871c4-5026-4b17-9b8b-fef99cc269a9",
					expectedPvName: "pvc-bb2b5186-3109-43af-85f9-bd1295175eb4",
					expectError:    false,
				},
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/pvc-bb2b5186-3109-43af-85f9-bd1295175eb4/dev/44b871c4-5026-4b17-9b8b-fef99cc269a9",
					expectedPodID:  "44b871c4-5026-4b17-9b8b-fef99cc269a9",
					expectedPvName: "pvc-bb2b5186-3109-43af-85f9-bd1295175eb4",
					expectError:    false,
				},
			}

			for _, tc := range testCases {
				podID, pvName, err := scanner.ExtractPodInfoFromVolumeDevice(tc.mountPoint)
				Expect(podID).To(Equal(tc.expectedPodID), "Pod ID should match for mount point: %s", tc.mountPoint)
				Expect(pvName).To(Equal(tc.expectedPvName), "PV name should match for mount point: %s", tc.mountPoint)
				if tc.expectError {
					Expect(err).To(HaveOccurred(), "Should have error for mount point: %s", tc.mountPoint)
				} else {
					Expect(err).ToNot(HaveOccurred(), "Should not have error for mount point: %s", tc.mountPoint)
				}
			}
		})

		It("should extract pod ID and PV name correctly for CSI volume devices without pvc- prefix", func() {
			testCases := []struct {
				mountPoint     string
				expectedPodID  string
				expectedPvName string
				expectError    bool
			}{
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/staging/my-pv-123/0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c",
					expectedPodID:  "0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c",
					expectedPvName: "my-pv-123",
					expectError:    false,
				},
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/test-volume-456/44b871c4-5026-4b17-9b8b-fef99cc269a9",
					expectedPodID:  "44b871c4-5026-4b17-9b8b-fef99cc269a9",
					expectedPvName: "test-volume-456",
					expectError:    false,
				},
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/storage-pv-789/dev/44b871c4-5026-4b17-9b8b-fef99cc269a9",
					expectedPodID:  "44b871c4-5026-4b17-9b8b-fef99cc269a9",
					expectedPvName: "storage-pv-789",
					expectError:    false,
				},
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/staging/bb2b5186-3109-43af-85f9-bd1295175eb4/0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c",
					expectedPodID:  "0001-0024-0f2f6170-a0aa-4360-aad6-1a21785627cd-0000000000000004-6b6a7960-e8c7-4a5f-995f-c89ebee3f68c",
					expectedPvName: "bb2b5186-3109-43af-85f9-bd1295175eb4",
					expectError:    false,
				},
			}

			for _, tc := range testCases {
				podID, pvName, err := scanner.ExtractPodInfoFromVolumeDevice(tc.mountPoint)
				Expect(podID).To(Equal(tc.expectedPodID), "Pod ID should match for mount point: %s", tc.mountPoint)
				Expect(pvName).To(Equal(tc.expectedPvName), "PV name should match for mount point: %s", tc.mountPoint)
				if tc.expectError {
					Expect(err).To(HaveOccurred(), "Should have error for mount point: %s", tc.mountPoint)
				} else {
					Expect(err).ToNot(HaveOccurred(), "Should not have error for mount point: %s", tc.mountPoint)
				}
			}
		})

		It("should extract pod ID and PV name correctly for CSI volume device publish mount points", func() {
			testCases := []struct {
				mountPoint     string
				expectedPodID  string
				expectedPvName string
				expectError    bool
			}{
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/pvc-12345678-1234-1234-1234-123456789abc/pod-12345678-1234-1234-1234-123456789abc",
					expectedPodID:  "pod-12345678-1234-1234-1234-123456789abc",
					expectedPvName: "pvc-12345678-1234-1234-1234-123456789abc",
					expectError:    false,
				},
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/my-storage-pv/abc123def456",
					expectedPodID:  "abc123def456",
					expectedPvName: "my-storage-pv",
					expectError:    false,
				},
				{
					mountPoint:     "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/pvc-with-underscores_789/pod-with-dashes-456",
					expectedPodID:  "pod-with-dashes-456",
					expectedPvName: "pvc-with-underscores_789",
					expectError:    false,
				},
			}

			for _, tc := range testCases {
				podID, pvName, err := scanner.ExtractPodInfoFromVolumeDevice(tc.mountPoint)
				Expect(podID).To(Equal(tc.expectedPodID), "Pod ID should match for mount point: %s", tc.mountPoint)
				Expect(pvName).To(Equal(tc.expectedPvName), "PV name should match for mount point: %s", tc.mountPoint)
				if tc.expectError {
					Expect(err).To(HaveOccurred(), "Should have error for mount point: %s", tc.mountPoint)
				} else {
					Expect(err).ToNot(HaveOccurred(), "Should not have error for mount point: %s", tc.mountPoint)
				}
			}
		})
	})

	Context("when given invalid mount point paths", func() {
		It("should return empty strings for non-CSI paths", func() {
			testCases := []struct {
				path string
			}{
				{
					path: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~projected/kube-api-access",
				},
				{
					path: "/run/containerd/io.containerd.runtime.v2.task/k8s.io/123/rootfs",
				},
				{
					path: "/var/lib/kubelet/pods/test-pod/volumes/kubernetes.io~empty-dir/test",
				},
				{
					path: "/some/other/path",
				},
				{
					path: "",
				},
			}

			for _, tc := range testCases {
				podID, pvName, err := scanner.ExtractPodInfoFromVolumeMount(tc.path)
				Expect(podID).To(BeEmpty(), "Pod ID should be empty for path: %s", tc.path)
				Expect(pvName).To(BeEmpty(), "PV name should be empty for path: %s", tc.path)
				Expect(err).ToNot(HaveOccurred(), "Should not have error for path: %s", tc.path)
			}
		})
	})

	Describe("GetPodMountPoints deadlock regression", func() {
		It("should not deadlock when calling GetMountStatus within GetPodMountPoints iterator", func() {
			// This test ensures that the deadlock between GetMountPoints iterator
			// and GetMountStatus calls within the iterator is fixed

			// Create a logger and config
			log, _ := logger.NewLogger("test")
			cfg := config.Config{}

			// Create a scanner with a fake filesystem
			fakeFS, err := fake.NewBuilder("/").Build()
			Expect(err).NotTo(HaveOccurred())
			scannerInstance := scanner.NewScannerImpl(mountinfo.NewReader(fakeFS, nil), log, cfg, fakeFS)

			// Add some mount points to the cache
			mountPoints := []cache.MountPoint{
				{
					MountPoint: "/var/lib/kubelet/pods/test-pod-1/volumes/kubernetes.io~csi/pvc-123/mount",
					Device:     "/dev/sda1",
					FSType:     "ext4",
				},
				{
					MountPoint: "/var/lib/kubelet/pods/test-pod-2/volumes/kubernetes.io~csi/pvc-456/mount",
					Device:     "/dev/sdb1",
					FSType:     "ext4",
				},
			}

			// Add all mount points to cache at once
			scannerInstance.ReplaceAllMountPoints(mountPoints)

			// This should not deadlock - the fix ensures GetMountStatus is called
			// outside the iterator lock by collecting pod mounts first
			// We call GetMountStatus for each pod mount to simulate the real scenario
			// that would cause a deadlock if the fix wasn't in place
			for _, podMount := range scannerInstance.GetPodMountPoints() {
				// This call to GetMountStatus would cause a deadlock if we were still
				// holding the iterator lock, because GetMountStatus needs to acquire
				// its own read lock on the cache
				// The mount status may not exist yet since we removed the side effect
				// The important thing is that this doesn't deadlock
				_, exists := scannerInstance.GetMountStatus(podMount.MountPoint.MountPoint)
				// We don't require the mount status to exist since we removed the automatic testing
				// The test passes if we reach here without deadlocking
				_ = exists // Use the variable to avoid unused variable warning
			}

			// The test passes if we reach here without deadlocking
			// The deadlock would occur if GetMountStatus was called while holding
			// the iterator lock, but our fix ensures the iterator uses a copy
			// of the data instead of holding locks during iteration
		})
	})
})
