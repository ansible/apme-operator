# OLM examples

- `cluster-catalog.yaml`: OLMv1 `ClusterCatalog` pointing at the published catalog image.
- `cluster-extension.yaml`: OLMv1 `ClusterExtension` installing package `apme-operator`.

See [`docs/olm-install.md`](../../docs/olm-install.md) for prerequisites,
OLMv0 installation with `operator-sdk run bundle`, and verification guidance.
Replace the image/version tags with the release you are installing.
