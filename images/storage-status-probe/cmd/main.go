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

// probe is a minimal, single-purpose binary: write a file to a mounted
// volume, read it back, verify the content, and remove it. It runs as the
// only container in a short-lived Pod created by the controller's
// StorageClassNodeAvailability reconciler, pinned to one node via
// spec.nodeName, to answer "can this specific node actually mount and use a
// volume of this StorageClass".
//
// The controller only watches the Pod's phase (Succeeded/Failed), never this
// binary's stdout, so the only contract that matters is the exit code: 0 for
// success, non-zero for any failure, with a human-readable reason on stderr
// for whoever reads `kubectl logs` while debugging.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	targetDirEnvVar     = "PROBE_TARGET_DIR"
	defaultTargetDir    = "/probe-volume"
	testFileNamePattern = ".storage-status-probe-%d"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("ok")
}

func run() error {
	targetDir := os.Getenv(targetDirEnvVar)
	if targetDir == "" {
		targetDir = defaultTargetDir
	}

	testFile := filepath.Join(targetDir, fmt.Sprintf(testFileNamePattern, time.Now().UnixNano()))
	content := []byte(fmt.Sprintf("storage-status probe %s", time.Now().Format(time.RFC3339Nano)))

	if err := os.WriteFile(testFile, content, 0o600); err != nil {
		return fmt.Errorf("writing probe file %q: %w", testFile, err)
	}

	// Cleanup is best-effort: a stuck backend that made WriteFile/ReadFile
	// fail almost certainly can't be cleaned up either, and the failure
	// already reported above is what matters.
	defer os.Remove(testFile)

	read, err := os.ReadFile(testFile)
	if err != nil {
		return fmt.Errorf("reading probe file %q back: %w", testFile, err)
	}

	if string(read) != string(content) {
		return fmt.Errorf("probe file %q content mismatch: wrote %q, read %q", testFile, content, read)
	}

	if err := os.Remove(testFile); err != nil {
		return fmt.Errorf("removing probe file %q: %w", testFile, err)
	}

	return nil
}
