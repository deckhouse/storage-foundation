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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// Without a public domain nothing can be published, so EnsurePublicURL must fail before it creates the
// headless Service: one made for a publish that cannot happen would only be left behind.
func TestEnsurePublicURLWithoutPublicDomainCreatesNothing(t *testing.T) {
	t.Setenv("ingressPublicDomain", "")
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	svc := types.NamespacedName{Namespace: "d8", Name: "headless"}

	_, err := EnsurePublicURL(context.Background(), c, c,
		HeadlessServiceCfg{ServiceName: svc, DeploymentName: "server", LabelApplicationValue: "test"},
		IngressCfg{})

	require.ErrorIs(t, err, ErrPublicDomainNotConfigured)
	err = c.Get(context.Background(), svc, &corev1.Service{})
	assert.True(t, apierrors.IsNotFound(err), "headless Service must not be created, got err=%v", err)
}
