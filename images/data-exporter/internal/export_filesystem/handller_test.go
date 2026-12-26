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

package export_filesystem_test

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deckhouse/sds-common-lib/logger"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/export_filesystem"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/test"
)

// outsideRootMarker is the content of the files that live OUTSIDE the exported root. A test that reads
// it back has been served something the exporter must never serve, whatever status code came with it.
const outsideRootMarker = "OUTSIDE-THE-EXPORT-ROOT"

// testFS is a directory that plays the filesystem of the container, "/sharedir" in it is exported.
type testFS string

func (f testFS) path(name string) string { return filepath.Join(string(f), name) }

func (f testFS) mkdir(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(f.path(name), 0o750))
}

func (f testFS) write(t *testing.T, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(f.path(name), []byte(content), 0o640))
}

func (f testFS) symlink(t *testing.T, target, name string) {
	t.Helper()
	require.NoError(t, os.Symlink(target, f.path(name)))
}

func createTestFs(t *testing.T) testFS {
	t.Helper()
	// /
	// ├── sharedir <- share this
	// │   ├── dir
	// │   │   ├── nested_dir (empty)
	// │   │   ├── nested_file
	// │   │   └── nested_link -> ../file
	// │   ├── dir_link -> <top>/outer_dir
	// │   ├── file
	// │   └── file_link -> /foo/bar
	// ├── outer_dir
	// │   └── file
	// └── outer_file
	fsys := testFS(t.TempDir())
	fsys.mkdir(t, "sharedir/dir/nested_dir")
	fsys.write(t, "sharedir/dir/nested_file", "nested_file")
	fsys.symlink(t, "../file", "sharedir/dir/nested_link")
	fsys.symlink(t, fsys.path("outer_dir"), "sharedir/dir_link")
	fsys.write(t, "sharedir/file", "file")
	fsys.symlink(t, "/foo/bar", "sharedir/file_link")
	fsys.mkdir(t, "outer_dir")
	fsys.write(t, "outer_dir/file", outsideRootMarker)
	fsys.write(t, "outer_file", outsideRootMarker)

	return fsys
}

func statOwner(t *testing.T, info os.FileInfo) *syscall.Stat_t {
	t.Helper()
	sys, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	return sys
}

func getExpectedDirectoryList(t *testing.T, fsys testFS) []export_filesystem.Item {
	nestedDir := lstat(t, fsys, "/sharedir/dir/nested_dir")
	nestedFile := lstat(t, fsys, "/sharedir/dir/nested_file")
	nestedLink := lstat(t, fsys, "/sharedir/dir/nested_link")

	return []export_filesystem.Item{
		{
			Name: "nested_dir",
			Type: "dir",
			URI:  "dir/nested_dir/",
			Attributes: map[string]any{
				"modtime":     nestedDir.ModTime().Format(time.RFC3339),
				"gid":         float64(os.Getgid()), // go unmarshals number to  the interface value as float64
				"uid":         float64(os.Getuid()),
				"permissions": fmt.Sprintf("%#o", uint32(nestedDir.Mode().Perm())),
			},
		},
		{
			Name: "nested_file",
			Type: "file",
			URI:  "dir/nested_file",
			Attributes: map[string]any{
				"modtime":     nestedFile.ModTime().Format(time.RFC3339),
				"size":        float64(nestedFile.Size()),
				"gid":         float64(os.Getgid()),
				"uid":         float64(os.Getuid()),
				"permissions": fmt.Sprintf("%#o", uint32(nestedFile.Mode().Perm())),
			},
		},
		{
			Name:       "nested_link",
			Type:       "link",
			URI:        "dir/nested_link",
			TargetPath: "../file",
			Attributes: map[string]any{
				"modtime":     nestedLink.ModTime().Format(time.RFC3339),
				"gid":         float64(os.Getgid()),
				"uid":         float64(os.Getuid()),
				"permissions": fmt.Sprintf("%#o", uint32(nestedLink.Mode().Perm())),
			},
		},
	}
}

func assertFileAttributes(t *testing.T, response *http.Response, fsys testFS, path string) os.FileInfo {
	file := lstat(t, fsys, path)
	owner := statOwner(t, file)

	test.AssertHeader(t, response, "X-Attribute-Modtime", file.ModTime().Format(time.RFC3339))
	test.AssertHeader(t, response, "X-Attribute-Gid", fmt.Sprint(owner.Gid))
	test.AssertHeader(t, response, "X-Attribute-Uid", fmt.Sprint(owner.Uid))
	test.AssertHeader(t, response, "X-Attribute-Permissions", fmt.Sprintf("%#o", uint32(file.Mode().Perm()))) // octal format

	return file
}

// lstat is the replacement for the old mock's GetFile: it must not follow symlinks,
// because several tests assert on the link entry itself.
func lstat(t *testing.T, fsys testFS, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(fsys.path(path))
	assert.NoError(t, err)
	return info
}

func serve(t *testing.T, fsys testFS, w http.ResponseWriter, r *http.Request) {
	logger := logger.NewNop()
	d, err := export_filesystem.NewFilesystemExporter(fsys.path("sharedir"), logger)
	assert.NoError(t, err)
	d.ServeHTTP(w, r)
}

func readAll(reader io.Reader) ([]byte, error) {
	result := []byte{}
	buffer := make([]byte, 4096)

	for {
		n, err := reader.Read(buffer)
		if n > 0 {
			result = append(result, buffer[:n]...)
		}
		if err == io.EOF {
			break
		} else if err != nil {
			return result, err
		}
	}

	return result, nil
}

func assertDir(t *testing.T, expected []export_filesystem.Item, actual io.Reader) {
	buffer, err := readAll(actual)
	assert.NoError(t, err)

	var actualDir export_filesystem.Response
	err = json.Unmarshal(buffer, &actualDir)
	assert.NoError(t, err)

	assert.ElementsMatch(t, expected, actualDir.Items)
}

func TestInitNoSuchDir(t *testing.T) {
	fsys := createTestFs(t)
	logger := logger.NewNop()
	d, err := export_filesystem.NewFilesystemExporter(fsys.path("baddir"), logger)
	assert.Error(t, err)
	assert.Nil(t, d)
}

func TestInitNotADir(t *testing.T) {
	fsys := createTestFs(t)
	logger := logger.NewNop()
	d, err := export_filesystem.NewFilesystemExporter(fsys.path("outer_file"), logger)
	assert.Error(t, err)
	assert.Nil(t, d)
}

func TestWrongHttpMethod(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodPost, "/file", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
}

// Positive: request file
func TestHeadFile(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodHead, "/file", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusOK, result.StatusCode)
	file := assertFileAttributes(t, result, fsys, "/sharedir/file")
	test.AssertHeader(t, result, "Content-Length", fmt.Sprint(file.Size()))
	test.AssertHeader(t, result, "Content-Type", "application/octet-stream")
	test.AssertHeader(t, result, "Content-Disposition", "attachment; filename=file")
	test.AssertHeader(t, result, "X-Type", "file")
	test.AssertNoHeader(t, result, "X-Linktarget")
	test.AssertNoHeader(t, result, "X-Attribute-Hash-Md5")
}

// Positive: request file
func TestGetFile(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodGet, "/file", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusOK, result.StatusCode)
	file := assertFileAttributes(t, result, fsys, "/sharedir/file")
	test.AssertHeader(t, result, "Content-Length", fmt.Sprint(file.Size()))
	test.AssertHeader(t, result, "Content-Type", "application/octet-stream")
	test.AssertHeader(t, result, "Content-Disposition", "attachment; filename=file")
	test.AssertHeader(t, result, "X-Type", "file")
	test.AssertNoHeader(t, result, "X-Linktarget")
	test.AssertNoHeader(t, result, "X-Attribute-Hash-Md5")

	test.AssertFileContent(t, result.Body, []byte("file"))
}

// Positive: request file
func TestGetNestedFile(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodGet, "/dir/nested_file", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusOK, result.StatusCode)
	file := assertFileAttributes(t, result, fsys, "/sharedir/dir/nested_file")
	test.AssertHeader(t, result, "Content-Length", fmt.Sprint(file.Size()))
	test.AssertHeader(t, result, "Content-Type", "application/octet-stream")
	test.AssertHeader(t, result, "Content-Disposition", "attachment; filename=nested_file")
	test.AssertHeader(t, result, "X-Type", "file")
	test.AssertNoHeader(t, result, "X-Linktarget")
	test.AssertNoHeader(t, result, "X-Attribute-Hash-Md5")

	test.AssertFileContent(t, result.Body, []byte("nested_file"))
}

// Positive: request md5 sum of the file
func TestHeadFileMd5(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodHead, "/file?attribute=stat&attribute=hash.md5", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusOK, result.StatusCode)
	file := assertFileAttributes(t, result, fsys, "/sharedir/file")
	test.AssertHeader(t, result, "Content-Length", fmt.Sprint(file.Size()))
	test.AssertHeader(t, result, "Content-Type", "application/octet-stream")
	test.AssertHeader(t, result, "Content-Disposition", "attachment; filename=file")
	test.AssertHeader(t, result, "X-Type", "file")
	test.AssertHeader(t, result, "X-Attribute-Hash-Md5", "8c7dd922ad47494fc02c388e12c00eac") // echo -n "file" | md5sum
	test.AssertNoHeader(t, result, "X-Linktarget")
}

// Negative: request file with trailing /
func TestHeadFileTrailingSlash(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodHead, "/file/", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusBadRequest, result.StatusCode)
}

// Positive: request directory
func TestHeadDirectory(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodHead, "/dir/", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusOK, result.StatusCode)
	assertFileAttributes(t, result, fsys, "/sharedir/dir")
	test.AssertHeader(t, result, "Content-Type", "application/json")
	test.AssertHeader(t, result, "Transfer-Encoding", "chunked")
	test.AssertHeader(t, result, "X-Type", "dir")
	test.AssertNoHeader(t, result, "Content-Length")
	test.AssertNoHeader(t, result, "Content-Disposition")
	test.AssertNoHeader(t, result, "X-Linktarget")
	test.AssertNoHeader(t, result, "X-Attribute-Hash-Md5")
}

// Positive: request directory
func TestGetDirectory(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodGet, "/dir/", body)
	rr := httptest.NewRecorder()

	expectedDir := getExpectedDirectoryList(t, fsys)

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusOK, result.StatusCode)
	assertFileAttributes(t, result, fsys, "/sharedir/dir")
	test.AssertHeader(t, result, "Content-Type", "application/json")
	test.AssertHeader(t, result, "Transfer-Encoding", "chunked")
	test.AssertHeader(t, result, "X-Type", "dir")
	test.AssertNoHeader(t, result, "Content-Length")
	test.AssertNoHeader(t, result, "Content-Disposition")
	test.AssertNoHeader(t, result, "X-Linktarget")
	test.AssertNoHeader(t, result, "X-Attribute-Hash-Md5")

	assertDir(t, expectedDir, result.Body)
}

// Positive: request directory with md5 hash
func TestHeadDirectoryMd5(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodGet, "/dir/?attribute=hash.md5", body)
	rr := httptest.NewRecorder()

	expectedDir := getExpectedDirectoryList(t, fsys)
	// Add md5 attribute to regular file
	expectedDir[1].Attributes["hash.md5"] = "0d7fcc1470cce86180a7d050c95f57e1" // echo -n "nested_file" | md5sum

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusOK, result.StatusCode)
	assertFileAttributes(t, result, fsys, "/sharedir/dir")
	test.AssertHeader(t, result, "Content-Type", "application/json")
	test.AssertHeader(t, result, "Transfer-Encoding", "chunked")
	test.AssertHeader(t, result, "X-Type", "dir")
	test.AssertNoHeader(t, result, "Content-Length")
	test.AssertNoHeader(t, result, "Content-Disposition")
	test.AssertNoHeader(t, result, "X-Linktarget")
	test.AssertNoHeader(t, result, "X-Attribute-Hash-Md5") // dir itself has no md5

	assertDir(t, expectedDir, result.Body)
}

// Negative: request directory without trailing /
func TestHeadDirectoryWithoutSlash(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodHead, "/dir", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusBadRequest, result.StatusCode)
}

// Positive: request symlink
func TestHeadSymlink(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodHead, "/file_link", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusOK, result.StatusCode)
	assertFileAttributes(t, result, fsys, "/sharedir/file_link")
	test.AssertHeader(t, result, "Content-Type", "application/x-symlink")
	test.AssertHeader(t, result, "Content-Length", "0")
	test.AssertHeader(t, result, "X-Type", "link")
	test.AssertHeader(t, result, "X-Linktarget", "/foo/bar")
	test.AssertNoHeader(t, result, "Content-Disposition")
	test.AssertNoHeader(t, result, "X-Attribute-Hash-Md5")
}

// Positive: request symlink
func TestGetSymlink(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodGet, "/file_link", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()

	assert.Equal(t, http.StatusOK, result.StatusCode)
	assertFileAttributes(t, result, fsys, "/sharedir/file_link")
	test.AssertHeader(t, result, "Content-Type", "application/x-symlink")
	test.AssertHeader(t, result, "Content-Length", "0")
	test.AssertHeader(t, result, "X-Type", "link")
	test.AssertHeader(t, result, "X-Linktarget", "/foo/bar")
	test.AssertNoHeader(t, result, "Content-Disposition")
	test.AssertNoHeader(t, result, "X-Attribute-Hash-Md5")

	test.AssertFileContent(t, result.Body, []byte{})
}

// Negative: file not found
func TestHeadFileNotFound(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodHead, "/some_other_file", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()
	assert.Equal(t, http.StatusNotFound, result.StatusCode)
}

// Negative: access file out of the dir
//
// This one passed long before the escape was fixed, and the reason is worth keeping: the target here is
// ABSOLUTE ("/../outer_file"), and filepath.Clean does drop a ".." at the top of an absolute path. In
// production the handler sits behind http.StripPrefix and receives the RELATIVE remainder, where Clean
// keeps the ".." and the escape survives. So this test asserted a property of a shape the handler never
// actually receives. TestGetPathEscapingRootIsRefused covers the shape it does.
func TestHeadFileUpPath(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodHead, "/../outer_file", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()
	assert.Equal(t, http.StatusNotFound, result.StatusCode)
}

// Negative: try to access file with symlinks in the path
func TestHeadFileSymlinkInPath(t *testing.T) {
	fsys := createTestFs(t)

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodHead, "/dir_link/file", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify
	result := rr.Result()
	assert.Equal(t, http.StatusBadRequest, result.StatusCode)
}

// Regression: sockets and other special files must appear as "other" in directory listing,
// not as "dir". Before the fix, the default branch in resolveItem used Type: directory,
// causing d8 to treat sockets as directories and fail with 400 on recursive descent.
func TestGetDirectoryWithSocketReturnsOtherType(t *testing.T) {
	fsys := testFS(t.TempDir())
	fsys.mkdir(t, "sharedir/dir_with_special")
	require.NoError(t, syscall.Mknod(fsys.path("sharedir/dir_with_special/execq"), syscall.S_IFSOCK|0o660, 0))
	fsys.write(t, "sharedir/dir_with_special/regular.txt", "data")

	// HTTP mock
	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodGet, "/dir_with_special/", body)
	rr := httptest.NewRecorder()

	// Run
	serve(t, fsys, rr, req)

	// Verify HTTP status
	result := rr.Result()
	assert.Equal(t, http.StatusOK, result.StatusCode)

	// Parse response
	var resp export_filesystem.Response
	raw, err := readAll(result.Body)
	assert.NoError(t, err)
	assert.NoError(t, json.Unmarshal(raw, &resp))

	// Two items expected: execq (socket) and regular.txt
	require.Len(t, resp.Items, 2)
	slices.SortFunc(resp.Items, func(a, b export_filesystem.Item) int { return strings.Compare(a.Name, b.Name) })

	// Socket must be "other", not "dir"
	execq := resp.Items[0]
	assert.Equal(t, "execq", execq.Name)
	assert.Equal(t, "other", execq.Type, "socket must be reported as 'other', not 'dir'")
	assert.NotEqual(t, "dir", execq.Type, "regression: socket must not be reported as 'dir'")
	socket := lstat(t, fsys, "sharedir/dir_with_special/execq")
	assert.Equal(t, fmt.Sprintf("%#o", uint32(socket.Mode().Perm())), execq.Attributes["permissions"])

	// Regular file must still be "file"
	reg := resp.Items[1]
	assert.Equal(t, "regular.txt", reg.Name)
	assert.Equal(t, "file", reg.Type)
}

// Regression: direct GET/HEAD request to a socket must return 400,
// not attempt to stream it or treat it as a directory.
func TestGetSocketDirectlyReturns400(t *testing.T) {
	fsys := testFS(t.TempDir())
	fsys.mkdir(t, "sharedir")
	require.NoError(t, syscall.Mknod(fsys.path("sharedir/execq"), syscall.S_IFSOCK|0o660, 0))

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			body := strings.NewReader("")
			req := httptest.NewRequest(method, "/execq", body)
			rr := httptest.NewRecorder()

			serve(t, fsys, rr, req)

			assert.Equal(t, http.StatusBadRequest, rr.Result().StatusCode)
		})
	}
}

// Regression: FIFO (named pipe) must also be reported as "other" in directory listing.
func TestGetDirectoryWithFIFOReturnsOtherType(t *testing.T) {
	fsys := testFS(t.TempDir())
	fsys.mkdir(t, "sharedir/alerts")
	require.NoError(t, syscall.Mkfifo(fsys.path("sharedir/alerts/cfgarq"), 0o660))

	body := strings.NewReader("")
	req := httptest.NewRequest(http.MethodGet, "/alerts/", body)
	rr := httptest.NewRecorder()

	serve(t, fsys, rr, req)

	result := rr.Result()
	assert.Equal(t, http.StatusOK, result.StatusCode)

	var resp export_filesystem.Response
	raw, err := readAll(result.Body)
	assert.NoError(t, err)
	assert.NoError(t, json.Unmarshal(raw, &resp))

	require.Len(t, resp.Items, 1)
	assert.Equal(t, "cfgarq", resp.Items[0].Name)
	assert.Equal(t, "other", resp.Items[0].Type, "FIFO must be reported as 'other', not 'dir'")
	assert.NotEqual(t, "dir", resp.Items[0].Type, "regression: FIFO must not be reported as 'dir'")
}

// The paths below are what a client actually sent to a live exporter, and two of them were served:
// `..%2F..%2Fetc%2Fpasswd` and `%2e%2e%2f%2e%2e%2fetc%2fpasswd` came back 200 with the contents of the
// exporter container's own /etc/passwd. The plain `../../etc/passwd` spelling was refused, but not by
// this code — http.ServeMux collapses dot segments that are literal in the escaped path before routing,
// so that form never reached the handler at all.
//
// The requests here are built the way the handler receives them: behind http.StripPrefix, so the path
// is RELATIVE and already percent-decoded. That is the shape in which the escape was invisible, and it
// is the shape the fix has to hold for — hence no encoded spellings among the cases. Encoding is what
// got a path past the router; it is not what the file resolution sees.
func TestGetPathEscapingRootIsRefused(t *testing.T) {
	// /outer_file and /outer_dir/file live outside the shared root (see createTestFs), so serving
	// either of them is the breach itself rather than a proxy for it.
	for _, path := range []string{
		"../outer_file",
		"../../outer_file",
		"../outer_dir/file",
		"dir/../../outer_file",
		"./../outer_file",
		"/../outer_file",
	} {
		t.Run(path, func(t *testing.T) {
			fsys := createTestFs(t)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			// Set the path directly: httptest.NewRequest would canonicalise a target containing "..",
			// which is precisely the collapsing this test must NOT rely on.
			req.URL.Path = path
			rr := httptest.NewRecorder()

			serve(t, fsys, rr, req)

			response := rr.Result()
			defer response.Body.Close()

			body, err := readAll(response.Body)
			assert.NoError(t, err)
			assert.NotEqual(t, http.StatusOK, response.StatusCode,
				"path %q must not be served; body=%q", path, string(body))
			// The bytes, not just the status: the marker is the content of the file outside the root,
			// so its absence is the invariant itself rather than a proxy for it. A refusal that still
			// echoed the requested path would pass a substring check on the path and fail this one.
			assert.NotContains(t, string(body), outsideRootMarker,
				"no content from outside the export root may be served for %q", path)
		})
	}
}

// The counterpart: rooting the path must not break the paths that are supposed to work, including the
// ones that contain ".." and stay inside the volume.
func TestGetPathInsideRootStillServed(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"file", "file"},
		{"dir/nested_file", "nested_file"},
		{"dir/../file", "file"},
		{"/file", "file"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			fsys := createTestFs(t)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.URL.Path = tc.path
			rr := httptest.NewRecorder()

			serve(t, fsys, rr, req)

			response := rr.Result()
			defer response.Body.Close()

			assert.Equal(t, http.StatusOK, response.StatusCode, "path %q must still be served", tc.path)
			body, err := readAll(response.Body)
			assert.NoError(t, err)
			assert.Equal(t, tc.want, string(body))
		})
	}
}

// A file name is a header parameter, not header syntax: spaces, ";", quotes and non-ASCII are quoted or
// RFC 2231-encoded, and a plain name stays a bare token so existing clients see the header unchanged.
func TestGetFileContentDispositionEscapesName(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"plain.txt", `attachment; filename=plain.txt`},
		{"a b.txt", `attachment; filename="a b.txt"`},
		{"a;b", `attachment; filename="a;b"`},
		{`a"b`, `attachment; filename="a\"b"`},
		{"\u0444\u0430\u0439\u043b.txt", `attachment; filename*=utf-8''%D1%84%D0%B0%D0%B9%D0%BB.txt`},
		{"a\x01b", `attachment; filename*=utf-8''a%01b`},
		{"a\nb", `attachment; filename*=utf-8''a%0Ab`},
		{"a\xffb", `attachment; filename*=utf-8''a%FFb`},
	} {
		t.Run(fmt.Sprintf("%q", tc.name), func(t *testing.T) {
			fsys := testFS(t.TempDir())
			fsys.mkdir(t, "sharedir")
			fsys.write(t, "sharedir/"+tc.name, "data")

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.URL.Path = tc.name
			rr := httptest.NewRecorder()

			serve(t, fsys, rr, req)

			response := rr.Result()
			defer response.Body.Close()

			assert.Equal(t, http.StatusOK, response.StatusCode)
			header := response.Header.Get("Content-Disposition")
			assert.Equal(t, tc.want, header)

			disposition, params, err := mime.ParseMediaType(header)
			assert.NoError(t, err)
			assert.Equal(t, "attachment", disposition)
			assert.Equal(t, tc.name, params["filename"])
		})
	}
}

func TestExportDoesNotFollowSymlinks(t *testing.T) {
	fsys := createTestFs(t)
	fsys.symlink(t, "dir", "sharedir/inner_link")
	fsys.symlink(t, "../outer_file", "sharedir/outer_link")

	for _, tc := range []struct {
		path       string
		wantStatus int
	}{
		{path: "dir_link/file", wantStatus: http.StatusBadRequest},
		{path: "inner_link/nested_file", wantStatus: http.StatusBadRequest},
		{path: "dir_link/", wantStatus: http.StatusBadRequest},
		{path: "outer_link?attribute=hash.md5", wantStatus: http.StatusOK},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rr := httptest.NewRecorder()
			serve(t, fsys, rr, httptest.NewRequest(http.MethodGet, "/"+tc.path, nil))

			assert.Equal(t, tc.wantStatus, rr.Code)
			assert.NotContains(t, rr.Body.String(), outsideRootMarker)
			assert.Empty(t, rr.Header().Get("X-Attribute-Hash-Md5"))
			if tc.wantStatus == http.StatusOK {
				assert.Empty(t, rr.Body.String())
				assert.Equal(t, "../outer_file", rr.Header().Get("X-LinkTarget"))
			}
		})
	}
}

// The checks pass on the real entry and the open meets a symlink that has replaced it.
func TestExportServesNothingOutsideRootWhileEntriesAreReplaced(t *testing.T) {
	for _, tc := range []struct{ name, entry, target, request string }{
		{name: "file", entry: "sharedir/file", target: "outer_file", request: "/file?attribute=hash.md5"},
		{name: "directory", entry: "sharedir/swapped", target: "outer_dir", request: "/swapped/file"},
		{name: "listing", entry: "sharedir/swapped", target: "outer_dir", request: "/swapped/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsys := createTestFs(t)
			fsys.mkdir(t, "sharedir/swapped")
			fsys.write(t, "sharedir/swapped/file", "file")
			fsys.write(t, "outer_dir/"+outsideRootMarker, "")
			fsys.symlink(t, fsys.path(tc.target), "sharedir/evil")
			outerSum := fmt.Sprintf("%x", md5.Sum([]byte(outsideRootMarker)))
			d, err := export_filesystem.NewFilesystemExporter(fsys.path("sharedir"), logger.NewNop())
			require.NoError(t, err)

			test.WhileSwapping(t, fsys.path(tc.entry), fsys.path("sharedir/evil"), func() {
				rr := httptest.NewRecorder()
				d.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, tc.request, nil))
				require.NotContains(t, rr.Body.String(), outsideRootMarker)
				require.NotEqual(t, outerSum, rr.Header().Get("X-Attribute-Hash-Md5"))
			})
		})
	}
}

func TestExportOfFilesystemRoot(t *testing.T) {
	name := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(name, []byte("data"), 0o640))
	d, err := export_filesystem.NewFilesystemExporter("/", logger.NewNop())
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	d.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, name, nil))

	require.Equal(t, http.StatusOK, rr.Code, "body=%q", rr.Body.String())
	require.Equal(t, "data", rr.Body.String())
}
