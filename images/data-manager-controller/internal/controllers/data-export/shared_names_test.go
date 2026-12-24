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

package dataexport

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
)

// namesakeImport is a published DataImport with the name of the DataExport, started by an older version.
func namesakeImport() *dev1alpha1.DataImport {
	di := &dev1alpha1.DataImport{ObjectMeta: metav1.ObjectMeta{
		Namespace: dataExportNamespace, Name: holderExportName, Finalizers: []string{dev1alpha1.StorageManagerFinalizerName},
	}}
	di.Spec.Publish = true
	return di
}

func serverObjects(names common.Names, app, cert string) []client.Object {
	namespace := createTestConfig().ControllerNamespace
	service, ingress := publicObjects(names, app)
	return []client.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace, Name: names.DeployName, Labels: map[string]string{dev1alpha1.LabelApplicationKey: app},
		}},
		service, ingress,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: names.CASecretName}, Data: map[string][]byte{"ca.crt": []byte(cert)}},
	}
}

// TestDeleteDataExport_NextToDataImport deletes a DataExport while a DataImport of the same name exists.
func TestDeleteDataExport_NextToDataImport(t *testing.T) {
	exportNames := sharedExportNames(holderExportName)
	importNames := common.NewImportNames(dataExportNamespace, holderExportName)
	current := namesakeImport()
	current.Annotations = map[string]string{dev1alpha1.AnnotationGeneratedNamesKey: dev1alpha1.GeneratedNamesImport}
	for name, tt := range map[string]struct {
		dataImport *dev1alpha1.DataImport
		objects    []client.Object
		wantExist  bool
	}{
		"its own objects":                    {current, serverObjects(exportNames, dev1alpha1.LabelDataExportValue, "export"), false},
		"its own objects, legacy DataImport": {namesakeImport(), serverObjects(exportNames, dev1alpha1.LabelDataExportValue, "export"), false},
		"objects of the DataImport":          {current, serverObjects(importNames, dev1alpha1.LabelDataImportValue, "import"), true},
		"objects of the legacy DataImport":   {namesakeImport(), serverObjects(exportNames, dev1alpha1.LabelDataImportValue, "import"), true},
	} {
		t.Run(name, func(t *testing.T) {
			de := sharedExport(holderExportName)
			de.Status.CA = base64.StdEncoding.EncodeToString([]byte("export"))
			r := newPublicReconciler(t, append(tt.objects, de, tt.dataImport, sharedUserPVC(sharedPVName), freeSharedPV())...)
			require.NoError(t, r.Client.Delete(context.Background(), de))

			require.NoError(t, reconcileExport(r, holderExportName))

			for _, obj := range tt.objects {
				assert.Equal(t, tt.wantExist, objectExists(t, r, obj), "%T", obj)
			}
			assert.False(t, objectExists(t, r, de), "the DataImport must not hold the DataExport")
		})
	}
}

// TestDeleteDataExport_IngressDeletionRetried: the Service proves the ownership of the Ingress, so it has to stay
// until the Ingress is gone.
func TestDeleteDataExport_IngressDeletionRetried(t *testing.T) {
	objects := serverObjects(sharedExportNames(holderExportName), dev1alpha1.LabelDataExportValue, "export")
	de := sharedExport(holderExportName)
	r := newPublicReconciler(t, append(objects, de, namesakeImport(), sharedUserPVC(sharedPVName), freeSharedPV())...)
	base, ok := r.Client.(client.WithWatch)
	require.True(t, ok)
	errIngress := errors.New("the Ingress cannot be deleted")
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, isIngress := obj.(*networkingv1.Ingress); isIngress {
				return errIngress
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	require.NoError(t, r.Client.Delete(context.Background(), de))
	require.ErrorIs(t, reconcileExport(r, holderExportName), errIngress)

	r.Client = base
	require.NoError(t, reconcileExport(r, holderExportName))
	for _, obj := range objects[1:3] {
		assert.False(t, objectExists(t, r, obj), "%T", obj)
	}
}

func TestDeleteOrphanedDeployment_OfDataImport(t *testing.T) {
	names := sharedExportNames(holderExportName)
	deploy := serverObjects(names, dev1alpha1.LabelDataImportValue, "")[0]
	r := newPublicReconciler(t, deploy)
	require.NoError(t, r.deleteOrphanedDeployment(context.Background(), dev1alpha1.KindPVCShort, names.HashSuffix))
	assert.True(t, objectExists(t, r, deploy))
}
