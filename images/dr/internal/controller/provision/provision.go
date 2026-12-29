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

package provision

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/ports"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

var ErrClaimDeleting = errors.New("the service claim is being deleted")

type Config struct {
	Ports *ports.Allocator
	// Namespace is the namespace of the module.
	Namespace   string
	HolderImage string
	APIReader   client.Reader
}

// CreateHolder creates a holder pod owned by a pod or a claim.
func CreateHolder(ctx context.Context, c client.Client, ownerKind string, owner client.Object, pod *corev1.Pod) error {
	pod.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: ownerKind, Name: owner.GetName(), UID: owner.GetUID()}}
	pod.Finalizers = []string{drapi.Finalizer}
	return c.Create(ctx, pod)
}

func GetOrCreate[T client.Object](ctx context.Context, c client.Writer, read, live client.Reader, key types.NamespacedName, cur T, build func() (T, error)) (T, error) {
	err := read.Get(ctx, key, cur)
	if err == nil || !apierrors.IsNotFound(err) {
		return cur, err
	}
	obj, err := build()
	if err != nil {
		return cur, err
	}
	err = c.Create(ctx, obj)
	if apierrors.IsAlreadyExists(err) {
		return cur, live.Get(ctx, key, cur)
	}
	return obj, err
}

// DeleteHolder deletes a holder pod.
func DeleteHolder(ctx context.Context, c client.Client, pod *corev1.Pod) error {
	if err := client.IgnoreNotFound(c.Delete(ctx, pod)); err != nil {
		return err
	}
	return ReleaseUnscheduled(ctx, c, pod)
}

// ReleaseUnscheduled lets a holder that never got a node go.
func ReleaseUnscheduled(ctx context.Context, c client.Client, pod *corev1.Pod) error {
	if pod.Spec.NodeName != "" {
		return nil
	}
	return kube.RemoveFinalizer(ctx, c, pod, func(o client.Object) bool {
		cur, ok := o.(*corev1.Pod)
		return ok && cur.Spec.NodeName == "" && cur.DeletionTimestamp != nil
	})
}

func ServiceClaim(of *corev1.PersistentVolumeClaim, name string, size int64) *corev1.PersistentVolumeClaim {
	block := corev1.PersistentVolumeBlock
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:  of.Namespace,
			Name:       name,
			Labels:     kube.ModuleLabels(),
			Finalizers: []string{drapi.Finalizer},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "v1", Kind: "PersistentVolumeClaim", Name: of.Name, UID: of.UID,
			}},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			VolumeMode:       &block,
			StorageClassName: of.Spec.StorageClassName,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: *resource.NewQuantity(roundUpMiB(size), resource.BinarySI)},
			},
		},
	}
	return pvc
}

func roundUpMiB(b int64) int64 {
	const mib = 1 << 20
	return (b + mib - 1) / mib * mib
}

// EnsureClaim creates the claim unless it exists.
func EnsureClaim(ctx context.Context, c client.Client, live client.Reader, pvc *corev1.PersistentVolumeClaim) error {
	cur, err := GetOrCreate(ctx, c, c, live, client.ObjectKeyFromObject(pvc), &corev1.PersistentVolumeClaim{},
		func() (*corev1.PersistentVolumeClaim, error) { return pvc, nil })
	if err != nil || cur == pvc {
		return err
	}
	if cur.DeletionTimestamp != nil {
		return ErrClaimDeleting
	}
	want := pvc.Spec.Resources.Requests.Storage()
	if cur.Spec.Resources.Requests.Storage().Cmp(*want) >= 0 {
		return nil
	}
	patch := client.MergeFrom(cur.DeepCopy())
	if cur.Spec.Resources.Requests == nil {
		cur.Spec.Resources.Requests = corev1.ResourceList{}
	}
	cur.Spec.Resources.Requests[corev1.ResourceStorage] = *want
	return c.Patch(ctx, cur, patch)
}

// ReleaseServiceClaim lets a metadata or snapshot claim that is being deleted go once no holder maps it.
func ReleaseServiceClaim(ctx context.Context, c client.Client, pvc *corev1.PersistentVolumeClaim) error {
	if pvc.DeletionTimestamp == nil || !controllerutil.ContainsFinalizer(pvc, drapi.Finalizer) {
		return nil
	}
	pods, err := holder.List(ctx, c, pvc.Namespace, "")
	if err != nil {
		return err
	}
	for _, h := range pods {
		if !holder.HasClaim(h, pvc.Name) {
			continue
		}
		if holder.Role(h) == holder.RoleSource && h.DeletionTimestamp == nil && h.Status.Phase == corev1.PodPending {
			return client.IgnoreNotFound(c.Delete(ctx, h, client.Preconditions{ResourceVersion: &h.ResourceVersion}))
		}
		return nil
	}
	return kube.RemoveFinalizer(ctx, c, pvc, nil)
}

// EnsureSharedSecret is the DRBD shared secret kept in the namespace of the module
func EnsureSharedSecret(ctx context.Context, c client.Client, live client.Reader, namespace, name string) (string, error) {
	key := types.NamespacedName{Namespace: namespace, Name: name}
	sec, err := GetOrCreate(ctx, c, c, live, key, &corev1.Secret{}, func() (*corev1.Secret, error) {
		// DRBD takes a shared secret of less than 64 bytes.
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			return nil, err
		}
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: kube.ModuleLabels()},
			Data:       map[string][]byte{holder.SecretKey: []byte(hex.EncodeToString(raw))},
		}, nil
	})
	if err != nil {
		return "", err
	}
	return string(sec.Data[holder.SecretKey]), nil
}

func DeleteSecret(ctx context.Context, c client.Client, namespace, name string) error {
	return client.IgnoreNotFound(c.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}))
}
