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
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
	"github.com/deckhouse/storage-foundation/common/publish"
)

func publicObjects(names common.Names, app string) (*corev1.Service, *networkingv1.Ingress) {
	namespace := createTestConfig().ControllerNamespace
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Namespace: namespace, Name: names.HeadlessServiceName, Labels: map[string]string{dev1alpha1.LabelApplicationKey: app},
	}}
	return service, &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: names.IngressResourceName}}
}

func newPublicReconciler(t *testing.T, objs ...client.Object) *DataexportReconciler {
	t.Helper()
	scheme := setupTestScheme()
	require.NoError(t, storagev1.AddToScheme(scheme))
	require.NoError(t, networkingv1.AddToScheme(scheme))
	c := newFakeClientWithStatus(t, scheme, objs...)
	return createTestReconciler(c, c, createTestConfig())
}

func objectExists(t *testing.T, r *DataexportReconciler, obj client.Object) bool {
	t.Helper()
	err := r.Client.Get(context.Background(), client.ObjectKeyFromObject(obj), obj)
	if apierrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

// TestDeleteDataExport_PublicResourcesGoneWhenVolumeCannotBeReturned makes the return of the volume fail on
// every reconcile. The public URL must disappear anyway.
func TestDeleteDataExport_PublicResourcesGoneWhenVolumeCannotBeReturned(t *testing.T) {
	service, ingress := publicObjects(sharedExportNames(holderExportName), dev1alpha1.LabelDataExportValue)
	r := newPublicReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV(), service, ingress)
	takeOver(t, r, holderExportName)
	base, ok := r.Client.(client.WithWatch)
	require.True(t, ok)
	errPV := errors.New("the PV cannot be changed")
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if _, isPV := obj.(*corev1.PersistentVolume); isPV {
				return errPV
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if _, isPV := obj.(*corev1.PersistentVolume); isPV {
				return errPV
			}
			return c.Update(ctx, obj, opts...)
		},
	})
	de := sharedExport(holderExportName)
	require.NoError(t, r.Client.Delete(context.Background(), de))

	require.ErrorIs(t, reconcileExport(r, holderExportName), errPV)

	assert.False(t, objectExists(t, r, service))
	assert.False(t, objectExists(t, r, ingress))
	assert.True(t, objectExists(t, r, de), "the finalizer must stay until the volume is returned")
}

// TestDeleteDataExport_VolumeReturnedWhenIngressCannotBeDeleted is the reverse: the volume does not wait for
// the public resources, but the DataExport does.
func TestDeleteDataExport_VolumeReturnedWhenIngressCannotBeDeleted(t *testing.T) {
	service, ingress := publicObjects(sharedExportNames(holderExportName), dev1alpha1.LabelDataExportValue)
	r := newPublicReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV(), service, ingress)
	takeOver(t, r, holderExportName)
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
	de := sharedExport(holderExportName)
	require.NoError(t, r.Client.Delete(context.Background(), de))

	require.ErrorIs(t, reconcileExport(r, holderExportName), errIngress)
	assertVolumeReturned(t, r)
	assert.True(t, objectExists(t, r, de))

	r.Client = base
	require.NoError(t, reconcileExport(r, holderExportName))
	assert.False(t, objectExists(t, r, ingress))
	assert.False(t, objectExists(t, r, de))
}

func TestReconcile_OrphanPublicResources(t *testing.T) {
	names := sharedExportNames("gone")
	key := types.NamespacedName{Namespace: dataExportNamespace, Name: "gone"}

	t.Run("deleted", func(t *testing.T) {
		service, ingress := publicObjects(names, dev1alpha1.LabelDataExportValue)
		r := newPublicReconciler(t, service, ingress)
		require.NoError(t, reconcileExport(r, key.Name))
		assert.False(t, objectExists(t, r, service))
		assert.False(t, objectExists(t, r, ingress))
	})
	t.Run("the Ingress alone is deleted", func(t *testing.T) {
		_, ingress := publicObjects(names, dev1alpha1.LabelDataExportValue)
		r := newPublicReconciler(t, ingress)
		require.NoError(t, reconcileExport(r, key.Name))
		assert.False(t, objectExists(t, r, ingress))
	})
	t.Run("a DataImport with the same name but other generated names does not matter", func(t *testing.T) {
		service, ingress := publicObjects(common.NewNames("VirtualDisk", "disk", key.Namespace, key.Name), dev1alpha1.LabelDataExportValue)
		dataImport := &dev1alpha1.DataImport{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}
		dataImport.Spec.Publish = true
		r := newPublicReconciler(t, service, ingress, dataImport)
		require.NoError(t, reconcileExport(r, key.Name))
		assert.False(t, objectExists(t, r, service))
		assert.False(t, objectExists(t, r, ingress))
	})
	t.Run("those of a DataImport with the same name are kept", func(t *testing.T) {
		service, ingress := publicObjects(names, dev1alpha1.LabelDataImportValue)
		dataImport := &dev1alpha1.DataImport{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}
		dataImport.Spec.Publish = true
		r := newPublicReconciler(t, service, ingress, dataImport)
		require.NoError(t, reconcileExport(r, key.Name))
		assert.True(t, objectExists(t, r, service))
		assert.True(t, objectExists(t, r, ingress))
	})
}

// TestReconcile_OrphanPublicResourcesTakenByDataImport creates a DataImport of the same name right after the
// check for one. It recreates the Service and updates the Ingress, and must keep both.
func TestReconcile_OrphanPublicResourcesTakenByDataImport(t *testing.T) {
	names := sharedExportNames("gone")
	service, ingress := publicObjects(names, dev1alpha1.LabelDataExportValue)
	service.UID, ingress.UID = "orphan-service", "orphan-ingress"
	r := newPublicReconciler(t, service, ingress)
	base, ok := r.Client.(client.WithWatch)
	require.True(t, ok)
	var preconditions []*metav1.Preconditions
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(_ context.Context, _ client.WithWatch, _ client.Object, opts ...client.DeleteOption) error {
			options := (&client.DeleteOptions{}).ApplyOptions(opts)
			preconditions = append(preconditions, options.Preconditions)
			return apierrors.NewConflict(corev1.Resource("objects"), "taken", errors.New("the precondition failed"))
		},
	})

	require.Error(t, reconcileExport(r, "gone"), "the next reconcile has to look again")
	require.NoError(t, base.Delete(context.Background(), ingress))
	require.Error(t, reconcileExport(r, "gone"))

	require.Len(t, preconditions, 2, "the Service tells the owner of the Ingress and must go last")
	for i, uid := range []types.UID{"orphan-ingress", "orphan-service"} {
		require.NotNil(t, preconditions[i])
		assert.Equal(t, uid, *preconditions[i].UID)
		assert.NotEmpty(t, *preconditions[i].ResourceVersion)
	}
}

// TestReconcilePublishResources_PublicURLOnlyWhenServing checks that status.publicURL waits for the route.
func TestReconcilePublishResources_PublicURLOnlyWhenServing(t *testing.T) {
	t.Setenv("ingressPublicDomain", "%s.example.com")
	t.Setenv("ingressClassName", "nginx")
	config := createTestConfig()
	names := sharedExportNames(holderExportName)
	_, ingress := publicObjects(names, dev1alpha1.LabelDataExportValue)
	ingress.Status.LoadBalancer.Ingress = []networkingv1.IngressLoadBalancerIngress{{IP: "192.0.2.1"}}
	r := newPublicReconciler(t, ingress,
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Namespace: config.OriginIngressNamespace, Name: common.OriginIngressName},
			Spec:       networkingv1.IngressSpec{TLS: []networkingv1.IngressTLS{{Hosts: []string{"api.example.com"}, SecretName: "origin-tls"}}},
		},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: config.OriginIngressNamespace, Name: "origin-tls"}},
	)
	de := sharedExport(holderExportName)
	de.Spec.Publish = true

	original := waitPublicURLServing
	t.Cleanup(func() { waitPublicURLServing = original })
	checks, checkErr := 0, publish.ErrPublicURLNotServing
	verification := publish.Verification{Reason: common.ReasonIngressUnreachable, Message: "no answer"}
	waitPublicURLServing = func(context.Context, client.Client, types.NamespacedName, string) (publish.Verification, error) {
		checks++
		return verification, checkErr
	}

	require.ErrorIs(t, r.reconcilePublishResources(context.Background(), de, names, false), publish.ErrPublicURLNotServing)
	assert.Empty(t, de.Status.PublicURL)
	ready := meta.FindStatusCondition(de.Status.Conditions, string(common.ConditionReady))
	require.NotNil(t, ready)
	assert.Equal(t, string(common.ReasonPublishFailed), ready.Reason)

	meta.SetStatusCondition(&de.Status.Conditions, metav1.Condition{
		Type: string(common.ConditionReady), Status: metav1.ConditionTrue, Reason: string(common.ReasonServerReady), Message: readyMessage,
	})
	conditionTypes := len(de.Status.Conditions)
	checkErr = nil
	require.NoError(t, r.reconcilePublishResources(context.Background(), de, names, false))
	assert.Equal(t, "https://api.example.com/"+dataExportNamespace+"/pvc/"+testUserPVCName+"/", de.Status.PublicURL)

	require.NoError(t, r.reconcilePublishResources(context.Background(), de, names, false))
	assert.Equal(t, 2, checks, "a URL that is already published is not checked again")
	assertReady := func(message string) {
		t.Helper()
		ready := meta.FindStatusCondition(de.Status.Conditions, string(common.ConditionReady))
		require.NotNil(t, ready)
		assert.Equal(t, metav1.ConditionTrue, ready.Status)
		assert.Equal(t, string(common.ReasonServerReady), ready.Reason)
		assert.Equal(t, message, ready.Message)
		assert.Len(t, de.Status.Conditions, conditionTypes, "the CRD of an older version must accept the status")
	}
	assertReady(readyMessage + ". no answer")

	// A failure replaced the remark, and the reconcile after it sets the usual message.
	setReadyMessage(de, readyMessage)
	require.NoError(t, r.reconcilePublishResources(context.Background(), de, names, true))
	assertReady(readyMessage + ". no answer")
	assert.Equal(t, 3, checks)

	de.Status.PublicURL = ""
	verification = publish.Verification{Verified: true, Reason: common.ReasonServerReached}
	require.NoError(t, r.reconcilePublishResources(context.Background(), de, names, false))
	assertReady(readyMessage)

	setReadyMessage(de, readyMessage+". no answer")
	de.Spec.Publish = false
	require.NoError(t, r.reconcilePublishResources(context.Background(), de, names, false))
	assert.Empty(t, de.Status.PublicURL)
	assertReady(readyMessage)
}

func TestReconcilePodReadyResources_MissingDeployment(t *testing.T) {
	r := newPublicReconciler(t)
	de := sharedExport(holderExportName)
	de.Spec.Publish = true
	de.Status.PublicURL = "https://api.example.com/published/"
	meta.SetStatusCondition(&de.Status.Conditions, metav1.Condition{
		Type: string(common.ConditionReady), Status: metav1.ConditionTrue, Reason: string(common.ReasonServerReady),
	})

	require.NoError(t, r.reconcilePodReadyResources(context.Background(), de, sharedExportNames(holderExportName)))

	assert.True(t, meta.IsStatusConditionFalse(de.Status.Conditions, string(common.ConditionReady)))
	assert.Empty(t, de.Status.PublicURL)
}

// TestDeleteDataExport_IngressDeletedWhenServiceCannotBe keeps the public route from surviving a Service that
// cannot be deleted.
func TestDeleteDataExport_IngressDeletedWhenServiceCannotBe(t *testing.T) {
	service, ingress := publicObjects(sharedExportNames(holderExportName), dev1alpha1.LabelDataExportValue)
	r := newPublicReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV(), service, ingress)
	takeOver(t, r, holderExportName)
	base, ok := r.Client.(client.WithWatch)
	require.True(t, ok)
	errService := errors.New("the Service cannot be deleted")
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, isService := obj.(*corev1.Service); isService {
				return errService
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	de := sharedExport(holderExportName)
	require.NoError(t, r.Client.Delete(context.Background(), de))

	require.ErrorIs(t, reconcileExport(r, holderExportName), errService)

	assert.False(t, objectExists(t, r, ingress))
	assertVolumeReturned(t, r)
	assert.True(t, objectExists(t, r, de))
}

// TestDeleteDataExport_KeepsPublicResourcesOfDataImport deletes a DataExport next to a published DataImport of
// the same name, while the Deployment they share cannot be deleted: the DataImport must stay reachable.
func TestDeleteDataExport_KeepsPublicResourcesOfDataImport(t *testing.T) {
	for name, published := range map[string]bool{"published DataImport": true, "DataImport is not published": false} {
		t.Run(name, func(t *testing.T) {
			names := sharedExportNames(holderExportName)
			service, ingress := publicObjects(names, dev1alpha1.LabelDataImportValue)
			deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: createTestConfig().ControllerNamespace, Name: names.DeployName}}
			dataImport := &dev1alpha1.DataImport{ObjectMeta: metav1.ObjectMeta{Namespace: dataExportNamespace, Name: holderExportName}}
			dataImport.Spec.Publish = published
			r := newPublicReconciler(t, sharedExport(holderExportName), sharedUserPVC(sharedPVName), freeSharedPV(), service, ingress, deploy, dataImport)
			base, ok := r.Client.(client.WithWatch)
			require.True(t, ok)
			errDeploy := errors.New("the Deployment cannot be deleted")
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					if _, isDeploy := obj.(*appsv1.Deployment); isDeploy {
						return errDeploy
					}
					return c.Delete(ctx, obj, opts...)
				},
			})
			require.NoError(t, r.Client.Delete(context.Background(), sharedExport(holderExportName)))

			require.ErrorIs(t, reconcileExport(r, holderExportName), errDeploy)

			assert.Equal(t, published, objectExists(t, r, service))
			assert.Equal(t, published, objectExists(t, r, ingress))
		})
	}
}
