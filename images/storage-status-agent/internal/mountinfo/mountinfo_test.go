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

// cspell:words fsys geesefs mpatha nsdelegate recursiveprot logbufs logbsize noquota namlen clientaddr

package mountinfo_test

import (
	"errors"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/cache"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/mountinfo"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/scanner"
)

const (
	drbdPodMount     = "/var/lib/kubelet/pods/0d6b5c1e-7a2f-4a8e-9a43-3f1c2b7e9d10/volumes/kubernetes.io~csi/pvc-2a7f1d3e-91b4-4c6e-8f0a-1b2c3d4e5f60/mount"
	roAfterErrMount  = "/var/lib/kubelet/pods/1e7c6d2f-8b3a-4b9f-8a54-4a2d3c8f0e21/volumes/kubernetes.io~csi/pvc-ro-after-error/mount"
	nfsPodMount      = "/var/lib/kubelet/pods/2f8d7e3a-9c4b-4ca0-9b65-5b3e4d9a1f32/volumes/kubernetes.io~csi/pvc-deb948ab-a318-4742-9e28-dbd2feff7ab5/mount"
	cephfsPodMount   = "/var/lib/kubelet/pods/3a9e8f4b-0d5c-4db1-8c76-6c4f5e0b2a43/volumes/kubernetes.io~csi/pvc-cephfs/mount"
	blockPublish     = "/var/lib/kubelet/plugins/kubernetes.io/csi/volumeDevices/publish/pvc-block-1/4b0f9a5c-1e6d-4ec2-9d87-7d5a6f1c3b54"
	intentionallyRO  = "/var/lib/kubelet/pods/5c1a0b6d-2f7e-4fd3-8e98-8e6b7a2d4c65/volumes/kubernetes.io~csi/pvc-intentionally-ro/mount"
	fusePodMount     = "/var/lib/kubelet/pods/6d2b1c7e-3a8f-4ae4-9fa9-9f7c8b3e5d76/volumes/kubernetes.io~csi/pvc-s3/mount"
	csiGlobalMount   = "/var/lib/kubelet/plugins/kubernetes.io/csi/replicated.csi.storage.deckhouse.io/5c1ad1e3f7c4/globalmount"
	escapedMountPath = "/mnt/with space\\and\nnewline"
)

func parseFixture() map[string]cache.MountPoint {
	data, err := os.ReadFile("testdata/mountinfo.txt")
	Expect(err).NotTo(HaveOccurred())
	mountPoints, err := mountinfo.Parse(strings.NewReader(string(data)), nil)
	Expect(err).NotTo(HaveOccurred())
	byPath := make(map[string]cache.MountPoint, len(mountPoints))
	for _, mp := range mountPoints {
		byPath[mp.MountPoint] = mp
	}
	Expect(byPath).To(HaveLen(len(mountPoints)), "fixture has no overmounted paths")
	return byPath
}

var _ = Describe("Parse", func() {
	It("parses every line of an agent container's mountinfo", func() {
		Expect(parseFixture()).To(HaveLen(18))
	})

	DescribeTable("converts a line to what mount(8) would list",
		func(mountPoint string, expected cache.MountPoint) {
			got, ok := parseFixture()[mountPoint]
			Expect(ok).To(BeTrue())
			Expect(got.MountID).To(BeNumerically(">", 0))
			got.MountID = 0
			Expect(got).To(Equal(expected))
		},
		Entry("container root on overlay", "/", cache.MountPoint{
			Device: "overlay", MountPoint: "/", FSType: "overlay",
			Options: []string{"rw", "relatime",
				"lowerdir=/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots/412/fs:/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots/411/fs",
				"upperdir=/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots/913/fs",
				"workdir=/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots/913/work"},
		}),
		Entry("identical per-mount and superblock options are not duplicated", "/proc", cache.MountPoint{
			Device: "proc", MountPoint: "/proc", FSType: "proc",
			Options: []string{"rw", "nosuid", "nodev", "noexec", "relatime"},
		}),
		Entry("read-only bind of a writable superblock is ro", "/sys/fs/cgroup", cache.MountPoint{
			Device: "cgroup2", MountPoint: "/sys/fs/cgroup", FSType: "cgroup2",
			Options: []string{"ro", "nosuid", "nodev", "noexec", "relatime", "nsdelegate", "memory_recursiveprot"},
		}),
		Entry("bind mount reports the source device, not the bound root", "/var/lib/kubelet", cache.MountPoint{
			Device: "/dev/sda1", MountPoint: "/var/lib/kubelet", FSType: "ext4",
			Options: []string{"rw", "relatime", "discard", "errors=remount-ro"},
		}),
		Entry("CSI volume mount on DRBD", drbdPodMount, cache.MountPoint{
			Device: "/dev/drbd1000", MountPoint: drbdPodMount, FSType: "ext4",
			Options: []string{"rw", "relatime"},
		}),
		Entry("CSI global mount", csiGlobalMount, cache.MountPoint{
			Device: "/dev/drbd1000", MountPoint: csiGlobalMount, FSType: "ext4",
			Options: []string{"rw", "relatime"},
		}),
		Entry("filesystem the kernel made read-only after an error, several optional fields", roAfterErrMount, cache.MountPoint{
			Device: "/dev/mapper/mpatha", MountPoint: roAfterErrMount, FSType: "ext4",
			Options: []string{"ro", "relatime", "stripe=256"},
		}),
		Entry("NFS volume", nfsPodMount, cache.MountPoint{
			Device: "nfs-server.nfs-server.svc.cluster.local:/pvc-deb948ab-a318-4742-9e28-dbd2feff7ab5", MountPoint: nfsPodMount, FSType: "nfs4",
			Options: []string{"rw", "relatime", "vers=4.2", "rsize=1048576", "wsize=1048576", "namlen=255", "hard", "proto=tcp",
				"timeo=600", "retrans=2", "sec=sys", "clientaddr=172.17.1.3", "local_lock=none", "addr=10.222.1.5"},
		}),
		Entry("CephFS volume", cephfsPodMount, cache.MountPoint{
			Device: "10.0.0.1:6789,10.0.0.2:6789:/volumes/csi/csi-vol-7b1e/9a0c", MountPoint: cephfsPodMount, FSType: "ceph",
			Options: []string{"rw", "relatime", "name=csi-cephfs-node", "secret=<hidden>", "acl", "mds_namespace=cephfs"},
		}),
		Entry("block volume published as a bind of a device node", blockPublish, cache.MountPoint{
			Device: "udev", MountPoint: blockPublish, FSType: "devtmpfs",
			Options: []string{"rw", "nosuid", "relatime", "size=4043920k", "nr_inodes=1010980", "mode=755", "inode64"},
		}),
		Entry("volume read-only from the start", intentionallyRO, cache.MountPoint{
			Device: "/dev/rbd0", MountPoint: intentionallyRO, FSType: "xfs",
			Options: []string{"ro", "relatime", "attr2", "inode64", "logbufs=8", "logbsize=32k", "noquota"},
		}),
		Entry("FUSE subtype", fusePodMount, cache.MountPoint{
			Device: "pvc-s3", MountPoint: fusePodMount, FSType: "fuse.geesefs",
			Options: []string{"rw", "nosuid", "nodev", "relatime", "user_id=0", "group_id=0", "default_permissions", "allow_other"},
		}),
		Entry("octal escapes in source and mount point", escapedMountPath, cache.MountPoint{
			Device: "/dev/disk/by-label/My Volume", MountPoint: escapedMountPath, FSType: "ext4",
			Options: []string{"rw", "relatime"},
		}),
		Entry("source shown as none", "/run/empty", cache.MountPoint{
			Device: "none", MountPoint: "/run/empty", FSType: "tmpfs",
			Options: []string{"rw"},
		}),
	)

	It("keeps the kernel mount ID of each line", func() {
		fixture := parseFixture()
		Expect(fixture[csiGlobalMount].MountID).To(Equal(1259))
		Expect(fixture[drbdPodMount].MountID).To(Equal(1260))
	})

	It("yields the pod mounts the scanner looks for", func() {
		var podMounts []string
		for _, mp := range parseFixture() {
			if pm, err := scanner.ConvertMountPointToPodMount(&mp); err == nil {
				podMounts = append(podMounts, pm.MountPoint.MountPoint)
			}
		}
		Expect(podMounts).To(ConsistOf(drbdPodMount, roAfterErrMount, nfsPodMount, cephfsPodMount, blockPublish, intentionallyRO, fusePodMount))
	})

	It("keeps writability visible to read-only detection", func() {
		mps := parseFixture()
		Expect(mps[drbdPodMount].HasWritableOption()).To(BeTrue())
		Expect(mps[roAfterErrMount].HasWritableOption()).To(BeFalse())
		Expect(mps[intentionallyRO].HasWritableOption()).To(BeFalse())
	})

	DescribeTable("merges per-mount and superblock options",
		func(vfs, super string, expected []string) {
			line := "36 35 98:0 / /mnt " + vfs + " - ext4 /dev/sdb " + super
			Expect(mountinfo.Parse(strings.NewReader(line), nil)).To(ConsistOf(
				cache.MountPoint{MountID: 36, Device: "/dev/sdb", MountPoint: "/mnt", FSType: "ext4", Options: expected}))
		},
		Entry("both rw", "rw,noatime", "rw,data=ordered", []string{"rw", "noatime", "data=ordered"}),
		Entry("per-mount ro", "ro,noatime", "rw,data=ordered", []string{"ro", "noatime", "data=ordered"}),
		Entry("superblock ro", "rw,noatime", "ro,data=ordered", []string{"ro", "noatime", "data=ordered"}),
		Entry("both ro", "ro", "ro", []string{"ro"}),
		Entry("identical", "rw,noatime", "rw,noatime", []string{"rw", "noatime"}),
		Entry("no mode on the superblock side", "rw,relatime", "errors=continue", []string{"rw", "relatime", "errors=continue"}),
	)

	It("returns nothing for empty input", func() {
		Expect(mountinfo.Parse(strings.NewReader(""), nil)).To(BeEmpty())
	})

	It("skips lines that do not follow the format", func() {
		input := strings.Join([]string{
			"22 1 0:21 / /proc rw - proc proc rw",
			"",
			"garbage",
			"23 1 0:22 / /sys rw shared:7 sysfs sysfs rw",
			"24 1 0:23 / rw - tmpfs tmpfs rw",
			"25 1 0:24 / /run rw - tmpfs",
			"26 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw",
			"x 1 8:1 / /bad-id rw - ext4 /dev/sda1 rw",
		}, "\n")
		mountPoints, err := mountinfo.Parse(strings.NewReader(input), nil)
		Expect(err).NotTo(HaveOccurred())
		paths := make([]string, 0, len(mountPoints))
		for _, mp := range mountPoints {
			paths = append(paths, mp.MountPoint)
		}
		Expect(paths).To(Equal([]string{"/proc", "/"}))
	})

	It("keeps backslashes that do not start an octal escape", func() {
		line := `36 35 98:0 / /mnt/a\b\12\0x rw - ext4 /dev/sdb rw`
		Expect(mountinfo.Parse(strings.NewReader(line), nil)).To(ConsistOf(
			HaveField("MountPoint", `/mnt/a\b\12\0x`)))
	})

	It("strips the suffix the kernel adds when the mount point was deleted", func() {
		line := `36 35 98:0 / /var/lib/kubelet/pods/u/volumes/x\040(deleted) rw - nfs4 srv:/x rw` + "\n" +
			`37 35 98:0 / /mnt/a\040b rw - ext4 /dev/sdb rw`
		Expect(mountinfo.Parse(strings.NewReader(line), nil)).To(ConsistOf(
			HaveField("MountPoint", "/var/lib/kubelet/pods/u/volumes/x"),
			HaveField("MountPoint", "/mnt/a b")))
	})

	It("passes every source through the resolver", func() {
		line := "26 1 8:1 / / rw - ext4 /dev/disk/by-id/wwn-0x1 rw\n27 1 0:5 / /proc rw - proc proc rw"
		resolve := func(source string) string { return "resolved:" + source }
		Expect(mountinfo.Parse(strings.NewReader(line), resolve)).To(ConsistOf(
			HaveField("Device", "resolved:/dev/disk/by-id/wwn-0x1"),
			HaveField("Device", "resolved:proc"),
		))
	})
})

var _ = Describe("Reader", func() {
	It("reads /proc/self/mountinfo", func() {
		builder := fake.NewBuilder("/")
		builder.WithFileAtPath("proc/self/mountinfo", fake.RWContentFromString(
			"26 1 8:1 / / rw - ext4 /dev/sda1 rw\n"))
		fsys, err := builder.Build()
		Expect(err).NotTo(HaveOccurred())

		Expect(mountinfo.NewReader(fsys, nil).GetMountPoints()).To(ConsistOf(cache.MountPoint{
			MountID: 26, Device: "/dev/sda1", MountPoint: "/", FSType: "ext4", Options: []string{"rw"},
		}))
	})

	It("fails when the mount table cannot be opened", func() {
		fsys, err := fake.NewBuilder("/").Build()
		Expect(err).NotTo(HaveOccurred())

		_, err = mountinfo.NewReader(fsys, nil).GetMountPoints()
		Expect(err).To(MatchError(ContainSubstring(mountinfo.Path)))
	})
})

var _ = Describe("CanonicalSource", func() {
	links := map[string]string{
		"/dev/disk/by-id/wwn-0x1":     "/dev/sdb",
		"/dev/mapper/mpatha":          "/dev/dm-3",
		"/dev/disk/by-id/dm-name-xyz": "/dev/dm-7",
		"/dev/dm-4":                   "/dev/dm-4",
		"/dev/sdc":                    "/dev/sdc",
	}
	dmNames := map[string]string{"dm-3": "mpatha", "dm-7": "xyz", "dm-4": "gone"}
	existing := map[string]bool{"/dev/mapper/mpatha": true, "/dev/mapper/xyz": true}

	evalSymlinks := func(p string) (string, error) {
		if r, ok := links[p]; ok {
			return r, nil
		}
		return "", errors.New("no such file")
	}
	dmName := func(dev string) (string, error) {
		if n, ok := dmNames[dev]; ok {
			return n, nil
		}
		return "", errors.New("not a dm device")
	}
	exists := func(p string) bool { return existing[p] }

	DescribeTable("resolves sources like mount(8)",
		func(source, expected string) {
			Expect(mountinfo.CanonicalSourceWith(source, evalSymlinks, dmName, exists)).To(Equal(expected))
		},
		Entry("plain device", "/dev/sdc", "/dev/sdc"),
		Entry("symlink to a disk", "/dev/disk/by-id/wwn-0x1", "/dev/sdb"),
		Entry("device-mapper name stays", "/dev/mapper/mpatha", "/dev/mapper/mpatha"),
		Entry("symlink to a dm node becomes the mapper name", "/dev/disk/by-id/dm-name-xyz", "/dev/mapper/xyz"),
		Entry("dm node without a mapper link stays", "/dev/dm-4", "/dev/dm-4"),
		Entry("unresolvable path stays", "/dev/missing", "/dev/missing"),
		Entry("network share is untouched", "server:/export", "server:/export"),
		Entry("pseudo filesystem is untouched", "udev", "udev"),
	)
})
