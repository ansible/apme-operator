# OLM Permissions and Tenant Isolation (ansible/apme-operator)

This operator watches `apme.ansible.com/apmes` (Namespaced, `TopologySimple`).

## OLMv0 aggregation

When installed via OLMv0 `ClusterServiceVersion` with `customresourcedefinitions.owned`,
OLM aggregates permissions for `apmes` into the `admin`/`edit` `ClusterRoles`.
Any user with `edit` in a namespace can `create` `Apme` in that namespace. This is
expected OLM behavior (see Red Hat RHSB-2026-022 Product Impact guidance for
generic OLM operators).

## What the reconciler does

The controller (`config/rbac/role.yaml`) creates only namespaced objects in the
`Apme`'s namespace: `ServiceAccount` (`internal/manifests/sa.go`), `PVC`,
`Deployment`/`StatefulSet` (`internal/manifests/deployment.go`,
`internal/manifests/postgres/statefulset.go`), `Service`, `Route`/`Ingress`,
`NetworkPolicy`, and `ConfigMap`/`Secret` references via `LocalObjectReference`.
It does not create `ClusterRoleBinding` or mint tokens, and `hostNetwork`/`hostPID`
are not used. The operator reads `pods` and `events` for status diagnostics.
Operand pods set hardened Pod Security fields (`RuntimeDefault` seccomp, no
privilege escalation, drop `ALL` capabilities), disable ServiceAccount token
automount, and managed Postgres uses the dedicated `<name>` ServiceAccount.
On OpenShift pod-level UID/GID/fsGroup/runAsNonRoot are left unset by default so
`restricted-v2` SCCs assign namespace ranges; on vanilla Kubernetes
image-compatible numeric defaults are applied (1001 for APME pods, 26 for
managed Postgres, `runAsNonRoot: true`) and can be overridden via
`spec.securityContext` / `spec.database.postgres.securityContext`. Shared
defaults live in `internal/manifests/containers/security.go` and
`internal/resolve/desired.go`.

Operator images are taken from `spec.image.registry`, `spec.version`,
`spec.database.postgres.image`, `spec.abbenay.image`, and `spec.plugins[].image`
(see `api/v1alpha1/apme_types.go` and `internal/resolve/desired.go`). A tenant
with `edit` can already `create` arbitrary `Deployment`s, so this does not expand
privilege beyond `edit` except for `route.openshift.io/custom-host` (generated
ClusterRole rule near the end of `config/rbac/role.yaml`).

## Hardening

* Validate `plugins[].image` and other image fields against an allowlist when the
  operator is run with `APME_ALLOWED_REGISTRIES` (env). If unset, behavior is
  unchanged for compatibility. See `internal/resolve/desired.go`.
* Restrict managed OpenShift Route hosts with
  `--allowed-route-host-suffixes` or `APME_ALLOWED_ROUTE_HOST_SUFFIXES`
  (comma-separated DNS suffixes, e.g. `apps.example.com`). A host must equal a
  suffix or end with `.<suffix>`. Empty/unset preserves compatibility (any
  valid DNS host allowed). A tenant-controlled host outside the allowlist fails
  with `Degraded=True`/`Ready=False` reason `RouteHostNotAllowed`. This bounds
  the custom-host permission granted to the operator: a namespace `edit` tenant
  can still create a Route in its own namespace, but the operator refuses to
  request an out-of-policy host on its behalf.
* Route TLS certificates can be supplied via
  `spec.exposure.route.tls.secretName` (user-owned same-namespace Secret;
  validated PEM `tls.crt`/`tls.key`, optional `ca.crt`; edge termination only).
  The operator reads the Secret but never adopts or deletes it. The certificate
  and key are copied into the managed Route `spec.tls` fields, so principals
  with Route read access in that namespace (for example namespace `view`) can
  read them; use this option only where that visibility is acceptable.
* Managed Route/Ingress exposure rejects non-default origin ports so a tenant
  cannot expect the operator to front arbitrary services; custom ports require
  disabling managed exposure and using an external proxy.
* To disable aggregation on OLMv0, set `OLMConfig` disablement per RHSB guidance
  or grant `Apme` access via explicit `RoleBinding` instead of relying on
  aggregated `edit`.
* OLMv1 (File-Based Catalog, `ClusterExtension`) does not aggregate and is not
  affected; it is the long-term path (OCP 4.18+). See
  [OLM installation](olm-install.md) for bundle/catalog images and examples.
* Release artifacts include `ghcr.io/ansible/apme-operator-bundle:vX.Y.Z` and
  `ghcr.io/ansible/apme-operator-catalog:vX.Y.Z` (plus Quay mirrors when
  release credentials are configured).
