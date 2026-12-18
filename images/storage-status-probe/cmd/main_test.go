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

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunSucceedsAndLeavesNoFileBehind(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(targetDirEnvVar, dir)

	if err := run(); err != nil {
		t.Fatalf("run() returned an error against a writable directory: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading probe dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected run() to clean up its probe file, found %d entries: %v", len(entries), entries)
	}
}

func TestRunFailsOnMissingDirectory(t *testing.T) {
	t.Setenv(targetDirEnvVar, filepath.Join(t.TempDir(), "does-not-exist"))

	if err := run(); err == nil {
		t.Fatal("expected run() to fail when the target directory does not exist")
	}
}

func TestRunUsesDefaultTargetDirWhenEnvVarUnset(t *testing.T) {
	t.Setenv(targetDirEnvVar, "")

	err := run()
	if err == nil {
		t.Fatal("expected run() to fail against the default target dir, which does not exist in a test environment")
	}
	if !strings.Contains(err.Error(), defaultTargetDir) {
		t.Fatalf("expected the error to mention the default target dir %q, got: %v", defaultTargetDir, err)
	}
}
