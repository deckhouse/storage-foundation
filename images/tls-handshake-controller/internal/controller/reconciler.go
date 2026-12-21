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

package controller

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	storagev1alpha1 "github.com/deckhouse/storage-foundation/api/v1alpha1"
)

const pollInterval = 10 * time.Second
const expirationWarning = 30 * 24 * time.Hour

type Reconciler struct {
	client.Client
	Reader          client.Reader
	Now             func() time.Time
	Publisher       *ModuleStatusPublisher
	ModuleV2Enabled bool
	lastReadiness   tlsReadiness
	// TLSHDDebug is written into the [debug] section of the tlshd.conf it renders.
	TLSHDDebug TLSHDDebug
}

type tlsReadiness struct {
	status, reason, message string
}

func (r *Reconciler) publishReadiness(ctx context.Context, status, reason, message string) error {
	if !r.ModuleV2Enabled {
		return r.Publisher.Publish(ctx, status, reason, message)
	}
	readiness := tlsReadiness{status: status, reason: reason, message: message}
	if readiness != r.lastReadiness {
		ctrl.LoggerFrom(ctx).Info("TLSHandshakeReady", "status", status, "reason", reason, "message", message)
		r.lastReadiness = readiness
	}
	return nil
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&storagev1alpha1.KernelTrustedCA{}).Complete(r)
}

func (r *Reconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	now := time.Now().UTC()
	if r.Now != nil {
		now = r.Now().UTC()
	}
	var list storagev1alpha1.KernelTrustedCAList
	if err := r.List(ctx, &list); err != nil {
		return ctrl.Result{}, err
	}

	handover := r.readHandover(ctx)
	all := make([]certificate, 0)
	managedReady := false
	managedUnavailable := false
	for i := range list.Items {
		item := &list.Items[i]
		certificates, err := validateCA(item.Spec.CA, now)
		if err == nil && item.Labels[ManagedByLabel] == "csi-nfs" {
			expected := item.Annotations[HandoverUIDAnnotation]
			if !handover.ModuleEnabled {
				err = fmt.Errorf("csi-nfs module is disabled")
			} else if handover.Err != nil {
				err = handover.Err
			} else if expected == "" || expected != handover.UID {
				err = fmt.Errorf("csi-nfs handover UID does not match the current source")
			}
			managedUnavailable = managedUnavailable || handover.ModuleEnabled && err != nil
		}
		if updateErr := r.updateStatus(ctx, item, certificates, err, now); updateErr != nil {
			return ctrl.Result{}, updateErr
		}
		if err == nil {
			all = append(all, certificates...)
			managedReady = managedReady || item.Labels[ManagedByLabel] == "csi-nfs"
		}
	}

	if len(all) == 0 {
		if err := r.deleteRuntimeSecret(ctx); err != nil {
			return ctrl.Result{}, err
		}
		if r.Publisher != nil || r.ModuleV2Enabled {
			reason, message := "Disabled", "No trusted certificate authority is enabled"
			if len(list.Items) != 0 {
				reason, message = "InvalidTrustSource", "No KernelTrustedCA passed semantic validation"
			}
			if managedUnavailable {
				reason, message = "TrustSourceUnavailable", "The csi-nfs trust source does not match the current handover marker"
			}
			if handover.ModuleEnabled && handover.Err != nil {
				reason, message = "IncompatibleCsiNfs", handover.Err.Error()
			}
			if err := r.publishReadiness(ctx, "False", reason, message); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{RequeueAfter: pollInterval}, nil
	}

	var identityCert, identityKey []byte
	var identityErr error
	if managedReady {
		identityCert, identityKey, identityErr = r.identity(ctx, now)
	}
	data, checksum, err := buildSnapshot(bundle(all), identityCert, identityKey, r.TLSHDDebug)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.writeRuntimeSecret(ctx, data, checksum); err != nil {
		return ctrl.Result{}, err
	}
	if r.Publisher != nil || r.ModuleV2Enabled {
		if handover.ModuleEnabled && handover.Err != nil {
			if err := r.publishReadiness(ctx, "False", "IncompatibleCsiNfs", handover.Err.Error()); err != nil {
				return ctrl.Result{}, err
			}
		} else if identityErr != nil {
			if err := r.publishReadiness(ctx, "False", "ClientIdentityUnavailable", identityErr.Error()); err != nil {
				return ctrl.Result{}, err
			}
		} else if handover.ModuleEnabled && handover.DesiredOwner == "csi-nfs" {
			if err := r.publishReadiness(ctx, "False", "Passive", "csi-nfs remains the desired tlshd owner"); err != nil {
				return ctrl.Result{}, err
			}
		} else {
			status, reason, message, aggregateErr := r.aggregateLeases(ctx, checksum, now)
			if aggregateErr != nil {
				return ctrl.Result{}, aggregateErr
			}
			if err := r.publishReadiness(ctx, status, reason, message); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	return ctrl.Result{RequeueAfter: pollInterval}, nil
}

type handoverState struct {
	ModuleEnabled bool
	UID           string
	DesiredOwner  string
	Err           error
}

func (r *Reconciler) readHandover(ctx context.Context) handoverState {
	enabled, err := r.csiNFSModuleEnabled(ctx)
	if err != nil {
		return handoverState{ModuleEnabled: true, Err: err}
	}
	if !enabled {
		return handoverState{}
	}
	var object corev1.ConfigMap
	if err := r.reader().Get(ctx, types.NamespacedName{Namespace: NFSNamespace, Name: NFSHandoverName}, &object); err != nil {
		return handoverState{ModuleEnabled: true, Err: fmt.Errorf("read csi-nfs handover: %w", err)}
	}
	if object.Data["protocolVersion"] != "1" {
		return handoverState{ModuleEnabled: true, UID: string(object.UID), Err: fmt.Errorf("unsupported csi-nfs handover protocolVersion %q", object.Data["protocolVersion"])}
	}
	owner := object.Data["desiredOwner"]
	if owner != "csi-nfs" && owner != "storage-foundation" {
		return handoverState{ModuleEnabled: true, UID: string(object.UID), Err: fmt.Errorf("unsupported csi-nfs desiredOwner %q", owner)}
	}
	return handoverState{ModuleEnabled: true, UID: string(object.UID), DesiredOwner: owner}
}

func (r *Reconciler) csiNFSModuleEnabled(ctx context.Context) (bool, error) {
	module := &unstructured.Unstructured{}
	gvk := moduleGVK
	if r.ModuleV2Enabled {
		gvk.Version = "v1beta1"
	}
	module.SetGroupVersionKind(gvk)
	if err := r.reader().Get(ctx, client.ObjectKey{Name: "csi-nfs"}, module); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("read Module/csi-nfs: %w", err)
	}
	if r.ModuleV2Enabled {
		enabled, found, err := unstructured.NestedBool(module.Object, "status", "enabled")
		if err != nil {
			return false, fmt.Errorf("read Module/csi-nfs effective enabled state: %w", err)
		}
		if !found {
			return false, fmt.Errorf("Module/csi-nfs has no effective enabled state")
		}
		return enabled, nil
	}
	conditions, _, err := unstructured.NestedSlice(module.Object, "status", "conditions")
	if err != nil {
		return false, fmt.Errorf("read Module/csi-nfs conditions: %w", err)
	}
	for _, item := range conditions {
		condition, ok := item.(map[string]interface{})
		if ok && condition["type"] == "EnabledByModuleManager" {
			switch condition["status"] {
			case "True":
				return true, nil
			case "False":
				return false, nil
			default:
				return false, fmt.Errorf("Module/csi-nfs effective enabled state is %q", condition["status"])
			}
		}
	}
	return false, fmt.Errorf("Module/csi-nfs has no EnabledByModuleManager condition")
}

func (r *Reconciler) identity(ctx context.Context, now time.Time) ([]byte, []byte, error) {
	var secret corev1.Secret
	if err := r.reader().Get(ctx, types.NamespacedName{Namespace: NFSNamespace, Name: NFSIdentityName}, &secret); err != nil {
		return nil, nil, err
	}
	cert, key := secret.Data[corev1.TLSCertKey], secret.Data[corev1.TLSPrivateKeyKey]
	if secret.Type != corev1.SecretTypeTLS {
		return nil, nil, fmt.Errorf("identity Secret type is %q, want %q", secret.Type, corev1.SecretTypeTLS)
	}
	if err := validateIdentity(cert, key, now); err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}

func (r *Reconciler) updateStatus(ctx context.Context, object *storagev1alpha1.KernelTrustedCA, certificates []certificate, validationErr error, now time.Time) error {
	status := storagev1alpha1.KernelTrustedCAStatus{ObservedGeneration: object.Generation}
	if validationErr == nil {
		sort.Slice(certificates, func(i, j int) bool { return certificates[i].Fingerprint < certificates[j].Fingerprint })
		status.CertificateCount = int32(len(certificates))
		for _, cert := range certificates {
			status.Certificates = append(status.Certificates, storagev1alpha1.KernelTrustedCACertificateStatus{Fingerprint: cert.Fingerprint, NotAfter: metav1.NewTime(cert.NotAfter)})
		}
		status.Conditions = append(status.Conditions, metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Valid", Message: "All certificates are valid", ObservedGeneration: object.Generation, LastTransitionTime: metav1.NewTime(now)})
		soonest := certificates[0].NotAfter
		for _, cert := range certificates[1:] {
			if cert.NotAfter.Before(soonest) {
				soonest = cert.NotAfter
			}
		}
		if soonest.Sub(now) < expirationWarning {
			status.Conditions = append(status.Conditions, metav1.Condition{Type: "ExpiringSoon", Status: metav1.ConditionTrue, Reason: "CertificateExpiresWithin30Days", Message: fmt.Sprintf("A certificate expires at %s", soonest.UTC().Format(time.RFC3339)), ObservedGeneration: object.Generation, LastTransitionTime: metav1.NewTime(now)})
		}
	} else {
		status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionFalse, Reason: "ValidationFailed", Message: validationErr.Error(), ObservedGeneration: object.Generation, LastTransitionTime: metav1.NewTime(now)}}
	}
	preserveTransitionTimes(object.Status.Conditions, status.Conditions)
	if reflect.DeepEqual(object.Status, status) {
		return nil
	}
	updated := object.DeepCopy()
	updated.Status = status
	return r.Status().Update(ctx, updated)
}

func preserveTransitionTimes(old, current []metav1.Condition) {
	for i := range current {
		for j := range old {
			if current[i].Type == old[j].Type && current[i].Status == old[j].Status && current[i].Reason == old[j].Reason && current[i].Message == old[j].Message {
				current[i].LastTransitionTime = old[j].LastTransitionTime
			}
		}
	}
}

func (r *Reconciler) deleteRuntimeSecret(ctx context.Context) error {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ControllerNamespace, Name: RuntimeSecretName}}
	err := r.Delete(ctx, secret)
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (r *Reconciler) writeRuntimeSecret(ctx context.Context, data map[string][]byte, checksum string) error {
	key := types.NamespacedName{Namespace: ControllerNamespace, Name: RuntimeSecretName}
	var secret corev1.Secret
	err := r.reader().Get(ctx, key, &secret)
	if apierrors.IsNotFound(err) {
		return r.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, Labels: map[string]string{"app": "tlshd"}, Annotations: map[string]string{ChecksumAnnotation: checksum}}, Type: corev1.SecretTypeOpaque, Data: data})
	}
	if err != nil {
		return err
	}
	if secret.Annotations[ChecksumAnnotation] == checksum && reflect.DeepEqual(secret.Data, data) {
		return nil
	}
	secret.Data = data
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	secret.Annotations[ChecksumAnnotation] = checksum
	return r.Update(ctx, &secret)
}

func (r *Reconciler) reader() client.Reader {
	if r.Reader != nil {
		return r.Reader
	}
	return r.Client
}
