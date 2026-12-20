# OLM and ClusterExtension installation

The APME Operator can be installed with Operator Lifecycle Manager (OLM) in
addition to the plain `install.yaml` manifest. Release publication produces:

| Artifact | Location |
|----------|----------|
| Operator image (multi-arch) | `ghcr.io/ansible/apme-operator:vX.Y.Z` |
| OLM bundle image (multi-arch) | `ghcr.io/ansible/apme-operator-bundle:vX.Y.Z` (plus `:latest` for non-prerelease releases) |
| File-based catalog image | `ghcr.io/ansible/apme-operator-catalog:vX.Y.Z` (plus `:latest` for non-prerelease releases) |
| GitHub Release assets | `install.yaml`, `bundle.tar.gz` |

When the release workflow has Quay credentials configured, the same bundle and
catalog images are also published under
`quay.io/<namespace>/apme-operator-bundle:vX.Y.Z` and
`quay.io/<namespace>/apme-operator-catalog:vX.Y.Z`. The OLM package name is
`apme-operator`, the CSV name is `apme-operator.vX.Y.Z`, and generated bundle
metadata uses the `alpha` channel.

OLMv0 installation aggregates the `Apme` CRD into the `edit`/`admin` roles
(OLMv1 does not aggregate). See
[OLM permissions and tenant isolation](olm-permissions.md) for the resulting
tenant model, and configure `APME_ALLOWED_ROUTE_HOST_SUFFIXES` (or the operator
`--allowed-route-host-suffixes` flag) when tenants should not be able to request
arbitrary OpenShift Route hosts.

## OLMv1 (`ClusterExtension`)

Requires an OLMv1-enabled cluster (`olm.operatorframework.io` APIs served, for
example OpenShift 4.18+ with operator-controller). Verify the API version served
on your cluster before applying; the example below uses the `v1` API.

1. Apply the catalog that references the published catalog image (replace the
   tag with the release you want; edit `deploy/olm/cluster-catalog.yaml`):

   ```sh
   kubectl apply -f deploy/olm/cluster-catalog.yaml
   ```

2. Verify the catalog becomes available and serves the `apme-operator` package:

   ```sh
   kubectl get clustercatalog apme-catalog -o jsonpath='{.status.conditions}{"\n"}'
   ```

3. Create the installation namespace and apply the `ClusterExtension`
   (`deploy/olm/cluster-extension.yaml` pins `version: 0.1.0`; adjust it):

   ```sh
   kubectl create namespace apme-operator-system --dry-run=client -o yaml | kubectl apply -f -
   kubectl apply -f deploy/olm/cluster-extension.yaml
   ```

4. Check installation and operands:

   ```sh
   kubectl get clusterextension apme-operator
   kubectl -n apme-operator-system get deploy,pods
   ```

The operator bundles a deployment that defaults to `APME_ALLOWED_ROUTE_HOST_SUFFIXES`
unset (compatible with any valid Route host). To enforce an allowlist on OLM
installs, set `APME_ALLOWED_ROUTE_HOST_SUFFIXES` on the operator Deployment
(for OLMv0 this can be done through Subscription `spec.config.env`; OLMv1 uses
the bundle/extension configuration mechanism supported by your OLM version), or
pass `--allowed-route-host-suffixes=apps.example.com` in the Deployment args.

## OLMv0 (`operator-sdk run bundle`, OpenShift OLM)

On an OpenShift cluster with OLM installed, install the published bundle image
directly (replace `v0.1.0` with the release tag):

```sh
kubectl create namespace apme-operator-system --dry-run=client -o yaml | kubectl apply -f -
operator-sdk run bundle ghcr.io/ansible/apme-operator-bundle:v0.1.0 \
  --namespace apme-operator-system
```

`operator-sdk` resolves the bundle image and creates the OLM `CatalogSource`,
`Subscription`, and CSV. Watch the CSV reach `Succeeded`:

```sh
kubectl -n apme-operator-system get csv,subscription,catalogsource
```

You can also build and inspect the bundle locally without a cluster:

```sh
make bundle IMG=ghcr.io/ansible/apme-operator:v0.1.0 VERSION=0.1.0
./bin/operator-sdk bundle validate ./bundle   # re-run validation; make bundle already validates
```

To install from the published catalog image with plain OLMv0 resources instead
of `operator-sdk run bundle`, create an `OperatorSource`/`CatalogSource` pointing
at `ghcr.io/ansible/apme-operator-catalog:v0.1.0` and a `Subscription` for package
`apme-operator` in a namespace (channel `alpha`). `operator-sdk run bundle` is
the recommended path because it creates those resources with the expected
defaults.

## Upgrade and removal

- Upgrade by changing the `ClusterExtension.spec.source.catalog.version` (OLMv1)
  or letting the `Subscription` resolve a newer catalog version (OLMv0).
- Delete the `Apme` CRs before removing the operator so owned operands are
  garbage-collected; retained Postgres PVCs are not deleted automatically.
- Remove the operator by deleting the `ClusterExtension` (OLMv1) or using
  `operator-sdk cleanup apme-operator` / deleting the OLM `Subscription` and
  CSV (OLMv0). See the user guide's [Uninstall](user-guide.md#uninstall) section
  for CRD and PVC cleanup.

## Verification scope

The repository CI builds and validates the OLM bundle in the test workflow
(`make bundle`, including `operator-sdk bundle validate ./bundle`) and during
the release workflow, and checks `kustomize build config/manifests` and
`kustomize build config/samples`. Live OLM installation is not exercised in
default CI because it requires an OLMv0/OLMv1 cluster; use the manual
verification guidance in the
[development guide](development.md#end-to-end-tests) (or a separately gated
OpenShift workflow) when an OCP cluster is available.
