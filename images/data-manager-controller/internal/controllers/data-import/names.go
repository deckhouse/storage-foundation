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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
	"github.com/deckhouse/storage-foundation/common"
)

// recordNames gives a DataImport the names of common.NewImportNames, by writing the annotation before anything is
// created under them. A DataImport that already has a Deployment or a Service of an older version keeps the names of
// common.LegacyImportNames. The objects decide, so an annotation that somebody removed is written again. It returns
// the DataImport to go on with, or nil if it is gone.
func (r *DataImportReconciler) recordNames(ctx context.Context, dataImport *dev1alpha1.DataImport) (*dev1alpha1.DataImport, error) {
	if hasFinalNames(dataImport) {
		return dataImport, nil
	}

	// The cache may be behind our own write.
	fresh := &dev1alpha1.DataImport{}
	if err := r.Reader.Get(ctx, client.ObjectKeyFromObject(dataImport), fresh); err != nil {
		if client.IgnoreNotFound(err) == nil {
			return nil, nil
		}
		return nil, fmt.Errorf("get DataImport: %w", err)
	}
	if hasFinalNames(fresh) {
		return fresh, nil
	}

	legacy, err := r.hasLegacyObjects(ctx, fresh)
	if err != nil {
		return nil, err
	}
	if legacy {
		return fresh, nil
	}

	if fresh.Annotations == nil {
		fresh.Annotations = map[string]string{}
	}
	fresh.Annotations[dev1alpha1.AnnotationGeneratedNamesKey] = dev1alpha1.GeneratedNamesImport
	if err := r.Client.Update(ctx, fresh); err != nil {
		return nil, fmt.Errorf("record the generated names of DataImport: %w", err)
	}
	return fresh, nil
}

// hasFinalNames reports whether there is nothing to choose: the names are recorded, or nothing will be created any
// more. The cleanup looks for the names of both schemes.
func hasFinalNames(dataImport *dev1alpha1.DataImport) bool {
	return common.HasImportNames(dataImport) || dataImport.DeletionTimestamp != nil || common.Phase(dataImport.Status.Phase).IsTerminal()
}

// hasLegacyObjects reports whether the import has a Deployment or a Service under the names of an older version. The
// Ingress comes after the Service, and the CA secret after the Deployment.
func (r *DataImportReconciler) hasLegacyObjects(ctx context.Context, dataImport *dev1alpha1.DataImport) (bool, error) {
	names := common.LegacyImportNames(dataImport.Namespace, dataImport.Name)
	for name, obj := range map[string]client.Object{
		names.DeployName:          &appsv1.Deployment{},
		names.HeadlessServiceName: &corev1.Service{},
	} {
		err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: name}, obj)
		if client.IgnoreNotFound(err) != nil {
			return false, fmt.Errorf("look for objects of an older version: %w", err)
		}
		if err == nil && obj.GetLabels()[dev1alpha1.LabelApplicationKey] == dev1alpha1.LabelDataImportValue {
			return true, nil
		}
	}
	return false, nil
}

func (r *DataImportReconciler) setRestarting() {
	meta.SetStatusCondition(&r.dataImport.Status.Conditions, metav1.Condition{
		Type:               string(common.ConditionReady),
		Status:             metav1.ConditionFalse,
		Reason:             string(common.ReasonPending),
		Message:            "Waiting for the upload server to start",
		ObservedGeneration: r.dataImport.Generation,
	})
}

// prepareServer makes sure that the upload server about to be started is the only one on the scratch PVC. An older
// version starts a server under the names of the other scheme after a rollback; left alone, it would expire the
// import while the client uploads to ours. Both servers are stopped then, because each of them publishes its own CA
// in the status. Nothing is read from the cache, which may not show the other server yet. It reports whether old
// servers are still there and the import has to wait.
func (r *DataImportReconciler) prepareServer(ctx context.Context) (bool, error) {
	started := false
	for _, names := range r.allNames() {
		deploy := &appsv1.Deployment{}
		err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Config.ControllerNamespace, Name: names.DeployName}, deploy)
		if client.IgnoreNotFound(err) != nil {
			return false, fmt.Errorf("get Deployment %s: %w", names.DeployName, err)
		}
		if err != nil || deploy.Labels[dev1alpha1.LabelApplicationKey] != dev1alpha1.LabelDataImportValue {
			continue
		}
		if names.DeployName != r.names.DeployName {
			_, err := r.stopImporter(ctx)
			return true, err
		}
		started = deploy.DeletionTimestamp == nil
	}
	if started {
		return false, nil
	}

	gone, err := r.importerPodsGone(ctx)
	if err != nil || !gone {
		return true, err
	}
	// Recorded before the new server is created: from here on, the status describes a server that is gone.
	return false, r.recordReplacedServer(ctx)
}

// recordReplacedServer keeps the hash of status.ca if a server has published it.
func (r *DataImportReconciler) recordReplacedServer(ctx context.Context) error {
	return r.updateAnnotations(ctx, func(fresh *dev1alpha1.DataImport) {
		if common.ServerState(fresh.Status.ServerState) == common.ServerStateReady {
			metav1.SetMetaDataAnnotation(&fresh.ObjectMeta, dev1alpha1.AnnotationReplacedServerCAKey, caHash(fresh.Status.CA))
		}
	})
}

// isRestarting reports whether the status may still describe the replaced server. It forgets that server once the
// status has another CA, which every start of a server generates, and the address of a pod that runs now.
func (r *DataImportReconciler) isRestarting(ctx context.Context) (bool, error) {
	replaced, ok := r.dataImport.Annotations[dev1alpha1.AnnotationReplacedServerCAKey]
	if !ok {
		return false, nil
	}
	if r.dataImport.Status.CA == "" || caHash(r.dataImport.Status.CA) == replaced {
		return true, nil
	}

	pods, err := r.importerPods(ctx)
	if err != nil {
		return false, err
	}
	for i := range pods {
		if pods[i].Status.PodIP != "" && pods[i].DeletionTimestamp == nil && r.dataImport.Status.URL == common.ServerURL(pods[i].Status.PodIP) {
			return false, r.updateAnnotations(ctx, func(fresh *dev1alpha1.DataImport) {
				delete(fresh.Annotations, dev1alpha1.AnnotationReplacedServerCAKey)
			})
		}
	}
	return true, nil
}

func caHash(ca string) string {
	sum := sha256.Sum256([]byte(ca))
	return hex.EncodeToString(sum[:8])
}

// updateAnnotations writes the annotations at once, unlike the status, which is written when the reconcile ends.
func (r *DataImportReconciler) updateAnnotations(ctx context.Context, change func(*dev1alpha1.DataImport)) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh := &dev1alpha1.DataImport{}
		if err := r.Reader.Get(ctx, client.ObjectKeyFromObject(r.dataImport), fresh); err != nil {
			return err
		}
		before := maps.Clone(fresh.Annotations)
		change(fresh)
		if !maps.Equal(before, fresh.Annotations) {
			if err := r.Client.Update(ctx, fresh); err != nil {
				return err
			}
		}
		r.dataImport.Annotations = fresh.Annotations
		return nil
	})
	if err != nil {
		return fmt.Errorf("update the annotations of DataImport: %w", err)
	}
	return nil
}

// allNames returns the names of the import and those of the other scheme: after a rollback and an update again,
// objects may exist under both.
func (r *DataImportReconciler) allNames() []common.Names {
	return []common.Names{
		common.NewImportNames(r.dataImport.Namespace, r.dataImport.Name),
		common.LegacyImportNames(r.dataImport.Namespace, r.dataImport.Name),
	}
}

// dataExportSharingNames returns the DataExport that has the same generated names, or nil.
func (r *DataImportReconciler) dataExportSharingNames(ctx context.Context, names common.Names) (*dev1alpha1.DataExport, error) {
	if names.DeployName != common.LegacyImportNames(r.dataImport.Namespace, r.dataImport.Name).DeployName {
		return nil, nil
	}
	return common.LivePVCDataExport(ctx, r.Reader, client.ObjectKeyFromObject(r.dataImport))
}
