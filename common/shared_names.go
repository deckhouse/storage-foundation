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
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	kubeerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	dev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
)

// A DataImport started by an older version (see LegacyImportNames) shares the names of its Deployment, Service,
// Ingress and CA Secret with a DataExport of a PersistentVolumeClaim of the same namespace and name. The functions
// below delete an object under such a name only if it does not belong to the transfer of the other kind.

// HasImportNames reports whether a DataImport has the names of NewImportNames.
func HasImportNames(dataImport *dev1alpha1.DataImport) bool {
	return dataImport.Annotations[dev1alpha1.AnnotationGeneratedNamesKey] == dev1alpha1.GeneratedNamesImport
}

// IsForeign reports whether an object carries the app label of the other kind. An object without the label
// counts as own.
func IsForeign(obj client.Object, app string) bool {
	label, ok := obj.GetLabels()[dev1alpha1.LabelApplicationKey]
	return ok && label != app
}

// LegacyDataImport returns the DataImport of that name if it may use the names of LegacyImportNames, or nil.
func LegacyDataImport(ctx context.Context, reader client.Reader, name types.NamespacedName) (*dev1alpha1.DataImport, error) {
	dataImport := &dev1alpha1.DataImport{}
	if err := reader.Get(ctx, name, dataImport); err != nil {
		if kubeerrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to check for a DataImport of the same name: %w", err)
	}
	if HasImportNames(dataImport) || !usesNames(dataImport, dataImport.Status.Phase) {
		return nil, nil
	}
	return dataImport, nil
}

// LivePVCDataExport returns the DataExport of that name if it may use the names of LegacyImportNames, or nil.
func LivePVCDataExport(ctx context.Context, reader client.Reader, name types.NamespacedName) (*dev1alpha1.DataExport, error) {
	dataExport := &dev1alpha1.DataExport{}
	if err := reader.Get(ctx, name, dataExport); err != nil {
		if kubeerrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to check for a DataExport of the same name: %w", err)
	}
	if dataExport.Spec.TargetRef.Group != "" || dataExport.Spec.TargetRef.Kind != dev1alpha1.KindPVC ||
		!usesNames(dataExport, dataExport.Status.Phase) {
		return nil, nil
	}
	return dataExport, nil
}

// usesNames is false once nothing of the transfer is left to run or to clean up.
func usesNames(obj client.Object, phase string) bool {
	return !Phase(phase).IsTerminal() || ContainsString(obj.GetFinalizers(), dev1alpha1.StorageManagerFinalizerName)
}

// SharedPublicResources describes the Service and the Ingress to delete.
type SharedPublicResources struct {
	Service, Ingress types.NamespacedName
	// App is the app label of the transfer that deletes them.
	App string
	// OtherPublished reports whether a published transfer of the other kind uses the same names.
	OtherPublished func(ctx context.Context) (bool, error)
}

// DeletePublicResources deletes the Ingress and the Service unless they belong to the transfer of the other kind.
// The app label of the Service tells the owner of both; without a Service they are left to the other transfer if
// it is published. The Service is therefore deleted last, and only once the Ingress is gone. It reports whether
// anything was deleted.
//
// An object is deleted only if every reader finds it; the last reader must not be a cache. It is read before
// the owner is checked and deleted only in the state it was read in: the other transfer, taking the names over
// meanwhile, either makes new objects or changes these, and keeps them in both cases.
func DeletePublicResources(ctx context.Context, c client.Client, readers []client.Reader, res SharedPublicResources) (bool, error) {
	ingress := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: res.Ingress.Namespace, Name: res.Ingress.Name}}
	ingressDeleted, err := deletePublicResource(ctx, c, readers, ingress, res)
	if err != nil {
		return false, err
	}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: res.Service.Namespace, Name: res.Service.Name}}
	serviceDeleted, err := deletePublicResource(ctx, c, readers, service, res)
	return ingressDeleted || serviceDeleted, err
}

func deletePublicResource(ctx context.Context, c client.Client, readers []client.Reader, obj client.Object, res SharedPublicResources) (bool, error) {
	key := client.ObjectKeyFromObject(obj)
	for _, reader := range readers {
		if err := reader.Get(ctx, key, obj); err != nil {
			if kubeerrors.IsNotFound(err) {
				return false, nil
			}
			return false, fmt.Errorf("failed to get %T %s: %w", obj, key, err)
		}
	}

	service := &corev1.Service{}
	err := readers[len(readers)-1].Get(ctx, res.Service, service)
	if client.IgnoreNotFound(err) != nil {
		return false, fmt.Errorf("failed to get Service %s: %w", res.Service, err)
	}
	if err != nil || service.Labels[dev1alpha1.LabelApplicationKey] != res.App {
		published, err := res.OtherPublished(ctx)
		if err != nil {
			return false, err
		}
		if published {
			log.FromContext(ctx).V(1).Info("Keeping a public resource of the transfer of the other kind", "name", key)
			return false, nil
		}
	}
	return deleteAsRead(ctx, c, obj)
}

// DeleteCASecret deletes the CA Secret of a transfer whose status.ca is ownCA. A Secret with another certificate is
// kept if otherUses reports a transfer of the other kind with the same names. The reader must not be a cache. It
// reports whether the Secret was deleted.
func DeleteCASecret(ctx context.Context, c client.Client, reader client.Reader, name types.NamespacedName, ownCA string, otherUses func(ctx context.Context) (bool, error)) (bool, error) {
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, name, secret); err != nil {
		if kubeerrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to get CA Secret %s: %w", name, err)
	}
	if ownCA == "" || base64.StdEncoding.EncodeToString(secret.Data["ca.crt"]) != ownCA {
		used, err := otherUses(ctx)
		if err != nil {
			return false, err
		}
		if used {
			log.FromContext(ctx).V(1).Info("Keeping the CA Secret of the transfer of the other kind", "name", name)
			return false, nil
		}
	}
	return deleteAsRead(ctx, c, secret)
}

// deleteAsRead deletes an object only if it has not changed since it was read.
func deleteAsRead(ctx context.Context, c client.Client, obj client.Object) (bool, error) {
	uid, resourceVersion := obj.GetUID(), obj.GetResourceVersion()
	if err := c.Delete(ctx, obj, client.Preconditions{UID: &uid, ResourceVersion: &resourceVersion}); err != nil {
		if kubeerrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to delete %T %s: %w", obj, client.ObjectKeyFromObject(obj), err)
	}
	return true, nil
}
