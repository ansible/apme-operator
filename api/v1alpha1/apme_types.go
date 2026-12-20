/*
Copyright 2026 Ansible.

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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// DefaultVersion is the APME image tag shipped with this operator.
	DefaultVersion = "2026.12.2"
	// DefaultRegistry is the default pull registry for APME images.
	DefaultRegistry = "quay.io/ansible"
	// DefaultAbbenayImage is the Abbenay sidecar image when AI is enabled.
	DefaultAbbenayImage = "ghcr.io/redhat-developer/abbenay:v2026.9.0"
	// DefaultPostgresImage is an OpenShift-friendly arbitrary-UID Postgres, pinned to a dated tag and digest.
	DefaultPostgresImage = "quay.io/sclorg/postgresql-16-c9s:20261202@sha256:25837922bc9dd86c3d77214079a6c9aaffea63443ad9a649f1bf2151c740d457"
	// FieldManager is the SSA field manager for owned objects.
	FieldManager = "apme-operator"
)

// DatabaseMode is the persistence mode the operator chose.
type DatabaseMode string

const (
	DatabaseManaged  DatabaseMode = "Managed"
	DatabaseExternal DatabaseMode = "External"
)

// Topology is the deployment shape. v1 always writes Simple.
type Topology string

const (
	TopologySimple Topology = "Simple"
)

// ApmeSpec defines the desired state of Apme.
// +kubebuilder:validation:XValidation:rule="!has(self.plugins) || self.plugins.map(p, p.name).size() == self.plugins.map(p, p.name).distinct().size()", message="plugins[].name must be unique"
// +kubebuilder:validation:XValidation:rule="!has(self.plugins) || self.plugins.filter(p, has(p.port) && p.port != 0).map(p, p.port).size() == self.plugins.filter(p, has(p.port) && p.port != 0).map(p, p.port).distinct().size()", message="plugins[].port must be unique when set"
type ApmeSpec struct {
	// Version is the APME image tag (without a leading v). Defaults to 2026.12.2.
	// +optional
	Version string `json:"version,omitempty"`

	// Image configures registry, pull policy, and pull secrets.
	// +optional
	Image ImageSpec `json:"image,omitempty"`

	// Replicas of the Simple APME Deployment. v1 requires 1.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1
	// +optional
	Replicas int32 `json:"replicas,omitempty"`

	// Components toggles optional sidecars/validators. Omitted fields default true.
	// +optional
	Components ComponentsSpec `json:"components,omitempty"`

	// Plugins are optional third-party Plugin sidecars in the Simple pod.
	// Omitted or empty means no plugin containers. Each entry uses an
	// org-supplied image (not {registry}/apme-{name}:{version}).
	// Engine discovers plugins via APME_PLUGIN_<NAME>_ADDRESS (ADR-042).
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	Plugins []PluginSpec `json:"plugins,omitempty"`

	// Database selects managed Postgres (default) or an external Secret.
	// +optional
	Database DatabaseSpec `json:"database,omitempty"`

	// Storage configures PVCs for sessions, Galaxy proxy cache, and Gateway Git fetches.
	// +optional
	Storage StorageSpec `json:"storage,omitempty"`

	// GalaxyProxy configures collection-download transport.
	// +optional
	GalaxyProxy GalaxyProxySpec `json:"galaxyProxy,omitempty"`

	// Exposure configures OpenShift Routes and optional Ingress.
	// +optional
	Exposure ExposureSpec `json:"exposure,omitempty"`

	// Abbenay is off by default.
	// +optional
	Abbenay AbbenaySpec `json:"abbenay,omitempty"`

	// SecurityContext configures pod-level runAsUser, runAsGroup, fsGroup, and
	// runAsNonRoot for the APME Deployment. On OpenShift leave unset so the
	// restricted-v2 SCC assigns namespace UID/GID/fsGroup ranges. On vanilla
	// Kubernetes unset fields default to UID/GID/fsGroup 1001 and
	// runAsNonRoot=true so the default images can write PVCs and pass the
	// restricted Pod Security Standard.
	// +optional
	SecurityContext SecurityContextSpec `json:"securityContext,omitempty"`

	// Resources, when set, are applied to every APME container as a floor override.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// NetworkPolicy defaults to enabled.
	// +optional
	NetworkPolicy NetworkPolicySpec `json:"networkPolicy,omitempty"`
}

// ImageSpec is the shared APME image pull configuration.
type ImageSpec struct {
	// Registry defaults to quay.io/ansible. Images are {registry}/apme-{name}:{version};
	// trailing slashes are trimmed.
	// +optional
	Registry string `json:"registry,omitempty"`
	// PullPolicy defaults to IfNotPresent. Applies to APME containers and managed Postgres containers.
	// +optional
	PullPolicy corev1.PullPolicy `json:"pullPolicy,omitempty"`
	// PullSecrets are imagePullSecrets on the APME and Postgres pods.
	// +optional
	PullSecrets []corev1.LocalObjectReference `json:"pullSecrets,omitempty"`
}

// ComponentsSpec toggles optional containers. Nil/omitted booleans default true.
type ComponentsSpec struct {
	// +optional
	Gitleaks *bool `json:"gitleaks,omitempty"`
	// +optional
	CollectionHealth *bool `json:"collectionHealth,omitempty"`
	// +optional
	DepAudit *bool `json:"depAudit,omitempty"`
	// UI toggles the RHDH Local Backstage UI container. Defaults true;
	// requires spec.exposure.uiBaseURL when enabled.
	// +optional
	UI *bool `json:"ui,omitempty"`
}

// PluginSpec is one third-party Plugin sidecar in the Simple pod.
type PluginSpec struct {
	// Name is a DNS-1123 label without hyphens, used as the container name
	// suffix and env-var token. Example: orgpolicy → container plugin-orgpolicy,
	// APME_PLUGIN_ORGPOLICY_ADDRESS.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z0-9]+$`
	Name string `json:"name"`

	// Image is the full plugin image reference (org-supplied).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// Port is the container/Engine loopback port in 50100–50199.
	// Omit to let the operator assign the next free port in that range.
	// +optional
	// +kubebuilder:validation:Minimum=50100
	// +kubebuilder:validation:Maximum=50199
	Port int32 `json:"port,omitempty"`

	// ConfigMapRef, when set, is mounted read-only at /etc/apme-plugin
	// on this plugin container only.
	// +optional
	ConfigMapRef LocalObjectRef `json:"configMapRef,omitempty"`

	// SecurityContext optionally overrides container-level runAsUser,
	// runAsGroup, and runAsNonRoot for this plugin container only. Unset fields
	// inherit the pod-level spec.securityContext defaults (on vanilla Kubernetes
	// the pod defaults are applied automatically; on OpenShift unset fields stay
	// SCC-managed). fsGroup is pod-level only and is configured through
	// spec.securityContext, not here.
	// +optional
	SecurityContext *ContainerSecurityContextSpec `json:"securityContext,omitempty"`
}

// DatabaseSpec selects Managed vs External Postgres (#543 contract).
type DatabaseSpec struct {
	// ConnectionSecretRef, when name is set, is External mode. Key defaults to database-url.
	// +optional
	ConnectionSecretRef SecretKeyRef `json:"connectionSecretRef,omitempty"`
	// CABundleConfigMapRef optionally references a same-namespace ConfigMap
	// containing a PEM CA bundle to trust for external Postgres TLS
	// verification (for example with ssl=verify-full). Key defaults to
	// ca-bundle.crt. Only valid in External mode.
	// +optional
	CABundleConfigMapRef *ConfigMapKeyRef `json:"caBundleConfigMapRef,omitempty"`
	// Postgres settings apply only in Managed mode.
	// +optional
	Postgres PostgresSpec `json:"postgres,omitempty"`
}

// SecretKeyRef names a Secret key. Empty Name means unset.
type SecretKeyRef struct {
	Name string `json:"name,omitempty"`
	Key  string `json:"key,omitempty"`
}

// SecurityContextSpec configures pod-level security context values for operand pods.
type SecurityContextSpec struct {
	// RunAsUser is the numeric UID for all containers in the pod.
	// On vanilla Kubernetes defaults to 1001 for APME pods and 26 for managed Postgres.
	// On OpenShift leave unset to use the SCC-assigned namespace range.
	// +kubebuilder:validation:Minimum=1
	// +optional
	RunAsUser *int64 `json:"runAsUser,omitempty"`
	// RunAsGroup is the numeric primary GID for all containers in the pod.
	// On vanilla Kubernetes defaults to the effective runAsUser (1001 APME or 26 Postgres).
	// On OpenShift leave unset to use the SCC-assigned namespace range.
	// +kubebuilder:validation:Minimum=0
	// +optional
	RunAsGroup *int64 `json:"runAsGroup,omitempty"`
	// FSGroup is the supplemental group applied to mounted volumes (including PVCs).
	// On vanilla Kubernetes defaults to the effective runAsUser (1001 APME or 26 Postgres).
	// On OpenShift leave unset so the SCC assigns the namespace fsGroup range.
	// +kubebuilder:validation:Minimum=0
	// +optional
	FSGroup *int64 `json:"fsGroup,omitempty"`
	// RunAsNonRoot enforces non-root containers. On vanilla Kubernetes defaults true.
	// On OpenShift leave unset; the restricted-v2 SCC enforces non-root with a numeric UID.
	// +optional
	RunAsNonRoot *bool `json:"runAsNonRoot,omitempty"`
}

// ContainerSecurityContextSpec configures container-level security context
// overrides for one plugin container. Only container-scoped fields are exposed;
// fsGroup is pod-level only and belongs on spec.securityContext.
type ContainerSecurityContextSpec struct {
	// RunAsUser is the numeric UID for this plugin container only.
	// +kubebuilder:validation:Minimum=1
	// +optional
	RunAsUser *int64 `json:"runAsUser,omitempty"`
	// RunAsGroup is the numeric primary GID for this plugin container only.
	// +kubebuilder:validation:Minimum=0
	// +optional
	RunAsGroup *int64 `json:"runAsGroup,omitempty"`
	// RunAsNonRoot enforces a non-root container for this plugin container only.
	// +optional
	RunAsNonRoot *bool `json:"runAsNonRoot,omitempty"`
}

// PostgresSpec configures the operator-owned Postgres StatefulSet.
type PostgresSpec struct {
	// Image overrides the default sclorg Postgres image.
	// +optional
	Image string `json:"image,omitempty"`
	// Storage for the Postgres PVC.
	// +optional
	Storage PVCSpec `json:"storage,omitempty"`
	// Resources for the Postgres container.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`
	// SecurityContext configures pod-level UID/GID/fsGroup for managed Postgres.
	// Omitted fields default on vanilla Kubernetes to 26/26/26 with
	// runAsNonRoot=true and remain unset on OpenShift for restricted-v2 SCC ranges.
	// +optional
	SecurityContext SecurityContextSpec `json:"securityContext,omitempty"`
	// TLS configures server certificates for managed Postgres.
	// Certificate-validated TLS is always enabled in Managed mode so the
	// Gateway can use ssl=verify-full against the in-cluster Service DNS name.
	// +optional
	TLS PostgresTLSSpec `json:"tls,omitempty"`
}

// PostgresTLSSpec selects operator-generated or user-provided Postgres server certificates.
type PostgresTLSSpec struct {
	// SecretName references a Secret with keys tls.crt, tls.key, and ca.crt.
	// tls.crt contains the server certificate optionally followed by
	// intermediate CA certificates; ca.crt contains the root CA certificate(s).
	// The Secret type should be kubernetes.io/tls (ca.crt is an additional key).
	// When empty, the operator generates and owns {metadata.name}-postgres-tls,
	// renews the generated CA/server pair before expiry, and rotates workloads
	// when certificate content changes. Provided certificates are validated for
	// key match, CA chain, expiry, and SANs for the managed Service DNS names
	// (for example apme-postgres.ns.svc); expired provided certificates are
	// rejected and valid provided certificates are not auto-renewed.
	// +optional
	SecretName string `json:"secretName,omitempty"`
}

// StorageSpec configures APME pod storage.
type StorageSpec struct {
	// +optional
	Sessions PVCSpec `json:"sessions,omitempty"`
	// +optional
	ProxyCache PVCSpec `json:"proxyCache,omitempty"`
	// GitFetchClaimName references an existing PVC in the Apme namespace for Gateway Git fetches.
	// It must expose a dedicated, writable tmpfs with kernel limits of at most 512 MiB and 65536 inodes.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*)?$`
	// +optional
	GitFetchClaimName string `json:"gitFetchClaimName,omitempty"`
}

// PVCSpec is size + optional storage class. Size may be increased after
// creation when the storage class supports expansion; shrinking and changing
// the storage class are rejected.
type PVCSpec struct {
	// Size may be increased after creation when the storage class supports expansion.
	// +optional
	Size resource.Quantity `json:"size,omitempty"`
	// StorageClass is immutable after the PVC is created.
	// +optional
	StorageClass string `json:"storageClass,omitempty"`
}

// ExposureSpec is Route (OCP) and Ingress (vanilla k8s).
type ExposureSpec struct {
	// UIBaseURL is the browser-facing origin of the RHDH Local UI, with a
	// scheme and optional port. Set it without a path or trailing slash.
	// Required when components.ui is enabled (the default). The managed
	// Route/Ingress host is derived from its hostname. A non-default port is
	// allowed only when Route and Ingress are disabled (for example port-forward
	// or an external proxy); managed Route/Ingress exposure only serves the
	// scheme's default port (443 for https, 80 for http).
	// +kubebuilder:validation:Pattern=`^https?://(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9.-]+)(:[0-9]+)?$`
	// +optional
	UIBaseURL string `json:"uiBaseURL,omitempty"`
	// APIBaseURL is the browser-facing origin for the Gateway API when
	// components.ui is disabled (headless). Required when headless Route or
	// Ingress exposure is enabled. Ignored when components.ui is enabled.
	// Set it without a path or trailing slash; the managed Route/Ingress host
	// is derived from its hostname. A non-default port is allowed only when
	// Route and Ingress are disabled (for example port-forward or an external
	// proxy); managed Route/Ingress exposure only serves the scheme's default
	// port (443 for https, 80 for http).
	// +kubebuilder:validation:Pattern=`^https?://(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9.-]+)(:[0-9]+)?$`
	// +optional
	APIBaseURL string `json:"apiBaseURL,omitempty"`
	// +optional
	Route RouteSpec `json:"route,omitempty"`
	// +optional
	Ingress IngressSpec `json:"ingress,omitempty"`
}

// RouteSpec is the OpenShift Route. Enabled defaults false: Routes are
// created only on explicit opt-in because the UI/API origin is explicit.
type RouteSpec struct {
	// Enabled defaults false. When true the operator creates <name>-ui and
	// <name>-api Routes. With the UI enabled this requires an HTTPS
	// spec.exposure.uiBaseURL with a DNS hostname; headless requires an HTTPS
	// spec.exposure.apiBaseURL with a DNS hostname.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// +optional
	TLS RouteTLSSpec `json:"tls,omitempty"`
}

// RouteTLSSpec is edge TLS on the Route.
type RouteTLSSpec struct {
	// Termination is the Route TLS termination mode. Only edge is supported.
	// +kubebuilder:default=edge
	// +kubebuilder:validation:Enum=edge
	// +optional
	Termination string `json:"termination,omitempty"`
	// InsecureEdgeTerminationPolicy controls plain HTTP handling on the edge Route.
	// +kubebuilder:default=Redirect
	// +kubebuilder:validation:Enum=None;Allow;Redirect
	// +optional
	InsecureEdgeTerminationPolicy string `json:"insecureEdgeTerminationPolicy,omitempty"`
	// SecretName optionally references a same-namespace TLS Secret supplying
	// the Route certificate instead of the OpenShift router default. The Secret
	// must contain non-empty tls.crt and tls.key keys with a matching PEM
	// certificate/key pair, and may contain a PEM ca.crt chain/bundle that is
	// placed in the Route caCertificate field. The Secret is user-owned: the
	// operator reads it on each reconcile, never adopts or deletes it, and
	// updates the Route when its content changes. The certificate and key are
	// copied into the managed Route spec.tls fields, so principals with Route
	// read access in this namespace can read them. Only edge termination is
	// supported.
	// +optional
	SecretName string `json:"secretName,omitempty"`
}

// IngressSpec is optional vanilla Kubernetes Ingress. The managed host is
// derived from spec.exposure.uiBaseURL (UI) or spec.exposure.apiBaseURL
// (headless); an IP origin produces a hostless Ingress.
type IngressSpec struct {
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// +optional
	ClassName string `json:"className,omitempty"`
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
	// +optional
	TLSSecretName string `json:"tlsSecretName,omitempty"`
}

// AbbenaySpec is the optional AI sidecar.
type AbbenaySpec struct {
	// Enabled defaults false.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// +optional
	Image string `json:"image,omitempty"`
	// TokenSecretRef is optional; empty name means the operator generates a Secret once.
	// +optional
	TokenSecretRef SecretKeyRef `json:"tokenSecretRef,omitempty"`
	// ConfigMapRef optionally seeds Abbenay config.yaml.
	// +optional
	ConfigMapRef LocalObjectRef `json:"configMapRef,omitempty"`
	// Persistence defaults on (small PVC) when Abbenay is enabled.
	// +optional
	Persistence AbbenayPersistenceSpec `json:"persistence,omitempty"`
}

// AbbenayPersistenceSpec controls the Abbenay config PVC.
type AbbenayPersistenceSpec struct {
	// Enabled defaults true when Abbenay is on. Set false for emptyDir.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
	// +optional
	Size resource.Quantity `json:"size,omitempty"`
	// +optional
	StorageClass string `json:"storageClass,omitempty"`
}

// LocalObjectRef is a same-namespace object name.
type LocalObjectRef struct {
	Name string `json:"name,omitempty"`
}

// NetworkPolicySpec toggles operand NetworkPolicies. Enabled defaults true.
type NetworkPolicySpec struct {
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
	// AllowPluginProbePorts adds custom plugin sidecar TCP probe ports to the
	// operator-owned APME NetworkPolicy ingress rules. Enabled defaults false.
	// Enable only when your CNI enforces NetworkPolicy on kubelet/node probe
	// traffic and you use custom plugin sidecars whose images cannot run an
	// in-container exec probe; this exposes those plugin ports to the same
	// unrestricted sources as Gateway :8080/UI :8081.
	// +optional
	AllowPluginProbePorts bool `json:"allowPluginProbePorts,omitempty"`
}

// GalaxyProxySpec controls the collection proxy's deployment settings.
type GalaxyProxySpec struct {
	// +optional
	TLS GalaxyProxyTLSSpec `json:"tls,omitempty"`
}

// GalaxyProxyTLSSpec controls default verification and additional CA trust.
type GalaxyProxyTLSSpec struct {
	// Verify defaults true. Set false only for an explicit lab opt-out.
	// Per-server validate_certs settings supplied by Portal/Gateway take precedence.
	// +optional
	Verify *bool `json:"verify,omitempty"`
	// CABundleConfigMapRef points to a same-namespace PEM CA bundle.
	// The operator merges it with system roots for the Galaxy Proxy.
	// +optional
	CABundleConfigMapRef *ConfigMapKeyRef `json:"caBundleConfigMapRef,omitempty"`
}

// ConfigMapKeyRef identifies one data key in a same-namespace ConfigMap.
type ConfigMapKeyRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Key defaults ca-bundle.crt.
	// +kubebuilder:default=ca-bundle.crt
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]+$`
	// +optional
	Key string `json:"key,omitempty"`
}

// ApmeStatus is the observed state of Apme.
type ApmeStatus struct {
	// Conditions: Ready, Progressing, Degraded, DatabaseReady.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// URL is the public UI (or API) URL.
	// +optional
	URL string `json:"url,omitempty"`
	// ObservedGeneration is the last spec generation reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Topology is always Simple in v1.
	// +optional
	Topology Topology `json:"topology,omitempty"`
	// Database is Managed or External.
	// +optional
	Database DatabaseMode `json:"database,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.url`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:resource:path=apmes,scope=Namespaced,shortName=apme

// Apme is the Schema for the apmes API. metadata.name must be a lowercase DNS
// label (no dots) of at most 43 characters so derived Service, StatefulSet, and
// PVC names, hostnames, and labels remain valid.
type Apme struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ApmeSpec   `json:"spec,omitempty"`
	Status ApmeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ApmeList contains a list of Apme.
type ApmeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Apme `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Apme{}, &ApmeList{})
}
