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

// Package peering gives clients to the apiservers of the project peers, as the
// peering module lets consumers reach them.
package peering

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/oauth2"
	authnv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/transport"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	capability         = "storage-replication"
	serviceAccountName = "replication-controller"
	tokenTTL           = time.Hour
	tokenRefresh       = 10 * time.Minute
	labelProject       = "projects.deckhouse.io/project"
	requestTimeout     = 15 * time.Second
)

var ErrPeerNotPaired = errors.New("the peer cluster is not paired with this project")

type peerClient struct {
	source string
	client client.Client
}

type Peer struct {
	reader    client.Reader
	tokens    client.Client
	namespace string

	mu      sync.Mutex
	current peerClient
}

// bearer puts a token for the audience on every request.
type tokenSource struct {
	tokens    client.Client
	namespace string
	audience  string
}

func NewPeer(reader client.Reader, tokens client.Client, namespace string) *Peer {
	return &Peer{reader: reader, tokens: tokens, namespace: namespace}
}

// Client returns a client to the apiserver of the peer and the name of this cluster as the peer knows it.
func (p *Peer) Client(ctx context.Context, peer string) (client.Client, string, error) {
	cfg, audience, source, self, err := p.config(ctx, peer)
	if err != nil {
		return nil, "", err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current.client != nil && p.current.source == source {
		return p.current.client, self, nil
	}

	cfg.WrapTransport = transport.ResettableTokenSourceWrapTransport(transport.NewCachedTokenSource(
		&tokenSource{tokens: p.tokens, namespace: p.namespace, audience: audience}))
	c, err := client.New(cfg, client.Options{})
	if err != nil {
		return nil, "", fmt.Errorf("client to the peer %q: %w", peer, err)
	}
	p.current = peerClient{source: source, client: c}
	return c, self, nil
}

// Paired tells whether the project of the namespace is paired with the peer.
func (p *Peer) Paired(ctx context.Context, peer, namespace string) error {
	var ns corev1.Namespace
	if err := p.reader.Get(ctx, types.NamespacedName{Name: namespace}, &ns); err != nil {
		return err
	}
	project := ns.Labels[labelProject]
	if project == "" {
		return fmt.Errorf("%w: namespace %q belongs to no project", ErrPeerNotPaired, namespace)
	}
	var pp projectPeer
	if err := get(ctx, p.reader, projectPeerKind, types.NamespacedName{Namespace: project, Name: peer}, &pp); err != nil {
		if k8serrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return fmt.Errorf("%w: no ProjectPeer %q in project %q", ErrPeerNotPaired, peer, project)
		}
		return err
	}
	switch state := pp.Status.State; state {
	case "Paired":
	case "PeerUnreachable":
		return fmt.Errorf("ProjectPeer %q is %q", peer, state)
	default:
		return fmt.Errorf("%w: ProjectPeer %q is %q, not Paired", ErrPeerNotPaired, peer, state)
	}
	for _, c := range pp.Status.Capabilities {
		if c.Name == capability {
			return nil
		}
	}
	return fmt.Errorf("%w: ProjectPeer %q offers no %s capability", ErrPeerNotPaired, peer, capability)
}

// config returns the connection to the peer, the audience of its tokens and a version of its source.
func (p *Peer) config(ctx context.Context, peer string) (*rest.Config, string, string, string, error) {
	var cp clusterPeer
	if err := get(ctx, p.reader, clusterPeerKind, types.NamespacedName{Name: peer}, &cp); err != nil {
		if k8serrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return nil, "", "", "", fmt.Errorf("no ClusterPeer %q", peer)
		}
		return nil, "", "", "", err
	}
	cfg, audience, source, err := clusterPeerConfig(peer, &cp)
	return cfg, audience, source, cp.Status.Peer.Alias, err
}

func (s *tokenSource) Token() (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	sa := &corev1.ServiceAccount{Namespace: s.namespace, Name: serviceAccountName}
	req := &authnv1.TokenRequest{Spec: authnv1.TokenRequestSpec{
		Audiences:         []string{s.audience},
		ExpirationSeconds: ptr.To(int64(tokenTTL.Seconds())),
	}}
	if err := s.tokens.SubResource("token").Create(ctx, sa, req); err != nil {
		return nil, fmt.Errorf("token for the audience %q: %w", s.audience, err)
	}
	return &oauth2.Token{AccessToken: req.Status.Token, TokenType: "Bearer", Expiry: req.Status.ExpirationTimestamp.Add(-tokenRefresh)}, nil
}

// clusterPeerConfig builds the connection from ClusterPeer.status.
func clusterPeerConfig(name string, cp *clusterPeer) (cfg *rest.Config, audience, source string, err error) {
	st := &cp.Status
	if st.Phase != "Active" {
		return nil, "", "", fmt.Errorf("ClusterPeer %q is %q, not Active", name, st.Phase)
	}
	if !slices.Contains(st.EffectiveCapabilities, capability) {
		return nil, "", "", fmt.Errorf("ClusterPeer %q has no %s capability", name, capability)
	}
	if st.Access.Endpoint == "" {
		return nil, "", "", fmt.Errorf("ClusterPeer %q has no access endpoint", name)
	}
	for _, a := range st.Access.Audiences {
		if a.Capability == capability {
			audience = a.Audience
		}
	}
	if audience == "" {
		return nil, "", "", fmt.Errorf("ClusterPeer %q publishes no audience for the %s capability", name, capability)
	}
	sum := sha256.Sum256([]byte(st.Access.Endpoint + "\x00" + st.Access.CABundle + "\x00" + audience))
	return &rest.Config{
		Host:    st.Access.Endpoint,
		CAData:  []byte(st.Access.CABundle),
		Timeout: requestTimeout,
	}, audience, fmt.Sprintf("clusterpeer/%x", sum), nil
}
