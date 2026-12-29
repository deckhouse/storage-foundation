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

package drbdutils_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/host/drbdutils"
)

type expectedCmd struct {
	Name         string
	Args         []string
	ResultOutput []byte
	ResultErr    error
}

type exitError struct{ Code int }

func (e exitError) Error() string { return "exit status " + strconv.Itoa(e.Code) }
func (e exitError) ExitCode() int { return e.Code }

func expectCommands(t *testing.T, tool *drbdutils.Tool, cmds ...*expectedCmd) {
	t.Helper()
	tool.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		t.Helper()
		if len(cmds) == 0 {
			t.Fatalf("unexpected command %s %v", name, args)
		}
		c := cmds[0]
		cmds = cmds[1:]
		if name != c.Name || !slices.Equal(args, c.Args) {
			t.Fatalf("command %s %v, want %s %v", name, args, c.Name, c.Args)
		}
		return c.ResultOutput, c.ResultErr
	}
	t.Cleanup(func() {
		if len(cmds) > 0 {
			t.Errorf("%d expected commands not run, next %s %v", len(cmds), cmds[0].Name, cmds[0].Args)
		}
	})
}

func TestExecuteDisconnectKnownError(t *testing.T) {
	tool := drbdutils.New()
	expectCommands(t, tool, &expectedCmd{
		Name:         drbdutils.DRBDSetupCommand,
		Args:         drbdutils.DisconnectArgs("res", 1),
		ResultOutput: []byte("Failure: (158) Unknown resource\n"),
		ResultErr:    exitError{Code: 10},
	})

	err := tool.ExecuteDisconnect(t.Context(), "res", 1)
	if !errors.Is(err, drbdutils.ErrDisconnectResourceNotFound) {
		t.Fatalf("ExecuteDisconnect() error = %v, want ErrDisconnectResourceNotFound", err)
	}
}

func TestExecuteStatusNotFoundHandling(t *testing.T) {
	t.Run("no such resource", func(t *testing.T) {
		tool := drbdutils.New()
		expectCommands(t, tool, &expectedCmd{
			Name:         drbdutils.DRBDSetupCommand,
			Args:         drbdutils.StatusArgs("res"),
			ResultOutput: []byte("res: No such resource\n"),
			ResultErr:    exitError{Code: 10},
		})

		result, err := tool.ExecuteStatus(t.Context(), "res")
		if err != nil {
			t.Fatalf("ExecuteStatus() unexpected error: %v", err)
		}
		if len(result) != 0 {
			t.Fatalf("ExecuteStatus() len = %d, want 0", len(result))
		}
	})

	t.Run("other exit-10 error", func(t *testing.T) {
		tool := drbdutils.New()
		expectCommands(t, tool, &expectedCmd{
			Name:         drbdutils.DRBDSetupCommand,
			Args:         drbdutils.StatusArgs("res"),
			ResultOutput: []byte("Failure: (129) Interrupted by Signal\n"),
			ResultErr:    exitError{Code: 10},
		})

		_, err := tool.ExecuteStatus(t.Context(), "res")
		if err == nil {
			t.Fatal("ExecuteStatus() error = nil, want non-nil")
		}
	})
}

func TestExecuteNewMinor(t *testing.T) {
	setupSysfs := func(t *testing.T, blockMinors ...string) (tool *drbdutils.Tool, sysBlock, sysBDI string) {
		t.Helper()
		sysBlock, sysBDI = t.TempDir(), t.TempDir()
		for _, m := range blockMinors {
			if err := os.Mkdir(sysBlock+"/drbd"+m, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		tool = drbdutils.New()
		tool.SysBlockPath, tool.SysBDIPath = sysBlock, sysBDI
		return tool, sysBlock, sysBDI
	}

	newMinorOK := func(resource string, minor, volume uint) *expectedCmd {
		return &expectedCmd{
			Name: drbdutils.DRBDSetupCommand,
			Args: drbdutils.NewMinorArgs(resource, minor, volume),
		}
	}

	newMinorVolumeExists := func(resource string, minor, volume uint) *expectedCmd {
		return &expectedCmd{
			Name:         drbdutils.DRBDSetupCommand,
			Args:         drbdutils.NewMinorArgs(resource, minor, volume),
			ResultOutput: []byte("res: Failure: (161) Minor or volume exists already (delete it first)\n"),
			ResultErr:    exitError{Code: 10},
		}
	}

	t.Run("auto minor allocates past the highest used", func(t *testing.T) {
		tool, sysBlock, _ := setupSysfs(t, "50000", "50005")

		expectCommands(t, tool, newMinorOK("res", 50006, 0), newMinorOK("res", 50007, 0))

		minor, err := tool.ExecuteNewAutoMinor(t.Context(), "res", 0)
		if err != nil || minor != 50006 {
			t.Fatalf("ExecuteNewAutoMinor() = (%d, %v), want (50006, nil)", minor, err)
		}

		if err := os.Mkdir(sysBlock+"/drbd50006", 0o755); err != nil {
			t.Fatal(err)
		}

		minor, err = tool.ExecuteNewAutoMinor(t.Context(), "res", 0)
		if err != nil || minor != 50007 {
			t.Fatalf("ExecuteNewAutoMinor() = (%d, %v), want (50007, nil)", minor, err)
		}
	})

	t.Run("auto minor starts at the bottom of its range", func(t *testing.T) {
		tool, _, _ := setupSysfs(t)

		expectCommands(t, tool, newMinorOK("res", 50000, 0))

		minor, err := tool.ExecuteNewAutoMinor(t.Context(), "res", 0)
		if err != nil || minor != 50000 {
			t.Fatalf("ExecuteNewAutoMinor() = (%d, %v), want (50000, nil)", minor, err)
		}
	})

	t.Run("auto minor does not retry a failure", func(t *testing.T) {
		tool, _, _ := setupSysfs(t, "50000")

		expectCommands(t, tool, newMinorVolumeExists("res", 50001, 0))

		if _, err := tool.ExecuteNewAutoMinor(t.Context(), "res", 0); err == nil {
			t.Fatal("ExecuteNewAutoMinor() error = nil, want error")
		}
	})

	t.Run("auto minor re-reads sysfs after a failure", func(t *testing.T) {
		tool, sysBlock, _ := setupSysfs(t, "50000")

		expectCommands(t, tool, newMinorVolumeExists("res", 50001, 0), newMinorOK("res", 50008, 0))

		if _, err := tool.ExecuteNewAutoMinor(t.Context(), "res", 0); err == nil {
			t.Fatal("ExecuteNewAutoMinor() error = nil, want error")
		}

		if err := os.Mkdir(sysBlock+"/drbd50007", 0o755); err != nil {
			t.Fatal(err)
		}

		minor, err := tool.ExecuteNewAutoMinor(t.Context(), "res", 0)
		if err != nil || minor != 50008 {
			t.Fatalf("ExecuteNewAutoMinor() = (%d, %v), want (50008, nil)", minor, err)
		}
	})

	t.Run("auto minor skips a leftover bdi node", func(t *testing.T) {
		tool, _, sysBDI := setupSysfs(t, "50000", "50001")
		if err := os.Mkdir(sysBDI+"/147:50002", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(sysBDI+"/252:50003", 0o755); err != nil {
			t.Fatal(err)
		}

		expectCommands(t, tool, newMinorOK("res", 50003, 0))

		minor, err := tool.ExecuteNewAutoMinor(t.Context(), "res", 0)
		if err != nil || minor != 50003 {
			t.Fatalf("ExecuteNewAutoMinor() = (%d, %v), want (50003, nil)", minor, err)
		}
	})

	t.Run("auto minor stays above the LINSTOR range", func(t *testing.T) {
		tool, _, _ := setupSysfs(t, "1000", "1001", "49999")

		expectCommands(t, tool, newMinorOK("res", 50000, 0))

		minor, err := tool.ExecuteNewAutoMinor(t.Context(), "res", 0)
		if err != nil || minor != 50000 {
			t.Fatalf("ExecuteNewAutoMinor() = (%d, %v), want (50000, nil)", minor, err)
		}
	})

	t.Run("auto minor wraps to the lowest free minor", func(t *testing.T) {
		tool, _, _ := setupSysfs(t, "50000", "50002", strconv.Itoa(drbdutils.MaxDeviceMinor))

		expectCommands(t, tool, newMinorOK("res", 50001, 0))

		minor, err := tool.ExecuteNewAutoMinor(t.Context(), "res", 0)
		if err != nil || minor != 50001 {
			t.Fatalf("ExecuteNewAutoMinor() = (%d, %v), want (50001, nil)", minor, err)
		}
	})
}

func TestExecuteCheckMD(t *testing.T) {
	const (
		minor      = uint(0)
		backingDev = "/dev/vg-0/test"
	)

	tests := []struct {
		name       string
		output     string
		exitCode   int
		wantExists bool
		wantErr    bool
	}{
		{name: "no metadata, exit 1", output: "No valid meta data found\n", exitCode: 1, wantExists: false},
		{name: "no metadata, exit 255", output: "No valid meta data found\n", exitCode: 255, wantExists: false},
		{name: "unclean, exit 1", output: "Found meta data is \"unclean\", please apply-al first\n", exitCode: 1, wantExists: true},
		{name: "unclean, exit 255", output: "Found meta data is \"unclean\", please apply-al first\n", exitCode: 255, wantExists: true},
		{name: "unknown failure", output: "some other error\n", exitCode: 20, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := drbdutils.New()
			expectCommands(t, tool, &expectedCmd{
				Name:         drbdutils.DRBDMetaCommand,
				Args:         drbdutils.CheckMDArgs(minor, backingDev),
				ResultOutput: []byte(tt.output),
				ResultErr:    exitError{Code: tt.exitCode},
			})

			exists, err := tool.ExecuteCheckMD(t.Context(), minor, backingDev)
			if tt.wantErr {
				if err == nil {
					t.Fatal("ExecuteCheckMD() error = nil, want non-nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("ExecuteCheckMD() unexpected error: %v", err)
			}
			if exists != tt.wantExists {
				t.Fatalf("ExecuteCheckMD() exists = %v, want %v", exists, tt.wantExists)
			}
		})
	}
}

func TestTheCommandsGoingThroughTheBitmapGetMoreTime(t *testing.T) {
	meta := "/dev/m"
	var left time.Duration
	tool := drbdutils.New()
	tool.Run = func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Fatal("a command runs without a deadline")
		}
		left = time.Until(dl)
		return nil, nil
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		run  func() error
		long bool
	}{
		{"create-md", func() error { return tool.ExecuteCreateMD(ctx, 0, meta) }, true},
		{"check-md", func() error { _, err := tool.ExecuteCheckMD(ctx, 0, meta); return err }, false},
		{"apply-al", func() error { return tool.ExecuteApplyAL(ctx, 0, meta) }, false},
		{"down", func() error { return tool.ExecuteDown(ctx, "r") }, false},
	} {
		_ = tc.run()
		if long := left > drbdutils.ExecTimeout; long != tc.long || left > drbdutils.MetaTimeout {
			t.Errorf("%s runs within %s", tc.name, left)
		}
	}
}

func TestAFailedNewPeerDoesNotTellTheSecret(t *testing.T) {
	tool := drbdutils.New()
	tool.Run = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return []byte("failed"), exitError{Code: 10}
	}
	err := tool.ExecuteNewPeer(context.Background(), "r", 1, "s3cr3t", false)
	if err == nil {
		t.Fatal("the command did not fail")
	}
	if strings.Contains(err.Error(), "s3cr3t") || !strings.Contains(err.Error(), "--shared-secret ***") {
		t.Errorf("the error tells %q", err)
	}
}
