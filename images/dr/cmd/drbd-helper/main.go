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
	"context"
	"os"
	"time"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/usermodehelper"
)

// timeout bounds how long the kernel waits for the helper
const timeout = 60 * time.Second

func main() {
	os.Exit(usermodehelper.Run(context.Background(), usermodehelper.RunDir, os.Args[1:], os.Getenv, timeout))
}
