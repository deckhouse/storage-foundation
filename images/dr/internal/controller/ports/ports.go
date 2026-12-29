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

package ports

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/storage-foundation/images/dr/internal/holder"
)

const (
	minPort int32 = 8000
	maxPort int32 = 8499
)

// Allocator hands out the DRBD ports of the holders.
type Allocator struct {
	mu sync.Mutex
	// reserved are the ports handed out by this process.
	reserved map[int32]bool
}

// Address is where the DRBD resource of a holder on the node listens.
func (p *Allocator) Address(ctx context.Context, c client.Client, node string) (string, error) {
	n := &corev1.Node{}
	if err := c.Get(ctx, types.NamespacedName{Name: node}, n); err != nil {
		return "", fmt.Errorf("node %s: %w", node, err)
	}
	ip := ""
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			ip = a.Address
			break
		}
	}
	if ip == "" {
		return "", fmt.Errorf("node %s has no InternalIP", node)
	}
	port, err := p.allocate(ctx, c)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(ip, strconv.Itoa(int(port))), nil
}

func (p *Allocator) allocate(ctx context.Context, c client.Client) (int32, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reserved == nil {
		p.reserved = map[int32]bool{}
	}
	used := map[int32]bool{}
	for port := range p.reserved {
		used[port] = true
	}
	pods, err := holder.List(ctx, c, "", "")
	if err != nil {
		return 0, err
	}
	for _, pod := range pods {
		if a := holder.Address(pod); a != "" {
			used[portOf(a)] = true
		}
	}
	for port := minPort; port <= maxPort; port++ {
		if !used[port] {
			p.reserved[port] = true
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free DRBD port in %d-%d", minPort, maxPort)
}

func portOf(address string) int32 {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(port)
	return int32(n)
}
