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

// Package volumeroot gives access to the files of a mounted volume and to nothing else.
package volumeroot

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

var (
	ErrSymlink = errors.New("symlink is not allowed")
	errChanged = errors.New("file was replaced while it was being opened")
)

// Root is the directory the volume is mounted at. Every operation is confined to it by the embedded
// os.Root, even if a path component is replaced with a symlink after it was checked.
type Root struct {
	*os.Root
}

func Open(path string) (*Root, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, errors.New("not a directory")
	}

	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}

	return &Root{root}, nil
}

// Name converts a URL path to a name relative to the root. The path is rooted before it is cleaned,
// so ".." cannot climb above the root. The root itself is ".".
func Name(urlPath string) string {
	name := strings.TrimPrefix(filepath.Clean("/"+urlPath), "/")
	if name == "" {
		return "."
	}

	return name
}

// LstatNoSymlinks is Lstat that returns ErrSymlink if a directory on the way to name is a symlink.
// The last component may be one: the caller sees it in the returned FileInfo.
func (r *Root) LstatNoSymlinks(name string) (fs.FileInfo, error) {
	for i, c := range name {
		if c != filepath.Separator {
			continue
		}
		fi, err := r.Lstat(name[:i])
		if err != nil {
			return nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %s", ErrSymlink, name[:i])
		}
	}

	return r.Lstat(name)
}

// OpenChecked opens the file the caller has got fi for, and fails if name now leads to another one.
// O_NONBLOCK keeps the open from hanging if the file was replaced with a FIFO.
func (r *Root) OpenChecked(name string, flag int, fi fs.FileInfo) (*os.File, error) {
	f, err := r.OpenFile(name, flag|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	opened, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !os.SameFile(fi, opened) {
		_ = f.Close()
		return nil, &fs.PathError{Op: "open", Path: name, Err: errChanged}
	}

	return f, nil
}
