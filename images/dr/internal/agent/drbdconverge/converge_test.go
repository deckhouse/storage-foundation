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

package drbdconverge

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
)

const (
	attached = `[{"name":"sfr-v-x","node-id":1,"role":"Secondary","devices":[{"volume":0,"minor":5,"disk-state":"UpToDate"}],"connections":[]}]`
	diskless = `[{"name":"sfr-v-x","node-id":1,"role":"Secondary","devices":[{"volume":0,"minor":5,"disk-state":"Diskless","client":true}],"connections":[]}]`
)

const twoAttached = `[{"name":"sfr-v-x","node-id":1,"role":"Secondary","devices":[{"volume":1,"minor":7,"disk-state":"UpToDate"},{"volume":0,"minor":5,"disk-state":"UpToDate"}],"connections":[]}]`

type expectedCmd struct {
	name string
	args []string
	out  string
}

func setup(t *testing.T, cmds ...expectedCmd) *DRBD {
	t.Helper()
	tool := drbdutils.New()
	tool.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		t.Helper()
		if len(cmds) == 0 {
			t.Fatalf("unexpected command %s %v", name, args)
		}
		c := cmds[0]
		cmds = cmds[1:]
		if name != c.name || !slices.Equal(args, c.args) {
			t.Fatalf("command %s %v, want %s %v", name, args, c.name, c.args)
		}
		return []byte(c.out), nil
	}
	t.Cleanup(func() {
		if len(cmds) > 0 {
			t.Errorf("%d expected commands not run, next %s %v", len(cmds), cmds[0].name, cmds[0].args)
		}
	})
	return &DRBD{Tool: tool}
}

func cmd(name string, out string, args ...string) expectedCmd {
	return expectedCmd{name: name, args: args, out: out}
}

func remote(down bool) Resource {
	return Resource{
		Name:    "sfr-v-x",
		NodeID:  1,
		Volumes: []Volume{{}},
		Peers: []Peer{{
			NodeID: 31, Local: netip.MustParseAddrPort("10.0.0.2:8000"), Remote: netip.MustParseAddrPort("10.1.0.5:8001"),
			SharedSecret: "s", DenyRemoteRead: true, Down: down,
		}},
	}
}

func TestNewRemotePeerIsCreatedDown(t *testing.T) {
	dr := setup(t,
		cmd("drbdsetup", attached, "status", "--json", "sfr-v-x"),
		cmd("drbdsetup", `[{"resource":"sfr-v-x","connections":[]}]`, "show", "--json", "--show-defaults", "sfr-v-x"),
		cmd("drbdsetup", "", "new-peer", "sfr-v-x", "31", "--_name=n31", "--protocol", "A",
			"--shared-secret", "s", "--cram-hmac-alg", "sha256", "--verify-alg", "crc32c", "--csums-alg", "crc32c", "--allow-remote-read=no",
			"--after-sb-0pri=disconnect", "--after-sb-1pri=disconnect", "--after-sb-2pri=disconnect"),
		cmd("drbdsetup", "", "new-path", "sfr-v-x", "31", "ipv4:10.0.0.2:8000", "ipv4:10.1.0.5:8001"),
	)
	if err := dr.Converge(t.Context(), remote(true)); err != nil {
		t.Fatal(err)
	}
}

func TestConnectedRemotePeerGoesDown(t *testing.T) {
	dr := setup(t,
		cmd("drbdsetup", attached, "status", "--json", "sfr-v-x"),
		cmd("drbdsetup", `[{"resource":"sfr-v-x","connections":[{"_peer_node_id":31,"_cstate":"Connected",
			"paths":[{"this_host":{"address":"10.0.0.2","port":8000},"remote_host":{"address":"10.1.0.5","port":8001}}]}]}]`,
			"show", "--json", "--show-defaults", "sfr-v-x"),
		cmd("drbdsetup", "", "disconnect", "sfr-v-x", "31"),
	)
	if err := dr.Converge(t.Context(), remote(true)); err != nil {
		t.Fatal(err)
	}
}

func TestStandAloneRemotePeerReconnects(t *testing.T) {
	dr := setup(t,
		cmd("drbdsetup", attached, "status", "--json", "sfr-v-x"),
		cmd("drbdsetup", `[{"resource":"sfr-v-x","connections":[{"_peer_node_id":31,"_cstate":"StandAlone",
			"paths":[{"this_host":{"address":"10.0.0.2","port":8000},"remote_host":{"address":"10.1.0.5","port":8001}}]}]}]`,
			"show", "--json", "--show-defaults", "sfr-v-x"),
		cmd("drbdsetup", "", "connect", "sfr-v-x", "31"),
	)
	if err := dr.Converge(t.Context(), remote(false)); err != nil {
		t.Fatal(err)
	}
}

func TestPeerAtANewAddressKeepsItsBitmap(t *testing.T) {
	dr := setup(t,
		cmd("drbdsetup", attached, "status", "--json", "sfr-v-x"),
		cmd("drbdsetup", `[{"resource":"sfr-v-x","connections":[{"_peer_node_id":31,"_cstate":"Connecting",
			"paths":[{"this_host":{"address":"10.0.0.2","port":8000},"remote_host":{"address":"10.1.0.9","port":8001}}]}]}]`,
			"show", "--json", "--show-defaults", "sfr-v-x"),
		cmd("drbdsetup", "", "disconnect", "sfr-v-x", "31"),
		cmd("drbdsetup", "", "del-path", "sfr-v-x", "31", "ipv4:10.0.0.2:8000", "ipv4:10.1.0.9:8001"),
		cmd("drbdsetup", "", "new-path", "sfr-v-x", "31", "ipv4:10.0.0.2:8000", "ipv4:10.1.0.5:8001"),
		cmd("drbdsetup", "", "connect", "sfr-v-x", "31"),
	)
	if err := dr.Converge(t.Context(), remote(false)); err != nil {
		t.Fatal(err)
	}
}

func TestMinorsFollowTheVolumeNumbers(t *testing.T) {
	dr := setup(t,
		cmd("drbdsetup", twoAttached, "status", "--json", "sfr-v-x"),
		cmd("drbdsetup", `[{"resource":"sfr-v-x","connections":[{"_peer_node_id":31,"_cstate":"Connected",
			"paths":[{"this_host":{"address":"10.0.0.2","port":8000},"remote_host":{"address":"10.1.0.5","port":8001}}]}]}]`,
			"show", "--json", "--show-defaults", "sfr-v-x"),
	)
	r := remote(false)
	r.Volumes = []Volume{{}, {}}
	if err := dr.Converge(t.Context(), r); err != nil {
		t.Fatal(err)
	}
}

func TestEveryVolumeOfANewPeerGetsItsResyncFloor(t *testing.T) {
	dr := setup(t,
		cmd("drbdsetup", twoAttached, "status", "--json", "sfr-v-x"),
		cmd("drbdsetup", `[{"resource":"sfr-v-x","connections":[]}]`, "show", "--json", "--show-defaults", "sfr-v-x"),
		cmd("drbdsetup", "", "new-peer", "sfr-v-x", "31", "--_name=n31", "--protocol", "A",
			"--shared-secret", "s", "--cram-hmac-alg", "sha256", "--verify-alg", "crc32c", "--csums-alg", "crc32c", "--allow-remote-read=no",
			"--after-sb-0pri=disconnect", "--after-sb-1pri=disconnect", "--after-sb-2pri=disconnect"),
		cmd("drbdsetup", "", "new-path", "sfr-v-x", "31", "ipv4:10.0.0.2:8000", "ipv4:10.1.0.5:8001"),
		cmd("drbdsetup", "", "peer-device-options", "sfr-v-x", "31", "0", "--c-min-rate=100M"),
		cmd("drbdsetup", "", "peer-device-options", "sfr-v-x", "31", "1", "--c-min-rate=100M"),
		cmd("drbdsetup", "", "connect", "sfr-v-x", "31"),
	)
	r := remote(false)
	r.Volumes = []Volume{{}, {}}
	r.Peers[0].CMinRate = "100M"
	if err := dr.Converge(t.Context(), r); err != nil {
		t.Fatal(err)
	}
}

func TestADiskKeptAwayIsNotAttached(t *testing.T) {
	dr := setup(t,
		cmd("drbdsetup", diskless, "status", "--json", "sfr-v-x"),
		cmd("drbdsetup", `[{"resource":"sfr-v-x","connections":[{"_peer_node_id":31,"_cstate":"Connected",
			"paths":[{"this_host":{"address":"10.0.0.2","port":8000},"remote_host":{"address":"10.1.0.5","port":8001}}]}]}]`,
			"show", "--json", "--show-defaults", "sfr-v-x"),
	)
	r := remote(false)
	r.Volumes = []Volume{{Disk: Disk{Data: "/dev/data", Meta: "/dev/meta"}, KeepDiskless: true}}
	if err := dr.Converge(t.Context(), r); err != nil {
		t.Fatal(err)
	}
}

func TestKeptPeerStaysWithItsBitmap(t *testing.T) {
	dr := setup(t,
		cmd("drbdsetup", attached, "status", "--json", "sfr-v-x"),
		cmd("drbdsetup", `[{"resource":"sfr-v-x","connections":[{"_peer_node_id":31,"_cstate":"Connecting",
			"paths":[{"this_host":{"address":"10.0.0.2","port":8000},"remote_host":{"address":"10.1.0.9","port":8001}}]}]}]`,
			"show", "--json", "--show-defaults", "sfr-v-x"),
	)
	r := remote(false)
	r.Peers = []Peer{{NodeID: 31, Keep: true}}
	if err := dr.Converge(t.Context(), r); err != nil {
		t.Fatal(err)
	}
}
