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

package volumes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/images/dr/internal/agent/csiproxy"
)

const kubeletDir = "/var/lib/kubelet"

// SourceClaimOf is the source claim that owns the metadata claim.
func SourceClaimOf(ctx context.Context, c client.Reader, namespace, metaClaim string) (*corev1.PersistentVolumeClaim, error) {
	meta := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: metaClaim}, meta); err != nil {
		return nil, fmt.Errorf("the metadata claim %s: %w", metaClaim, err)
	}
	if len(meta.OwnerReferences) == 0 {
		return nil, fmt.Errorf("the metadata claim %s has no source claim", metaClaim)
	}
	ref := meta.OwnerReferences[0]
	src := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, src); err != nil {
		return nil, fmt.Errorf("the source claim of %s: %w", metaClaim, err)
	}
	if src.UID != ref.UID {
		return nil, fmt.Errorf("the source claim of %s is not found", metaClaim)
	}
	return src, nil
}

// VolumeHandleOf is the CSI volume handle of a bound claim, empty while it is not bound to a CSI volume.
func VolumeHandleOf(ctx context.Context, c client.Reader, namespace, claim string) (string, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: claim}, pvc); err != nil || pvc.Spec.VolumeName == "" {
		return "", client.IgnoreNotFound(err)
	}
	pv := &corev1.PersistentVolume{}
	if err := c.Get(ctx, types.NamespacedName{Name: pvc.Spec.VolumeName}, pv); err != nil || pv.Spec.CSI == nil {
		return "", client.IgnoreNotFound(err)
	}
	return pv.Spec.CSI.VolumeHandle, nil
}

// Device returns the host path of the block device kubelet mapped for the pod
// from the persistent volume pvName.
func Device(pod *corev1.Pod, pvName string) (string, error) {
	p := filepath.Join(kubeletDir, "pods", string(pod.UID), "volumeDevices", "kubernetes.io~csi", pvName)
	dev, err := BlockDevice(p)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("volume %s of pod %s is not mapped yet", pvName, pod.Name)
	}
	return dev, err
}

// BlockDevice checks that path is a block device and returns its /dev/block/major:minor path.
// Required to fit into 128 bytes DRBD takes for a disk path.
func BlockDevice(path string) (string, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return "", os.ErrNotExist
		}
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFBLK {
		return "", fmt.Errorf("%s is not a block device", path)
	}
	return fmt.Sprintf("/dev/block/%d:%d", unix.Major(st.Rdev), unix.Minor(st.Rdev)), nil
}

func BackingDevice(b csiproxy.Backings, volumeHandle string) (string, error) {
	if b == "" || volumeHandle == "" {
		return "", os.ErrNotExist
	}
	return BlockDevice(b.Path(volumeHandle))
}

func ClaimDevice(ctx context.Context, c client.Reader, pod *corev1.Pod, claim string) (string, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: claim}, pvc); err != nil {
		return "", fmt.Errorf("claim %s: %w", claim, err)
	}
	if pvc.Spec.VolumeName == "" {
		return "", fmt.Errorf("claim %s is not bound yet", claim)
	}
	return Device(pod, pvc.Spec.VolumeName)
}
