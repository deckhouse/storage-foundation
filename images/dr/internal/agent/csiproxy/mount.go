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

package csiproxy

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (p *Proxy) bindDevice(device, target string) error {
	if p.same(target, device) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return status.Errorf(codes.Internal, "creating the target directory: %v", err)
	}
	f, err := os.OpenFile(target, os.O_CREATE, 0o640)
	if err != nil {
		return status.Errorf(codes.Internal, "creating the target file: %v", err)
	}
	_ = f.Close()
	bind := p.bind
	if bind == nil {
		bind = func(device, target string) error { return unix.Mount(device, target, "", unix.MS_BIND, "") }
	}
	if err := bind(device, target); err != nil {
		return status.Errorf(codes.Internal, "bind-mounting %s: %v", device, err)
	}
	return nil
}

func (p *Proxy) same(path, device string) bool {
	if p.sameDevice != nil {
		return p.sameDevice(path, device)
	}
	var a, b unix.Stat_t
	if unix.Stat(path, &a) != nil || unix.Stat(device, &b) != nil {
		return false
	}
	return a.Mode&unix.S_IFMT == unix.S_IFBLK && a.Rdev == b.Rdev
}

func (p *Proxy) unbindDevice(target string) error {
	unbind := p.unbind
	if unbind == nil {
		unbind = func(target string) error { return unix.Unmount(target, 0) }
	}
	if err := unbind(target); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
		return status.Errorf(codes.Internal, "unmounting %s: %v", target, err)
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return status.Errorf(codes.Internal, "removing %s: %v", target, err)
	}
	return nil
}
