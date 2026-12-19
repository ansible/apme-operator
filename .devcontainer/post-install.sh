#!/bin/bash
set -euxo pipefail

KIND_VERSION=v0.33.0
KIND_SHA256=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
curl -fsSLo ./kind "https://kind.sigs.k8s.io/dl/${KIND_VERSION}/kind-linux-amd64"
echo "${KIND_SHA256}  ./kind" | sha256sum --check --strict
chmod +x ./kind
mv ./kind /usr/local/bin/kind

KUBEBUILDER_VERSION=v4.16.0
KUBEBUILDER_SHA256=539984e58832044f2326b1bb940c1eaf784f1849e65d06d3a4a4a8b5dfac7ca7
curl -fsSLo kubebuilder "https://github.com/kubernetes-sigs/kubebuilder/releases/download/${KUBEBUILDER_VERSION}/kubebuilder_linux_amd64"
echo "${KUBEBUILDER_SHA256}  kubebuilder" | sha256sum --check --strict
chmod +x kubebuilder
mv kubebuilder /usr/local/bin/

KUBECTL_VERSION=v1.38.0
KUBECTL_SHA256=1926169e7cc6b4db41157ea544fb523ef2bf610602d2685839e5628fea9c6cdd
curl -fsSLo kubectl "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl"
echo "${KUBECTL_SHA256}  kubectl" | sha256sum --check --strict
chmod +x kubectl
mv kubectl /usr/local/bin/kubectl

docker network inspect kind >/dev/null 2>&1 || \
  docker network create -d=bridge --subnet=172.19.0.0/24 kind

kind version
kubebuilder version
docker --version
go version
kubectl version --client
