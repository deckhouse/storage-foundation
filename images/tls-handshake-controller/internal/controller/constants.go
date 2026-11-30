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

package controller

const (
	ControllerNamespace = "d8-storage-foundation"
	RuntimeSecretName   = "tlshd-runtime"
	NFSNamespace        = "d8-csi-nfs"
	NFSIdentityName     = "tlshd-client-identity"
	NFSHandoverName     = "tlshd-handover"

	ManagedByLabel        = "storage.deckhouse.io/managed-by"
	HandoverUIDAnnotation = "storage.deckhouse.io/handover-uid"
	ChecksumAnnotation    = "storage-foundation.deckhouse.io/checksum"

	ConfigKey            = "tlshd.conf"
	BundleKey            = "ca-bundle.pem"
	ClientCertificateKey = "client.crt"
	ClientPrivateKeyKey  = "client.key"
	ManifestKey          = "manifest.json"
)
