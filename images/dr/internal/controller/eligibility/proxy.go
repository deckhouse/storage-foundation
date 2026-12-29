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

package eligibility

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	ProxySocket    = "replicator.sock"
	ProxyContainer = "replicator"
	RegistrarName  = "node-driver-registrar"
)

// proxyState tells which of the drivers can not be replicated.
func proxyState(ctx context.Context, c client.Reader, drivers []string) (unsupported, missing []string, err error) {
	list := &appsv1.DaemonSetList{}
	if err := c.List(ctx, list, client.UnsafeDisableDeepCopy); err != nil {
		return nil, nil, err
	}
	proxied, pending := map[string]bool{}, map[string]bool{}
	for i := range list.Items {
		ds := &list.Items[i]
		driver, socket := registration(&ds.Spec.Template.Spec)
		if driver == "" {
			continue
		}
		sidecar := slices.ContainsFunc(ds.Spec.Template.Spec.Containers, func(c corev1.Container) bool { return c.Name == ProxyContainer })
		if socket == ProxySocket && sidecar {
			proxied[driver] = true
		}
		if socket != ProxySocket || !sidecar || !rolledOut(ds) {
			pending[driver] = true
		}
	}
	for _, d := range drivers {
		switch {
		case !proxied[d]:
			unsupported = append(unsupported, d)
		case pending[d]:
			missing = append(missing, d)
		}
	}
	return unsupported, missing, nil
}

// registration is the driver the registrar of a pod registers and the socket
// it gives kubelet.
func registration(spec *corev1.PodSpec) (driver, socket string) {
	i := slices.IndexFunc(spec.Containers, func(c corev1.Container) bool { return c.Name == RegistrarName })
	if i < 0 {
		return "", ""
	}
	c := spec.Containers[i]
	for _, a := range c.Args {
		v, ok := strings.CutPrefix(a, "--kubelet-registration-path=")
		if !ok {
			continue
		}
		if strings.HasPrefix(v, "$(") && strings.HasSuffix(v, ")") {
			name := v[2 : len(v)-1]
			v = ""
			for _, e := range c.Env {
				if e.Name == name {
					v = e.Value
				}
			}
		}
		if v == "" {
			return "", ""
		}
		return filepath.Base(filepath.Dir(v)), filepath.Base(v)
	}
	return "", ""
}

func rolledOut(ds *appsv1.DaemonSet) bool {
	st := ds.Status
	return st.ObservedGeneration >= ds.Generation && st.DesiredNumberScheduled > 0 &&
		st.UpdatedNumberScheduled == st.DesiredNumberScheduled && st.NumberAvailable == st.DesiredNumberScheduled
}
