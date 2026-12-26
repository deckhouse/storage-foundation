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

package volumeroot

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestName(t *testing.T) {
	for path, want := range map[string]string{
		"": ".", "/": ".", "..": ".", "/../": ".",
		"file": "file", "/dir/file": "dir/file", "dir/": "dir",
		"../../etc/passwd": "etc/passwd", "dir/../../file": "file",
	} {
		require.Equal(t, want, Name(path), "path %q", path)
	}
}

// The entry is replaced after it was checked and before it is opened.
func TestOpenCheckedRefusesReplacedFile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace func(path string) error
	}{
		{name: "link outside the root", replace: func(path string) error { return os.Symlink("../outer", path) }},
		{name: "absolute link outside the root", replace: func(path string) error {
			return os.Symlink(filepath.Join(filepath.Dir(filepath.Dir(path)), "outer"), path)
		}},
		{name: "link to another file of the volume", replace: func(path string) error { return os.Symlink("other", path) }},
		{name: "another file", replace: func(path string) error { return os.WriteFile(path, []byte("new"), 0o640) }},
		{name: "hard link to another file", replace: func(path string) error {
			return os.Link(filepath.Join(filepath.Dir(path), "other"), path)
		}},
		{name: "directory", replace: func(path string) error { return os.Mkdir(path, 0o750) }},
		// Without O_NONBLOCK the open would wait for a writer forever.
		{name: "FIFO", replace: func(path string) error { return syscall.Mkfifo(path, 0o640) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			top := t.TempDir()
			dir := filepath.Join(top, "volume")
			path := filepath.Join(dir, "file")
			require.NoError(t, os.Mkdir(dir, 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(top, "outer"), []byte("outer"), 0o640))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "other"), []byte("other"), 0o640))
			require.NoError(t, os.WriteFile(path, []byte("data"), 0o640))
			root, err := Open(dir)
			require.NoError(t, err)
			defer root.Close()
			fi, err := root.LstatNoSymlinks("file")
			require.NoError(t, err)

			f, err := root.OpenChecked("file", os.O_RDONLY, fi)
			require.NoError(t, err)
			content, err := io.ReadAll(f)
			require.NoError(t, err)
			require.Equal(t, "data", string(content))
			// The old file stays, so its inode number is not reused.
			require.NoError(t, os.Rename(path, filepath.Join(dir, "old")))
			require.NoError(t, f.Close())
			require.NoError(t, tc.replace(path))

			f, err = root.OpenChecked("file", os.O_RDONLY, fi)

			require.Error(t, err)
			require.Nil(t, f)
		})
	}
}
