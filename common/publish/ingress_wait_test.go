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

package publish

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// TestEnsureIngressResourceWaitsForIngressMissingFromCache reproduces a client cache that lags behind the
// API server: right after the Ingress is created, a read still does not find it.
func TestEnsureIngressResourceWaitsForIngressMissingFromCache(t *testing.T) {
	t.Setenv("ingressPublicDomain", "%s.example.com")
	t.Setenv("ingressClassName", "nginx")

	synctest.Test(t, func(t *testing.T) {
		cfg := IngressCfg{
			IngressName:      types.NamespacedName{Namespace: "d8-module", Name: "published"},
			OriginIngress:    types.NamespacedName{Namespace: "d8-system", Name: "origin"},
			TargetSecretName: "published-tls",
			Path:             "/user-ns/pvc/my-pvc",
		}
		scheme := runtime.NewScheme()
		require.NoError(t, corev1.AddToScheme(scheme))
		require.NoError(t, networkingv1.AddToScheme(scheme))

		created, missed := false, 0
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&networkingv1.Ingress{
				ObjectMeta: metav1.ObjectMeta{Namespace: cfg.OriginIngress.Namespace, Name: cfg.OriginIngress.Name},
				Spec: networkingv1.IngressSpec{
					TLS: []networkingv1.IngressTLS{{Hosts: []string{"api.example.com"}, SecretName: "origin-tls"}},
				},
			},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: cfg.OriginIngress.Namespace, Name: "origin-tls"}},
		).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if ing, ok := obj.(*networkingv1.Ingress); ok {
					created = true
					ing.Status.LoadBalancer.Ingress = []networkingv1.IngressLoadBalancerIngress{{IP: "192.0.2.1"}}
				}
				return c.Create(ctx, obj, opts...)
			},
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*networkingv1.Ingress); ok && created && missed == 0 && key == cfg.IngressName {
					missed++
					return apierrors.NewNotFound(networkingv1.Resource("ingresses"), key.Name)
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

		url, err := EnsureIngressResource(t.Context(), c, c, cfg)

		require.NoError(t, err)
		assert.Equal(t, 1, missed)
		assert.Equal(t, "https://api.example.com/user-ns/pvc/my-pvc/", url)
	})
}
