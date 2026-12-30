# Patches

Applied to `kubernetes-csi/external-snapshotter` v8.6.0 in glob order —
`000-vsc-only-mode.patch` must stay first: `003-volumesnapshot-dataimport-fork.patch`
was generated on top of it and overlaps in `pkg/common-controller/snapshot_controller.go`
(the historical build order was fork-branch content first, then the numbered patches).

## Verifying an edit locally

Editing a patch is verifiable without a build: the whole chain applies to a throwaway
copy of the upstream tag in about a minute. Take the version from `oss.yaml` (entry
`id: snapshot-controller`); the upstream repository is public
(<https://github.com/kubernetes-csi/external-snapshotter>), so a fresh shallow clone of the
tag is the simplest source. If you reuse an existing local checkout instead, export the tag
into a temp dir with `git archive` (then `git init` there) — never `git worktree`, and never
switch branches in that checkout, because work in progress may be sitting in it. Then replay
the chain the way `werf.inc.yaml` does (cwd = upstream root, plain `git apply`, glob order),
checking each patch against the state the previous ones produced:

```bash
tmp=$(mktemp -d)
git clone -q --depth 1 --branch v8.6.0 https://github.com/kubernetes-csi/external-snapshotter.git "$tmp"
cd "$tmp"
for p in <this-dir>/*.patch; do
  git apply --check "$p" && git apply "$p" && echo "ok $p" || { echo "FAILED $p"; break; }
done
```

After editing the body of a patch, two kinds of metadata go stale and must be recomputed:
the hunk headers (`@@ -a,b +c,d @@` counts, plus the new-side start of every later hunk in
the same file) and the `index <pre>..<post>` blob hashes (`git hash-object` on the produced
file; the pre-image hash is a free check that the computation is right). Recounting headers
by hand catches most mistakes but not all — for them `git apply --check` is the ground
truth.

The recomputed post-image hash has no automatic gate. Nothing in the apply path reads it: a
falsified one passes both `git apply --check` and `git apply --3way --check` with exit 0 and
identical output. It still matters — it is the half of the line an edit changes — so confirm
it the only way that works, by comparing `git hash-object` on the produced file against what
the line records. Run `git apply --3way --check` anyway, but for what it does validate: it
needs the recorded *pre*-image blob to exist, so it confirms the pre-image hash and that the
tree is the one the patch was generated against. Apply the preceding patches and `git add -A`
first so those blobs are in the temp repo. Expect `repository lacks the necessary blob` and a
fallback to direct application for the `pkg/common-controller/` files, whose recorded
pre-images predate this tree — that is expected and the command still succeeds.

To type-check the result, run `go build -mod=vendor ./...` on the tag plus
`000-vsc-only-mode.patch` and `003-volumesnapshot-dataimport-fork.patch` only. The CVE
patches bump `go.mod` without re-vendoring (the build re-runs `go mod vendor` afterwards),
so with them applied `-mod=vendor` refuses to run.

## 000-vsc-only-mode.patch

Deckhouse fork: VSC-only snapshot content mode (`pkg/vscmode` + sidecar/common
controller wiring). Lets the csi-snapshotter sidecar create and delete physical
snapshots for `VolumeSnapshotContent` objects with a completely EMPTY
`spec.volumeSnapshotRef` (no bound `VolumeSnapshot`) — the VolumeCaptureRequest
flow relies on this. vsc-only is the default mode (`SNAPSHOT_CONTROLLER_VSC_MODE`
unset); legacy per-content behavior is preserved for bound (wired-ref) contents.
Touches `pkg/` only (no `client/`, `vendor/`, `go.mod`). Since v8.6.0 it also
adapts the upstream `pkg/sidecar-controller/csi_handler_test.go` (new in v8.6.0) to
the extra `vscmode.VSCMode` argument of `NewCSIHandler`, passing the legacy mode so
those upstream tests keep their upstream semantics.

This patch is the sole source of the VSC-only changes: they are maintained here as a
patch in this repo, not on any external-snapshotter fork/branch (the `3p`
external-snapshotter repo only mirrors upstream). Keep this file byte-for-byte in sync
with the identically named patch in `images/csi-external-snapshotter/patches/v8.6.0/` —
same content, both builds.

## 003-volumesnapshot-dataimport-fork.patch

Deckhouse fork of the CSI `VolumeSnapshot` API for the state-snapshotter
import flow. Generated against v8.5.0 + `000-vsc-only-mode.patch` and applies
unchanged to v8.6.0 + `000-vsc-only-mode.patch` — must keep applying on top of
that pair (see the ordering note above).

- Adds `spec.source.import` (an empty marker object, third mutually-exclusive
  source) and extends the CEL one-of to allow an empty source (restore intent)
  or exactly one of `persistentVolumeClaimName` / `volumeSnapshotContentName` /
  `import`; once present, `import` cannot be removed. The marker carries no
  DataImport name — the owning `DataImport` is resolved by reverse-lookup
  (`DataImport.spec.targetRef`), mirroring the unified `spec.source.import: {}`
  marker used by every state-snapshotter snapshot kind.
- Adds `status.boundSnapshotContentName` (points at the cluster-scoped
  state-snapshotter `SnapshotContent`, alongside legacy
  `boundVolumeSnapshotContentName`) plus `status.data` — a self-contained data
  binding (`sourceRef` + `artifactRef` + volume metadata: `volumeMode` / `fsType` /
  `storageClassName` / `size`) whose JSON wire shape is
  byte-identical to the state-snapshotter `SnapshotContent.status.data` and to
  the domain data leaves, so d8 resolves the captured-volume descriptor from the
  namespaced `VolumeSnapshot` alone (no cluster-scoped `SnapshotContent` read).
  Forking the Go types + deepcopy is enough: `updateSnapshotStatus` does
  read -> `DeepCopy()` -> `UpdateStatus`, so the field is preserved without
  controller logic changes.
- Behavioral skip: `syncSnapshot` and `syncSnapshotByKey` (before snapshot-class
  resolution) skip any `VolumeSnapshot` whose `spec.source.import` is set
  — those objects are owned/bound by the state-snapshotter common controller.

The patch edits both `./client/...` (the authoritative copy via `go.mod`
`replace => ./client`) and `vendor/...`. The werf build does `rm -rf vendor` and
compiles `./client`, so the `vendor/` hunks are NOT consumed by the image build;
they are kept only so local `-mod=vendor` builds of external-snapshotter stay
consistent. The deployed CRD is hand-maintained in `crds/` (this build does not
run controller-gen), so the CEL markers here and the CRD must be kept in sync by
hand.

## 004-fix-cve.patch

Byte-for-byte the same file as
`images/csi-external-snapshotter/patches/v8.6.0/001-fix-cve.patch` (both images
build from the same upstream `go.mod`; neither `000` nor `003` touches it). Bumps
the modules Trivy flags in the upstream `go.mod` of v8.6.0 to their minimal fixed
releases:

- `github.com/google/cel-go` `v0.28.1 -> v0.29.0` (GHSA-gcjh-h69q-9w9g)
- `golang.org/x/crypto` `v0.52.0 -> v0.57.0` (CVE-2026-56854,
  CVE-2026-56855, CVE-2026-78662)
- `google.golang.org/grpc` `v1.81.1 -> v1.83.2` (GHSA-hrxh-6v49-42gf,
  CVE-2026-84303, CVE-2026-84304, CVE-2026-84445)
- `go.opentelemetry.io/otel/sdk`, `.../exporters/otlp/otlptrace`,
  `.../exporters/otlp/otlptrace/otlptracegrpc` `v1.43.0 -> v1.45.0`
  (CVE-2026-81870)
- `golang.org/x/net` -> `v0.60.0` (CVE-2026-78669) and `golang.org/x/text`
  -> `v0.42.0` (CVE-2026-56851)
- `github.com/klauspost/compress` -> `v1.18.7` (CVE-2026-63209)

Minimal version selection moves the rest of the set along (`golang.org/x/sys` /
`sync` / `term`, the remaining otel modules). The remaining `golang.org/x/crypto` advisory
GO-2026-5932 has no fixed release and is covered by `../known_vulnerabilities.vex`.
Touches only `go.mod` / `go.sum` (the build re-runs `go mod download` /
`go mod vendor`).

## 005-metrics-authorization.patch

Deckhouse addition: the controller checks every metrics scrape itself instead of a
`kube-rbac-proxy` sidecar. Generated against v8.6.0 + `000`, `003` and `004`.

- New `cmd/snapshot-controller/metrics_auth.go`: when `METRICS_AUTHORIZATION_NAMESPACE` and
  `METRICS_AUTHORIZATION_DEPLOYMENT` are both set, the `--http-endpoint` listener is wrapped in TLS
  with a self-signed certificate generated at start (`k8s.io/client-go/util/cert`), and the mux is
  wrapped in the middleware of `github.com/deckhouse/deckhouse/pkg/kube-rbac-auth`: a `TokenReview`
  of the bearer token, then a `SubjectAccessReview` for `get` on
  `deployments/prometheus-metrics` named by the variables, for `--metrics-path` only. Every
  other path (`/healthz/leader-election`) answers `404`, as it did behind the proxy, whose only
  upstream path was `/metrics`. The reviews use a clientset of their own, built from the
  controller's rest config, so they do not share the QPS of the controller. Without the variables
  the endpoint is plain HTTP, exactly as upstream.
- New `cmd/snapshot-controller/metrics_auth_test.go`: `401` without a token or with an invalid
  one, `403` for a token without the right, `200` for one with it, the exact resource attributes
  of the review, plain HTTP without the variables and TLS with them.
- `cmd/snapshot-controller/main.go`: one hunk at the `net.Listen` of `--http-endpoint` passes the
  listener and the mux through `secureMetricsEndpoint` (four lines added, one changed).
- `go.mod` / `go.sum`: `github.com/deckhouse/deckhouse/pkg/kube-rbac-auth v0.1.0` as a direct
  requirement. It needs `k8s.io/*` v0.35.9 or newer, and v8.6.0 is on v0.36.1, so minimal version
  selection changes no other module; `go mod tidy -diff` is empty on the result.

The new files cannot conflict with an upstream bump; only the `main.go` hunk and the `go.mod`
line have to be carried over. `900-fix-cve-go-deps.patch` is regenerated on top of this patch
like the others and applies after it unchanged.

## 900-fix-cve-go-deps.patch

Generated by `fix_go_vulns.py` (deckhouse/storage/common) against `v8.6.0` on top of the other patches in this directory; regenerated on every run, do not edit by hand. When the upstream version changes, delete this patch or rerun the script (`fix_go_vulns.py --only <module>`): the old one will not apply to the new tag. Raises Go dependencies with known vulnerabilities to the lowest fixed versions:

- `go.mod`: `cel.dev/expr` v0.25.2 → v0.25.3
- `go.mod`: `github.com/go-openapi/swag/conv` v0.26.0 → v0.27.1
- `go.mod`: `github.com/go-openapi/swag/jsonutils` v0.26.0 → v0.27.1
- `go.mod`: `github.com/go-openapi/swag/typeutils` v0.26.0 → v0.27.1
- `go.mod`: `github.com/go-openapi/swag/yamlutils` v0.26.0 → v0.27.1 (CVE-2026-85280)
- `go.mod`: `github.com/grpc-ecosystem/grpc-gateway/v2` v2.29.0 → v2.34.0
- `go.mod`: `github.com/klauspost/compress` v1.18.7 → v1.20.2 (CVE-2026-116591)
- `go.mod`: `go.opentelemetry.io/auto/sdk` v1.2.1 → v1.2.2
- `go.mod`: `go.opentelemetry.io/otel` v1.45.0 → v1.48.0
- `go.mod`: `go.opentelemetry.io/otel/exporters/otlp/otlptrace` v1.45.0 → v1.48.0 (CVE-2026-162188)
- `go.mod`: `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc` v1.45.0 → v1.48.0 (CVE-2026-162186, CVE-2026-162188, CVE-2026-162195)
- `go.mod`: `go.opentelemetry.io/otel/metric` v1.45.0 → v1.48.0
- `go.mod`: `go.opentelemetry.io/otel/sdk` v1.45.0 → v1.48.0 (CVE-2026-128085)
- `go.mod`: `go.opentelemetry.io/otel/trace` v1.45.0 → v1.48.0 (CVE-2026-128085)
- `go.mod`: `go.yaml.in/yaml/v3` v3.0.4 → v3.0.6
- `go.mod`: `golang.org/x/crypto` v0.57.0 → v0.60.0 (GO-2026-5932)
- `go.mod`: `golang.org/x/exp` v0.0.0-20260112195511-716be5621a96 → v0.0.0-20261113113407-e3970619a1a4
- `go.mod`: `golang.org/x/net` v0.60.0 → v0.64.0 (CVE-2026-78661, CVE-2026-97044, CVE-2026-97045, CVE-2026-97047)
- `go.mod`: `golang.org/x/sync` v0.23.0 → v0.25.0
- `go.mod`: `golang.org/x/sys` v0.48.0 → v0.50.0
- `go.mod`: `golang.org/x/term` v0.46.0 → v0.48.0
- `go.mod`: `golang.org/x/text` v0.42.0 → v0.44.0
- `go.mod`: `google.golang.org/genproto/googleapis/api` v0.0.0-20260803160001-6ac0973c030d → v0.0.0-20261202194610-22e8acf14972
- `go.mod`: `google.golang.org/genproto/googleapis/rpc` v0.0.0-20260803160001-6ac0973c030d → v0.0.0-20261202194610-22e8acf14972
- `go.mod`: `google.golang.org/grpc` v1.83.2 → v1.85.0
- `go.mod`: `google.golang.org/protobuf` v1.36.12-0.20260120151049-f2248ac996af → v1.36.12
