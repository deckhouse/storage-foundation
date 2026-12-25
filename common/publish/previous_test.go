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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

var (
	previousServiceCfg = HeadlessServiceCfg{ServiceName: types.NamespacedName{Namespace: "d8-module", Name: "published"}, PodLabel: "pod", LabelApplicationValue: "data-exporter"}
	previousIngressCfg = IngressCfg{
		IngressName:      types.NamespacedName{Namespace: "d8-module", Name: "published"},
		OriginIngress:    types.NamespacedName{Namespace: "d8-system", Name: "origin"},
		TargetSecretName: "published-tls",
		Path:             "/user-ns/pvc/my-pvc",
	}
)

func previousClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	t.Setenv("ingressPublicDomain", "%s.example.com")
	t.Setenv("ingressClassName", "nginx")
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, networkingv1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objs,
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Namespace: "d8-system", Name: "origin"},
			Spec:       networkingv1.IngressSpec{TLS: []networkingv1.IngressTLS{{Hosts: []string{"api.example.com"}, SecretName: "origin-tls"}}},
		},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "d8-system", Name: "origin-tls"}},
	)...).Build()
}

func previousIngress() *networkingv1.Ingress {
	pathType := networkingv1.PathTypeImplementationSpecific
	ingress := makeIngress(previousIngressCfg, "api.example.com", previousIngressCfg.Path, &pathType, "nginx", "console.example.com")
	ingress.Status.LoadBalancer.Ingress = []networkingv1.IngressLoadBalancerIngress{{IP: "192.0.2.1"}}
	return ingress
}

func TestEnsurePublicURL_PreviousObjectTerminating(t *testing.T) {
	now := metav1.Now()
	service, ingress := makeHeadlessService(previousServiceCfg), previousIngress()
	for name, obj := range map[string]client.Object{"service": service, "ingress": ingress} {
		t.Run(name, func(t *testing.T) {
			obj.SetDeletionTimestamp(&now)
			obj.SetFinalizers([]string{"example.com/hold"})
			c := previousClient(t, obj)
			url, err := EnsurePublicURL(t.Context(), c, c, previousServiceCfg, previousIngressCfg)
			require.ErrorIs(t, err, ErrTerminating)
			assert.Empty(t, url)
		})
	}
}

// TestEnsurePublicURL_CacheShowsDeleted: the objects are created although the cache still has the previous ones.
func TestEnsurePublicURL_CacheShowsDeleted(t *testing.T) {
	stale := previousClient(t, makeHeadlessService(previousServiceCfg), previousIngress())
	api := interceptor.NewClient(previousClient(t).(client.WithWatch), interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if ingress, ok := obj.(*networkingv1.Ingress); ok {
				ingress.Status = previousIngress().Status
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	cached := interceptor.NewClient(api, interceptor.Funcs{
		Get: func(ctx context.Context, _ client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			return stale.Get(ctx, key, obj, opts...)
		},
	})

	_, err := EnsurePublicURL(t.Context(), cached, api, previousServiceCfg, previousIngressCfg)

	require.NoError(t, err)
	assert.NoError(t, api.Get(t.Context(), previousServiceCfg.ServiceName, &corev1.Service{}))
	assert.NoError(t, api.Get(t.Context(), previousIngressCfg.IngressName, &networkingv1.Ingress{}))
}

// TestEnsurePublicURL_IngressDeletedWhileWaiting: the Ingress starts to be deleted after the first look at it.
func TestEnsurePublicURL_IngressDeletedWhileWaiting(t *testing.T) {
	reads := 0
	c := interceptor.NewClient(previousClient(t, previousIngress()).(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := c.Get(ctx, key, obj, opts...); err != nil {
				return err
			}
			if key == previousIngressCfg.IngressName {
				if reads++; reads > 1 {
					now := metav1.Now()
					obj.SetDeletionTimestamp(&now)
				}
			}
			return nil
		},
	})

	url, err := EnsurePublicURL(t.Context(), c, c, previousServiceCfg, previousIngressCfg)

	require.ErrorIs(t, err, ErrTerminating)
	assert.Empty(t, url)
	assert.Equal(t, 2, reads)
}
