# Development guide

Build, deploy, and test the APME Operator locally.

## Prerequisites

- Go **1.26.7** (see `go.mod`; the devcontainer and CI pin Go 1.26.7). Newer Go releases may require a matching golangci-lint upgrade.
- `kubectl` / `oc` and access to a cluster (OpenShift preferred for Routes)
- A container runtime for images (`docker` or `podman`; Makefile uses `CONTAINER_TOOL`)
- Optional: [prek](https://github.com/j178/prek) for git hooks — `uv tool install prek && prek install` (runs the same lint path as CI)

Operator SDK **v1.42.3** was used to scaffold. Day-to-day work is via `make` (see `make help`).

## Build and deploy

Supported manager image architectures: **linux/amd64** and **linux/arm64** (same as release).

`make docker-build` is single-arch (host or `PLATFORM`). Use that when the build host matches the cluster. For ARM or mixed clusters — or whenever the cluster arch may differ from the build host — use `docker-buildx` so the registry tag is a multi-arch index:

```sh
export IMG=quay.io/$USER/apme-operator:dev
make docker-buildx IMG=$IMG
make deploy IMG=$IMG
```

Single-arch alternatives (single-arch clusters only — mixed clusters need
`docker-buildx` above, since a single-arch tag CrashLoops on the other arch):

```sh
# Native host arch
make docker-build docker-push deploy IMG=$IMG

# Cross-build one platform (BuildKit), e.g. amd64 host → all-ARM single-arch cluster
make docker-build PLATFORM=linux/arm64 docker-push deploy IMG=$IMG
```

Private mirrors must copy the **full multi-arch index**, not one platform digest; an amd64-only retag fails on ARM with `exec format error`.

Install CRDs only: `make install`.

`scripts/operator.mk` wraps a common inner loop (`NAMESPACE`, `QUAY_USER` / `IMAGE`, `DEV_CR`):

```sh
make -f scripts/operator.mk deploy   # build, push, deploy operator, apply DEV_CR
make -f scripts/operator.mk down     # delete CR, undeploy operator
```

Run the manager locally against a configured kubeconfig (no image push):

```sh
make install
make run
```

### Useful variables

| Variable | Default | Purpose |
|----------|---------|---------|
| `IMG` | `controller:latest` | Operator image for build/deploy |
| `PLATFORM` | (unset) | Optional single platform for `docker-build` (e.g. `linux/arm64`) |
| `PLATFORMS` | `linux/amd64,linux/arm64` | Platforms for `docker-buildx` (matches release) |
| `CONTAINER_TOOL` | `docker` | Image build/push tool |
| `NAMESPACE` (`operator.mk`) | `apme` | Namespace for the sample CR |
| `DEV_CR` (`operator.mk`) | `config/samples/apme_v1alpha1_apme.yaml` | CR applied by `operator.mk deploy` |

## Quality gates

```sh
make lint
make test
```

After changes under `api/` or kubebuilder markers:

```sh
make manifests generate
make lint
make test
```

| Target | Purpose |
|--------|---------|
| `make lint` | golangci-lint |
| `make test` | envtest unit tests (excludes `./test/e2e`) |
| `make manifests` | CRD / RBAC generation |
| `make generate` | DeepCopy and related codegen |
| `make test-e2e` | Kind + ginkgo e2e (optional / slower) |
| `make bundle` | OLM bundle generation |

envtest coverage includes managed Postgres, external Secret, Abbenay on/off cleanup, UI/NetworkPolicy/TLS cleanup, leftover Postgres detection across all managed objects, and managed→external mode switch (leftover Postgres is not deleted). Fake-client unit tests cover Route garbage collection, host recreate/recreate-on-change, Route TLS Secret validation/rotation, Route host suffix allowlisting, managed exposure port validation, image-pull status messages, and managed Postgres API error propagation.

CI mirrors these targets: `.github/workflows/test.yml` (also builds
`config/samples` and `config/manifests` with kustomize and validates the OLM
bundle via `make bundle`), `prek.yml`, `test-e2e.yml`, and `release.yml` (on
version tags; also generates/validates the OLM bundle and publishes
bundle/catalog images).

### End-to-end tests

`make test-e2e` creates a Kind cluster, builds and loads the manager image,
installs CRDs, and runs `test/e2e/`. The suite covers:

- **Manager (vanilla Kind):** manager pod runs under a restricted-Pod-Security
  namespace, serves authenticated metrics, and the metrics endpoint is scraped
  through a TokenRequest token.
- **Operand reconciliation (vanilla Kubernetes):** applies an `Apme` CR in a
  `restricted` Pod Security namespace with UI/optional validators disabled and
  managed Postgres enabled (headless, no Route/Ingress). Because Kind has no
  dynamic storage provisioner in this setup, the test pre-creates static
  `hostPath` PVs with a `no-provisioner` StorageClass and prepares node
  directories with the operand UID/GID via `docker exec`. It verifies the
  operator creates the Deployment, Postgres StatefulSet, Services, and PVCs;
  that vanilla pod security defaults are applied (APME 1001/1001/1001 and
  `runAsNonRoot: true`, Postgres 26/26/26); that PVCs bind and are actually
  writable from a restricted-PSA writer pod; that the Deployment, StatefulSet,
  and operand pods become Ready; and that `Apme` status reports `Ready=True`
  with `database=Managed`.
- **Images:** the suite pulls the default APME/Postgres images plus a small
  `busybox` image for the PVC write check, so CI needs network access to those
  registries and a generous timeout.

**OpenShift limitation:** default CI has no OpenShift cluster, so Route API
discovery/admission, `routes/custom-host` RBAC, OpenShift `restricted-v2` SCC
UID/GID assignment, custom Route TLS Secrets on a real router, and live OLM /
`ClusterExtension` installation are not exercised end-to-end in CI. Their
controller/manifest logic is covered by envtest and fake-client tests, and the
OLM bundle is validated (`operator-sdk bundle validate ./bundle`) during
release. Do not add a guaranteed-failing OCP job; when an OpenShift cluster is
available, manually verify (or add a separately gated workflow configured with
cluster credentials) by deploying `install.yaml` or the OLM bundle, applying an
`Apme` CR with `exposure.route.enabled: true` (and optionally
`exposure.route.tls.secretName`), checking `status.conditions`/`status.url` and
Route admission, and confirming SCC-assigned securityContext fields remain
unset in the operand pods.

To test Route creation and the Deployment template that the operator generates
when it discovers the SCC API, use a disposable [kind-ocp](https://github.com/stackrox/kind-ocp)
cluster. Only the `openshift-api-crds` layer is needed. The suite builds the
operator from the checkout. It does not test Route admission or SCC enforcement.

```sh
(
  set -eu
  cfg="$(mktemp)"
  cat >"$cfg" <<EOF
prefix: apme-e2e-$$
profile: api
profiles:
  api:
    layers: [openshift-api-crds]
EOF
  kind-ocp create --config "$cfg" --count 1
  trap 'kind-ocp delete --config "$cfg"; unlink "$cfg"' EXIT
  KIND_CLUSTER="apme-e2e-$$-1"
  KUBECONFIG="$(kind-ocp kubeconfig "$KIND_CLUSTER" --config "$cfg")"
  export KIND_CLUSTER KUBECONFIG
  APME_OPENSHIFT_E2E=1 go test ./test/e2e -run TestE2E -count=1 -v -ginkgo.label-filter=openshift
)
```

## Release

Operator releases are independent of APME image tags. Each operator release pins
a default APME tag via `DefaultVersion` in `api/v1alpha1/apme_types.go`
(override per CR with `spec.version`). End users install with:

```sh
kubectl apply -f https://github.com/ansible/apme-operator/releases/latest/download/install.yaml
```

1. Bump `DefaultVersion` (and samples/docs) when adopting a new APME tag.
2. Tag the repo: `git tag v0.1.0 && git push upstream v0.1.0`
3. `.github/workflows/release.yml` builds `linux/amd64` + `linux/arm64`, verifies
   both arches are in the pushed index, pushes to `ghcr.io/<owner>/apme-operator`,
   builds and validates the OLM bundle, publishes
   `ghcr.io/<owner>/apme-operator-bundle` (multi-arch) and
   `ghcr.io/<owner>/apme-operator-catalog` images, attaches `dist/install.yaml`
   and `dist/bundle.tar.gz` to a GitHub Release, and mirrors images to Quay when
   `QUAY_USERNAME` / `QUAY_PASSWORD` are configured.
   OLM installation and `ClusterExtension` examples live in
   [olm-install.md](olm-install.md) and `deploy/olm/`.

Local equivalent:

```sh
make docker-buildx IMG=ghcr.io/$USER/apme-operator:0.1.0
make build-installer IMG=ghcr.io/$USER/apme-operator:0.1.0
```

## Project layout

```
api/v1alpha1/          Apme CRD types
cmd/                   manager main
config/                CRD, RBAC, manager, samples, kustomize
internal/controller/   thin reconciler (server-side apply)
internal/resolve/      CR → Desired (defaults, database mode)
internal/manifests/    SA, PVC, Services, Routes, Ingress, NP, Deployment
  containers/          one builder per APME container
  postgres/            StatefulSet + generated Secret
scripts/operator.mk    inner-loop helpers
test/                  e2e and shared test helpers
```

## Agent / automation notes

Repo-specific agent skills live under [`.agents/skills/`](../.agents/skills/). See [AGENTS.md](../AGENTS.md) for quality-gate expectations when opening PRs.
