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

package fsstats_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"

	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/fsstats"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

var _ = Describe("ParseMountstats", func() {
	var mockLogger logger.Logger

	BeforeEach(func() {
		mockLogger = logger.NewLoggerWrap(GinkgoLogr)
	})

	// cspell:ignore CLIENTID DELEGRETURN GETACL GETATTR GETDEVICEINFO GETDEVICELIST GETXATTR LAYOUTCOMMIT LAYOUTERROR LAYOUTGET LAYOUTRETURN LAYOUTSTATS LISTXATTRS LOCKOWNER LOCKT LOCKU LOOKUPP Mult NOATTR PNFS REMOVEXATTR SECINFO SETACL SETATTR SETCLIENTID SETXATTR STATEID acdirmax acdirmin acregmax acregmin clientaddr dtsize namlen nfsv pseudoflavor statvers timeo wsize wtmult
	When("parsing real NFS mountstats output", func() {
		It("should parse all fields from the exact mountstats output", func() {
			// Real output from /proc/self/mountstats for NFS
			mountstatsContent := `device nfs-server.nfs-server.svc.cluster.local:/pvc-deb948ab-a318-4742-9e28-dbd2feff7ab5 mounted on /var/lib/kubelet/pods/0c1121df-8356-458e-bd37-0071a0a96407/volumes/kubernetes.io~csi/pvc-deb948ab-a318-4742-9e28-dbd2feff7ab5/mount with fstype nfs4 statvers=1.1
	opts:	rw,vers=4.1,rsize=1048576,wsize=1048576,namlen=255,acregmin=3,acregmax=60,acdirmin=30,acdirmax=60,hard,proto=tcp,timeo=60,retrans=3,sec=sys,clientaddr=94.26.248.233,local_lock=none
	age:	360
	impl_id:	name='',domain='',date='0,0'
	caps:	caps=0xc003c03f,wtmult=512,dtsize=1048576,bsize=0,namlen=255
	nfsv4:	bm0=0xfdffbfff,bm1=0x40f9be3e,bm2=0x803,acl=0x3,sessions,pnfs=not configured,lease_time=90,lease_expired=0
	sec:	flavor=1,pseudoflavor=1
	events:	1 0 0 0 0 1 2 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 ` + `
	bytes:	0 0 0 0 0 0 0 0 ` + `
	RPC iostats version: 1.1  p/v: 100003/4 (nfs)
	xprt:	tcp 0 0 2 0 54 24 24 0 24 0 2 0 0
	per-op statistics
	        NULL: 1 1 0 44 24 0 0 0 0
	        READ: 0 0 0 0 0 0 0 0 0
	       WRITE: 0 0 0 0 0 0 0 0 0
	      COMMIT: 0 0 0 0 0 0 0 0 0
	        OPEN: 0 0 0 0 0 0 0 0 0
	OPEN_CONFIRM: 0 0 0 0 0 0 0 0 0
	 OPEN_NOATTR: 0 0 0 0 0 0 0 0 0
	OPEN_DOWNGRADE: 0 0 0 0 0 0 0 0 0
	       CLOSE: 0 0 0 0 0 0 0 0 0
	     SETATTR: 0 0 0 0 0 0 0 0 0
	      FSINFO: 2 2 0 424 328 0 0 0 0
	       RENEW: 0 0 0 0 0 0 0 0 0
	 SETCLIENTID: 0 0 0 0 0 0 0 0 0
	SETCLIENTID_CONFIRM: 0 0 0 0 0 0 0 0 0
	        LOCK: 0 0 0 0 0 0 0 0 0
	       LOCKT: 0 0 0 0 0 0 0 0 0
	       LOCKU: 0 0 0 0 0 0 0 0 0
	      ACCESS: 1 1 0 216 168 0 0 0 0
	     GETATTR: 2 2 0 424 480 0 0 0 0
	      LOOKUP: 1 1 0 260 276 0 0 0 0
	 LOOKUP_ROOT: 1 1 0 200 260 0 0 0 0
	      REMOVE: 0 0 0 0 0 0 0 0 0
	      RENAME: 0 0 0 0 0 0 0 0 0
	        LINK: 0 0 0 0 0 0 0 0 0
	     SYMLINK: 0 0 0 0 0 0 0 0 0
	      CREATE: 0 0 0 0 0 0 0 0 0
	    PATHCONF: 1 1 0 204 116 0 0 0 0
	      STATFS: 1 1 0 216 160 0 0 0 0
	    READLINK: 0 0 0 0 0 0 0 0 0
	     READDIR: 0 0 0 0 0 0 0 0 0
	 SERVER_CAPS: 3 3 0 636 480 0 0 0 0
	 DELEGRETURN: 0 0 0 0 0 0 0 0 0
	      GETACL: 0 0 0 0 0 0 0 0 0
	      SETACL: 0 0 0 0 0 0 0 0 0
	FS_LOCATIONS: 1 1 0 160 132 0 0 0 0
	RELEASE_LOCKOWNER: 0 0 0 0 0 0 0 0 0
	     SECINFO: 0 0 0 0 0 0 0 0 0
	FSID_PRESENT: 0 0 0 0 0 0 0 0 0
	 EXCHANGE_ID: 2 2 0 536 280 0 1 1 0
	CREATE_SESSION: 1 1 0 224 124 0 0 0 0
	DESTROY_SESSION: 0 0 0 0 0 0 0 0 0
	    SEQUENCE: 5 5 0 660 400 0 1 1 0
	GET_LEASE_TIME: 0 0 0 0 0 0 0 0 0
	RECLAIM_COMPLETE: 1 1 0 140 88 0 0 0 0
	   LAYOUTGET: 0 0 0 0 0 0 0 0 0
	GETDEVICEINFO: 0 0 0 0 0 0 0 0 0
	LAYOUTCOMMIT: 0 0 0 0 0 0 0 0 0
	LAYOUTRETURN: 0 0 0 0 0 0 0 0 0
	SECINFO_NO_NAME: 1 1 0 188 104 0 0 0 0
	TEST_STATEID: 0 0 0 0 0 0 0 0 0
	FREE_STATEID: 0 0 0 0 0 0 0 0 0
	GETDEVICELIST: 0 0 0 0 0 0 0 0 0
	BIND_CONN_TO_SESSION: 0 0 0 0 0 0 0 0 0
	DESTROY_CLIENTID: 0 0 0 0 0 0 0 0 0
	        SEEK: 0 0 0 0 0 0 0 0 0
	    ALLOCATE: 0 0 0 0 0 0 0 0 0
	  DEALLOCATE: 0 0 0 0 0 0 0 0 0
	 LAYOUTSTATS: 0 0 0 0 0 0 0 0 0
	       CLONE: 0 0 0 0 0 0 0 0 0
	        COPY: 0 0 0 0 0 0 0 0 0
	OFFLOAD_CANCEL: 0 0 0 0 0 0 0 0 0
	     LOOKUPP: 0 0 0 0 0 0 0 0 0
	 LAYOUTERROR: 0 0 0 0 0 0 0 0 0
	 COPY_NOTIFY: 0 0 0 0 0 0 0 0 0
	    GETXATTR: 0 0 0 0 0 0 0 0 0
	    SETXATTR: 0 0 0 0 0 0 0 0 0
	  LISTXATTRS: 0 0 0 0 0 0 0 0 0
	 REMOVEXATTR: 0 0 0 0 0 0 0 0 0
	   READ_PLUS: 0 0 0 0 0 0 0 0 0
`

			mountPoint := "/var/lib/kubelet/pods/0c1121df-8356-458e-bd37-0071a0a96407/volumes/kubernetes.io~csi/pvc-deb948ab-a318-4742-9e28-dbd2feff7ab5/mount"
			device := "nfs-server.nfs-server.svc.cluster.local:/pvc-deb948ab-a318-4742-9e28-dbd2feff7ab5"

			// Create fake filesystem
			builder := fake.NewBuilder("/")
			builder.WithFileAtPath("proc/self/mountstats", fake.RWContentFromString(mountstatsContent))
			fakeFS, err := builder.Build()
			Expect(err).NotTo(HaveOccurred())

			// Parse mountstats
			Expect(fsstats.ParseMountstats(mockLogger, fakeFS)).To(MatchAllKeys(Keys{
				mountPoint: PointTo(MatchFields(IgnoreExtras, Fields{
					"MountPoint": Equal(mountPoint),
					"FSType":     Equal("nfs4"),
					"Device":     Equal(device),
					"NFS": PointTo(MatchFields(IgnoreExtras, Fields{
						"Version":  Equal("nfs4"),
						"Server":   Equal("nfs-server.nfs-server.svc.cluster.local"),
						"Export":   Equal("/pvc-deb948ab-a318-4742-9e28-dbd2feff7ab5"),
						"Protocol": Equal("tcp"),
						"Age":      Equal(int64(360)),
						"MountOptions": SatisfyAll(
							Not(BeNil()),
							HaveKeyWithValue("rw", Equal("true")),
							HaveKeyWithValue("vers", Equal("4.1")),
							HaveKeyWithValue("rsize", Equal("1048576")),
							HaveKeyWithValue("wsize", Equal("1048576")),
							HaveKeyWithValue("proto", Equal("tcp")),
							HaveKeyWithValue("hard", Equal("true")),
						),
						"ImplID": PointTo(MatchFields(IgnoreExtras, Fields{
							"Name":   Equal(""),
							"Domain": Equal(""),
							"Date":   Equal("0,0"),
						})),
						"Caps": PointTo(MatchFields(IgnoreExtras, Fields{
							"Caps":    Equal("0xc003c03f"),
							"WtMult":  Equal(uint64(512)),
							"DtSize":  Equal(uint64(1048576)),
							"BSize":   Equal(uint64(0)),
							"NameLen": Equal(uint64(255)),
						})),
						"NFSv4": PointTo(MatchFields(IgnoreExtras, Fields{
							"Bm0":          Equal("0xfdffbfff"),
							"Bm1":          Equal("0x40f9be3e"),
							"Bm2":          Equal("0x803"),
							"ACL":          Equal("0x3"),
							"Sessions":     BeTrue(),
							"PNFS":         Equal("not configured"),
							"LeaseTime":    Equal(uint64(90)),
							"LeaseExpired": Equal(uint64(0)),
						})),
						"Security": PointTo(MatchFields(IgnoreExtras, Fields{
							"Flavor":       Equal(uint64(1)),
							"PseudoFlavor": Equal(uint64(1)),
						})),
						"Events": SatisfyAll(
							Not(BeNil()),
							HaveLen(27),
							MatchElementsWithIndex(IndexIdentity, IgnoreExtras, Elements{
								"0": Equal(uint64(1)),
								"5": Equal(uint64(1)),
								"6": Equal(uint64(2)),
							}),
						),
						"Bytes": SatisfyAll(
							Not(BeNil()),
							HaveLen(8),
							MatchElementsWithIndex(IndexIdentity, IgnoreExtras, Elements{
								"0": Equal(uint64(0)),
								"1": Equal(uint64(0)),
								"2": Equal(uint64(0)),
								"3": Equal(uint64(0)),
								"4": Equal(uint64(0)),
								"5": Equal(uint64(0)),
								"6": Equal(uint64(0)),
								"7": Equal(uint64(0)),
							}),
						),
						"RPCVersion":    Equal("1.1"),
						"RPCProgram":    Equal(uint32(100003)),
						"RPCVersionNum": Equal(uint32(4)),
						"Xprt": PointTo(MatchFields(IgnoreExtras, Fields{
							"Protocol":          Equal("tcp"),
							"Sends":             Equal(uint64(0)),
							"Receives":          Equal(uint64(0)),
							"BadTransactionIDs": Equal(uint64(2)),
							"ImpliedConnects":   Equal(uint64(0)),
							"CongestionWindow":  Equal(uint64(54)),
							"Retransmissions":   Equal(uint64(24)),
							"BindConnect":       Equal(uint64(24)),
							"BacklogRequests":   Equal(uint64(0)),
							"RTT":               Equal(uint64(24)),
							"Execute":           Equal(uint64(0)),
						})),
						"Operations": SatisfyAll(
							Not(BeNil()),
							HaveLen(69),
							HaveKeyWithValue("NULL", PointTo(MatchFields(IgnoreExtras, Fields{
								"Name":          Equal("NULL"),
								"Ops":           Equal(uint64(1)),
								"Errors":        Equal(uint64(1)),
								"Retries":       Equal(uint64(0)),
								"Transmissions": Equal(uint64(44)),
								"BytesRead":     Equal(uint64(24)),
								"BytesWritten":  Equal(uint64(0)),
								"RTT":           Equal(uint64(0)),
								"Execute":       Equal(uint64(0)),
							}))),
							HaveKeyWithValue("ACCESS", PointTo(MatchFields(IgnoreExtras, Fields{
								"Ops":           Equal(uint64(1)),
								"Errors":        Equal(uint64(1)),
								"Transmissions": Equal(uint64(216)),
								"BytesRead":     Equal(uint64(168)),
							}))),
							HaveKeyWithValue("FSINFO", PointTo(MatchFields(IgnoreExtras, Fields{
								"Ops":           Equal(uint64(2)),
								"Errors":        Equal(uint64(2)),
								"Transmissions": Equal(uint64(424)),
								"BytesRead":     Equal(uint64(328)),
							}))),
							HaveKeyWithValue("EXCHANGE_ID", PointTo(MatchFields(IgnoreExtras, Fields{
								"Ops":     Equal(uint64(2)),
								"Errors":  Equal(uint64(2)),
								"RTT":     Equal(uint64(1)),
								"Execute": Equal(uint64(1)),
							}))),
							HaveKeyWithValue("SEQUENCE", PointTo(MatchFields(IgnoreExtras, Fields{
								"Ops":           Equal(uint64(5)),
								"Errors":        Equal(uint64(5)),
								"Transmissions": Equal(uint64(660)),
								"BytesRead":     Equal(uint64(400)),
							}))),
						),
					})),
				},
				))}), "Check all NFS stats")
		})
	})
})
