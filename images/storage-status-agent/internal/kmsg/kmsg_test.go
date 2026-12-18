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

package kmsg_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/sds-common-lib/fs"
	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/kmsg"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

var _ = Describe("StartKernelMessageStream device extraction", func() {
	var (
		mockLogger  logger.Logger
		fakeFS      fs.OS
		kmsgContent string
		messageChan <-chan kmsg.KernelMessage
		msg         kmsg.KernelMessage
	)

	BeforeEach(func() {
		mockLogger = logger.NewLoggerWrap(GinkgoLogr)
	})

	JustBeforeEach(func(ctx SpecContext) {
		builder := fake.NewBuilder("/")
		if kmsgContent != "" {
			builder.WithFileAtPath("proc/kmsg", fake.RWContentFromString(kmsgContent))
		}
		var err error
		fakeFS, err = builder.Build()
		Expect(err).NotTo(HaveOccurred())

		messageChan = kmsg.StartKernelMessageStream(ctx, mockLogger, fakeFS)
		Eventually(messageChan).Should(Receive(&msg))
	})

	When("extracting device from kernel messages via stream", func() {
		When("device path has /dev/ prefix", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] sda: I/O error, dev /dev/sda, sector 12345"
			})

			It("should extract device path with /dev/ prefix", func() {
				Expect(msg.Device).To(Equal("/dev/sda"))
				Expect(msg.Message).To(Equal(kmsgContent))
			})
		})

		When("device path has /dev/ prefix for dm devices", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] dm-0: I/O error, dev /dev/dm-0, sector 12345"
			})

			It("should extract device path with /dev/ prefix for dm devices", func() {
				Expect(msg.Device).To(Equal("/dev/dm-0"))
			})
		})

		When("device path has /dev/ prefix for nvme devices", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] nvme0n1: I/O error, dev /dev/nvme0n1, sector 12345"
			})

			It("should extract device path with /dev/ prefix for nvme devices", func() {
				Expect(msg.Device).To(Equal("/dev/nvme0n1"))
			})
		})

		When("device name without /dev/ prefix", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] sda: I/O error, sector 12345"
			})

			It("should extract device name without /dev/ prefix and add it", func() {
				Expect(msg.Device).To(Equal("/dev/sda"))
			})
		})

		When("dm device name without /dev/ prefix", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] dm-0: I/O error, sector 12345"
			})

			It("should extract device name for dm devices without /dev/ prefix", func() {
				Expect(msg.Device).To(Equal("/dev/dm-0"))
			})
		})

		When("nvme device name without /dev/ prefix", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] nvme0n1: I/O error, sector 12345"
			})

			It("should extract device name for nvme devices without /dev/ prefix", func() {
				Expect(msg.Device).To(Equal("/dev/nvme0n1"))
			})
		})

		When("device name with partition number", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] sda1: I/O error, sector 12345"
			})

			It("should extract device name with partition number", func() {
				Expect(msg.Device).To(Equal("/dev/sda1"))
			})
		})

		When("rbd device name without /dev/ prefix", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] rbd: rbd0: capacity 10737418240 features 0x3d"
			})

			It("should extract the rbd device name", func() {
				Expect(msg.Device).To(Equal("/dev/rbd0"))
			})
		})

		When("a Ceph OSD goes down", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] libceph: osd4 down"
			})

			It("has no device to correlate but is flagged relevant", func() {
				Expect(msg.Device).To(BeEmpty())
				Expect(msg.Relevant).To(BeTrue())
			})
		})

		When("a CephFS MDS session goes stale", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] ceph: mds0 caps stale"
			})

			It("has no device to correlate but is flagged relevant", func() {
				Expect(msg.Device).To(BeEmpty())
				Expect(msg.Relevant).To(BeTrue())
			})
		})

		When("no device is found in message", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] Some other kernel message without device"
			})

			It("should return empty device when no device is found", func() {
				Expect(msg.Device).To(BeEmpty())
				Expect(msg.Message).To(Equal(kmsgContent))
			})
		})

		When("message has multiple device references", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] sda: I/O error, dev /dev/sda, trying /dev/sdb"
			})

			It("should handle messages with multiple device references", func() {
				// Should return the first match
				Expect(msg.Device).To(Equal("/dev/sda"))
			})
		})

		When("message has complex device paths", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] device /dev/disk/by-id/wwn-0x5000c50012345678 found"
			})

			It("should handle complex device paths", func() {
				Expect(msg.Device).To(Equal("/dev/disk/by-id/wwn-0x5000c50012345678"))
			})
		})

		When("device name in different context", func() {
			BeforeEach(func() {
				kmsgContent = "kernel: [12345.678] Buffer I/O error on device sda, logical block 12345"
			})

			It("should handle device names in different contexts", func() {
				Expect(msg.Device).To(Equal("/dev/sda"))
			})
		})

		When("message has empty lines", func() {
			BeforeEach(func() {
				kmsgContent = "\nkernel: [12345.678] sda: I/O error, sector 12345\n"
			})

			It("should skip empty lines", func() {
				Expect(msg.Device).To(Equal("/dev/sda"))
				Expect(msg.Message).To(Equal("kernel: [12345.678] sda: I/O error, sector 12345"))
			})
		})
	})
})

var _ = Describe("StartKernelMessageStream", func() {
	var (
		mockLogger logger.Logger
		fakeFS     fs.OS
	)

	BeforeEach(func() {
		mockLogger = logger.NewLoggerWrap(GinkgoLogr)
		var err error
		fakeFS, err = fake.NewBuilder("/").Build()
		Expect(err).NotTo(HaveOccurred())
	})

	When("with basic fakeFS setup", func() {
		BeforeEach(func() {
			var err error
			fakeFS, err = fake.NewBuilder("/").
				WithFileAtPath("proc/kmsg", fake.RWContentFromString("kernel: [12345.678] sda: I/O error, sector 12345")).
				Build()
			Expect(err).NotTo(HaveOccurred())
		})

		It("should handle context cancellation gracefully", func(ctx context.Context) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()

			messageChan := kmsg.StartKernelMessageStream(ctx, mockLogger, fakeFS)

			// Cancel immediately
			cancel()

			// Channel should eventually be closed after cancellation
			Eventually(messageChan).Should(BeClosed())
		})

		It("should return a channel", func(ctx context.Context) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()

			messageChan := kmsg.StartKernelMessageStream(ctx, mockLogger, fakeFS)
			Expect(messageChan).NotTo(BeNil())

			// Clean up - cancel and verify channel eventually closes
			cancel()
			Eventually(messageChan).Should(BeClosed())
		})

	})

	When("with /proc/kmsg not available", func() {
		It("should handle /proc/kmsg not being available", func(ctx SpecContext) {
			messageChan := kmsg.StartKernelMessageStream(ctx, mockLogger, fakeFS)

			// Since fakeFS doesn't have /proc/kmsg, channel should be closed quickly
			Eventually(messageChan).Should(BeClosed())
		})
	})
})
