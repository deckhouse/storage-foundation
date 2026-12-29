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

package target

import (
	"context"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/deckhouse/storage-foundation/api/drapi"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/provision"
	"github.com/deckhouse/storage-foundation/images/dr/internal/controller/seal"
	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
	"github.com/deckhouse/storage-foundation/images/dr/internal/replstatus"
	"github.com/deckhouse/storage-foundation/images/dr/internal/sizing"
)

type Reconciler struct {
	Client client.Client
	Config provision.Config
	Clock  clock.PassiveClock

	mu sync.Mutex
	// regroupSince is since when a group of claims has no holder of its own.
	regroupSince map[string]time.Time
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ns := req.Namespace
	claimList := &corev1.PersistentVolumeClaimList{}
	if err := r.Client.List(ctx, claimList, client.InNamespace(ns), client.HasLabels{drapi.SourceClaimUIDLabelKey}); err != nil {
		return ctrl.Result{}, err
	}
	holders, err := holder.List(ctx, r.Client, ns, holder.RoleTarget)
	if err != nil {
		return ctrl.Result{}, err
	}
	claims := map[string]*corev1.PersistentVolumeClaim{}
	for i := range claimList.Items {
		claims[claimList.Items[i].Name] = &claimList.Items[i]
	}
	kept, pending, err := r.settleHolders(ctx, holders, claims)
	if err != nil {
		return ctrl.Result{}, err
	}
	holderOf, requeue, err := r.ensureGroups(ctx, claimList.Items, kept, pending)
	if err != nil {
		return ctrl.Result{}, err
	}
	for _, c := range claimList.Items {
		if pending[c.Name] {
			continue
		}
		if err := r.reportClaim(ctx, &c, holderOf[c.Name]); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.markWaitingPods(ctx, ns, claims); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

// settleHolders finishes the take-overs of the holders.
func (r *Reconciler) settleHolders(ctx context.Context, holders []*corev1.Pod, claims map[string]*corev1.PersistentVolumeClaim) ([]*corev1.Pod, map[string]bool, error) {
	pending := map[string]bool{}
	var kept []*corev1.Pod
	for _, h := range holders {
		names := holder.Claims(h, holder.Data)
		takingOver := slices.ContainsFunc(names, func(name string) bool {
			c := claims[name]
			return c != nil && !drapi.ReplicationEnabled(c)
		})
		if takingOver {
			for _, name := range names {
				pending[name] = true
			}
		}
		done, err := r.finishTakeOver(ctx, h, claims)
		if err != nil {
			return nil, nil, err
		}
		if h.DeletionTimestamp != nil {
			if err := provision.ReleaseUnscheduled(ctx, r.Client, h); err != nil {
				return nil, nil, err
			}
		}
		if !done && h.DeletionTimestamp == nil && !takingOver {
			kept = append(kept, h)
		}
	}
	return slices.DeleteFunc(kept, func(h *corev1.Pod) bool {
		for _, name := range holder.Claims(h, holder.Data) {
			if c := claims[name]; c == nil || c.DeletionTimestamp != nil {
				if err := provision.DeleteHolder(ctx, r.Client, h); err != nil {
					log.FromContext(ctx).Error(err, "deleting the holder of a claim that is gone", "holder", h.Name)
				}
				return true
			}
		}
		return false
	}), pending, nil
}

// finishTakeOver ends the replication of the claims of a holder the agent took over.
func (r *Reconciler) finishTakeOver(ctx context.Context, h *corev1.Pod, claims map[string]*corev1.PersistentVolumeClaim) (bool, error) {
	names := holder.Claims(h, holder.Data)
	if len(names) == 0 {
		return false, nil
	}
	for _, name := range names {
		c := claims[name]
		if c == nil || replstatus.TookOver(c, h) == nil {
			return false, nil
		}
	}
	for _, name := range names {
		c := claims[name]
		if err := kube.PatchAnnotations(ctx, r.Client, c, map[string]string{
			drapi.ReplicationEnabledAnnotationKey: "", drapi.TargetAddressAnnotationKey: "", drapi.SealingKeyAnnotationKey: "", drapi.SealedSecretAnnotationKey: "",
		}); err != nil {
			return false, err
		}
		if err := deleteServiceClaims(ctx, r.Client, c); err != nil {
			return false, err
		}
	}
	if err := provision.DeleteSecret(ctx, r.Client, r.Config.Namespace, holder.SharedSecretName(h.Name)); err != nil {
		return false, err
	}
	if err := provision.DeleteSecret(ctx, r.Client, r.Config.Namespace, holder.UnsealingKeyName(h.Name)); err != nil {
		return false, err
	}
	return true, provision.DeleteHolder(ctx, r.Client, h)
}

func (r *Reconciler) createHolder(ctx context.Context, g group) (*corev1.Pod, error) {
	if err := r.ensureServiceClaims(ctx, g); err != nil {
		return nil, err
	}
	var mounts []holder.Mount
	for i, c := range g {
		mounts = append(mounts,
			holder.Mount{Volume: holder.Volume(holder.Data, i), Claim: c.Name},
			holder.Mount{Volume: holder.Volume(holder.Meta, i), Claim: holder.MetadataClaimName(c.UID)},
			holder.Mount{Volume: holder.Volume(holder.Snapshot, i), Claim: holder.SnapshotClaimName(c.UID)})
	}
	h := holder.PodSpec(g[0].Namespace, holder.Name(g[0].UID), r.Config.HolderImage, "", mounts)
	if err := provision.CreateHolder(ctx, r.Client, "PersistentVolumeClaim", g[0], h); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// The holder of a former group of this name is still going.
			return nil, nil
		}
		return nil, err
	}
	log.FromContext(ctx).Info("placing the target claims", "holder", h.Name, "claims", g.names())
	return h, nil
}

// ensureServiceClaims keeps the metadata and snapshot claims of a group as large as its target claims need.
func (r *Reconciler) ensureServiceClaims(ctx context.Context, g group) error {
	for _, c := range g {
		size := c.Spec.Resources.Requests.Storage().Value()
		for _, s := range []*corev1.PersistentVolumeClaim{
			provision.ServiceClaim(c, holder.MetadataClaimName(c.UID), sizing.MetadataSizeBytes(size)),
			provision.ServiceClaim(c, holder.SnapshotClaimName(c.UID), sizing.SnapshotSizeBytes(size)),
		} {
			if err := provision.EnsureClaim(ctx, r.Client, r.Config.APIReader, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// ensureSecret gets the holder its DRBD shared secret into the namespace of the module.
func (r *Reconciler) ensureSecret(ctx context.Context, g group, h *corev1.Pod) error {
	ns := r.Config.Namespace
	kept := &corev1.Secret{}
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: holder.SharedSecretName(h.Name)}, kept)
	if err == nil {
		for _, c := range g {
			if err := kube.PatchAnnotations(ctx, r.Client, c, map[string]string{drapi.SealingKeyAnnotationKey: "", drapi.SealedSecretAnnotationKey: ""}); err != nil {
				return err
			}
		}
		return provision.DeleteSecret(ctx, r.Client, ns, holder.UnsealingKeyName(h.Name))
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	sealKey := types.NamespacedName{Namespace: ns, Name: holder.UnsealingKeyName(h.Name)}
	keySecret, err := provision.GetOrCreate(ctx, r.Client, r.Client, r.Config.APIReader, sealKey, &corev1.Secret{}, func() (*corev1.Secret, error) {
		k, err := seal.NewKey()
		if err != nil {
			return nil, err
		}
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: sealKey.Name, Labels: kube.ModuleLabels()},
			Data:       map[string][]byte{"key": k},
		}, nil
	})
	if err != nil {
		return err
	}
	pub, err := seal.Public(keySecret.Data["key"])
	if err != nil {
		return err
	}
	for _, c := range g {
		if c.Annotations[drapi.SealingKeyAnnotationKey] == pub {
			continue
		}
		// A secret sealed with a former key does not open.
		if err := kube.PatchAnnotations(ctx, r.Client, c, map[string]string{drapi.SealingKeyAnnotationKey: pub, drapi.SealedSecretAnnotationKey: ""}); err != nil {
			return err
		}
	}
	for _, c := range g {
		sealed := c.Annotations[drapi.SealedSecretAnnotationKey]
		if sealed == "" || c.Annotations[drapi.SealingKeyAnnotationKey] != pub {
			continue
		}
		key, err := seal.Open(keySecret.Data["key"], sealed)
		if err != nil || len(key) == 0 || len(key) > 63 {
			log.FromContext(ctx).Info("the sealed shared secret of a target claim does not open", "claim", c.Name, "err", err)
			continue
		}
		dst := &corev1.Secret{}
		dst.Namespace, dst.Name = ns, holder.SharedSecretName(h.Name)
		dst.Labels = kube.ModuleLabels()
		dst.Data = map[string][]byte{holder.SecretKey: key}
		if err := r.Client.Create(ctx, dst); err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
		return nil
	}
	return nil
}

// deleteServiceClaims deletes the metadata and snapshot claims of a target claim.
func deleteServiceClaims(ctx context.Context, c client.Client, pvc *corev1.PersistentVolumeClaim) error {
	for _, name := range []string{holder.MetadataClaimName(pvc.UID), holder.SnapshotClaimName(pvc.UID)} {
		s := &corev1.PersistentVolumeClaim{}
		s.Namespace, s.Name = pvc.Namespace, name
		if err := client.IgnoreNotFound(c.Delete(ctx, s)); err != nil {
			return err
		}
	}
	return nil
}
