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

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	iofs "io/fs"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/deckhouse/sds-common-lib/fs/failer"
	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/sds-common-lib/logger"
	"github.com/deckhouse/storage-foundation/common"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/authorization"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/config"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/export_filesystem"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/mock"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/ttl_control"
	"github.com/deckhouse/storage-foundation/images/data-exporter/internal/volumeroot"
)

func createBlockFuzzTest(t assert.TestingT) *fake.OS {
	fsys, err := fake.NewBuilder("/").
		WithFileAtPath("block", os.ModeDevice, fake.RWContentFromString("fake_device_content")).
		Build()
	assert.NoError(t, err)

	return fsys
}

// createFsFuzzTest returns the directory to export:
//
//	dir
//	├── nested_dir (empty)
//	├── nested_file
//	└── nested_link -> ../file
//	dir_link -> ../outer_dir
//	file
//	file_link -> /foo/bar
func createFsFuzzTest(f *testing.F) string {
	top := f.TempDir()
	root := filepath.Join(top, "sharedir")
	require.NoError(f, os.MkdirAll(filepath.Join(root, "dir", "nested_dir"), 0o750))
	require.NoError(f, os.WriteFile(filepath.Join(root, "dir", "nested_file"), []byte("nested_file"), 0o640))
	require.NoError(f, os.Symlink("../file", filepath.Join(root, "dir", "nested_link")))
	require.NoError(f, os.Symlink("../outer_dir", filepath.Join(root, "dir_link")))
	require.NoError(f, os.WriteFile(filepath.Join(root, "file"), []byte("file"), 0o640))
	require.NoError(f, os.Symlink("/foo/bar", filepath.Join(root, "file_link")))
	require.NoError(f, os.Mkdir(filepath.Join(top, "outer_dir"), 0o750))
	require.NoError(f, os.WriteFile(filepath.Join(top, "outer_dir", "file"), []byte("outer"), 0o640))

	return root
}

var errInjected = errors.New("injected failure")

// failingVolume makes operations of the filesystem export fail at random.
type failingVolume struct {
	export_filesystem.Volume
	rand        *rand.Rand
	probability float64
}

func (v *failingVolume) shouldFail() bool { return v.rand.Float64() < v.probability }

func (v *failingVolume) LstatNoSymlinks(name string) (iofs.FileInfo, error) {
	if v.shouldFail() {
		return nil, errInjected
	}
	return v.Volume.LstatNoSymlinks(name)
}

func (v *failingVolume) OpenChecked(name string, flag int, fi iofs.FileInfo) (*os.File, error) {
	if v.shouldFail() {
		return nil, errInjected
	}
	f, err := v.Volume.OpenChecked(name, flag, fi)
	if err == nil && v.shouldFail() {
		// Every operation on the returned file fails.
		_ = f.Close()
	}
	return f, err
}

func (v *failingVolume) Readlink(name string) (string, error) {
	if v.shouldFail() {
		return "", errInjected
	}
	return v.Volume.Readlink(name)
}

func createRequest(
	t *testing.T,
	authType string,
	basicCreds string,
	bearerToken string,
	wrongAuth string,
	rawURL string,
	methodIdx int,
	body []byte,
) *http.Request {
	// Map method index to a broad set of methods (includes unsupported ones)
	methods := []string{
		http.MethodGet,
		http.MethodHead,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
		http.MethodOptions,
		http.MethodTrace,
		http.MethodConnect,
	}

	if methodIdx < 0 {
		methodIdx = -methodIdx
	}
	method := methods[methodIdx%len(methods)]

	// Create request using http.NewRequest to avoid builder panics
	req, err := http.NewRequest(method, rawURL, bytes.NewReader(body))
	if err != nil {
		t.Skip()
	}

	// Set Authorization header based on fuzzed auth type
	switch strings.ToLower(authType) {
	case "basic":
		encoded := base64.StdEncoding.EncodeToString([]byte(basicCreds))
		req.Header.Set("Authorization", "Basic "+encoded)
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	default:
		req.Header.Set("Authorization", wrongAuth)
	}

	return req
}

// FuzzHTTPServer fuzzes the HTTP server endpoints using go-fuzz-headers.
func FuzzHandler(f *testing.F) {
	// Seed corpus with a few URLs and independent data bytes
	// fs
	// regular cases (correct prefix, auth, URL)
	f.Add("bearer", "", "token-123", "", "https://foo.bar/de-ns/de-kind/de-name/api/v1/files/file", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/de-ns/de-kind/de-name/api/v1/files/file", 1, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/file", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/file?attribute=stat&attribute=hash.md5", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/file/", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/bad_file", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/file_link", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir_link", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir_link", 1, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir/", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir/", 1, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/de-ns/de-kind/de-name/api/v1/files/dir/", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir/?attribute=stat&attribute=hash.md5", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir/nested_file", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir/nested_file", 1, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir/nested_file?attribute=hash.md5", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "d", "token-123", "", "https://foo.bar/api/v1/files/dir/nested_link", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir/nested_dir/", 0, []byte("12345"), int64(1234), byte(5))
	f.Add("bearer", "", "token-123", "", "https://foo.bar/api/v1/files/dir/nested_dir", 0, []byte("12345"), int64(1234), byte(5))
	// random cases
	f.Add("basic", "user:pass", "", "", "https://foo.bar/api/v1/files/", 0, []byte("12345"), int64(174757), byte(20))
	f.Add("bearer", "", "dXNlcjpwYXNzd2Q=", "", "https://foo.bar/hello/v1/files/dir/?attribute=stat", 1, []byte("hello"), int64(573558), byte(0))
	f.Add("wrong", "", "", " abcdйцукен///⚺⪣⾓␜ⅷⱦ⣠ⵉ⾛⃚⴦ⶭ", "https://foo.bar/de-ns/de-kind/de-name/api/v1/files/dir_link?attribute=stat&attribute=hash.md5", 2, []byte("qwerty"), int64(88478), byte(255))
	f.Add("basic", "user:pass", "", "", "https://foo.bar/de-ns/de-kind/de-name/api/v1/files/file/", 3, []byte("284756"), int64(8474), byte(100))
	f.Add("bearer", "", "113edec49eaa=", "", "https://foo.bar/de-ns/de-kind/de-name/api/v1/files/../../foo", 0, []byte("84831"), int64(5875), byte(50))
	f.Add("bearer", "", "⡋⃤⣿⋎⭔┛⺗⏯╽", "", "https://foo.bar/de-ns/de-kind/de-name/api/v1/files/ abcdйцукен///⚺⪣⾓␜ⅷⱦ⣠ⵉ⾛⃚⴦ⶭ", 0, []byte("48575"), int64(1234), byte(10))
	// block
	// regular cases
	f.Add("bearer", "", "some-token", "", "https://foo.bar/api/v1/block", 0, []byte("12345"), int64(4567), byte(5))
	f.Add("bearer", "", "some-token", "", "https://foo.bar/api/v1/block", 1, []byte("12345"), int64(4567), byte(5))
	f.Add("bearer", "", "some-token", "", "https://foo.bar/de-ns/de-kind/de-name/api/v1/block", 0, []byte("12345"), int64(4567), byte(5))
	f.Add("bearer", "", "some-token", "", "https://foo.bar/api/v1/block/", 0, []byte("12345"), int64(4567), byte(5))
	f.Add("bearer", "", "some-token", "", "https://foo.bar/api/v1/block/file", 0, []byte("12345"), int64(4567), byte(5))
	// random cases
	f.Add("wrong", "", "", "somerandom", "https://foo.bar/de-ns/de-kind/de-name/api/v1/block", 1, []byte("hello"), int64(2345), byte(4))
	f.Add("basic", "user:password", "", "", "https://foo.bar/api/v1/block/file", 0, []byte("12345"), int64(174757), byte(10))
	f.Add("bearer", "", "113edec49eaa=", "", "https://foo.bar/dir/de-ns/de-kind/de-name/api/v1/block", 1, []byte("hello"), int64(434), byte(0))
	f.Add("bearer", "", "FMfjh84frk=", "", "https://foo.bar/de-ns/de-kind/de-name/api/v1/block/☰∉Ⅿ⏵⡪↿⊡/../⪭⬆⮖Ⰶ⭆⫳✨", 1, []byte("hello"), int64(434), byte(0))

	opt := config.URLOpt{
		DataManagerNamespace:       "de-ns",
		DataManagerTargetKindShort: "de-kind",
		DataManagerTargetName:      "de-name",
	}

	fsys := createBlockFuzzTest(f)
	logger := logger.NewNop()
	volume, err := volumeroot.Open(createFsFuzzTest(f))
	require.NoError(f, err)

	f.Fuzz(func(t *testing.T, authType string, basicCreds string, bearerToken string, wrongAuth string, rawURL string, methodIdx int, body []byte, failSeed int64, failProb byte) {
		iteration := func(t *testing.T) {
			// Failure injection is a decorator around the filesystem now, not a field on the
			// mock, so the handlers are constructed per iteration on top of the wrapped one.
			// Construction itself touches the filesystem, so an injected failure there is a
			// legitimate outcome and ends the iteration rather than failing the test.
			probability := float64(failProb) / 255.0
			exportFS := export_filesystem.NewVolumeExporter(&failingVolume{
				Volume:      volume,
				rand:        rand.New(rand.NewSource(failSeed)),
				probability: probability,
			}, logger)
			failing := failer.NewOS(fsys, failer.NewProbabilityFailer(failSeed, probability))

			exportBlock, err := NewExporterHandler(failing, "/block", config.VolumeModeBlock, logger)
			if err != nil {
				return
			}

			ctrl := gomock.NewController(t)
			k8sClient := mock.NewMockUserAuthorizer(ctrl)
			k8sClient.
				EXPECT().
				AuthenticateUserByToken(gomock.Any(), gomock.Any()).
				Return(true, "user", []string{"group"}, nil).
				AnyTimes()

			k8sClient.
				EXPECT().
				AuthorizeUser(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
				Return(true, "", nil).
				AnyTimes()

			updater := mock.NewMockDataManagerAccessTimestampUpdater(ctrl)
			updater.EXPECT().UpdateAccessTimestamp(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			setter := mock.NewMockDataManagerServerStateSetter(ctrl)
			setter.EXPECT().SetServerState(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			ttlControl, err := ttl_control.NewTTLControl(common.OperationExport, "1m", opt.DataManagerNamespace, opt.DataManagerTargetName, updater, setter, logger)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			ttlControl.Start(ctx, &wg)
			defer func() {
				time.Sleep(3 * time.Minute)
				synctest.Wait()
				cancel()
				wg.Wait()
			}()

			auth := func(handler http.Handler) http.Handler {
				return authorization.Authorize(
					handler,
					k8sClient,
					common.OperationExport,
					opt.DataManagerNamespace,
				)
			}

			{
				// handle fs request
				mux := http.NewServeMux()
				handler := auth(ttlControl.Wrap(exportFS))
				MuxAddFSHandler(mux, opt, handler, logger)

				req := createRequest(t, authType, basicCreds, bearerToken, wrongAuth, rawURL, methodIdx, body)
				rr := httptest.NewRecorder()
				mux.ServeHTTP(rr, req)
			}

			{
				// handle block request
				mux := http.NewServeMux()
				handler := auth(ttlControl.Wrap(exportBlock))
				MuxAddBlockHandler(mux, opt, handler, logger)

				req := createRequest(t, authType, basicCreds, bearerToken, wrongAuth, rawURL, methodIdx, body)
				rr := httptest.NewRecorder()
				mux.ServeHTTP(rr, req)
			}
		}
		synctest.Test(t, iteration)
	})
}
