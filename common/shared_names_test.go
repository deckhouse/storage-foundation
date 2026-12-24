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

package common

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	kubeerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
)

func TestNewImportNames(t *testing.T) {
	namespace, name := strings.Repeat("n", 63), strings.Repeat("i", 253)
	names, legacy := NewImportNames(namespace, name), LegacyImportNames(namespace, name)

	for _, short := range []string{
		dev1alpha1.KindPVCShort, dev1alpha1.KindVirtualDiskShort, dev1alpha1.KindVolumeSnapshotShort,
		dev1alpha1.KindVirtualDiskSnapshotShort, dev1alpha1.KindSnapshotShort,
	} {
		export := NewNamesFromShort(short, name, namespace, name)
		assert.NotEqual(t, export.DeployName, names.DeployName)
		assert.NotEqual(t, export.HeadlessServiceName, names.HeadlessServiceName)
		assert.NotEqual(t, export.IngressResourceName, names.IngressResourceName)
		assert.NotEqual(t, export.CASecretName, names.CASecretName)
		assert.NotEqual(t, export.TargetKindShort, names.TargetKindShort, "it is a part of the URL path")
	}
	for _, generated := range []string{names.DeployName, names.HeadlessServiceName, names.IngressResourceName, names.CASecretName, names.ImportScratchPVCName, names.PodLabel} {
		assert.Empty(t, validation.IsDNS1035Label(generated), generated)
	}

	// An older controller looks for these two after a rollback.
	assert.Equal(t, legacy.ImportScratchPVCName, names.ImportScratchPVCName)
	assert.Equal(t, legacy.DeployName, names.PodLabel)
}

func TestDeleteCASecret(t *testing.T) {
	key := types.NamespacedName{Namespace: "d8", Name: "ca"}
	ours := base64.StdEncoding.EncodeToString([]byte("ours"))
	for name, tt := range map[string]struct {
		cert, ownCA string
		otherUses   bool
		wantDeleted bool
	}{
		"our certificate, the other transfer waits to write its own": {"ours", ours, true, true},
		"a certificate of the other transfer":                        {"theirs", ours, true, false},
		"we never published a certificate":                           {"theirs", "", true, false},
		"nobody else has the name":                                   {"stale", ours, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}, Data: map[string][]byte{"ca.crt": []byte(tt.cert)}}
			c := fake.NewClientBuilder().WithObjects(secret).Build()
			deleted, err := DeleteCASecret(context.Background(), c, c, key, tt.ownCA, func(context.Context) (bool, error) { return tt.otherUses, nil })
			require.NoError(t, err)
			assert.Equal(t, tt.wantDeleted, deleted)
			err = c.Get(context.Background(), key, secret)
			assert.Equal(t, tt.wantDeleted, kubeerrors.IsNotFound(err))
		})
	}
}

// TestDeleteCASecret_TakenOver changes the Secret after it was found to have no other user.
func TestDeleteCASecret_TakenOver(t *testing.T) {
	key := types.NamespacedName{Namespace: "d8", Name: "ca"}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, UID: "ca-uid"}}
	base := fake.NewClientBuilder().WithObjects(secret).Build()
	var got *metav1.Preconditions
	c := interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(_ context.Context, _ client.WithWatch, _ client.Object, opts ...client.DeleteOption) error {
			got = (&client.DeleteOptions{}).ApplyOptions(opts).Preconditions
			return kubeerrors.NewConflict(corev1.Resource("secrets"), key.Name, nil)
		},
	})
	before := &corev1.Secret{}
	require.NoError(t, base.Get(context.Background(), key, before))

	_, err := DeleteCASecret(context.Background(), c, base, key, "", func(ctx context.Context) (bool, error) {
		changed := before.DeepCopy()
		changed.Data = map[string][]byte{"ca.crt": []byte("theirs")}
		return false, base.Update(ctx, changed)
	})

	require.Error(t, err)
	require.NotNil(t, got)
	assert.Equal(t, before.UID, *got.UID)
	assert.Equal(t, before.ResourceVersion, *got.ResourceVersion, "the Secret must be deleted only as it was read")
}
