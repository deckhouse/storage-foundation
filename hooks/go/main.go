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
	"github.com/deckhouse/module-sdk/pkg/app"

	_ "github.com/deckhouse/storage-foundation/hooks/go/020-webhook-certs"
	_ "github.com/deckhouse/storage-foundation/hooks/go/030-remove-finalizers-on-module-delete"
	_ "github.com/deckhouse/storage-foundation/hooks/go/030-snapshot-validation-webhook-certs"
	_ "github.com/deckhouse/storage-foundation/hooks/go/040-vrr-provisioner-rbac"
	_ "github.com/deckhouse/storage-foundation/hooks/go/050-aggregation-api-certs"
	_ "github.com/deckhouse/storage-foundation/hooks/go/060-grants-crd-fields"
	_ "github.com/deckhouse/storage-foundation/hooks/go/060-tls-handshake-ready"
	_ "github.com/deckhouse/storage-foundation/hooks/go/070-dr-webhook-certs"
	_ "github.com/deckhouse/storage-foundation/hooks/go/080-engine-sysext-nodes"
)

func main() {
	app.Run()
}
