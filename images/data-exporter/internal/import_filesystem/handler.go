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

package importfilesystem

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/deckhouse/sds-common-lib/logger"
	"github.com/deckhouse/storage-foundation/common"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/config"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/httpiohelpers"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/repository"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/volumeroot"
)

var (
	errPathMustBeAbsolute = errors.New("path must be absolute")
	errPathOutsideRoot    = errors.New("path must name a file inside the import root")
)

const (
	tempSuffix = ".tempupload"

	defaultDirPerm  = os.FileMode(0o750)
	defaultFilePerm = os.FileMode(0o640)
)

type ImportFilesystemHandler struct {
	root         *volumeroot.Root
	logger       logger.Logger
	mu           *sync.Mutex
	isWriting    bool
	client       *repository.Client
	cfg          *config.Config
	repository   *repository.Client
	isServiceOff bool
}

func NewImportFilesystemHandler(path string, logger logger.Logger, client *repository.Client, cfg *config.Config, repository *repository.Client) (*ImportFilesystemHandler, error) {
	isServiceOff, err := client.CheckIsServiceAvailable(context.Background(), cfg.URLOpt.DataManagerNamespace, cfg.DataManagerName)
	if err != nil {
		logger.Error("failed to check if service is available", "error", err)
		return nil, err
	}

	cleanPath := filepath.Clean(path)
	if !filepath.IsAbs(cleanPath) {
		logger.Error("path must be absolute", "path", path)
		return nil, errPathMustBeAbsolute
	}

	root, err := volumeroot.Open(cleanPath)
	if err != nil {
		logger.Error("Failed to initialize filesystem importer", "path", cleanPath, "error", err)
		return nil, err
	}

	if _, err := fs.ReadDir(root.FS(), "."); err != nil {
		_ = root.Close()
		logger.Error("Failed to read directory", "path", cleanPath, "error", err)
		return nil, err
	}

	return &ImportFilesystemHandler{root, logger, &sync.Mutex{}, false, client, cfg, repository, isServiceOff}, nil
}

func (h *ImportFilesystemHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.isServiceOff {
		http.Error(w, "service is off", http.StatusForbidden)
		return
	}

	isDir := r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/")
	switch r.Method {
	case http.MethodPut:
		h.CreateFile(w, r)
	case http.MethodPost:
		h.CompleteImport(w, r)
	case http.MethodHead:
		if isDir {
			http.Error(w, "HEAD is supported for files only", http.StatusBadRequest)
			return
		}
		h.HeadFile(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *ImportFilesystemHandler) CreateFile(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.isWriting {
		h.mu.Unlock()
		http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
		return
	}
	h.isWriting = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.isWriting = false
		h.mu.Unlock()
	}()

	perm, uid, gid, err := httpiohelpers.ParseFileAttributes(r)
	if err != nil {
		h.logger.Error("failed to parse file attributes", "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	modTime, _, err := httpiohelpers.ParseExtraAttributes(r)
	if err != nil {
		h.logger.Error("failed to parse extra attributes", "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	offset, expectedTotal, err := httpiohelpers.ParseUploadHeaders(r)
	if err != nil {
		h.logger.Error("failed to parse upload headers", "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	name, err := h.resolvePath(r.URL.Path)
	if err != nil {
		h.logger.Error("refused upload path", "path", r.URL.Path, "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	tempName := name + tempSuffix
	parentDir := filepath.Dir(name)

	if parentDir != "." {
		if err := h.root.MkdirAll(parentDir, defaultDirPerm); err != nil {
			h.logger.Error("failed to create parent directories", "dir", parentDir, "error", err)
			http.Error(w, "failed to create parent directories", http.StatusInternalServerError)
			return
		}
	}

	// Check if target file exists
	var exists bool
	var finalSize int64
	if fi, err := h.root.Lstat(name); err == nil {
		exists = true
		finalSize = fi.Size()
	} else if os.IsNotExist(err) {
		exists = false
	} else {
		h.logger.Error("failed to stat file path", "path", name, "error", err)
		http.Error(w, "failed to check file", http.StatusInternalServerError)
		return
	}

	// Check if file is fully uploaded
	isUploaded := exists && expectedTotal >= 0 && finalSize == expectedTotal
	if isUploaded {
		h.logger.Info("file already exists", "path", name, "size", finalSize)
		http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
		return
	}

	filePerm := defaultFilePerm
	if perm != nil {
		filePerm = os.FileMode(*perm)
	}

	// Check if temporary file exists
	var tempExists bool
	var currentSize int64
	var tempInfo os.FileInfo
	if fi, err := h.root.Lstat(tempName); err == nil {
		tempExists = true
		tempInfo = fi
		currentSize = fi.Size()
	} else if os.IsNotExist(err) {
		tempExists = false
	} else {
		h.logger.Error("failed to stat temporary file path", "path", tempName, "error", err)
		http.Error(w, "failed to check temporary file", http.StatusInternalServerError)
		return
	}

	var f *os.File
	if !tempExists {
		if offset != 0 {
			h.logger.Info("upload offset mismatch", "path", name, "offset", offset)
			w.Header().Set("X-Expected-Offset", "0")
			http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
			return
		}
		f, err = h.root.OpenFile(tempName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, filePerm)
	} else {
		if !tempInfo.Mode().IsRegular() {
			h.logger.Error("temporary file is not a regular file", "path", tempName, "mode", tempInfo.Mode())
			http.Error(w, "Error file access denied", http.StatusInternalServerError)
			return
		}
		repeatsLastByte := offset == lastByteOffset(currentSize) && currentSize <= expectedTotal
		if offset != currentSize && !repeatsLastByte {
			h.logger.Info("upload offset mismatch", "path", name, "currentSize", currentSize, "offset", offset)
			expectedOffset := currentSize
			if currentSize == expectedTotal {
				expectedOffset = lastByteOffset(currentSize)
			}
			w.Header().Set("X-Expected-Offset", strconv.FormatInt(expectedOffset, 10))
			http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
			return
		}

		f, err = h.root.OpenChecked(tempName, os.O_WRONLY, tempInfo)
		if err == nil {
			if _, err = f.Seek(offset, io.SeekStart); err != nil {
				h.logger.Error("failed to seek in file", "path", tempName, "offset", offset, "error", err)
				_ = f.Close()
				http.Error(w, "failed to seek", http.StatusInternalServerError)
				return
			}
		}
	}
	if err != nil {
		h.logger.Error("failed to open file", "path", tempName, "error", err)
		http.Error(w, "Error file access denied", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	written, copyErr := io.Copy(f, r.Body)
	if copyErr != nil && !errors.Is(copyErr, io.EOF) {
		h.logger.Error("failed to write request body to file", "path", tempName, "error", copyErr)
		http.Error(w, "Error writing request body", http.StatusInternalServerError)
		return
	}

	newSize := max(currentSize, offset+written)
	isComplete := expectedTotal >= 0 && newSize == expectedTotal

	// The attributes are set last, on this very file, whatever its name leads to by then. The file is closed before
	// that: closing reports delayed write errors, and a write delayed by a network filesystem changes the time.
	var uploaded *os.File
	if isComplete {
		uploaded, err = duplicate(f)
		if err != nil {
			h.logger.Error("failed to duplicate the file descriptor", "path", tempName, "error", err)
			http.Error(w, "Error file access denied", http.StatusInternalServerError)
			return
		}
		defer uploaded.Close()
	}

	err = f.Close()
	if err != nil {
		h.logger.Error("failed to close file after write", "path", tempName, "error", err)
		http.Error(w, "Error closing file", http.StatusInternalServerError)
		return
	}

	if !isComplete {
		w.Header().Set("X-Next-Offset", strconv.FormatInt(newSize, 10))
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if err := h.root.Rename(tempName, name); err != nil {
		h.logger.Error("failed to rename temporary file", "from", tempName, "to", name, "error", err)
		http.Error(w, "error renaming temporary file", http.StatusInternalServerError)
		return
	}

	if err := httpiohelpers.SetFileAttributes(uploaded, filePerm, uid, gid, modTime); err != nil {
		h.logger.Error("failed to set file attributes", "path", name, "error", err)
		http.Error(w, "error setting file attributes", http.StatusInternalServerError)
		return
	}

	if err := uploaded.Close(); err != nil {
		h.logger.Error("failed to close file after setting attributes", "path", name, "error", err)
		http.Error(w, "Error closing file", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
}

// duplicate returns another descriptor of the open file.
func duplicate(f *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, os.NewSyscallError("fcntl", err)
	}

	return os.NewFile(uintptr(fd), f.Name()), nil
}

func (h *ImportFilesystemHandler) CompleteImport(w http.ResponseWriter, _ *http.Request) {
	err := h.client.SetServerState(context.Background(), common.OperationImport, h.cfg.URLOpt.DataManagerNamespace, h.cfg.DataManagerName, common.ServerStateFinished)
	if err != nil {
		h.logger.Error("failed to set data import finished", "error", err)
		http.Error(w, "failed to set data import finished", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// lastByteOffset is the offset from which a client continues a temporary file of the given size. A temporary file stays
// complete if its rename fails. A client that is told its full size has nothing to send and ends the import without
// the file. The last byte, sent again, makes the server repeat the rename.
func lastByteOffset(size int64) int64 {
	return max(size-1, 0)
}

func (h *ImportFilesystemHandler) HeadFile(w http.ResponseWriter, r *http.Request) {
	name, err := h.resolvePath(r.URL.Path)
	if err != nil {
		h.logger.Error("refused upload path", "path", r.URL.Path, "error", err)
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	tempName := name + tempSuffix

	tfi, err := h.root.Lstat(tempName)
	if err == nil {
		w.Header().Set("X-Next-Offset", strconv.FormatInt(lastByteOffset(tfi.Size()), 10))
		w.WriteHeader(http.StatusOK)
		return
	} else if !os.IsNotExist(err) {
		h.logger.Error("failed to stat temporary file path", "path", tempName, "error", err)
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	fi, err := h.root.Lstat(name)
	if err != nil {
		w.Header().Set("Content-Length", "0")
		if os.IsNotExist(err) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		h.logger.Error("failed to stat file path", "path", name, "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	w.WriteHeader(http.StatusOK)
}

// resolvePath returns the name of the file inside the root. A volume being imported has no reason to
// contain symlinks, so a path that goes through one or ends with one is refused.
func (h *ImportFilesystemHandler) resolvePath(urlPath string) (string, error) {
	name := volumeroot.Name(urlPath)
	if name == "." {
		return "", errPathOutsideRoot
	}

	for _, n := range []string{name, name + tempSuffix} {
		fi, err := h.root.LstatNoSymlinks(n)
		if errors.Is(err, volumeroot.ErrSymlink) {
			return "", err
		}
		// Any other error is reported by the operation that needs the file.
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %s", volumeroot.ErrSymlink, n)
		}
	}

	return name, nil
}
