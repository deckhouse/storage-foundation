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

// Package optionalkind gates controllers on API kinds that another module
// may or may not install, such as the BlockDevice and LVMVolumeGroup kinds
// of sds-node-configurator.
//
// A controller that watches a kind the API server does not serve never
// syncs its cache and stops the whole manager, so such controllers are
// registered only when their kind is served. A kind that shows up later
// (the module providing it is enabled afterwards) is picked up by a
// restart: Watcher ends the manager with ErrKindAppeared, and the process
// exits so the kubelet starts it again with the kind in place.
package optionalkind

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ErrKindAppeared is returned by Watcher.Start when a kind that was not
// served at startup has become available.
var ErrKindAppeared = errors.New("an optional API kind became available, restart to start its controllers")

// DefaultInterval is how often Watcher checks for absent kinds.
const DefaultInterval = 5 * time.Minute

// Available reports whether the API server serves gvk. Only the absence of
// the kind yields false with a nil error; a failed discovery is an error.
func Available(mapper meta.RESTMapper, gvk schema.GroupVersionKind) (bool, error) {
	_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	switch {
	case err == nil:
		return true, nil
	case meta.IsNoMatchError(err):
		return false, nil
	default:
		return false, fmt.Errorf("discovering %s: %w", gvk, err)
	}
}

// Controller is a controller that watches Kind and is added to the
// manager by Add.
type Controller struct {
	Kind schema.GroupVersionKind
	Add  func() error
}

// AddServed adds every controller whose kind is served, logs once for
// every one that is left out, and returns the kinds that are not served.
func AddServed(mapper meta.RESTMapper, log logr.Logger, controllers ...Controller) (absent []schema.GroupVersionKind, err error) {
	for _, c := range controllers {
		served, err := Available(mapper, c.Kind)
		if err != nil {
			return nil, err
		}
		if !served {
			log.Info("API kind is not served, its controller stays off until it is", "kind", c.Kind.String())
			absent = append(absent, c.Kind)
			continue
		}
		if err := c.Add(); err != nil {
			return nil, fmt.Errorf("adding the controller for %s: %w", c.Kind, err)
		}
	}
	return absent, nil
}

// Watcher polls for kinds that were absent at startup. It is a
// controller-runtime manager runnable: Start blocks until the context ends
// (returning nil) or one of the kinds is served (returning ErrKindAppeared,
// which stops the manager).
type Watcher struct {
	Mapper   meta.RESTMapper
	Kinds    []schema.GroupVersionKind
	Interval time.Duration
	Log      logr.Logger
}

// Start implements manager.Runnable.
func (w *Watcher) Start(ctx context.Context) error {
	if len(w.Kinds) == 0 {
		return nil
	}
	interval := w.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}

		for _, gvk := range w.Kinds {
			ok, err := Available(w.Mapper, gvk)
			if err != nil {
				w.Log.Error(err, "checking an optional API kind failed, will retry", "kind", gvk.String())
				continue
			}
			if ok {
				w.Log.Info("optional API kind is now served, restarting to start its controllers", "kind", gvk.String())
				return fmt.Errorf("%s: %w", gvk, ErrKindAppeared)
			}
		}
	}
}

// NeedLeaderElection implements manager.LeaderElectionRunnable: every
// replica has to restart, not only the leader.
func (w *Watcher) NeedLeaderElection() bool {
	return false
}
