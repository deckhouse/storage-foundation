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

package importfilesystem_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

func headOffset(t *testing.T, handler http.Handler) int {
	t.Helper()

	rr := serve(handler, newHeadRequest("file"))
	require.Equal(t, http.StatusOK, rr.Code)
	offset, err := strconv.Atoi(rr.Header().Get("X-Next-Offset"))
	require.NoError(t, err)

	return offset
}

func TestHeadNamesLastByteOfTemporaryFile(t *testing.T) {
	for size, want := range map[int]int{0: 0, 1: 0, 2: 1, 45: 44} {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "file.tempupload"), make([]byte, size), 0o640))

		require.Equal(t, want, headOffset(t, newHandler(t, root)), "size %d", size)
	}
}

// The final name is taken by a directory, so the rename fails. The server is started again before the upload is
// repeated.
func TestFailedRenameIsRepeatedWithTheLastByte(t *testing.T) {
	for _, content := range []string{"", "0", "0123456789"} {
		for _, ask := range []string{"HEAD", "409"} {
			t.Run(strconv.Itoa(len(content))+" bytes, "+ask, func(t *testing.T) {
				root := t.TempDir()
				final := filepath.Join(root, "file")
				require.NoError(t, os.Mkdir(final, 0o750))
				require.Equal(t, http.StatusInternalServerError, serve(newHandler(t, root), newPutRequest("file", content)).Code)
				requireFileContent(t, final+".tempupload", content)

				resume := func() int {
					handler := newHandler(t, root)
					offset := 0
					if ask == "HEAD" {
						offset = headOffset(t, handler)
					} else if len(content) > 1 {
						rr := serve(handler, newPutRequest("file", content))
						require.Equal(t, http.StatusConflict, rr.Code)
						var err error
						offset, err = strconv.Atoi(rr.Header().Get("X-Expected-Offset"))
						require.NoError(t, err)
					}
					if content != "" {
						require.Less(t, offset, len(content), "the client has nothing to send")
					}
					return serve(handler, newChunk("file", offset, len(content), content[offset:])).Code
				}

				require.Equal(t, http.StatusInternalServerError, resume(), "the name is still taken")
				requireFileContent(t, final+".tempupload", content)
				require.NoError(t, os.Remove(final))
				require.Equal(t, http.StatusCreated, resume())
				requireFileContent(t, final, content)
				requireNotExist(t, final+".tempupload")
			})
		}
	}
}

// Clients that got the full size from an older server send an empty part at the end of the file.
func TestFailedRenameIsRepeatedWithEmptyPart(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "file.tempupload"), []byte("0123456789"), 0o640))

	require.Equal(t, http.StatusCreated, serve(newHandler(t, root), newChunk("file", 10, 10, "")).Code)
	requireFileContent(t, filepath.Join(root, "file"), "0123456789")
}

func TestPutAcceptsOnlyEndAndLastByte(t *testing.T) {
	const total = 10
	for _, tc := range []struct {
		size     int
		accepted []int
		expected string
	}{
		{size: 0, accepted: []int{0}, expected: "0"},
		{size: 1, accepted: []int{0, 1}, expected: "1"},
		{size: 5, accepted: []int{4, 5}, expected: "5"},
		{size: total, accepted: []int{total - 1, total}, expected: "9"},
		{size: total + 1, expected: "11"},
	} {
		for offset := range total + 3 {
			t.Run(strconv.Itoa(tc.size)+" at "+strconv.Itoa(offset), func(t *testing.T) {
				root := t.TempDir()
				temp := filepath.Join(root, "file.tempupload")
				before := strings.Repeat("x", tc.size)
				require.NoError(t, os.WriteFile(temp, []byte(before), 0o640))

				rr := serve(newHandler(t, root), newChunk("file", offset, total, "yy"))

				for _, accepted := range tc.accepted {
					if offset == accepted {
						require.NotEqual(t, http.StatusConflict, rr.Code)
						return
					}
				}
				if tc.size == total+1 && offset == total+1 {
					return // Accepted as before: the part starts at the end of the file.
				}
				require.Equal(t, http.StatusConflict, rr.Code)
				require.Equal(t, tc.expected, rr.Header().Get("X-Expected-Offset"))
				requireFileContent(t, temp, before)
				requireNotExist(t, filepath.Join(root, "file"))
			})
		}
	}
}

func TestBodyAtLastByte(t *testing.T) {
	for _, tc := range []struct {
		name string
		body io.Reader
		code int
		want string
	}{
		{name: "empty", body: strings.NewReader(""), code: http.StatusNoContent, want: "01234"},
		{name: "last byte", body: strings.NewReader("4"), code: http.StatusNoContent, want: "01234"},
		{name: "continued", body: strings.NewReader("4567"), code: http.StatusNoContent, want: "01234567"},
		{name: "broken before the first byte", body: iotest.ErrReader(io.ErrUnexpectedEOF), code: http.StatusInternalServerError, want: "01234"},
		{name: "broken later", body: io.MultiReader(strings.NewReader("45"), iotest.ErrReader(io.ErrUnexpectedEOF)), code: http.StatusInternalServerError, want: "012345"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			temp := filepath.Join(root, "file.tempupload")
			require.NoError(t, os.WriteFile(temp, []byte("01234"), 0o640))
			handler := newHandler(t, root)
			req := newChunk("file", 4, 10, "")
			req.Body = io.NopCloser(tc.body)

			rr := serve(handler, req)

			require.Equal(t, tc.code, rr.Code, "body=%q", rr.Body.String())
			requireFileContent(t, temp, tc.want)
			if tc.code == http.StatusNoContent {
				require.Equal(t, strconv.Itoa(len(tc.want)), rr.Header().Get("X-Next-Offset"))
			}
			offset := headOffset(t, handler)
			require.Equal(t, http.StatusCreated, serve(handler, newChunk("file", offset, 10, "0123456789"[offset:])).Code)
			requireFileContent(t, filepath.Join(root, "file"), "0123456789")
		})
	}
}

// The answer to every part is lost: the client sends the part again, or asks for the offset and continues from it.
func TestRepeatedPartsKeepTheData(t *testing.T) {
	const content = "0123456789abcdefghij"
	for _, part := range []int{1, 2, 7} {
		for _, ask := range []bool{false, true} {
			t.Run(strconv.Itoa(part)+" "+strconv.FormatBool(ask), func(t *testing.T) {
				root := t.TempDir()
				handler := newHandler(t, root)
				send := func(offset int) {
					end := min(offset+part, len(content))
					code := serve(handler, newChunk("file", offset, len(content), content[offset:end])).Code
					require.Contains(t, []int{http.StatusCreated, http.StatusNoContent, http.StatusConflict}, code)
				}
				for offset := 0; offset < len(content); offset += part {
					if ask && offset > 0 {
						send(headOffset(t, handler))
					}
					send(offset)
					send(offset)
				}
				if ask {
					for i := 0; i < len(content); i++ {
						if _, err := os.Lstat(filepath.Join(root, "file")); err == nil {
							break
						}
						send(headOffset(t, handler))
					}
				}
				requireFileContent(t, filepath.Join(root, "file"), content)
			})
		}
	}
}

func TestParallelPartsKeepTheData(t *testing.T) {
	const part = 3
	content := strings.Repeat("0123456789", 5)
	root := t.TempDir()
	handler := newHandler(t, root)
	final := filepath.Join(root, "file")

	var wg sync.WaitGroup
	for offset := 0; offset < len(content); offset += part {
		wg.Go(func() {
			end := min(offset+part, len(content))
			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
				if _, err := os.Lstat(final); err == nil {
					return
				}
				serve(handler, newChunk("file", offset, len(content), content[offset:end]))
			}
		})
	}
	wg.Wait()

	requireFileContent(t, final, content)
}
