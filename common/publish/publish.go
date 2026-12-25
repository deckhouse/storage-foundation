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

package publish

import (
	"context"
	"errors"

	networkingv1 "k8s.io/api/networking/v1"
	kubeerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// ErrTerminating marks a Service or an Ingress that is still being deleted. It cannot be used and has to be
// created again when it is gone.
var ErrTerminating = errors.New("the object is still being deleted")

// Ensures public URL available for deployment
// Shorthand to configure both headless service and ingress
func EnsurePublicURL(ctx context.Context, client client.Client, reader client.Reader, serviceCfg HeadlessServiceCfg, ingressCfg IngressCfg) (string, error) {
	logger := log.FromContext(ctx)
	logger.Info("Ensuring public URL")

	// Checked before any object is created: without a public domain nothing can be published, and a
	// headless Service made for it would only be left behind.
	if _, err := publicDomainFromEnv(); err != nil {
		return "", err
	}

	// Create or update the headless service
	if err := EnsureHeadlessService(ctx, client, reader, serviceCfg); err != nil {
		logger.Error(err, "Failed to ensure headless service")
		return "", err
	}

	// Create or update the ingress for public access
	url, err := EnsureIngressResource(ctx, client, reader, ingressCfg)
	if err != nil {
		logger.Error(err, "Failed to ensure ingress")
		return "", err
	}

	logger.Info("Public URL is ready", "publicURL", url)

	return url, nil
}

// Checks if public URL is ready (Ingress & Headless Service are ready)
// Returns:
// - bool: true if public URL is ready, false if it is not ready
// - error: error if failed to check if public URL is ready
func IsPublishReady(ctx context.Context, client client.Client, ingressName types.NamespacedName) (bool, error) {
	logger := log.FromContext(ctx).WithValues("ingressNamespace", ingressName.Namespace, "ingressName", ingressName.Name)

	ingress := &networkingv1.Ingress{}
	err := client.Get(ctx, ingressName, ingress)
	if err != nil && !kubeerrors.IsNotFound(err) {
		logger.Error(err, "Failed to get Ingress")
		return false, err
	}

	isReady := err == nil && len(ingress.Status.LoadBalancer.Ingress) > 0
	return isReady, nil
}
