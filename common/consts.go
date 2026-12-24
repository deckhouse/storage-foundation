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

package common

// List of common constants, but not related to CRD schema
const (
	FileServerPort           = 8085
	ServiceAccountController = "controller"
	ServiceAccountServer     = "data-exporter"
	ImagePullSecretsName     = "storage-foundation-module-registry"
	CongigMapName            = "data-exporter-image" // TODO: rename config map
	DummyJobConfigMapName    = "dummy-image"

	BlockMountPath      = "/mnt/block-storage"
	FilesystemMountPath = "/mnt/filesystem-storage"

	// DataServerHeader is set by the data server on each of its responses. The controller uses it to tell the
	// server from everything else that can answer on the public host.
	DataServerHeader = "X-Data-Server"

	IngressSecretName      = "data-exporter-ingress-secret"
	OriginIngressNamespace = "d8-user-authn"
	OriginIngressName      = "kubernetes-api"
)

type Operation string

const (
	OperationExport Operation = "export"
	OperationImport Operation = "import"
)
