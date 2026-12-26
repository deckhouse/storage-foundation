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

package test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"golang.org/x/sys/unix"
)

func AssertHeader(t *testing.T, response *http.Response, name string, expected string) {
	header, ok := response.Header[name]
	if ok {
		expected := []string{expected}
		assert.Equal(t, expected, header)
	} else {
		assert.Fail(t, fmt.Sprintf("%s header is missing", name))
	}
}

func AssertNoHeader(t *testing.T, response *http.Response, name string) {
	_, ok := response.Header[name]
	if ok {
		assert.Fail(t, fmt.Sprintf("Unexpected header %s presents", name))
	}
}

func AssertFileContent(t *testing.T, reader io.ReadCloser, expected []byte) {
	buf := make([]byte, len(expected))
	n, err := reader.Read(buf)
	if err != nil && err != io.EOF {
		panic("Error reading from Reader")
	}

	if n != len(expected) {
		t.Errorf("Invalid buffer length: actual %d, expected %d", n, len(expected))
	}

	if !bytes.Equal(buf[:n], expected) {
		t.Error("Invalid buffer content")
	}
}

// WhileSwapping calls fn again and again while another goroutine keeps exchanging the entries a and b.
func WhileSwapping(t *testing.T, a, b string, fn func()) {
	t.Helper()

	exchange := func() error {
		return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
	}
	stop := make(chan struct{})
	done := make(chan error, 1)
	var swaps atomic.Int64
	go func() {
		for ; ; swaps.Add(1) {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := exchange(); err != nil {
				done <- err
				return
			}
		}
	}()
	defer func() {
		close(stop)
		if err := <-done; err != nil {
			t.Errorf("exchange %s and %s: %v", a, b, err)
		}
	}()

	// Calls that ran between two exchanges prove nothing, so only those that overlapped one count.
	overlapped := 0
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline) || overlapped < 100; {
		if time.Now().After(deadline.Add(time.Minute)) {
			t.Fatalf("only %d calls overlapped an exchange", overlapped)
		}
		before := swaps.Load()
		fn()
		if swaps.Load() != before {
			overlapped++
		}
	}
}
