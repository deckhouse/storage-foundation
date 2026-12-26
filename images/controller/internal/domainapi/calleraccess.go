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

package domainapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	"k8s.io/apiserver/pkg/endpoints/request"

	"github.com/deckhouse/state-snapshotter/pkg/snapshotsdk/restoreapi"
	"github.com/deckhouse/state-snapshotter/pkg/snapshotsdk/transform"
)

// downloadReviewTimeout bounds the question whether the caller may download the manifests. The snapshot
// core is asked about as well, so it is a part of facadeCallerBudget.
const downloadReviewTimeout = 3 * time.Second

// restorationTimeout bounds a whole restoration read. The number of the calls that check the objects depends
// on the snapshot, so they get what the other calls have left of it.
const restorationTimeout = facadeCallerBudget - time.Second

var errNoCaller = errors.New("the caller of the request is not known")

type authorizerContextKey struct{}

// withAuthorizer lets the handlers behind next ask authz about the caller of the request. It is a wrapper
// because the authorizer exists only once the generic apiserver is configured, after the handlers are built.
func withAuthorizer(next http.Handler, authz authorizer.UnconditionalAuthorizer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authorizerContextKey{}, authz)))
	})
}

// callerAccess returns the reviewer that speaks for the caller of the request. The caller is the one the
// generic apiserver authenticated, with impersonation applied, and never a header read here.
func callerAccess(ctx context.Context) (restoreapi.AccessReviewer, error) {
	caller, ok := request.UserFrom(ctx)
	if !ok || caller == nil {
		return nil, errNoCaller
	}
	authz, ok := ctx.Value(authorizerContextKey{}).(authorizer.UnconditionalAuthorizer)
	if !ok || authz == nil {
		return nil, fmt.Errorf("%w: no authorizer is configured", transform.ErrUnavailable)
	}
	return func(ctx context.Context, attrs authorizationv1.ResourceAttributes) (bool, error) {
		decision, _, err := authz.Authorize(ctx, authorizer.AttributesRecord{
			User:            caller,
			Verb:            attrs.Verb,
			Namespace:       attrs.Namespace,
			APIGroup:        attrs.Group,
			APIVersion:      attrs.Version,
			Resource:        attrs.Resource,
			Subresource:     attrs.Subresource,
			Name:            attrs.Name,
			ResourceRequest: true,
		})
		if decision == authorizer.DecisionAllow {
			return true, nil
		}
		return false, err
	}, nil
}

// mayDownload reports whether the caller may download the manifests of the VolumeSnapshot through the
// group it addressed.
func mayDownload(ctx context.Context, review restoreapi.AccessReviewer, group, namespace, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadReviewTimeout)
	defer cancel()
	return review(ctx, authorizationv1.ResourceAttributes{
		Verb:        "get",
		Group:       group,
		Version:     GroupVersion,
		Resource:    ResourceVolumeSnapshots,
		Subresource: SubresourceManifestsDownload,
		Namespace:   namespace,
		Name:        name,
	})
}

func noCallerError(group, name string) error {
	return apierrors.NewForbidden(
		schema.GroupResource{Group: group, Resource: ResourceVolumeSnapshots + "/" + SubresourceManifestsRestore}, name, errNoCaller)
}

// kindDiscovery is the part of the discovery client the lookup needs. It must not be a cached one: a CRD
// may be installed or removed at any time.
type kindDiscovery interface {
	ServerGroupsWithContext(ctx context.Context) (*metav1.APIGroupList, error)
	ServerResourcesForGroupVersionWithContext(ctx context.Context, groupVersion string) (*metav1.APIResourceList, error)
}

// namespacedResources finds the namespaced resources that serve a kind. The version the object was captured
// in may be retired while the kind is still served, so the other versions of the group are tried after it.
func namespacedResources(discovery kindDiscovery) restoreapi.KindResourceLookup {
	return func(ctx context.Context, gvk schema.GroupVersionKind) ([]string, error) {
		// The group version comes from a manifest and becomes a part of a request path.
		if len(validation.IsDNS1035Label(gvk.Version)) > 0 ||
			(gvk.Group != "" && len(validation.IsDNS1123Subdomain(gvk.Group)) > 0) {
			return nil, nil
		}
		served, err := servedResources(ctx, discovery, gvk)
		if err != nil {
			return nil, err
		}
		if len(served) == 0 {
			groups, err := discovery.ServerGroupsWithContext(ctx)
			if err != nil {
				return nil, err
			}
			for _, version := range otherVersions(groups, gvk) {
				served, err = servedResources(ctx, discovery, gvk.GroupKind().WithVersion(version))
				if err != nil {
					return nil, err
				}
				if len(served) > 0 {
					break
				}
			}
		}
		var names []string
		for i := range served {
			if !served[i].Namespaced {
				return nil, nil
			}
			names = append(names, served[i].Name)
		}
		return names, nil
	}
}

func otherVersions(groups *metav1.APIGroupList, gvk schema.GroupVersionKind) []string {
	var versions []string
	for i := range groups.Groups {
		if groups.Groups[i].Name != gvk.Group {
			continue
		}
		for _, served := range groups.Groups[i].Versions {
			if served.Version != gvk.Version {
				versions = append(versions, served.Version)
			}
		}
	}
	return versions
}

func servedResources(ctx context.Context, discovery kindDiscovery, gvk schema.GroupVersionKind) ([]metav1.APIResource, error) {
	list, err := discovery.ServerResourcesForGroupVersionWithContext(ctx, gvk.GroupVersion().String())
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var served []metav1.APIResource
	for i := range list.APIResources {
		if list.APIResources[i].Kind == gvk.Kind && !strings.Contains(list.APIResources[i].Name, "/") {
			served = append(served, list.APIResources[i])
		}
	}
	return served, nil
}
