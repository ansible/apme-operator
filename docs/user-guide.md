# User guide

Install and configure APME with the `Apme` custom resource.

## Prerequisites

- A Kubernetes cluster with `kubectl` (or OpenShift with `oc`)
- The APME Operator deployed in the cluster (see [Install the operator](#install-the-operator) or the [development guide](development.md#build-and-deploy))
- For OpenShift Routes: a project/namespace, plus an HTTPS origin with a DNS hostname in `exposure.uiBaseURL` (or `exposure.apiBaseURL` when headless) under a host covered by the router certificate (normally the cluster's `*.apps` domain)
- For vanilla Kubernetes: an Ingress controller/IngressClass, a default StorageClass (or explicit `storageClass` fields), and the [vanilla Kubernetes section](#vanilla-kubernetes-non-openshift) prerequisites
- For external Postgres: a Secret with a validated `postgresql+asyncpg://` URL (and optionally a CA bundle ConfigMap for private-CA TLS)

## Install the operator

Prefer a published release (no local image build):

```sh
kubectl apply -f https://github.com/ansible/apme-operator/releases/latest/download/install.yaml
```

Pin a version when you need a fixed install:

```sh
kubectl apply -f https://github.com/ansible/apme-operator/releases/download/v0.1.0/install.yaml
```

Each GitHub Release attaches `install.yaml` with the controller image pinned to that tag
(`ghcr.io/ansible/apme-operator:<version>`). Releases also publish OLM bundle and
catalog images for OpenShift OLM and OLMv1 `ClusterExtension` installs; see the
[OLM installation guide](olm-install.md). For local iteration, use the
[development build-and-deploy](development.md#build-and-deploy) path.

## Deploy an Apme instance

Minimal managed-Postgres example (OpenShift Route):

```yaml
apiVersion: apme.ansible.com/v1alpha1
kind: Apme
metadata:
  name: apme
spec:
  version: "2026.12.2"
  replicas: 1                 # max 1 in v1
  exposure:
    # Browser-facing origin for the RHDH Local UI and the derived Route host.
    uiBaseURL: https://apme.apps.example.com
    route:
      enabled: true
  # database.connectionSecretRef unset => operator creates Postgres
  abbenay:
    enabled: false
```

Apply (with a local checkout):

```sh
kubectl create namespace apme --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -n apme -f config/samples/apme_v1alpha1_apme.yaml
```

Or without a checkout:

```sh
kubectl apply -n apme -f https://raw.githubusercontent.com/ansible/apme-operator/main/config/samples/apme_v1alpha1_apme.yaml
```

Samples in-repo:

| File | Use |
|------|-----|
| [`config/samples/apme_v1alpha1_apme.yaml`](../config/samples/apme_v1alpha1_apme.yaml) | Managed Postgres + OpenShift Route (edit `uiBaseURL`) |
| [`config/samples/apme_v1alpha1_apme_ingress.yaml`](../config/samples/apme_v1alpha1_apme_ingress.yaml) | Vanilla Kubernetes Ingress + TLS Secret (edit host/class/secret) |
| [`config/samples/apme_v1alpha1_apme_external.yaml`](../config/samples/apme_v1alpha1_apme_external.yaml) | External DB Secret (optional CA ConfigMap) |
| [`config/samples/apme_v1alpha1_apme_plugins.yaml`](../config/samples/apme_v1alpha1_apme_plugins.yaml) | Example `spec.plugins` entry (`apme-plugins`) |

`config/samples` is kustomize-buildable (`kubectl create namespace apme && kubectl apply -k config/samples`); every sample has a unique name and builds into the `apme` namespace. `kubectl apply -n <ns> -f <sample>` also works for individual files without a namespace.

## Spec overview

`metadata.name` must be a lowercase DNS label starting with a letter, without dots, and at most 43 characters long. The operator appends suffixes such as `-postgres` to derive Service, StatefulSet, and PVC names, uses the name as a label value, and derives Postgres pod hostnames; invalid names fail reconciliation with a clear status message.

| Field | Default / notes |
|-------|-----------------|
| `version` | APME **calendar** image tag (default `2026.12.2`), not a git SHA and not the operator release tag |
| `image.registry` | `quay.io/ansible`; images are `{registry}/apme-{name}:{version}` |
| `replicas` | `1` (maximum 1 in v1) |
| `components.*` | Optional toggles (`gitleaks`, `collectionHealth`, `depAudit`, `ui`); omitted booleans default **true** |
| `exposure.uiBaseURL` | Browser-facing origin of the RHDH Local UI. **Required** whenever `components.ui` is enabled (the default). Drives Backstage URLs/CORS and the managed exposure hostname. Optional custom ports are only valid when Route and Ingress are disabled (external proxy/port-forward); managed Route/Ingress exposure only serves port 443 (https) or 80 (http) |
| `exposure.apiBaseURL` | Browser-facing origin of the Gateway API in headless mode (`components.ui: false`). **Required** when headless Route or Ingress exposure is enabled; ignored when UI is on. Same default-port restriction as `uiBaseURL` when Route/Ingress are enabled |
| `plugins` | Optional third-party Plugin sidecars; omitted/empty = none (see below). Per-plugin `securityContext` can override `runAsUser`, `runAsGroup`, and `runAsNonRoot` for that container |
| `database` | Managed Postgres unless `connectionSecretRef.name` is set |
| `storage` | PVC sizes for sessions and Galaxy proxy cache, and an optional existing claim for Gateway Git fetches. Sizes can be increased; shrinking or changing `storageClass` is rejected; negative sizes are rejected and omitted/zero sizes use the defaults |
| `securityContext` | Pod-level `runAsUser`, `runAsGroup`, `fsGroup`, `runAsNonRoot` for the APME Deployment. On vanilla Kubernetes defaults to 1001/1001/1001 and `runAsNonRoot: true`; on OpenShift defaults remain unset for the SCC namespace range |
| `database.postgres.securityContext` | Pod-level security context for managed Postgres. Vanilla defaults 26/26/26 and `runAsNonRoot: true`; OpenShift defaults unset for SCC ranges |
| `database.caBundleConfigMapRef` | External Postgres only: same-namespace PEM CA bundle ConfigMap/key (default key `ca-bundle.crt`) for TLS verification |
| `galaxyProxy.tls` | Default collection-download verification and optional Hub CA ConfigMap |
| `exposure.route` | **Opt-in** (`enabled: false` by default); needs the OpenShift Route API and an HTTPS `uiBaseURL` (or `apiBaseURL` when headless) with a DNS hostname. The Route host is derived from that origin; on clusters without the Route API enabling it fails with `Degraded=True`/`RouteAPINotAvailable`. Optional `route.tls.secretName` supplies a same-namespace Route TLS certificate; operator-configured allowed host suffixes are enforced when set |
| `exposure.route.tls.secretName` | Optional user-owned same-namespace TLS Secret (`tls.crt`, `tls.key`, optional `ca.crt`) loaded into the managed Route (`certificate`/`key`/`caCertificate`). Edge termination only; changes update the Route; the Secret is never adopted or deleted |
| `exposure.ingress` | Optional vanilla Kubernetes Ingress. The Ingress host is derived from the active origin; an IP origin produces a hostless Ingress. Ready/URL wait for an Ingress controller to populate `status.loadBalancer` |
| `abbenay` | AI sidecar; **off** by default |
| `resources` | Optional floor overrides applied to every APME container |
| `networkPolicy` | Enabled by default; only Gateway :8080 and UI :8081 are admitted. Set `networkPolicy.allowPluginProbePorts: true` to add custom plugin TCP probe ports when your CNI enforces NetworkPolicy on kubelet probes |

Full schema: [`api/v1alpha1/apme_types.go`](../api/v1alpha1/apme_types.go) and the generated CRD under `config/crd/`.

## Pod security

Operand containers run with a hardened container security context:
`RuntimeDefault` seccomp, `allowPrivilegeEscalation: false`, and all Linux
capabilities dropped. Operand pods disable ServiceAccount token automount.
Managed Postgres uses the dedicated `<name>` ServiceAccount.

### Platform defaults (OpenShift vs vanilla Kubernetes)

The operator detects OpenShift capability from the `security.openshift.io`
SCC API at startup (Route availability is detected separately from
`route.openshift.io`). If API discovery fails transiently at startup it waits
briefly and then defaults to OpenShift-safe behavior (SCC-managed fields left
unset) rather than injecting vanilla UID/GID values that restricted-v2 could
reject:

- **OpenShift (default, primary runtime):** pod-level `runAsUser`, `runAsGroup`,
  `fsGroup`, and `runAsNonRoot` are left unset so the `restricted-v2` SCC assigns
  the namespace UID/GID/fsGroup ranges and enforces non-root. This preserves
  existing OpenShift behavior. Explicit `spec.securityContext` values are still
  applied if set, but must be compatible with the project's SCC range.
- **Vanilla Kubernetes:** unset fields default to image-compatible values so
  typical CSI PVCs are writable without an SCC and the operands pass the
  restricted Pod Security Standard:
  - APME Deployment: `runAsUser: 1001`, `runAsGroup: 1001`, `fsGroup: 1001`,
    `runAsNonRoot: true`.
  - Managed Postgres: `runAsUser: 26`, `runAsGroup: 26`, `fsGroup: 26`,
    `runAsNonRoot: true`.
  These values match the default images and let kubelet apply fsGroup ownership
  to mounted PVCs.

Override pod-level values with `spec.securityContext` (APME) or
`spec.database.postgres.securityContext` (managed Postgres). If only
`runAsUser` is set, `runAsGroup` and `fsGroup` default to that UID on vanilla
Kubernetes; on OpenShift unset fields remain unset. Example:

```yaml
spec:
  securityContext:
    runAsUser: 2000
    runAsGroup: 2000
    fsGroup: 2000
    runAsNonRoot: true
  database:
    postgres:
      securityContext:
        runAsUser: 26
        runAsGroup: 26
        fsGroup: 26
```

Set all pod values to numeric non-root values for restricted Pod Security
Admission. On OpenShift do not set values that fall outside the namespace SCC
range; omit them to let SCC admission choose. Custom plugin and Postgres images
must run with the configured UID/GID (the default Abbenay image resolves to UID
1001 and works with the vanilla defaults).

`spec.securityContext` is pod-wide and applies to every container in the Simple
pod. If a custom plugin image hard-codes a different UID/GID, set
`spec.plugins[].securityContext` to override `runAsUser`, `runAsGroup`, and/or
`runAsNonRoot` for that plugin container only; unset fields continue to inherit
the pod defaults (vanilla) or remain SCC-managed (OpenShift). `fsGroup` is
pod-level only and cannot be overridden per plugin. Example:

```yaml
spec:
  plugins:
    - name: orgpolicy
      image: registry.example.com/apme-plugin-orgpolicy:1.0
      securityContext:
        runAsUser: 2000
        runAsGroup: 2000
        runAsNonRoot: true
```

### Gateway Git fetch storage

Git-hosted collection and role requirements are disabled by default. Before
enabling **Settings → Git collections and roles → Allow Git requirements for
all projects**, provision bounded temporary storage for the Gateway and set
`spec.storage.gitFetchClaimName` to an existing PVC in the `Apme` namespace.
When Git requirements stay disabled, leave the claim field unset. Regular scans,
project repository checkouts, and Galaxy dependencies work without this volume.

The operator mounts the claim at `/run/apme-git` in the Gateway and sets
`APME_GIT_FETCH_ROOT` to that path.

```yaml
spec:
  storage:
    gitFetchClaimName: apme-git-fetch
```

Provision a claim dedicated to this deployment. Its filesystem must appear in
the Gateway as a writable tmpfs mount with positive kernel-enforced limits of
at most **512 MiB** and **65,536 inodes**. A PVC's requested capacity alone
cannot enforce these limits. A memory-backed `emptyDir` supports a size limit
but cannot set an inode limit. Ensure the mount is writable by the Gateway's
runtime UID or group and account for the tmpfs in the Gateway's memory budget.

For a single-node deployment, a cluster administrator can mount a dedicated
tmpfs and expose it through a local PersistentVolume with affinity to that node.

Create the claim before setting the reference. The operator checks the claim's
existence, volume mode, and lifecycle state before updating the Deployment.
The replacement APME pod waits for Kubernetes to bind and mount the claim.
The Gateway checks the mount and limits when it fetches Git requirements.

[Git collection and role requirements](https://github.com/ansible/apme/blob/v2026.12.2/docs/guides/GIT_REQUIREMENTS.md) · [Gateway Git fetch safeguards](https://github.com/ansible/apme/blob/v2026.12.2/docs/guides/SAFE_GIT_FETCH.md#temporary-storage)

### Images and tags

The operator pulls one shared tag for all APME containers:

`{spec.image.registry}/apme-{component}:{spec.version}`

Examples with defaults: `quay.io/ansible/apme-engine:2026.12.2`, `…/apme-ui:2026.12.2`, `…/apme-gateway:2026.12.2`.

- Tags are **APME calendar releases** published on Quay under `quay.io/ansible/apme-*`.
- They are **not** operator git tags (`v0.1.0`) and **not** Helm chart SHA digests unless that digest is also tagged on the Quay `apme-*` repositories.
- Set `spec.version` to a tag that exists on Quay for your registry; use `spec.image.pullSecrets` / a mirror registry when pulling privately.
- If a tag is missing, pods show `ImagePullBackOff` and the `Apme` status surfaces an `ImagePullError` / waiting message with the resolved image name.
- Trailing slashes on `spec.image.registry` are trimmed before building image references. Malformed registries (for example, empty path components like `quay.io//ansible` or a URL scheme) fail reconciliation with a validation error.
- Image allowlist validation (`APME_ALLOWED_REGISTRIES`) checks only images that are used: a disabled Abbenay `image` and managed-Postgres `image` in external database mode are ignored.

### UI (RHDH Local Backstage)

The UI is the RHDH Local Backstage host, deployed as the `ui` container from
`{registry}/apme-ui:{version}` — the same shared tag as every other APME
container. `spec.version` must select an APME release whose `apme-ui` image is
the Backstage host (the legacy nginx SPA builds are not supported by this
operator).

`spec.exposure.uiBaseURL` sets the browser origin and is required whenever the
UI is enabled (the default); the reconcile fails with a clear message until it
is set.

```yaml
spec:
  exposure:
    uiBaseURL: https://apme.apps.example.com
    route:
      enabled: true
```

Routes and Ingress derive their host from the active origin's DNS hostname.
An enabled OpenShift Route requires a DNS hostname and an **HTTPS** origin, so
Routes are opt-in (`exposure.route.enabled: true`); creating a managed Route
with that host needs `routes/custom-host` RBAC on the operator ServiceAccount
(included in the bundled ClusterRole). For an IP origin, use a hostless
Ingress or an external proxy. When a proxy terminates the browser origin,
forward the original Host matching that origin; separate Route/Ingress host
overrides are not supported.

Managed Route and Ingress exposure only serves the scheme's default port
(`443` for `https`, `80` for `http`). A custom port in `uiBaseURL`/`apiBaseURL`
is rejected with `Degraded=True` while Route or Ingress is enabled; use the
default port, or disable managed exposure and put an external proxy/port-forward
in front of the service for non-default ports.

#### Route host allowlist and custom certificates

When OLM aggregates the `Apme` CRD into `edit`, any namespace tenant with `edit`
could otherwise request an arbitrary custom Route host through
`spec.exposure.uiBaseURL`. Operators installed via OLM can restrict managed
Route hosts with the operator flag
`--allowed-route-host-suffixes` or environment variable
`APME_ALLOWED_ROUTE_HOST_SUFFIXES` (comma-separated DNS suffixes, leading dots
accepted, for example `apps.example.com,apps.other.example`). A host must equal
an allowed suffix or end with `.<suffix>` (case-insensitive). Empty/unset keeps
the previous compatibility behavior (any valid DNS host allowed). Invalid
suffix configuration fails operator startup; a disallowed `Apme` host fails
reconciliation with `Degraded=True`/`Ready=False` reason `RouteHostNotAllowed`.

Routes use the OpenShift router's default certificate unless
`spec.exposure.route.tls.secretName` references a same-namespace TLS Secret
containing a matching PEM `tls.crt`/`tls.key` pair (and optional PEM `ca.crt`
for `caCertificate`). Only `edge` termination is supported. The operator
validates the Secret on every reconcile, never adopts or deletes it, and updates
the Route when the referenced certificate content changes. Missing or invalid
Secrets fail reconciliation with a clear error. The certificate and key are
copied into the managed Route `spec.tls` fields, so principals with Route read
access in the namespace (for example namespace `view`) can read them; use this
option only where that visibility is acceptable.

The UI serves its own auth and plugin endpoints and proxies `/api/v1` to the
Gateway over pod-local HTTP; the Gateway keeps the versioned API on
`/api/v1` beside the UI. This is the personal RHDH profile with guest sign-in
and shared APME access: anyone who can reach the origin can use the instance.
Use it on a trusted cluster or behind access controls. To use port forwarding
without a managed external endpoint, leave Routes and Ingress disabled and use
`http://localhost:8081` when forwarding the UI service to that port. The UI
service is always reachable within the cluster.

### Headless API-only deployment

Set `components.ui: false` to omit the UI container and UI Routes/Ingress. The
Gateway API is served at `/` instead of `/api/v1`. When headless Route or
Ingress exposure is enabled, set `spec.exposure.apiBaseURL`; the managed host
is derived from its hostname.

```yaml
spec:
  components:
    ui: false
  exposure:
    apiBaseURL: https://api.apme.apps.example.com
    route:
      enabled: true
```

### Third-party plugins (`spec.plugins`)

Org-specific policy containers (banned collections, custom scanners, etc.) belong in `spec.plugins`, not in the built-in OPA/Native images. Each entry is an org-supplied image; the operator does **not** pull `quay.io/ansible/apme-*` for plugins.

```yaml
spec:
  plugins:
    - name: orgpolicy
      image: registry.example.com/apme-plugin-orgpolicy:1.0
      # port: 50100   # optional; omit to auto-assign in 50100–50199
      configMapRef:
        name: orgpolicy-data   # optional; mounted read-only at /etc/apme-plugin
      # Optional container-level overrides for this plugin only. Unset fields
      # inherit pod defaults (vanilla) or stay SCC-managed (OpenShift).
      # fsGroup is pod-level only via spec.securityContext.
      # securityContext:
      #   runAsUser: 2000
      #   runAsGroup: 2000
      #   runAsNonRoot: true
```

| Contract | Value |
|----------|--------|
| Container name | `plugin-<name>` |
| Listen env (plugin) | `APME_PLUGIN_LISTEN=0.0.0.0:<port>` |
| Engine discovery | `APME_PLUGIN_<NAME>_ADDRESS=127.0.0.1:<port>` (`name` uppercased) |
| Port range | `50100–50199` (explicit or operator-assigned; stable across reconciles) |
| `name` | Required, unique, `[a-z0-9]+`, max 32 (no hyphens) |

Plugins are optional for Engine: until ansible/apme ships ADR-042 discovery, unknown `APME_PLUGIN_*` env vars are ignored. See also [`config/samples/apme_v1alpha1_apme_plugins.yaml`](../config/samples/apme_v1alpha1_apme_plugins.yaml).

## Abbenay provider configuration

For a Red Hat MaaS endpoint that implements OpenAI Chat Completions, configure
the provider with `engine: redhat`. The virtual provider name, model names,
credentials, and endpoint remain specific to your environment. For example:

```yaml
providers:
  rh-maas:
    engine: redhat
    base_url: https://your-maas-endpoint.example/v1
    models:
      gpt-oss-20b: {}
```

The `openai` engine uses OpenAI's Responses API. Using it with a MaaS endpoint
that implements Chat Completions can fail during streaming, including errors
such as `text part ... not found`.

`spec.abbenay.configMapRef` seeds the persistent configuration only when
`config.yaml` does not exist. Updating the seed ConfigMap does not replace an
existing configuration. Update an existing provider through Abbenay's settings
interface; use the corrected seed for new instances.

`spec.abbenay.tokenSecretRef` may reference a user-owned Secret and key; the
configured key must exist and be non-empty. When omitted, the operator generates
an owned `{name}-abbenay` Secret once. Changes to the token value roll the
Deployment, and an unowned same-named generated Secret causes a visible error
instead of being adopted.

## Galaxy proxy administration

### Private Hub certificate trust

The operator supports explicit TLS settings in the `Apme` spec:

```yaml
spec:
  galaxyProxy:
    tls:
      verify: true
      caBundleConfigMapRef:
        name: private-hub-ca
        key: ca-bundle.crt
```

Create the referenced ConfigMap in the same namespace with PEM CA certificates
under the selected key (`ca-bundle.crt` by default). An init container merges
these certificates with the Galaxy Proxy image's system roots and supplies
`SSL_CERT_FILE` to the proxy. The operator validates the bundle and includes its
contents in the pod checksum; updates are picked up during regular reconciliation
and restart the pod to rebuild trust. No additional UID or SCC privileges are needed.

Verification defaults to enabled. Set `verify: false` for an explicit lab opt-out;
the operator then sets `ANSIBLE_GALAXY_IGNORE=true`. Per-server `validate_certs`
settings from Portal/Gateway override this deployment default. For Portal-managed
Hub sources, configure `ansible.rhaap.checkSSL` consistently with the intended
TLS policy. Disabling verification does not add missing collections to Hub.

### Shared administration token

The operator creates an owned `{name}-proxy-admin` Secret with a `token` key.
Engine, Gateway, and Galaxy Proxy share this token through `APME_PROXY_ADMIN_TOKEN`,
allowing Gateway to synchronize configured Galaxy servers through the proxy's
authenticated administration API. The token is preserved across reconciles;
changes to the Secret trigger a workload rollout.

A same-named Secret without this instance's controller ownership, or with an
empty token, causes a visible reconciliation error. Resolve the name collision
before retrying reconciliation.

This authenticates Gateway configuration pushes and Engine collection preparation
to Galaxy Proxy. Collection source URLs still come
from the configured Galaxy servers.

Configure collection sources in Gateway or through the connected Portal before
scanning. Gateway's empty server list is authoritative and disables upstream
collection resolution. Configure public Galaxy explicitly if it is an intended
source.
The operator sets `APME_PROXY_REQUIRE_GATEWAY_CONFIG=1`, so the proxy waits for
Gateway configuration even when the cache is empty or unavailable. Gateway
reconciles every 15 seconds to recover from failed pushes and proxy-only restarts.

### Storage updates

Storage size and storage class changes are reconciled without leaving an opaque immutable-field error:

- Sessions, Galaxy proxy cache, and Abbenay PVCs can be expanded when their StorageClass supports volume expansion. Decreasing a size or changing its `storageClassName` is rejected with a clear `Degraded` status message; the existing PVC is left untouched.
- Managed Postgres expands its retained `data-{name}-postgres-0` PVC in place while keeping the StatefulSet `volumeClaimTemplate` stable, so unchanged reconciles remain no-ops. Shrinking or changing the Postgres `storageClass` is rejected the same way. If the data PVC does not exist yet, the StatefulSet is recreated with the updated template. Retained PVCs are never deleted automatically.

## Database

### Managed (default)

Leave `spec.database.connectionSecretRef` unset. The operator creates a single-replica Postgres StatefulSet, Service, credentials Secret, TLS Secret, SSL ConfigMap, PVC, and NetworkPolicy. Managed Postgres always serves TLS so the Gateway can connect with `ssl=verify-full` to the in-cluster Service DNS name.

The operator-owned `{name}-postgres` Secret must contain non-empty `username`, `password`, `database`, and `database-url` keys and be controlled by the `Apme` instance; a same-named unowned Secret causes a collision error instead of being adopted or modified. The credential fields must agree with `database-url`.

Managed credentials are **operator-owned and immutable** after creation. The
operator records a hash annotation (`apme.ansible.com/credentials-hash`) and
rejects edits to `username`, `password`, `database`, or `database-url` with a
clear `Degraded=True` reconciliation error instead of rolling only one side and
breaking authentication. To recover, restore the original values, or delete the
managed Postgres StatefulSet **and** retained `data-{name}-postgres-0` PVC to
recreate the database from scratch. There is no in-place credential rotation
procedure in v1.

The generated credentials Secret is owned by the `Apme` CR while the Postgres data PVC is retained when the StatefulSet is deleted. If the credentials Secret is missing but the managed Postgres StatefulSet or retained `data-{name}-postgres-0` PVC still exists, reconciliation refuses to generate a new password and reports a `Degraded=True` error. Generating a new password would not match the existing database and would break Gateway authentication. Restore the original credentials Secret, or delete the retained StatefulSet/PVC before recreating the instance and its database from scratch.

Override image, storage, or resources under `spec.database.postgres`. Managed Postgres uses `spec.image.pullPolicy` (default `IfNotPresent`) for both its init container and main Postgres container.

#### Postgres TLS certificates

By default the operator generates a CA and server certificate into `{name}-postgres-tls` (`tls.crt`, `tls.key`, `ca.crt`); the CA private key is not stored in the Secret. Generated server certificates are valid for 365 days and are renewed automatically when they enter the last 30 days of validity (or if they have already expired), replacing the CA and server certificate as a pair. Changes to certificate or CA content change a content hash on both the Gateway Deployment and Postgres StatefulSet pod templates, so both workloads roll together and init containers reload the new material. To bring your own certificates (for example from cert-manager):

```yaml
spec:
  database:
    postgres:
      tls:
        secretName: my-postgres-tls
```

The Secret must be `kubernetes.io/tls` (or opaque) with:

| Key | Purpose |
|-----|---------|
| `tls.crt` | Postgres server certificate, optionally followed by intermediate CA certificates |
| `tls.key` | Postgres server private key |
| `ca.crt` | Root CA that signed `tls.crt` or its chain (Gateway trusts this) |

Server certificates must include SANs for the managed Service DNS names, for example `apme-postgres`, `apme-postgres.<namespace>`, `apme-postgres.<namespace>.svc`, and `apme-postgres.<namespace>.svc.cluster.local`. A generated `{name}-postgres-tls` Secret must be controlled by the `Apme` instance; a user-provided `secretName` Secret does not require operator ownership but must contain all three non-empty keys. Changes to the TLS Secret content (for example `tls.crt`, `tls.key`, or `ca.crt`) roll both the Gateway Deployment and the managed Postgres StatefulSet so rotated material is picked up.

On every reconcile the operator validates the TLS Secret: PEM parsing, key/certificate match, CA chain verification, expiry, and required SANs. Invalid, mismatched, or expired user-provided material is rejected with a clear reconciliation error; certificates that are still valid but close to expiry are accepted, and users are responsible for rotating them (for example with cert-manager). Rotating the Secret triggers the same coordinated rollout of Postgres and Gateway. Unexpected keys (for example a legacy `ca.key` or other extra data) are removed from operator-generated TLS Secrets.

Switching `secretName` to a different Secret deletes the operator-owned generated
`{name}-postgres-tls` Secret. A user-provided Secret is never deleted.

### External

Point at an existing Secret:

```yaml
spec:
  database:
    connectionSecretRef:
      name: apme-external-db
      key: database-url          # default if omitted
```

The Secret value must be a `postgresql+asyncpg://` URL with a host and database
name (same contract as [APME #543](https://github.com/ansible/apme/pull/543)).
The operator validates the scheme/host/path without echoing credentials.
Changes to the Secret content roll the Deployment. `DatabaseReady` reports false
while the Secret is missing, terminating, lacks a non-empty configured key, has
an invalid URL, has an invalid configured CA bundle, or until the Gateway
Deployment is ready.

For private-CA TLS verification (for example `ssl=verify-full`), provide a
same-namespace ConfigMap containing PEM CA certificates:

```yaml
spec:
  database:
    connectionSecretRef:
      name: apme-external-db
      key: database-url
    caBundleConfigMapRef:
      name: apme-external-db-ca
      key: ca-bundle.crt       # default if omitted
```

The operator mounts the CA bundle into a merged system+custom bundle and sets
`SSL_CERT_FILE` and `PGSSLROOTCERT` on the Gateway; changing the ConfigMap
content rolls the Deployment. `caBundleConfigMapRef` is rejected in managed
Postgres mode (managed Postgres uses `spec.database.postgres.tls`).

Switching from managed to external **does not delete** leftover managed Postgres
objects (StatefulSet, Service, credentials/TLS Secrets, SSL ConfigMap,
NetworkPolicy, or PVC). The operator keeps `Degraded=True` with reason
`LeftoverManagedPostgres` while any operator-owned managed Postgres object
remains; delete those objects yourself if you no longer need them.

## Exposure

- **Route (OpenShift, primary):** opt-in — `spec.exposure.route.enabled` defaults false because the UI/API browser origin is explicit. When enabled, the Route host is derived from `exposure.uiBaseURL` (or `exposure.apiBaseURL` when headless) and requires an HTTPS origin with a DNS hostname. Setting that host requires the operator ServiceAccount to have `create` on `route.openshift.io/routes/custom-host` (included in the bundled ClusterRole). If that permission is missing, status sets `Degraded=True` with reason `RoutePermissionDenied`. If the Route API is not served by the cluster (for example vanilla Kubernetes), enabling Route fails with `Degraded=True` and `Ready=False` reason `RouteAPINotAvailable` telling you to enable Ingress or disable Route; it never silently succeeds. Route admission waits for the router's `Admitted=True` condition and reports the router's failure reason/message when it is not admitted.
- Disabling Routes (`enabled: false`) or turning off `components.ui` deletes only Routes owned by the `Apme` CR; a disabled Ingress is deleted the same way. Changing the active origin hostname recreates owned Routes so the new host converges without manual deletion.
- **Ingress (vanilla Kubernetes):** set `spec.exposure.ingress.enabled: true` plus `className` / annotations / `tlsSecretName` as needed. The Ingress host follows the active origin hostname; an IP origin produces a hostless Ingress. The operator waits for the Ingress controller to populate `status.loadBalancer` before setting `Ready=True` and `status.url`; if it never gets an address the `Ready`/`Progressing` message says the Ingress is not served yet. Controllers that do not publish a LoadBalancer/address (some NodePort/hostPort setups) will stay not-ready; use a controller that publishes status or an external proxy. A `className` must match an installed controller or be left empty only when the cluster has a default IngressClass.

Status surfaces a public URL when ready:

```sh
kubectl get apme apme -n apme -o jsonpath='{.status.url}{"\n"}'
```

Conditions include `Ready`, `Progressing`, `Degraded`, and `DatabaseReady`. Columns: `kubectl get apme`. `Degraded` reasons include `ImagePullError`, `WorkloadError`, `StoragePending`, `StorageLost`, `StorageError`, `DatabaseError`, `RoutePermissionDenied`, `RouteAPINotAvailable`, `RouteHostNotAllowed`, `LeftoverManagedPostgres`, and `ReconcileError`.

## Vanilla Kubernetes (non-OpenShift)

1. **Prerequisites:** install an Ingress controller and define/choose its
   `IngressClass`; ensure a default StorageClass exists or set
   `storage.sessions.storageClass` / `storage.proxyCache.storageClass` /
   `database.postgres.storage.storageClass` explicitly; create the namespace.
2. **Install the operator:** apply the release `install.yaml` or `make deploy`
   exactly as for OpenShift. No OLM is required for vanilla Kubernetes.
3. **Pod Security Admission:** the default vanilla pod security contexts
   (`runAsNonRoot: true`, numeric UID/GID/fsGroup) are compatible with the
   `restricted` Pod Security Standard. Namespaces enforcing `restricted` (or
   `baseline`) work with the defaults; use `spec.securityContext` and
   `spec.database.postgres.securityContext` if you need custom UID/GID/fsGroup.
4. **Exposure via Ingress:** set `exposure.route.enabled: false` (the default)
   and `exposure.ingress.enabled: true`. Create the TLS Secret referenced by
   `exposure.ingress.tlsSecretName` in the same namespace (or use cert-manager
   annotations such as `cert-manager.io/cluster-issuer`) with `tls.crt`/`tls.key`
   for the origin hostname. A hostless Ingress for an IP origin uses HTTP unless
   your controller handles TLS differently. Do not enable Route on vanilla
   Kubernetes—it returns `RouteAPINotAvailable`.
5. **Apply the sample:** edit host/class/TLS names, then apply:

```sh
kubectl create namespace apme --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -n apme -f config/samples/apme_v1alpha1_apme_ingress.yaml
kubectl get apme -n apme
```

See [`config/samples/apme_v1alpha1_apme_ingress.yaml`](../config/samples/apme_v1alpha1_apme_ingress.yaml) for a complete Ingress CR with TLS/class/annotation notes and commented security-context overrides. Built-in container probes use loopback `exec` probes (and the managed Postgres readiness probe runs `pg_isready`) so the default NetworkPolicy only needs to admit Gateway :8080 and UI :8081. Custom plugin sidecars still use a TCP probe; if your CNI enforces NetworkPolicy on kubelet probes, set `spec.networkPolicy.allowPluginProbePorts: true` (this admits the plugin ports from the same unrestricted sources as 8080/8081).

### Troubleshooting matrix

| Condition / reason | Typical message | Action |
|---|---|---|
| `Degraded=True` `RouteAPINotAvailable`, `Ready=False` | Route API not served; use Ingress or disable route | Set `exposure.route.enabled: false` and `exposure.ingress.enabled: true` on vanilla Kubernetes |
| `Degraded=True` `RoutePermissionDenied` | missing `routes/custom-host` permission | Grant the operator SA `create` on `route.openshift.io/routes/custom-host` (bundled ClusterRole) or disable Route |
| `Degraded=True` `RouteHostNotAllowed` | host is outside the configured allowed Route host suffixes | Use a host under `APME_ALLOWED_ROUTE_HOST_SUFFIXES`/`--allowed-route-host-suffixes`, or adjust the operator configuration |
| `Ready=False` with Route admission message | `Route ... was not admitted: HostAlreadyClaimed: ...` | Change the origin hostname or remove the conflicting Route; ensure host is under the router domain and DNS/certificate cover it |
| `Ready=False` with Ingress message | `Ingress ... is not served yet (no load balancer address)` | Install/enable an Ingress controller, set `exposure.ingress.className` or cluster default IngressClass, and check Ingress events |
| `Degraded=True` `StoragePending` / `StorageLost` / `StorageError` | `PVC ... is Pending` / `is Lost` / unreadable | Check `kubectl get sc,pvc -n <ns>`; configure `storageClass`/default StorageClass; verify CSI provisioning; delete/recreate Lost PVC |
| `Degraded=True` `ImagePullError` | `ImagePullBackOff: <image>` | Fix image/registry/tag; configure `image.pullSecrets`/mirror registry |
| `Degraded=True` `WorkloadError` | `Deployment ... ReplicaFailure ... PodSecurity ...` / `CreateContainerConfigError` / `CrashLoopBackOff` / `FailedMount` / event | Read the condition message and `kubectl describe pod -n <ns>`; fix PSA labels/securityContext, missing Secret/ConfigMap, or volume/storage |
| `DatabaseReady=False` / `Degraded=True` `DatabaseError` | external secret missing/being deleted/invalid URL/CA bundle invalid or Gateway not ready | Create/fix the Secret -> `postgresql+asyncpg://` URL, fix CA ConfigMap PEM, check Gateway pod |
| `Degraded=True` with managed credentials modified | `managed Postgres credentials secret ... was modified` | Restore original operator-managed credential values or delete managed StatefulSet/PVC to recreate DB |
| `Degraded=True` `LeftoverManagedPostgres` | managed Postgres objects remain after switching to external DB | Delete leftover managed Postgres objects or switch back to managed |

## Cleanup when disabling components

- Setting `components.ui: false` deletes the operator-owned `{name}-ui` Service
  and UI Route (when the Route API is present). Same-named objects not controlled
  by the `Apme` CR are left alone.
- Setting `abbenay.enabled: false` deletes the operator-owned generated
  `{name}-abbenay` token Secret and default `{name}-abbenay-config` ConfigMap.
  The Abbenay config PVC (`{name}-abbenay-config`) is retained to preserve data;
  delete it manually if you no longer need it. User-provided token Secrets and
  config ConfigMaps are never deleted.
- Setting `networkPolicy.enabled: false` deletes the operator-owned
  `{name}-engine` and `{name}-postgres` NetworkPolicies. Same-named policies not
  controlled by the `Apme` CR are left alone.

## Uninstall

1. Delete the `Apme` CR — owner references garbage-collect owned children.
2. Remove the operator: delete the release install (`kubectl delete -f …/install.yaml`) or `make undeploy`
3. Remove CRDs if desired: `make uninstall` (destructive for all `Apme` instances cluster-wide)

Managed Postgres PVCs may retain data depending on storage class reclaim policy; delete PVCs explicitly if you need a clean slate.
