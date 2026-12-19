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

package monitoring

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

func TestAgentMetricsOnManagerRegistry(t *testing.T) {
	m := GetMetrics("test-node")
	m.SetBlockedProcesses(2)
	m.ReconcileDuration("test-controller").Observe(1)
	t.Cleanup(func() { reconcileDuration.DeleteLabelValues("test-node", "test-controller") })

	const want = `
# HELP storage_status_blocked_processes Number of processes currently in uninterruptible sleep (D state), from /proc.
# TYPE storage_status_blocked_processes gauge
storage_status_blocked_processes{node="test-node"} 2
# HELP storage_status_reconcile_duration_seconds How long in seconds reconciling of resource takes.
# TYPE storage_status_reconcile_duration_seconds summary
storage_status_reconcile_duration_seconds{controller="test-controller",node="test-node",quantile="0.5"} 1
storage_status_reconcile_duration_seconds{controller="test-controller",node="test-node",quantile="0.9"} 1
storage_status_reconcile_duration_seconds{controller="test-controller",node="test-node",quantile="0.99"} 1
storage_status_reconcile_duration_seconds_sum{controller="test-controller",node="test-node"} 1
storage_status_reconcile_duration_seconds_count{controller="test-controller",node="test-node"} 1
`
	err := testutil.GatherAndCompare(metrics.Registry, strings.NewReader(want),
		blockedProcesses, "storage_status_reconcile_duration_seconds")
	if err != nil {
		t.Fatal(err)
	}
}
