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

// Package holder describes the pods that keep the volumes of a replicated pod or of its target claims attached to a
// node.
//
// DRBD needs the block devices of the volumes on the node, but only kubelet
// attaches a volume, and only for a pod. A holder pod mounts the volumes as
// raw block devices and does nothing else; the agent of its node opens the
// devices kubelet mapped for it.
package holder

import (
	"context"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/images/dr/internal/kube"
)

const (
	Data     Kind = "data"
	Meta     Kind = "meta"
	Snapshot Kind = "snap"
)

// Kind is what a holder volume keeps for a DRBD volume.
type Kind string

// Mount is a claim a holder pod maps as the pod volume.
type Mount struct {
	Volume, Claim string
}

// Volume is the pod volume of a holder pod of the kind for the DRBD volume i.
func Volume(k Kind, i int) string { return string(k) + "-" + strconv.Itoa(i) }

func Claim(pod *corev1.Pod, volume string) string {
	for _, v := range pod.Spec.Volumes {
		if v.Name == volume && v.PersistentVolumeClaim != nil {
			return v.PersistentVolumeClaim.ClaimName
		}
	}
	return ""
}

// Claims are the claims of the kind the holder pod mounts, in the order of the DRBD volumes.
func Claims(pod *corev1.Pod, k Kind) []string {
	var res []string
	for i := 0; ; i++ {
		c := Claim(pod, Volume(k, i))
		if c == "" {
			return res
		}
		res = append(res, c)
	}
}

// ClaimNames are the claims of the mounts.
func ClaimNames(ms []Mount) []string {
	var res []string
	for _, m := range ms {
		res = append(res, m.Claim)
	}
	return res
}

// HasClaim tells whether the pod has the claim as a volume.
func HasClaim(pod *corev1.Pod, claim string) bool {
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim {
			return true
		}
	}
	return false
}

// List returns the holder pods of a role in the namespace.
func List(ctx context.Context, c client.Reader, namespace, role string) ([]*corev1.Pod, error) {
	pods := &corev1.PodList{}
	if err := c.List(ctx, pods, client.InNamespace(namespace), client.MatchingLabels{kube.ModuleLabelKey: kube.ModuleName}); err != nil {
		return nil, err
	}
	var res []*corev1.Pod
	for i := range pods.Items {
		if r := Role(&pods.Items[i]); r != "" && (role == "" || r == role) {
			res = append(res, &pods.Items[i])
		}
	}
	return res, nil
}

// Running tells whether kubelet started the pod, so its devices are mapped.
func Running(pod *corev1.Pod) bool {
	return pod != nil && pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning
}

// PodSpec is a holder pod in namespace that maps the claims as block devices.
func PodSpec(namespace, name, image, nodeName string, claims []Mount) *corev1.Pod {
	nonRoot := true
	noEscalation := false
	user := int64(64535)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: kube.ModuleLabels()},
		Spec: corev1.PodSpec{
			NodeName:                      nodeName,
			RestartPolicy:                 corev1.RestartPolicyAlways,
			TerminationGracePeriodSeconds: ptr.To(int64(1)),
			AutomountServiceAccountToken:  ptr.To(false),
			Tolerations:                   []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:   &nonRoot,
				RunAsUser:      &user,
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:  "holder",
				Image: image,
				Args:  []string{"holder"},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: &noEscalation,
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1m"), corev1.ResourceMemory: resource.MustParse("8Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi")},
				},
			}},
		},
	}
	for _, m := range claims {
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
			Name:         m.Volume,
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: m.Claim}},
		})
		pod.Spec.Containers[0].VolumeDevices = append(pod.Spec.Containers[0].VolumeDevices, corev1.VolumeDevice{Name: m.Volume, DevicePath: "/dev/dr-" + m.Volume})
	}
	return pod
}
