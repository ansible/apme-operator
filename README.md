# APME Operator

[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![Tests](https://github.com/ansible/apme-operator/actions/workflows/test.yml/badge.svg)](https://github.com/ansible/apme-operator/actions/workflows/test.yml)
[![Code of Conduct](https://img.shields.io/badge/code%20of%20conduct-Ansible-yellow.svg)](https://docs.ansible.com/ansible/latest/community/code_of_conduct.html)

A Kubernetes operator for deploying and managing [APME](https://github.com/ansible/apme) on OpenShift, built with [Operator SDK](https://sdk.operatorframework.io/) / [Kubebuilder](https://book.kubebuilder.io/) (Go).

The operator reconciles a namespaced `Apme` custom resource into the **Simple** all-in-one topology (Gateway and UI share the engine Deployment), with **Postgres-only** persistence — either a managed single-replica StatefulSet or an external connection Secret. Operands default to NetworkPolicies and hardened pod specs; OpenShift uses SCC-assigned UID/GID/fsGroup ranges, while vanilla Kubernetes applies image-compatible numeric defaults (`runAsNonRoot`, UID/GID/fsGroup) and supports explicit CR overrides.

## Scope (v1)

| Included | Not in v1 |
|----------|-----------|
| Simple topology (`status.topology: Simple`) | Split / Gateway-outside topology |
| Managed or external Postgres | Backup / Restore CRDs |
| Opt-in OpenShift Routes and Ingress | Multi-replica Simple deployments |

## Quick start

Requires `kubectl` (or `oc`) and a cluster. OpenShift is the primary target (Routes); vanilla Kubernetes is supported via Ingress with an installed ingress controller and appropriate storage/security defaults (see [Vanilla Kubernetes](docs/user-guide.md#vanilla-kubernetes-non-openshift)).

### Install from a release (preferred)

Release images are multi-arch (`linux/amd64` + `linux/arm64`). Prefer this path on any cluster architecture.

```sh
kubectl apply -f https://github.com/ansible/apme-operator/releases/latest/download/install.yaml

kubectl create namespace apme --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -n apme -f https://raw.githubusercontent.com/ansible/apme-operator/main/config/samples/apme_v1alpha1_apme.yaml
```

Edit `spec.exposure.uiBaseURL` in the sample to the HTTPS hostname users visit (covered by your router certificate/DNS). On **vanilla Kubernetes** use the Ingress sample instead and edit its host, IngressClass, and TLS Secret (or cert-manager annotations):

```sh
kubectl apply -n apme -f config/samples/apme_v1alpha1_apme_ingress.yaml
```

`route.enabled` requires the OpenShift Route API and fails with `RouteAPINotAvailable` on vanilla clusters; see [Vanilla Kubernetes](docs/user-guide.md#vanilla-kubernetes-non-openshift) for StorageClass, Pod Security Admission, Ingress/TLS, sample, and troubleshooting guidance.

Pin a version with `…/releases/download/vX.Y.Z/install.yaml`. See the [user guide](docs/user-guide.md#install-the-operator).

If you mirror the operator image to a private registry, copy the **full multi-arch index** (all platforms), not a single platform digest — an amd64-only retag CrashLoops on ARM nodes with `exec format error`.

### Build and deploy from source

`make docker-build` produces a **single-arch** image for the host (or `PLATFORM`). For ARM or mixed clusters, publish a multi-arch tag with `docker-buildx` instead:

```sh
export IMG=quay.io/$USER/apme-operator:dev
# Multi-arch (amd64 + arm64) — required when the cluster arch may differ from the build host:
make docker-buildx IMG=$IMG
make deploy IMG=$IMG

# Or single-arch (BuildKit) only when every node shares one arch,
# e.g. amd64 host building for an all-ARM single-arch cluster:
# make docker-build PLATFORM=linux/arm64 docker-push deploy IMG=$IMG
```

```sh
kubectl create namespace apme --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -n apme -f config/samples/apme_v1alpha1_apme.yaml
```

The sample sets `spec.exposure.uiBaseURL` — the browser origin of the RHDH Local UI, which every UI-enabled `Apme` requires. The managed Route/Ingress host is derived from that origin. For a headless API-only deployment set `components.ui: false` and `spec.exposure.apiBaseURL`; no UI container or UI ingress is created. `config/samples` is kustomize-buildable (`kubectl apply -k config/samples` after creating namespace `apme`).

Check status:

```sh
kubectl get apme -n apme
kubectl get pods -n apme
```

CRDs only: `make install`. Tear down: delete the `Apme` CR (owned objects GC), then remove the install manifest or `make undeploy` / `make uninstall`.

## Documentation

| Doc | Contents |
|-----|----------|
| [User guide](docs/user-guide.md) | CR fields, database modes, exposure, samples |
| [Development](docs/development.md) | Prerequisites, make targets, layout, tests |
| [Contributing](CONTRIBUTING.md) | PR workflow and quality gates |
| [Security](.github/SECURITY.md) | Vulnerability reporting |
| [OLM installation](docs/olm-install.md) | OLM bundle/catalog images, `ClusterExtension`, and `operator-sdk run bundle` |
| [OLM permissions](docs/olm-permissions.md) | OLM aggregation and tenant isolation considerations |

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) and the [development guide](docs/development.md).

We ask contributors to follow the [Ansible code of conduct](https://docs.ansible.com/ansible/latest/community/code_of_conduct.html).

## Get help

- Issues: [github.com/ansible/apme-operator/issues](https://github.com/ansible/apme-operator/issues)
- Forum: [forum.ansible.com](https://forum.ansible.com)
- APME product: [github.com/ansible/apme](https://github.com/ansible/apme)
