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

// Tests for utility functions and helper methods
package cache_test

import (
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
)

var _ = Describe("FunctionCallback", func() {
	It("should create new function callback", func() {
		var called bool
		var receivedChange cache.CacheChange

		callback := func(change cache.CacheChange) {
			called = true
			receivedChange = change
		}

		fnCallback := cache.NewFunctionCallback(callback)
		Expect(fnCallback).ToNot(BeNil())

		// Test OnCacheChanged
		testChange := cache.CacheChange{
			MountPointChange: cache.MountPointChange{New: &cache.MountPoint{}},
		}
		fnCallback.OnCacheChanged(testChange)

		Expect(called).To(BeTrue())
		Expect(receivedChange.MountPointChange.New).ToNot(BeNil())
	})

	It("should handle nil callback function", func() {
		fnCallback := cache.NewFunctionCallback(nil)
		Expect(fnCallback).ToNot(BeNil())

		// Should not panic when calling OnCacheChanged with nil function
		testChange := cache.CacheChange{
			MountPointChange: cache.MountPointChange{New: &cache.MountPoint{}},
		}
		Expect(func() { fnCallback.OnCacheChanged(testChange) }).ToNot(Panic())
	})
})

var _ = Describe("MountPoint utility functions", func() {
	It("should check writable option correctly", func() {
		mp := cache.MountPoint{
			Device:     "/dev/sda1",
			MountPoint: "/mnt/test",
			FSType:     "ext4",
			Options:    []string{"rw", "noatime"},
		}

		Expect(mp.HasWritableOption()).To(BeTrue())

		mp.Options = []string{"ro", "noatime"}
		Expect(mp.HasWritableOption()).To(BeFalse())

		mp.Options = []string{"noatime"}
		Expect(mp.HasWritableOption()).To(BeFalse())

		mp.Options = []string{}
		Expect(mp.HasWritableOption()).To(BeFalse())
	})

	It("should format DeviceID string correctly", func() {
		deviceID := cache.DeviceID{Major: 8, Minor: 1}
		Expect(deviceID.String()).To(Equal("8:1"))

		deviceID = cache.DeviceID{Major: 0, Minor: 0}
		Expect(deviceID.String()).To(Equal("0:0"))

		deviceID = cache.DeviceID{Major: 253, Minor: 15}
		Expect(deviceID.String()).To(Equal("253:15"))
	})
})

var _ = Describe("MountStatus String method", func() {
	It("should format OK status correctly", func() {
		status := cache.NewMountStatusOK()
		Expect(status.String()).To(Equal("OK"))
	})

	It("should format error status correctly", func() {
		status := cache.NewMountStatusError("device not found")
		Expect(status.String()).To(Equal("Not OK: device not found"))

		status = cache.NewMountStatusError("permission denied")
		Expect(status.String()).To(Equal("Not OK: permission denied"))
	})
})

var _ = Describe("FilesystemStats error detection", func() {
	It("should detect NFS errors", func() {
		fs := cache.FilesystemStats{
			MountPoint: "/mnt/nfs",
			FSType:     "nfs",
			Device:     "server:/export",
			Timestamp:  time.Now(),
			NFS: &cache.NFSStats{
				Version: "4",
				Errors: &cache.NFSErrors{
					ClientTimeouts: 150, // Above threshold
				},
			},
		}

		Expect(fs.HasErrors()).To(BeTrue())
		Expect(fs.GetErrorReason()).To(ContainSubstring("NFS: client timeouts=150"))
	})

	It("should detect CephFS errors", func() {
		fs := cache.FilesystemStats{
			MountPoint: "/mnt/ceph",
			FSType:     "ceph",
			Device:     "cephfs",
			Timestamp:  time.Now(),
			CephFS: &cache.CephFSStats{
				SessionState: "HUNG",
			},
		}

		Expect(fs.HasErrors()).To(BeTrue())
		Expect(fs.GetErrorReason()).To(Equal("CephFS: session hung"))
	})

	It("should return no errors for healthy filesystems", func() {
		fs := cache.FilesystemStats{
			MountPoint: "/mnt/nfs",
			FSType:     "nfs",
			Device:     "server:/export",
			Timestamp:  time.Now(),
			NFS: &cache.NFSStats{
				Version: "4",
				Errors: &cache.NFSErrors{
					ClientTimeouts: 50, // Below threshold
				},
			},
		}

		Expect(fs.HasErrors()).To(BeFalse())
		Expect(fs.GetErrorReason()).To(ContainSubstring("client timeouts=50")) // GetErrorReason reports all non-zero errors
	})

	It("should handle filesystems without specific stats", func() {
		fs := cache.FilesystemStats{
			MountPoint: "/mnt/local",
			FSType:     "ext4",
			Device:     "/dev/sda1",
			Timestamp:  time.Now(),
		}

		Expect(fs.HasErrors()).To(BeFalse())
		Expect(fs.GetErrorReason()).To(Equal(""))
	})
})

var _ = Describe("NFSStats error detection", func() {
	It("should detect client timeout errors", func() {
		nfs := cache.NFSStats{
			Version: "4",
			Errors: &cache.NFSErrors{
				ClientTimeouts: 150, // Above threshold
			},
		}

		Expect(nfs.HasErrors()).To(BeTrue())
		Expect(nfs.GetErrorReason()).To(ContainSubstring("client timeouts=150"))
	})

	It("should detect retransmission errors", func() {
		nfs := cache.NFSStats{
			Version: "4",
			Errors: &cache.NFSErrors{
				RetransErrors: 1500, // Above threshold
			},
		}

		Expect(nfs.HasErrors()).To(BeTrue())
		Expect(nfs.GetErrorReason()).To(ContainSubstring("retrans errors=1500"))
	})

	It("should handle multiple error types", func() {
		nfs := cache.NFSStats{
			Version: "4",
			Errors: &cache.NFSErrors{
				ClientTimeouts: 150,
				ServerTimeouts: 25,
				RetransErrors:  1500,
			},
		}

		Expect(nfs.HasErrors()).To(BeTrue())
		Expect(nfs.GetErrorReason()).To(SatisfyAll(
			ContainSubstring("client timeouts=150"),
			ContainSubstring("server timeouts=25"),
			ContainSubstring("retrans errors=1500"),
		))
	})

	It("should return no errors for healthy NFS", func() {
		nfs := cache.NFSStats{
			Version: "4",
			Errors: &cache.NFSErrors{
				ClientTimeouts: 50,  // Below threshold
				RetransErrors:  500, // Below threshold
			},
		}

		Expect(nfs.HasErrors()).To(BeFalse())
		Expect(nfs.GetErrorReason()).To(ContainSubstring("client timeouts=50")) // GetErrorReason reports all non-zero errors
	})

	It("should handle nil errors", func() {
		nfs := cache.NFSStats{
			Version: "4",
			Errors:  nil,
		}

		Expect(nfs.HasErrors()).To(BeFalse())
		Expect(nfs.GetErrorReason()).To(Equal(""))
	})
})

var _ = Describe("CephFSStats error detection", func() {
	It("should detect hung session", func() {
		ceph := cache.CephFSStats{
			SessionState: "HUNG",
		}

		Expect(ceph.HasErrors()).To(BeTrue())
		Expect(ceph.GetErrorReason()).To(Equal("session hung"))
	})

	It("should return no errors for healthy CephFS", func() {
		ceph := cache.CephFSStats{
			SessionState: "ACTIVE",
		}

		Expect(ceph.HasErrors()).To(BeFalse())
		Expect(ceph.GetErrorReason()).To(Equal(""))
	})
})

var _ = Describe("FilesystemStats JSON marshaling", func() {
	It("should marshal filesystem stats with NFS data", func() {
		fs := cache.FilesystemStats{
			MountPoint: "/mnt/nfs",
			FSType:     "nfs",
			Device:     "server:/export",
			Timestamp:  time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC),
			NFS: &cache.NFSStats{
				Version: "4",
				Errors: &cache.NFSErrors{
					ClientTimeouts: 150,
				},
			},
		}

		data, err := json.Marshal(fs)
		Expect(err).ToNot(HaveOccurred())

		var result map[string]any
		err = json.Unmarshal(data, &result)
		Expect(err).ToNot(HaveOccurred())

		Expect(result).To(SatisfyAll(
			HaveKeyWithValue("mountPoint", Equal("/mnt/nfs")),
			HaveKeyWithValue("fsType", Equal("nfs")),
			HaveKeyWithValue("device", Equal("server:/export")),
			HaveKey("timestamp"),
			HaveKey("nfs"),
			HaveKeyWithValue("hasErrors", Equal(true)),
			HaveKeyWithValue("errorReason", ContainSubstring("NFS: client timeouts=150")),
		))
	})

	It("should marshal filesystem stats with CephFS data", func() {
		fs := cache.FilesystemStats{
			MountPoint: "/mnt/ceph",
			FSType:     "ceph",
			Device:     "cephfs",
			Timestamp:  time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC),
			CephFS: &cache.CephFSStats{
				SessionState: "HUNG",
			},
		}

		data, err := json.Marshal(fs)
		Expect(err).ToNot(HaveOccurred())

		var result map[string]any
		err = json.Unmarshal(data, &result)
		Expect(err).ToNot(HaveOccurred())

		Expect(result).To(SatisfyAll(
			HaveKey("cephFS"),
			HaveKeyWithValue("hasErrors", Equal(true)),
			HaveKeyWithValue("errorReason", Equal("CephFS: session hung")),
		))
	})

	It("should marshal filesystem stats without specific stats", func() {
		fs := cache.FilesystemStats{
			MountPoint: "/mnt/local",
			FSType:     "ext4",
			Device:     "/dev/sda1",
			Timestamp:  time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC),
		}

		data, err := json.Marshal(fs)
		Expect(err).ToNot(HaveOccurred())

		var result map[string]any
		err = json.Unmarshal(data, &result)
		Expect(err).ToNot(HaveOccurred())

		Expect(result).To(SatisfyAll(
			HaveKeyWithValue("hasErrors", Equal(false)),
			Not(HaveKey("errorReason")),
		))
	})
})
