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
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1" // cspell:ignore appsv1
	storagev1 "k8s.io/api/storage/v1"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/api/status/v1alpha1"
	"github.com/deckhouse/storage-foundation/images/storage-status-controller/pkg/deckhouse"
)

// Labels that Deckhouse and lib-helm put on what a module renders: heritage
// and module through helm_lib_module_labels, app through the CSI templates
// (helm_lib_csi_controller_manifests, helm_lib_csi_node_manifests), which put
// the role on the Deployment and DaemonSet and the workload's fullname on its
// pods.
const (
	heritageLabel = "heritage"
	heritageValue = "deckhouse"
	moduleLabel   = "module"
	appLabel      = "app"

	csiControllerRole = "csi-controller"
	csiNodeRole       = "csi-node"
)

var csiRoles = []string{csiControllerRole, csiNodeRole}

// StorageModule is a storage module found in the cluster and the components a
// probe has to see running before it can call the module healthy.
type StorageModule struct {
	// Name is the Deckhouse module name.
	Name string
	// Namespace is where the module's components run.
	Namespace string
	// Components are sorted by Check.
	Components []StorageComponent
}

// StorageComponent is one part of a module the check watches.
type StorageComponent struct {
	// Check is the condition type on StorageModuleAvailability.
	Check string
	// Selector matches the pods of the component. Empty when Workload is.
	Selector string
	// Workload is "Deployment <name>" or "DaemonSet <name>". It is empty
	// when the module owns a CSIDriver but runs no workload in this role.
	Workload string
	// WantsPods is false for a Deployment scaled to zero and for a DaemonSet
	// that schedules no pod.
	WantsPods bool
}

// discoverStorageModules lists the storage modules deployed in the cluster.
//
// A storage module is a Deckhouse Module that declares the storage subsystem
// and runs a component in its namespace: a Deployment or DaemonSet rendered
// by lib-helm's CSI templates or one labelled v1alpha1.AvailabilityCheckLabel.
// A module that owns a CSIDriver always gets the csi-controller and csi-node
// checks, so a lost workload is reported rather than dropped.
//
// Modules of other subsystems, such as the CSI drivers of cloud providers, and
// workloads without the Deckhouse labels are left out.
func discoverStorageModules(ctx context.Context, c client.Reader) ([]StorageModule, error) {
	var modules deckhouse.ModuleList
	if err := c.List(ctx, &modules); err != nil {
		return nil, fmt.Errorf("listing Deckhouse modules: %w", err)
	}

	namespaces := make(map[string]string)
	for i := range modules.Items {
		module := &modules.Items[i]
		if module.IsStorage() && module.Properties.Namespace != "" {
			namespaces[module.Name] = module.Properties.Namespace
		}
	}

	withDriver, err := modulesWithCSIDriver(ctx, c)
	if err != nil {
		return nil, err
	}

	workloads, err := deckhouseWorkloads(ctx, c)
	if err != nil {
		return nil, err
	}

	found := make(map[string]map[string]StorageComponent)
	roles := make(map[string]map[string]bool)
	for _, w := range workloads {
		name := w.meta.Labels[moduleLabel]
		namespace, known := namespaces[name]
		if !known || w.meta.Namespace != namespace {
			continue
		}
		check, role := w.check()
		if check == "" {
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(w.selector)
		if err != nil || selector.Empty() {
			continue
		}
		if found[name] == nil {
			found[name] = make(map[string]StorageComponent)
			roles[name] = make(map[string]bool)
		}
		if role != "" {
			roles[name][role] = true
		}
		if _, taken := found[name][check]; taken {
			continue
		}
		found[name][check] = StorageComponent{
			Check:     check,
			Selector:  selector.String(),
			Workload:  w.kind + " " + w.meta.Name,
			WantsPods: w.wantsPods,
		}
	}

	for name := range withDriver {
		if _, known := namespaces[name]; !known {
			continue
		}
		if found[name] == nil {
			found[name] = make(map[string]StorageComponent)
		}
		for _, role := range csiRoles {
			if roles[name][role] {
				continue
			}
			if _, taken := found[name][role]; !taken {
				found[name][role] = StorageComponent{Check: role}
			}
		}
	}

	result := make([]StorageModule, 0, len(found))
	for name, components := range found {
		module := StorageModule{Name: name, Namespace: namespaces[name]}
		for _, component := range components {
			module.Components = append(module.Components, component)
		}
		sort.Slice(module.Components, func(i, j int) bool {
			return module.Components[i].Check < module.Components[j].Check
		})
		result = append(result, module)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

// moduleOfProvisioner names the Deckhouse module that owns the CSI driver
// behind a StorageClass provisioner, from the labels Deckhouse puts on the
// CSIDriver object. ok is false for a driver no module owns.
func moduleOfProvisioner(ctx context.Context, c client.Reader, provisioner string) (name string, ok bool, err error) {
	var driver storagev1.CSIDriver
	if err := c.Get(ctx, types.NamespacedName{Name: provisioner}, &driver); err != nil {
		if k8errors.IsNotFound(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("getting CSIDriver %q: %w", provisioner, err)
	}
	name, ok = deckhouseModule(driver.Labels)
	return name, ok, nil
}

func modulesWithCSIDriver(ctx context.Context, c client.Reader) (map[string]bool, error) {
	var drivers storagev1.CSIDriverList
	if err := c.List(ctx, &drivers, client.MatchingLabels{heritageLabel: heritageValue}); err != nil {
		return nil, fmt.Errorf("listing CSIDrivers: %w", err)
	}
	result := make(map[string]bool)
	for i := range drivers.Items {
		if name, ok := deckhouseModule(drivers.Items[i].Labels); ok {
			result[name] = true
		}
	}
	return result, nil
}

func deckhouseModule(objectLabels map[string]string) (string, bool) {
	if objectLabels[heritageLabel] != heritageValue || objectLabels[moduleLabel] == "" {
		return "", false
	}
	return objectLabels[moduleLabel], true
}

type workload struct {
	kind      string
	meta      metav1.ObjectMeta
	selector  *metav1.LabelSelector
	podLabels map[string]string
	wantsPods bool
}

// deckhouseWorkloads lists the Deployments and DaemonSets Deckhouse rendered,
// sorted by kind and name so that a check two workloads claim always goes to
// the same one.
func deckhouseWorkloads(ctx context.Context, c client.Reader) ([]workload, error) {
	var deployments appsv1.DeploymentList
	if err := c.List(ctx, &deployments, client.MatchingLabels{heritageLabel: heritageValue}); err != nil {
		return nil, fmt.Errorf("listing Deployments: %w", err)
	}
	var daemonSets appsv1.DaemonSetList
	if err := c.List(ctx, &daemonSets, client.MatchingLabels{heritageLabel: heritageValue}); err != nil {
		return nil, fmt.Errorf("listing DaemonSets: %w", err)
	}

	workloads := make([]workload, 0, len(deployments.Items)+len(daemonSets.Items))
	for i := range deployments.Items {
		d := &deployments.Items[i]
		workloads = append(workloads, workload{
			kind:      "Deployment",
			meta:      d.ObjectMeta,
			selector:  d.Spec.Selector,
			podLabels: d.Spec.Template.Labels,
			wantsPods: d.Spec.Replicas == nil || *d.Spec.Replicas > 0,
		})
	}
	for i := range daemonSets.Items {
		ds := &daemonSets.Items[i]
		workloads = append(workloads, workload{
			kind:      "DaemonSet",
			meta:      ds.ObjectMeta,
			selector:  ds.Spec.Selector,
			podLabels: ds.Spec.Template.Labels,
			wantsPods: ds.Status.DesiredNumberScheduled > 0,
		})
	}
	sort.SliceStable(workloads, func(i, j int) bool {
		if workloads[i].kind != workloads[j].kind {
			return workloads[i].kind < workloads[j].kind
		}
		return workloads[i].meta.Name < workloads[j].meta.Name
	})
	return workloads, nil
}

// check names the condition the workload is reported under, and its CSI role
// if it has one.
//
// A CSI workload is reported under its role, or under its fullname when the
// fullname extends the role: csi-ceph runs csi-controller-rbd next to
// csi-controller-cephfs, while csi-hpe names its node plugin csi-hpe and keeps
// the csi-node check.
func (w workload) check() (check, role string) {
	if value := w.meta.Labels[v1alpha1.AvailabilityCheckLabel]; value != "" {
		return value, ""
	}
	app := w.meta.Labels[appLabel]
	for _, csiRole := range csiRoles {
		if app != csiRole {
			continue
		}
		if fullname := w.podLabels[appLabel]; strings.HasPrefix(fullname, csiRole) {
			return fullname, csiRole
		}
		return csiRole, csiRole
	}
	return "", ""
}

func (c StorageComponent) podSelector() (labels.Selector, error) {
	return labels.Parse(c.Selector)
}
