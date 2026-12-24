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

package dataimport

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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
	"github.com/deckhouse/storage-foundation/common/config"
)

func serverObjects(namespace string, names common.Names, app, cert string) []client.Object {
	object := func(name string, labels map[string]string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels}
	}
	labels := map[string]string{dev1alpha1.LabelApplicationKey: app}
	return []client.Object{
		&appsv1.Deployment{ObjectMeta: object(names.DeployName, labels)},
		&corev1.Service{ObjectMeta: object(names.HeadlessServiceName, labels)},
		&networkingv1.Ingress{ObjectMeta: object(names.IngressResourceName, nil)},
		&corev1.Secret{ObjectMeta: object(names.CASecretName, nil), Data: map[string][]byte{"ca.crt": []byte(cert)}},
	}
}

func assertExist(t *testing.T, c client.Client, want bool, objs ...client.Object) {
	t.Helper()
	for _, obj := range objs {
		err := c.Get(context.Background(), client.ObjectKeyFromObject(obj), obj)
		if want {
			assert.NoError(t, err, "%T must stay", obj)
		} else {
			assert.True(t, apierrors.IsNotFound(err), "%T must be gone, got %v", obj, err)
		}
	}
}

func namesakeExport(name string) *dev1alpha1.DataExport {
	de := &dev1alpha1.DataExport{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name, Finalizers: []string{dev1alpha1.StorageManagerFinalizerName}}}
	de.Spec.Publish = true
	de.Spec.TargetRef = dev1alpha1.DataExportTargetRefSpec{Kind: dev1alpha1.KindPVC, Name: "data"}
	return de
}

// TestReconcile_ChoosesNames runs the first reconcile of this version over a DataImport in every state an older
// one may have left it in.
func TestReconcile_ChoosesNames(t *testing.T) {
	const name = "names"
	legacyNames := common.LegacyImportNames("ns", name)
	importer := map[string]string{dev1alpha1.LabelApplicationKey: dev1alpha1.LabelDataImportValue}
	exporter := map[string]string{dev1alpha1.LabelApplicationKey: dev1alpha1.LabelDataExportValue}
	inModule := func(name string, labels map[string]string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: flowControllerNamespace, Name: name, Labels: labels}
	}
	for title, tt := range map[string]struct {
		mutate     func(*dev1alpha1.DataImport)
		object     client.Object
		wantLegacy bool
	}{
		"new": {},
		"started, but nothing is created yet": {
			mutate: func(di *dev1alpha1.DataImport) {
				di.Finalizers = []string{dev1alpha1.StorageManagerFinalizerName}
				di.Status.Conditions = []metav1.Condition{{Type: string(common.ConditionReady), Status: metav1.ConditionFalse, Reason: string(common.ReasonPending)}}
			},
		},
		"an older version has only created the Deployment": {
			object: &appsv1.Deployment{ObjectMeta: inModule(legacyNames.DeployName, importer)}, wantLegacy: true,
		},
		"an older version has only created the Service": {
			object: &corev1.Service{ObjectMeta: inModule(legacyNames.HeadlessServiceName, importer)}, wantLegacy: true,
		},
		"a DataExport of the same name has a Deployment": {
			object: &appsv1.Deployment{ObjectMeta: inModule(legacyNames.DeployName, exporter)},
		},
	} {
		t.Run(title, func(t *testing.T) {
			di := newPopulateDataImport(name)
			if tt.mutate != nil {
				tt.mutate(di)
			}
			objs := []client.Object{di, wffcStorageClass("wffc"), wffcVolumeSnapshotClass(), exporterImageConfigMap(flowControllerNamespace)}
			if tt.object != nil {
				objs = append(objs, tt.object)
			}
			r, c, _ := newPopulateDataFlowReconciler(t, objs, nil, pendingOnPVCCreateInterceptor())
			want := common.NewImportNames(di.Namespace, di.Name)
			if tt.wantLegacy {
				want = common.LegacyImportNames(di.Namespace, di.Name)
			}

			for range 2 {
				_, err := r.Reconcile(context.Background(), diReq(di))
				require.NoError(t, err)
				assert.Equal(t, want, r.names)
				require.NoError(t, c.Get(context.Background(), client.ObjectKeyFromObject(di), di))
				assert.Equal(t, !tt.wantLegacy, common.HasImportNames(di))
				assertExist(t, c, true, &appsv1.Deployment{ObjectMeta: inModule(want.DeployName, nil)})
			}
		})
	}
}

// TestReconcile_NothingIsCreatedBeforeNamesAreRecorded: otherwise a restart could change the names.
func TestReconcile_NothingIsCreatedBeforeNamesAreRecorded(t *testing.T) {
	di := newPopulateDataImport("names")
	errUpdate := errors.New("the DataImport cannot be updated")
	r, c, _ := newPopulateDataFlowReconciler(t,
		[]client.Object{di, wffcStorageClass("wffc"), wffcVolumeSnapshotClass(), exporterImageConfigMap(flowControllerNamespace)}, nil,
		interceptor.Funcs{Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error { return errUpdate }})

	_, err := r.Reconcile(context.Background(), diReq(di))

	require.ErrorIs(t, err, errUpdate)
	pvcs, deployments := &corev1.PersistentVolumeClaimList{}, &appsv1.DeploymentList{}
	require.NoError(t, c.List(context.Background(), pvcs))
	require.NoError(t, c.List(context.Background(), deployments))
	assert.Empty(t, pvcs.Items)
	assert.Empty(t, deployments.Items)
	require.NoError(t, c.Get(context.Background(), client.ObjectKeyFromObject(di), di))
}

func TestRecordNames_StaleCache(t *testing.T) {
	stale := newPopulateDataImport("names")
	recorded := stale.DeepCopy()
	recorded.Annotations = map[string]string{dev1alpha1.AnnotationGeneratedNamesKey: dev1alpha1.GeneratedNamesImport}
	r, _, _ := newPopulateDataFlowReconciler(t, []client.Object{recorded}, nil,
		interceptor.Funcs{Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
			return errors.New("there is nothing to write")
		}})
	got, err := r.recordNames(context.Background(), stale)
	require.NoError(t, err)
	assert.True(t, common.HasImportNames(got))
}

// TestReconcile_AnnotationRemoved: the names of a running import must not change.
func TestReconcile_AnnotationRemoved(t *testing.T) {
	di := newPopulateDataImport("names")
	r, c, _ := newPopulateDataFlowReconciler(t,
		[]client.Object{di, wffcStorageClass("wffc"), wffcVolumeSnapshotClass(), exporterImageConfigMap(flowControllerNamespace)}, nil, pendingOnPVCCreateInterceptor())
	_, err := r.Reconcile(context.Background(), diReq(di))
	require.NoError(t, err)
	require.NoError(t, c.Get(context.Background(), client.ObjectKeyFromObject(di), di))
	di.Annotations = nil
	require.NoError(t, c.Update(context.Background(), di))

	_, err = r.Reconcile(context.Background(), diReq(di))

	require.NoError(t, err)
	require.NoError(t, c.Get(context.Background(), client.ObjectKeyFromObject(di), di))
	assert.True(t, common.HasImportNames(di))
	deployments := &appsv1.DeploymentList{}
	require.NoError(t, c.List(context.Background(), deployments))
	require.Len(t, deployments.Items, 1)
	assert.Equal(t, common.NewImportNames(di.Namespace, di.Name).DeployName, deployments.Items[0].Name)
}

// TestReconcile_OneServerAfterAnotherScheme: a rollback and an update again, or an annotation added by hand, leave
// servers of both schemes on one scratch PVC. One new server may start after all the others are gone, and the import
// is ready once that server has published itself.
func TestReconcile_OneServerAfterAnotherScheme(t *testing.T) {
	t.Run("new names", func(t *testing.T) { testOneServer(t, true) })
	t.Run("names of an older version", func(t *testing.T) { testOneServer(t, false) })
}

var errTimeout = errors.New("timeout")

func testOneServer(t *testing.T, newNames bool) {
	ctx := context.Background()
	di := newPopulateDataImport("names")
	di.Finalizers = []string{dev1alpha1.StorageManagerFinalizerName}
	di.Status.ServerState = string(common.ServerStateReady)
	di.Status.CA = base64.StdEncoding.EncodeToString([]byte("old"))
	di.Status.URL = common.ServerURL("192.0.2.1")
	// With the names of an older version, the server of the other scheme is ours.
	names, other := common.LegacyImportNames(di.Namespace, di.Name), common.NewImportNames(di.Namespace, di.Name)
	if newNames {
		names, other = other, names
		di.Annotations = map[string]string{dev1alpha1.AnnotationGeneratedNamesKey: dev1alpha1.GeneratedNamesImport}
	}
	own := serverObjects(flowControllerNamespace, names, dev1alpha1.LabelDataImportValue, "old")
	ownDeploy := own[0]
	otherDeploy := serverObjects(flowControllerNamespace, other, dev1alpha1.LabelDataImportValue, "")[0]
	pod := func(name, ip string) *corev1.Pod {
		pod := importerPodFixture(name, flowControllerNamespace, names.PodLabel)
		pod.Status.PodIP = ip
		return pod
	}
	scratch := boundInternalScratchPVC(names.ImportScratchPVCName, flowControllerNamespace)
	otherPod, ownPod := pod("other", "192.0.2.1"), pod("own", "192.0.2.2")
	objs := []client.Object{
		di, wffcStorageClass("wffc"), wffcVolumeSnapshotClass(), exporterImageConfigMap(flowControllerNamespace),
		scratch, otherPod, ownPod, ownDeploy, otherDeploy,
	}
	if !newNames {
		objs = append(objs, own[1]) // Without the Service, the import would go on with the new names.
	}
	r, c, _ := newPopulateDataFlowReconciler(t, objs, nil)
	// The cache never shows the other server.
	base, ok := c.(client.WithWatch)
	require.True(t, ok)
	createTimeouts := 1
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			err := c.Create(ctx, obj, opts...)
			if _, isDeployment := obj.(*appsv1.Deployment); isDeployment && createTimeouts > 0 {
				createTimeouts--
				return errors.Join(err, errTimeout)
			}
			return err
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == other.DeployName {
				return apierrors.NewNotFound(appsv1.Resource("deployments"), key.Name)
			}
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, isPods := list.(*corev1.PodList); isPods {
				return nil
			}
			return c.List(ctx, list, opts...)
		},
	})
	setReady := func(status metav1.ConditionStatus, reason common.ConditionReason) {
		t.Helper()
		meta.SetStatusCondition(&di.Status.Conditions, metav1.Condition{Type: string(common.ConditionReady), Status: status, Reason: string(reason), Message: "set by the test"})
		require.NoError(t, c.Status().Update(ctx, di))
	}
	reconcile := func(wantReady bool) {
		t.Helper()
		result, err := r.Reconcile(ctx, diReq(di))
		require.NoError(t, err)
		assert.Equal(t, dataImportRequeueInterval, result.RequeueAfter)
		require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(di), di))
		assert.Equal(t, wantReady, meta.IsStatusConditionTrue(di.Status.Conditions, string(common.ConditionReady)))
		assertExist(t, c, true, scratch)
	}

	reconcile(false)
	assertExist(t, c, false, ownDeploy, otherDeploy)
	for _, old := range []client.Object{otherPod, ownPod} {
		reconcile(false)
		assertExist(t, c, false, ownDeploy, otherDeploy)
		require.NoError(t, c.Delete(ctx, old))
	}

	setReady(metav1.ConditionTrue, common.ReasonServerReady)
	_, err := r.Reconcile(ctx, diReq(di))
	require.ErrorIs(t, err, errTimeout)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(di), di))
	assert.True(t, meta.IsStatusConditionFalse(di.Status.Conditions, string(common.ConditionReady)), "the old server is gone")
	reconcile(false)
	assertExist(t, c, true, ownDeploy)
	assertExist(t, c, false, otherDeploy)
	reconcile(false)

	require.NoError(t, c.Create(ctx, pod("new", "192.0.2.3")))
	reconcile(false)
	// An error of a reconcile must not hide that the restart is not over.
	setReady(metav1.ConditionFalse, common.ReasonPublishFailed)
	reconcile(false)
	di.Status.CA = base64.StdEncoding.EncodeToString([]byte("new"))
	require.NoError(t, c.Status().Update(ctx, di))
	reconcile(false)
	di.Status.URL = common.ServerURL("192.0.2.3")
	require.NoError(t, c.Status().Update(ctx, di))
	reconcile(true)
	reconcile(true)
	assertExist(t, c, true, ownDeploy)
	assert.NotContains(t, di.Annotations, dev1alpha1.AnnotationReplacedServerCAKey)
}

// TestTeardownImportInfra_NamesOfBothSchemes: after a rollback and an update again, objects of the import may exist
// under the names of both schemes; those of a DataExport must stay.
func TestTeardownImportInfra_NamesOfBothSchemes(t *testing.T) {
	const name = "both"
	for title, app := range map[string]string{
		"left by an older version": dev1alpha1.LabelDataImportValue,
		"of a DataExport":          dev1alpha1.LabelDataExportValue,
	} {
		t.Run(title, func(t *testing.T) {
			di := teardownDataImport(name, dev1alpha1.DataImportModePopulateData)
			di.Status.CA = base64.StdEncoding.EncodeToString([]byte("import"))
			cert := "import"
			if app == dev1alpha1.LabelDataExportValue {
				cert = "export"
			}
			own := serverObjects(teardownControllerNS, common.NewImportNames("ns", name), dev1alpha1.LabelDataImportValue, "import")
			shared := serverObjects(teardownControllerNS, common.LegacyImportNames("ns", name), app, cert)
			r, c, _ := newTeardownReconciler(t, di, append(append([]client.Object{namesakeExport(name)}, own...), shared...), nil)

			_, err := r.teardownImportInfra(context.Background())
			require.NoError(t, err)
			assertExist(t, c, false, own...)
			assertExist(t, c, app == dev1alpha1.LabelDataExportValue, shared...)

			allGone, err := r.teardownImportInfra(context.Background())
			require.NoError(t, err)
			assert.True(t, allGone, "objects of the DataExport must not hold the import")
		})
	}
}

// TestReleaseOrphanedResources_NameTakenByDataExport: the cache still shows the Deployment of the import that is
// gone, while a DataExport already has one of that name.
func TestReleaseOrphanedResources_NameTakenByDataExport(t *testing.T) {
	gone := types.NamespacedName{Namespace: "ns", Name: "gone"}
	name := common.LegacyImportNames(gone.Namespace, gone.Name).DeployName
	cache := fake.NewClientBuilder().WithScheme(teardownScheme(t)).
		WithObjects(&appsv1.Deployment{ObjectMeta: importObjectMeta(teardownControllerNS, name, gone)}).Build()
	exporter := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Namespace: teardownControllerNS, Name: name, Labels: map[string]string{dev1alpha1.LabelApplicationKey: dev1alpha1.LabelDataExportValue},
	}}
	api := fake.NewClientBuilder().WithScheme(teardownScheme(t)).WithObjects(exporter).Build()
	r := &DataImportReconciler{
		Client: interceptor.NewClient(api, interceptor.Funcs{
			List: func(ctx context.Context, _ client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				return cache.List(ctx, list, opts...)
			},
		}),
		Reader: api, Config: &config.Options{ControllerNamespace: teardownControllerNS},
	}

	require.NoError(t, r.releaseOrphanedResources(context.Background(), gone))
	assertExist(t, api, true, exporter)
}
