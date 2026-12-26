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
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapiserver "k8s.io/apiserver/pkg/server"
	utilcompatibility "k8s.io/apiserver/pkg/util/compatibility"
	"k8s.io/client-go/rest"

	"github.com/deckhouse/state-snapshotter/pkg/snapshotsdk/restoreapi"
)

const (
	readClaims = testNamespace + ":/persistentvolumeclaims"
	readConfig = testNamespace + ":/configmaps"
)

// claimAndConfigJSON is the captured PVC next to a ConfigMap and an object of a kind nobody serves. A
// capture holds only the PVC, but an import may load anything.
func claimAndConfigJSON() []byte {
	claim := strings.TrimSuffix(strings.TrimSpace(string(capturedPVCJSON())), "]")
	return []byte(claim + `,
      {"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"hidden-config","namespace":"` + capturedNamespace + `"},"data":{"k":"hidden-content"}},
      {"apiVersion":"gone.io/v1","kind":"Relic","metadata":{"name":"hidden-relic","namespace":"` + capturedNamespace + `"}}]`)
}

func restorationRequest(group, query string) *http.Request {
	return httptest.NewRequest(http.MethodGet, subresourcePath(group, testNamespace, testVSName, SubresourceManifestsRestore)+query, nil)
}

func handlerOver(manifests []byte) *Handler {
	return newTestHandler(newFakeReader().withVolumeSnapshot(newVolumeSnapshot()).withContent(newSnapshotContent()), &fakeCore{manifests: manifests})
}

func TestRestoration_ChecksEveryObjectForTheCaller(t *testing.T) {
	for _, tc := range []struct {
		name       string
		allowed    []string
		wantStatus int
		wantKinds  []string
	}{
		{name: "no rights on the objects", wantStatus: http.StatusForbidden, wantKinds: []string{"ConfigMap", "PersistentVolumeClaim", "Relic.gone.io"}},
		{name: "a part is readable", allowed: []string{readClaims}, wantStatus: http.StatusForbidden, wantKinds: []string{"ConfigMap", "Relic.gone.io"}},
		{name: "the right to download the manifests", allowed: []string{downloadIn(PrimaryGroup)}, wantStatus: http.StatusOK},
		{name: "the same right on this snapshot only", allowed: []string{downloadIn(PrimaryGroup) + "/" + testVSName}, wantStatus: http.StatusOK},
		{name: "the same right on another snapshot", allowed: []string{downloadIn(PrimaryGroup) + "/other", readClaims, readConfig}, wantStatus: http.StatusForbidden, wantKinds: []string{"Relic.gone.io"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveAs(handlerOver(claimAndConfigJSON()), restorationRequest(PrimaryGroup, ""), &grants{allowed: tc.allowed})
			if rec.Code != tc.wantStatus {
				t.Fatalf("status: got %d want %d (body %s)", rec.Code, tc.wantStatus, rec.Body)
			}
			if tc.wantStatus == http.StatusOK {
				if got := len(decodeObjects(t, rec.Body.Bytes())); got != 3 {
					t.Fatalf("objects: got %d want 3", got)
				}
				return
			}
			var kinds []string
			for _, cause := range decodeStatus(t, rec.Body.Bytes()).Details.Causes {
				if cause.Type != restoreapi.CauseTypeUnreadableKind {
					t.Fatalf("unexpected cause %+v", cause)
				}
				kinds = append(kinds, cause.Message)
			}
			if !slices.Equal(kinds, tc.wantKinds) {
				t.Fatalf("kinds: got %v want %v", kinds, tc.wantKinds)
			}
			assertNothingHidden(t, rec)
		})
	}
}

func TestRestoration_ReturnsTheClaimToACallerWhoCanReadIt(t *testing.T) {
	for _, group := range []string{PrimaryGroup, DeprecatedAliasGroup} {
		for _, grant := range []string{readClaims, readClaims + "/" + testPVCName} {
			whole := serve(handlerOver(capturedPVCJSON()), restorationRequest(group, ""))
			checked := serveAs(handlerOver(capturedPVCJSON()), restorationRequest(group, ""), &grants{allowed: []string{grant}})
			if checked.Code != http.StatusOK || checked.Body.String() != whole.Body.String() {
				t.Fatalf("%s with %s: got %d %s, want the answer of an administrator %s", group, grant, checked.Code, checked.Body, whole.Body)
			}
		}
	}
}

func TestRestoration_OmitsWhatTheCallerCannotRead(t *testing.T) {
	const omit = "?unreadable=omit"

	rec := serveAs(handlerOver(claimAndConfigJSON()), restorationRequest(PrimaryGroup, omit), &grants{allowed: []string{readClaims}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d (body %s)", rec.Code, rec.Body)
	}
	const start = `{"kind":"RestoreManifests","complete":false,"omitted":[{"group":"","kind":"ConfigMap"},{"group":"gone.io","kind":"Relic"}],"items":[{`
	if body := rec.Body.String(); !strings.HasPrefix(body, start) || strings.Count(body, `"kind":"PersistentVolumeClaim"`) != 1 {
		t.Fatalf("got %s", body)
	}
	assertNothingHidden(t, rec)

	rec = serve(handlerOver(claimAndConfigJSON()), restorationRequest(PrimaryGroup, omit))
	if body := rec.Body.String(); !strings.HasPrefix(body, `{"kind":"RestoreManifests","complete":true,"omitted":[],"items":[{`) {
		t.Fatalf("the form for a full answer: got %s", body)
	}

	if rec = serve(handlerOver(claimAndConfigJSON()), restorationRequest(PrimaryGroup, "?unreadable=")); rec.Code != http.StatusBadRequest {
		t.Fatalf("an empty value: got %d want 400", rec.Code)
	}
}

func TestRestoration_ReportsAnUnreadableObjectLikeAnAbsentOne(t *testing.T) {
	for _, suffix := range []string{"", "&unreadable=omit"} {
		var bodies []string
		for _, name := range []string{"hidden-config", "absent-config"} {
			rec := serveAs(handlerOver(claimAndConfigJSON()),
				restorationRequest(PrimaryGroup, "?scope=node&kind=ConfigMap&name="+name+suffix), &grants{allowed: []string{readClaims}})
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s%s: got %d want 404 (body %s)", name, suffix, rec.Code, rec.Body)
			}
			bodies = append(bodies, strings.ReplaceAll(rec.Body.String(), name, "NAME"))
		}
		if bodies[0] != bodies[1] {
			t.Fatalf("the answers differ: %s and %s", bodies[0], bodies[1])
		}
	}

	rec := serveAs(handlerOver(claimAndConfigJSON()),
		restorationRequest(PrimaryGroup, "?scope=node&kind=PersistentVolumeClaim&name="+testPVCName), &grants{allowed: []string{readClaims}})
	if rec.Code != http.StatusOK || len(decodeObjects(t, rec.Body.Bytes())) != 1 {
		t.Fatalf("a readable object next to an unreadable one: got %d %s", rec.Code, rec.Body)
	}
}

func TestRestoration_AFailedCheckIsNotARefusal(t *testing.T) {
	for name, authz := range map[string]*grants{
		"the right to download": {fail: downloadIn(PrimaryGroup), allowed: []string{readClaims}},
		"the right to read":     {fail: readClaims},
	} {
		t.Run(name, func(t *testing.T) {
			rec := serveAs(handlerOver(capturedPVCJSON()), restorationRequest(PrimaryGroup, "?unreadable=omit"), authz)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status: got %d want 503 (body %s)", rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "the review of") {
				t.Fatalf("the reason of the failure is shown: %s", rec.Body)
			}
		})
	}
}

// The compilation runs before any object is checked, so its errors must not name what they are about.
func TestRestoration_HidesTheDetailsOfAFailureFromACallerWhoIsChecked(t *testing.T) {
	ready := func() *fakeReader {
		return newFakeReader().withVolumeSnapshot(newVolumeSnapshot()).withContent(newSnapshotContent())
	}
	for _, tc := range []struct {
		name   string
		reader *fakeReader
		core   *fakeCore
		hidden string
	}{
		{name: "a claim without a data binding", hidden: "app-ns/data", core: &fakeCore{manifests: capturedPVCJSON()},
			reader: newFakeReader().withVolumeSnapshot(newVolumeSnapshot()).withContent(newSnapshotContent(withoutDataBinding()))},
		{name: "content not ready", hidden: testContent, core: &fakeCore{},
			reader: newFakeReader().withVolumeSnapshot(newVolumeSnapshot()).withContent(newSnapshotContent(withContentNotReady()))},
		{name: "content of another snapshot", hidden: testContent, core: &fakeCore{},
			reader: newFakeReader().withVolumeSnapshot(newVolumeSnapshot()).withContent(newSnapshotContent(withSnapshotRef(nil)))},
		{name: "a relayed failure", hidden: "hidden-config", reader: ready(),
			core: &fakeCore{fetchErr: &coreStatusError{code: http.StatusBadGateway, reason: "BadGateway", message: "hidden-config"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := newTestHandler(tc.reader, tc.core)
			whole := serve(handler, restorationRequest(PrimaryGroup, ""))
			checked := serveAs(handler, restorationRequest(PrimaryGroup, ""), &grants{})
			if checked.Code != whole.Code || checked.Code < 400 {
				t.Fatalf("status: got %d, an administrator gets %d", checked.Code, whole.Code)
			}
			got, full := decodeStatus(t, checked.Body.Bytes()), decodeStatus(t, whole.Body.Bytes())
			if got.Reason != full.Reason {
				t.Fatalf("reason: got %q, an administrator gets %q", got.Reason, full.Reason)
			}
			if !strings.Contains(full.Message, tc.hidden) {
				t.Fatalf("the case hides nothing: an administrator gets %q", full.Message)
			}
			if strings.Contains(checked.Body.String(), tc.hidden) {
				t.Fatalf("the details are shown: %s", checked.Body)
			}
		})
	}

	rec := serveAs(newTestHandler(newFakeReader(), &fakeCore{}), restorationRequest(PrimaryGroup, ""), &grants{})
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), testVSName) {
		t.Fatalf("an absent snapshot: got %d %s", rec.Code, rec.Body)
	}
}

func TestRestoration_RefusesADuplicateObjectAfterTheRights(t *testing.T) {
	config := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"twice","namespace":"` + capturedNamespace + `"}}`
	handler := handlerOver([]byte("[" + config + "," + config + "]"))
	if rec := serve(handler, restorationRequest(PrimaryGroup, "")); rec.Code != http.StatusConflict {
		t.Fatalf("an administrator: got %d want 409 (body %s)", rec.Code, rec.Body)
	}
	if rec := serveAs(handler, restorationRequest(PrimaryGroup, ""), &grants{allowed: []string{readConfig}}); rec.Code != http.StatusConflict {
		t.Fatalf("a caller who can read it: got %d want 409 (body %s)", rec.Code, rec.Body)
	}
	if rec := serveAs(handler, restorationRequest(PrimaryGroup, ""), &grants{}); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "twice") {
		t.Fatalf("a caller who cannot: got %d want 403 without the name (body %s)", rec.Code, rec.Body)
	}
}

// The snapshot core reads the output under its own ServiceAccount, which has no rights on the objects of
// users. Without the right to download, every restore of a tree with a volume would be refused.
func TestSnapshotCore_IsGrantedTheWholeOutput(t *testing.T) {
	template, err := os.ReadFile("../../../../templates/controller/rbac-for-us.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const rule = `- apiGroups: ["` + PrimaryGroup + `"]
  resources: ["volumesnapshots/` + SubresourceManifestsRestore + `", "volumesnapshots/` + SubresourceManifestsDownload + `"]
  verbs: ["get"]`
	if !strings.Contains(string(template), rule) {
		t.Fatalf("the delegation role does not have the rule:\n%s", rule)
	}
}

func TestRestoration_FailsClosedWithoutACallerOrAnAuthorizer(t *testing.T) {
	mux := http.NewServeMux()
	handlerOver(capturedPVCJSON()).SetupRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, restorationRequest(PrimaryGroup, ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no caller: got %d want 403", rec.Code)
	}
	if rec = serveAs(handlerOver(capturedPVCJSON()), restorationRequest(PrimaryGroup, ""), nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no authorizer: got %d want 503", rec.Code)
	}
}

// The checks of the objects are bounded together with the calls before them, however many there are.
func TestRestoration_ChecksTheObjectsWithinTheCallerBudget(t *testing.T) {
	start := time.Now()
	checked := map[string]bool{}
	inBudget := func(ctx context.Context, what string) {
		checked[what] = true
		if deadline, ok := ctx.Deadline(); !ok || deadline.Sub(start) >= facadeCallerBudget {
			t.Errorf("%s is not bounded by the budget of the caller", what)
		}
	}
	reader := newFakeReader().withVolumeSnapshot(newVolumeSnapshot()).withContent(newSnapshotContent())
	kinds := func(ctx context.Context, gvk schema.GroupVersionKind) ([]string, error) {
		inBudget(ctx, "discovery")
		return testKinds(ctx, gvk)
	}
	core := &fakeCore{manifests: capturedPVCJSON()}
	handler := NewHandler(NewRestoreService(reader, core, kinds, logr.Discard()), nil, logr.Discard())
	rights := &grants{allowed: []string{readClaims}}
	rec := serveAs(handler, restorationRequest(PrimaryGroup, ""), authorizer.AuthorizerFunc(
		func(ctx context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
			if a.GetResource() == "persistentvolumeclaims" {
				inBudget(ctx, "the review of an object")
			}
			return rights.Authorize(ctx, a)
		}))
	if rec.Code != http.StatusOK || len(checked) != 2 {
		t.Fatalf("got %d, checked %v (body %s)", rec.Code, checked, rec.Body)
	}
}

// The caller and the authorizer come from the generic apiserver, so the server has to pass them on.
func TestAggregatedServer_ChecksTheObjectsForTheAuthenticatedCaller(t *testing.T) {
	mux := http.NewServeMux()
	handlerOver(capturedPVCJSON()).SetupRoutes(mux)

	scheme := runtime.NewScheme()
	metav1.AddToGroupVersion(scheme, schema.GroupVersion{Version: "v1"})
	config := genericapiserver.NewConfig(serializer.NewCodecFactory(scheme))
	config.EffectiveVersion = utilcompatibility.DefaultBuildEffectiveVersion()
	config.ExternalAddress = "127.0.0.1:8443"
	config.LoopbackClientConfig = &rest.Config{Host: "https://127.0.0.1:8443"}
	config.Authentication.Authenticator = authenticator.RequestFunc(func(*http.Request) (*authenticator.Response, bool, error) {
		return &authenticator.Response{User: &user.DefaultInfo{Name: "test-caller"}}, true, nil
	})
	rights := &grants{}
	config.Authorization.Authorizer = authorizer.AuthorizerFunc(rights.Authorize)
	server, err := newAggregatedServer(config.Complete(nil), apiServerName, mux)
	if err != nil {
		t.Fatal(err)
	}
	server.PrepareRun()

	endpoint := testNamespace + ":" + PrimaryGroup + "/" + ResourceVolumeSnapshots + "/" + SubresourceManifestsRestore
	for _, tc := range []struct {
		name       string
		allowed    []string
		wantStatus int
		wantCauses int
	}{
		{name: "no right to the endpoint", allowed: []string{readClaims}, wantStatus: http.StatusForbidden},
		{name: "no right to the claim", allowed: []string{endpoint}, wantStatus: http.StatusForbidden, wantCauses: 1},
		{name: "the right to the claim", allowed: []string{endpoint, readClaims}, wantStatus: http.StatusOK},
		{name: "the right to download", allowed: []string{endpoint, downloadIn(PrimaryGroup)}, wantStatus: http.StatusOK},
	} {
		rights.allowed = tc.allowed
		req := restorationRequest(PrimaryGroup, "")
		// Only the authenticated caller counts, whatever the headers claim.
		req.Header.Set("X-Remote-User", "system:admin")
		req.Header.Set("X-Remote-Group", "system:masters")
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus {
			t.Fatalf("%s: got %d want %d (body %s)", tc.name, rec.Code, tc.wantStatus, rec.Body)
		}
		if rec.Code == http.StatusForbidden {
			causes := 0
			if details := decodeStatus(t, rec.Body.Bytes()).Details; details != nil {
				causes = len(details.Causes)
			}
			if causes != tc.wantCauses {
				t.Fatalf("%s: got %d causes want %d (body %s)", tc.name, causes, tc.wantCauses, rec.Body)
			}
		}
	}
}

type fakeDiscovery map[string][]metav1.APIResource

func (d fakeDiscovery) ServerResourcesForGroupVersionWithContext(_ context.Context, gv string) (*metav1.APIResourceList, error) {
	if gv == "broken.io/v1" {
		return nil, errors.New("connection refused")
	}
	served, ok := d[gv]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{}, gv)
	}
	return &metav1.APIResourceList{APIResources: served}, nil
}

func (d fakeDiscovery) ServerGroupsWithContext(context.Context) (*metav1.APIGroupList, error) {
	list := &metav1.APIGroupList{}
	for gv := range d {
		parsed, err := schema.ParseGroupVersion(gv)
		if err != nil {
			continue
		}
		list.Groups = append(list.Groups, metav1.APIGroup{
			Name: parsed.Group, Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: gv, Version: parsed.Version}},
		})
	}
	return list, nil
}

func TestNamespacedResources(t *testing.T) {
	lookup := namespacedResources(fakeDiscovery{
		"v1": {
			{Name: "persistentvolumeclaims/status", Kind: "PersistentVolumeClaim", Namespaced: true},
			{Name: "persistentvolumeclaims", Kind: "PersistentVolumeClaim", Namespaced: true},
			{Name: "nodes", Kind: "Node"},
		},
		"kept.io/v1": {{Name: "widgets", Kind: "Widget", Namespaced: true}},
		"v1/../x":    {{Name: "traps", Kind: "Trap", Namespaced: true}},
	})
	for _, tc := range []struct {
		group, version, kind string
		want                 []string
	}{
		{version: "v1", kind: "PersistentVolumeClaim", want: []string{"persistentvolumeclaims"}},
		{version: "v1", kind: "Node"},
		{version: "v1", kind: "Absent"},
		{group: "gone.io", version: "v1", kind: "Relic"},
		{group: "kept.io", version: "v1beta1", kind: "Widget", want: []string{"widgets"}},
		{version: "v1/../x", kind: "Trap"},
	} {
		got, err := lookup(context.Background(), schema.GroupVersionKind{Group: tc.group, Version: tc.version, Kind: tc.kind})
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s/%s %s: got %v, %v want %v", tc.group, tc.version, tc.kind, got, err, tc.want)
		}
	}
	if _, err := lookup(context.Background(), schema.GroupVersionKind{Group: "broken.io", Version: "v1", Kind: "Any"}); err == nil {
		t.Error("a failed discovery must not look like a kind nobody serves")
	}
}

func assertNothingHidden(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(rec.Body.String(), "hidden-") {
		t.Fatalf("the answer shows what the caller cannot read: %s", rec.Body)
	}
}
