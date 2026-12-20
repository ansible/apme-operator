package resolve

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
)

const (
	pluginPortMin      int32  = 50100
	pluginPortMax      int32  = 50199
	defaultCABundleKey string = "ca-bundle.crt"
)

// APMEAllowedRegistriesEnv is the env var for optional image registry allowlist (comma-separated, e.g. "quay.io/ansible,registry.redhat.io").
const APMEAllowedRegistriesEnv = "APME_ALLOWED_REGISTRIES"

// APMEAllowedRouteHostSuffixesEnv is the env var for optional Route host suffix
// allowlist (comma-separated DNS suffixes, e.g. "apps.example.com,apps.other.example").
// Empty/unset preserves the previous behavior (any valid host allowed).
const APMEAllowedRouteHostSuffixesEnv = "APME_ALLOWED_ROUTE_HOST_SUFFIXES"

// maxCRNameLength leaves room for the longest derived names, including the
// Postgres StatefulSet's data PVC (data-<name>-postgres-0), so pod hostnames,
// object names, and label values stay within 63 characters.
const maxCRNameLength = 43

var (
	registryHostLabelPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$`)
	registrySegmentPattern   = regexp.MustCompile(`^[a-z0-9]+(?:(?:__|[._]|-+)[a-z0-9]+)*$`)
	crNamePattern            = regexp.MustCompile(`^[a-z](?:[-a-z0-9]*[a-z0-9])?$`)
)

// ValidateName rejects Apme names that cannot produce valid derived Kubernetes
// object names, Service names, hostnames, and label values.
func ValidateName(name string) error {
	if len(name) > maxCRNameLength {
		return fmt.Errorf("metadata.name %q is too long (%d characters); use at most %d characters so derived Service, StatefulSet, and PVC names and labels stay within 63 characters", name, len(name), maxCRNameLength)
	}
	if !crNamePattern.MatchString(name) {
		return fmt.Errorf("metadata.name %q must be a lowercase DNS label starting with a letter (a-z, 0-9, '-') without dots", name)
	}
	return nil
}

// ValidateRegistry validates a normalized image registry prefix (host[:port][/path]).
func ValidateRegistry(registry string) error {
	if registry == "" {
		return nil
	}
	if strings.TrimSpace(registry) != registry {
		return fmt.Errorf("spec.image.registry %q must not contain leading or trailing whitespace", registry)
	}
	if strings.Contains(registry, "://") {
		return fmt.Errorf("spec.image.registry %q must not include a URL scheme", registry)
	}
	if strings.HasSuffix(registry, "/") {
		return fmt.Errorf("spec.image.registry %q must not end with a slash", registry)
	}
	parts := strings.Split(registry, "/")
	if err := validateRegistryHost(parts[0]); err != nil {
		return fmt.Errorf("spec.image.registry %q has an invalid registry host: %w", registry, err)
	}
	for _, part := range parts[1:] {
		if part == "" {
			return fmt.Errorf("spec.image.registry %q contains an empty path component", registry)
		}
		if !registrySegmentPattern.MatchString(part) {
			return fmt.Errorf("spec.image.registry %q has invalid path component %q", registry, part)
		}
	}
	return nil
}

func validateRegistryHost(host string) error {
	if host == "" {
		return fmt.Errorf("host is empty")
	}
	if strings.Count(host, ":") > 1 {
		return fmt.Errorf("host %q has too many colons", host)
	}
	hostname := host
	if i := strings.LastIndex(host, ":"); i >= 0 {
		hostname = host[:i]
		port := host[i+1:]
		if port == "" {
			return fmt.Errorf("port is empty")
		}
		for _, c := range port {
			if c < '0' || c > '9' {
				return fmt.Errorf("port %q must be numeric", port)
			}
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return fmt.Errorf("port %q must be between 1 and 65535", port)
		}
	}
	if hostname == "" {
		return fmt.Errorf("hostname is empty")
	}
	if len(hostname) > 253 {
		return fmt.Errorf("hostname %q is too long", hostname)
	}
	for _, label := range strings.Split(hostname, ".") {
		if label == "" {
			return fmt.Errorf("hostname %q contains an empty label", hostname)
		}
		if len(label) > 63 {
			return fmt.Errorf("hostname label %q is too long", label)
		}
		if !registryHostLabelPattern.MatchString(label) {
			return fmt.Errorf("hostname label %q is invalid", label)
		}
	}
	return nil
}

func normalizeRegistry(raw string) string {
	if raw == "" {
		return ""
	}
	trimmed := strings.TrimRight(raw, "/")
	if trimmed == "" {
		return raw
	}
	return trimmed
}

// ValidateImages returns an error if the registry is malformed or any used image
// registry is not in the allowlist. Unused images are passed as empty strings.
// When APME_ALLOWED_REGISTRIES is empty/unset, all images are allowed (backwards compatible).
func ValidateImages(registry, postgresImage, abbenayImage string, plugins []ResolvedPlugin) error {
	if err := ValidateRegistry(registry); err != nil {
		return err
	}
	allow := strings.TrimSpace(os.Getenv(APMEAllowedRegistriesEnv))
	if allow == "" {
		return nil
	}
	allowed := strings.Split(allow, ",")
	for i := range allowed {
		allowed[i] = strings.TrimSpace(strings.TrimSuffix(allowed[i], "/"))
	}
	check := func(img, field string) error {
		if strings.TrimSpace(img) == "" {
			return nil
		}
		for _, a := range allowed {
			if a == "" {
				continue
			}
			if img == a || strings.HasPrefix(img, a+"/") {
				return nil
			}
		}
		return fmt.Errorf("image %q for %s not in allowlist %s (from %s)", img, field, allow, APMEAllowedRegistriesEnv)
	}
	if err := check(registry, "spec.image.registry"); err != nil {
		return err
	}
	if err := check(postgresImage, "spec.database.postgres.image"); err != nil {
		return err
	}
	if err := check(abbenayImage, "spec.abbenay.image"); err != nil {
		return err
	}
	for _, p := range plugins {
		if err := check(p.Image, fmt.Sprintf("spec.plugins[%s].image", p.Name)); err != nil {
			return err
		}
	}
	return nil
}

// ResolvedPlugin is one third-party Plugin sidecar with an assigned port.
type ResolvedPlugin struct {
	Name          string
	Image         string
	Port          int32
	ConfigMapName string
	// Container-level security context overrides explicitly configured for this
	// plugin. Nil fields inherit pod-level defaults or SCC-managed values.
	RunAsUser    *int64
	RunAsGroup   *int64
	RunAsNonRoot *bool
}

// Options controls platform-specific defaults.
type Options struct {
	// OpenShift leaves SCC-managed pod security context fields unset by default
	// so restricted-v2 can assign namespace UID/GID/fsGroup ranges.
	OpenShift bool
}

// SecurityContextValues is the resolved pod-level security context for an operand.
type SecurityContextValues struct {
	RunAsNonRoot *bool
	RunAsUser    *int64
	RunAsGroup   *int64
	FSGroup      *int64
}

// Desired is the fully defaulted intent for one Apme instance.
type Desired struct {
	Name      string
	Namespace string

	Version     string
	Registry    string
	PullPolicy  corev1.PullPolicy
	PullSecrets []corev1.LocalObjectReference
	Replicas    int32

	Gitleaks         bool
	CollectionHealth bool
	DepAudit         bool
	UI               bool
	// UIBaseURL is the validated browser origin of the UI.
	UIBaseURL string
	// APIBaseURL is the validated browser origin of the Gateway API in
	// headless mode (components.ui: false). Ignored when UI is enabled.
	APIBaseURL string

	Plugins []ResolvedPlugin

	ProxyAdminTokenName string
	ProxyAdminTokenKey  string
	GalaxyTLSVerify     *bool
	GalaxyCAConfigMap   string
	GalaxyCAKey         string

	Abbenay              bool
	AbbenayImage         string
	AbbenayTokenName     string
	AbbenayTokenKey      string
	GenerateAbbenayToken bool
	AbbenayConfigMap     string
	AbbenayPersist       bool
	AbbenayPVCSize       resource.Quantity
	AbbenayStorageClass  string

	DatabaseMode         apmev1alpha1.DatabaseMode
	DatabaseSecretName   string
	DatabaseSecretKey    string
	GeneratePostgres     bool
	PostgresImage        string
	PostgresSize         resource.Quantity
	PostgresStorageClass string
	PostgresResources    corev1.ResourceRequirements
	// PostgresTLSSecretName is the Secret with tls.crt/tls.key/ca.crt for managed Postgres.
	PostgresTLSSecretName string
	// GeneratePostgresTLS is true when the operator should create, validate, and
	// automatically renew (before expiry) PostgresTLSSecretName.
	GeneratePostgresTLS bool

	// ExternalDBCAConfigMap/ExternalDBCAKey optionally supply a PEM CA bundle for
	// verifying external Postgres TLS connections.
	ExternalDBCAConfigMap string
	ExternalDBCAKey       string

	// PodSecurityContext and PostgresSecurityContext are resolved pod-level
	// security contexts. On OpenShift defaults are unset for SCC ranges; explicit
	// CR values are still honored.
	PodSecurityContext      SecurityContextValues
	PostgresSecurityContext SecurityContextValues

	SessionsSize           resource.Quantity
	SessionsStorageClass   string
	ProxyCacheSize         resource.Quantity
	ProxyCacheStorageClass string
	GitFetchClaimName      string

	RouteEnabled                       bool
	RouteHost                          string
	RouteTermination                   string
	RouteInsecureEdgeTerminationPolicy string
	// RouteTLSSecretName is the optional user-provided TLS Secret for managed Routes.
	RouteTLSSecretName string
	// RouteTLSCertificate/Key/CA hold loaded PEM material for the desired Route.
	// They are populated by the reconciler from RouteTLSSecretName.
	RouteTLSCertificate  string
	RouteTLSKey          string
	RouteTLSCA           string
	IngressEnabled       bool
	IngressClassName     string
	IngressHost          string
	IngressAnnotations   map[string]string
	IngressTLSSecretName string

	NetworkPolicy         bool
	AllowPluginProbePorts bool
	Resources             corev1.ResourceRequirements
	ProxyEnv              []corev1.EnvVar
}

func defaultTrue(p *bool) bool {
	if p == nil {
		return true
	}
	return *p
}

func qtyOr(q resource.Quantity, def string) resource.Quantity {
	if q.IsZero() {
		return resource.MustParse(def)
	}
	return q
}

// From applies v1 defaults to an Apme CR for a vanilla Kubernetes cluster.
func From(cr *apmev1alpha1.Apme) Desired {
	return FromWithOptions(cr, Options{})
}

// FromWithOptions applies v1 defaults and platform-specific defaults to an Apme CR.
func FromWithOptions(cr *apmev1alpha1.Apme, opts Options) Desired {
	d := Desired{
		Name:                  cr.Name,
		Namespace:             cr.Namespace,
		ProxyAdminTokenName:   cr.Name + "-proxy-admin",
		ProxyAdminTokenKey:    "token",
		GalaxyTLSVerify:       cr.Spec.GalaxyProxy.TLS.Verify,
		Version:               cr.Spec.Version,
		Registry:              normalizeRegistry(cr.Spec.Image.Registry),
		PullPolicy:            cr.Spec.Image.PullPolicy,
		PullSecrets:           cr.Spec.Image.PullSecrets,
		Replicas:              cr.Spec.Replicas,
		Gitleaks:              defaultTrue(cr.Spec.Components.Gitleaks),
		CollectionHealth:      defaultTrue(cr.Spec.Components.CollectionHealth),
		DepAudit:              defaultTrue(cr.Spec.Components.DepAudit),
		UI:                    defaultTrue(cr.Spec.Components.UI),
		Abbenay:               cr.Spec.Abbenay.Enabled,
		AbbenayTokenName:      cr.Spec.Abbenay.TokenSecretRef.Name,
		AbbenayTokenKey:       cr.Spec.Abbenay.TokenSecretRef.Key,
		AbbenayConfigMap:      cr.Spec.Abbenay.ConfigMapRef.Name,
		NetworkPolicy:         defaultTrue(cr.Spec.NetworkPolicy.Enabled),
		AllowPluginProbePorts: cr.Spec.NetworkPolicy.AllowPluginProbePorts,
		Resources:             cr.Spec.Resources,
		UIBaseURL:             cr.Spec.Exposure.UIBaseURL,
		APIBaseURL:            cr.Spec.Exposure.APIBaseURL,
		IngressEnabled:        cr.Spec.Exposure.Ingress.Enabled,
		IngressClassName:      cr.Spec.Exposure.Ingress.ClassName,
		IngressAnnotations:    cr.Spec.Exposure.Ingress.Annotations,
		IngressTLSSecretName:  cr.Spec.Exposure.Ingress.TLSSecretName,
	}

	if d.Version == "" {
		d.Version = apmev1alpha1.DefaultVersion
	}
	if ref := cr.Spec.GalaxyProxy.TLS.CABundleConfigMapRef; ref != nil {
		d.GalaxyCAConfigMap = ref.Name
		d.GalaxyCAKey = ref.Key
	}
	if d.GalaxyCAKey == "" {
		d.GalaxyCAKey = defaultCABundleKey
	}
	if d.Registry == "" {
		d.Registry = apmev1alpha1.DefaultRegistry
	}
	if d.PullPolicy == "" {
		d.PullPolicy = corev1.PullIfNotPresent
	}
	if d.Replicas == 0 {
		d.Replicas = 1
	}

	d.RouteEnabled = cr.Spec.Exposure.Route.Enabled
	d.RouteTLSSecretName = cr.Spec.Exposure.Route.TLS.SecretName
	d.RouteTermination = cr.Spec.Exposure.Route.TLS.Termination
	if d.RouteTermination == "" {
		d.RouteTermination = "edge"
	}
	d.RouteInsecureEdgeTerminationPolicy = cr.Spec.Exposure.Route.TLS.InsecureEdgeTerminationPolicy
	if d.RouteInsecureEdgeTerminationPolicy == "" {
		d.RouteInsecureEdgeTerminationPolicy = "Redirect"
	}

	d.SessionsSize = qtyOr(cr.Spec.Storage.Sessions.Size, "10Gi")
	d.SessionsStorageClass = cr.Spec.Storage.Sessions.StorageClass
	d.ProxyCacheSize = qtyOr(cr.Spec.Storage.ProxyCache.Size, "10Gi")
	d.ProxyCacheStorageClass = cr.Spec.Storage.ProxyCache.StorageClass
	d.GitFetchClaimName = cr.Spec.Storage.GitFetchClaimName

	if ref := cr.Spec.Database.CABundleConfigMapRef; ref != nil {
		d.ExternalDBCAConfigMap = ref.Name
		d.ExternalDBCAKey = ref.Key
		if d.ExternalDBCAKey == "" {
			d.ExternalDBCAKey = defaultCABundleKey
		}
	}
	if cr.Spec.Database.ConnectionSecretRef.Name != "" {
		d.DatabaseMode = apmev1alpha1.DatabaseExternal
		d.DatabaseSecretName = cr.Spec.Database.ConnectionSecretRef.Name
		d.DatabaseSecretKey = cr.Spec.Database.ConnectionSecretRef.Key
		if d.DatabaseSecretKey == "" {
			d.DatabaseSecretKey = "database-url"
		}
	} else {
		d.DatabaseMode = apmev1alpha1.DatabaseManaged
		d.GeneratePostgres = true
		d.DatabaseSecretName = cr.Name + "-postgres"
		d.DatabaseSecretKey = "database-url"
		d.PostgresImage = cr.Spec.Database.Postgres.Image
		if d.PostgresImage == "" {
			d.PostgresImage = apmev1alpha1.DefaultPostgresImage
		}
		d.PostgresSize = qtyOr(cr.Spec.Database.Postgres.Storage.Size, "10Gi")
		d.PostgresStorageClass = cr.Spec.Database.Postgres.Storage.StorageClass
		d.PostgresResources = cr.Spec.Database.Postgres.Resources
		d.PostgresSecurityContext = resolveSecurityContext(cr.Spec.Database.Postgres.SecurityContext, opts.OpenShift, 26)
		d.PostgresTLSSecretName = cr.Spec.Database.Postgres.TLS.SecretName
		if d.PostgresTLSSecretName == "" {
			d.GeneratePostgresTLS = true
			d.PostgresTLSSecretName = cr.Name + "-postgres-tls"
		}
	}
	d.PodSecurityContext = resolveSecurityContext(cr.Spec.SecurityContext, opts.OpenShift, 1001)

	if d.Abbenay {
		d.AbbenayImage = cr.Spec.Abbenay.Image
		if d.AbbenayImage == "" {
			d.AbbenayImage = apmev1alpha1.DefaultAbbenayImage
		}
		if d.AbbenayTokenKey == "" {
			d.AbbenayTokenKey = "token"
		}
		if d.AbbenayTokenName == "" {
			d.GenerateAbbenayToken = true
			d.AbbenayTokenName = cr.Name + "-abbenay"
		}
		d.AbbenayPersist = defaultTrue(cr.Spec.Abbenay.Persistence.Enabled)
		d.AbbenayPVCSize = qtyOr(cr.Spec.Abbenay.Persistence.Size, "1Gi")
		d.AbbenayStorageClass = cr.Spec.Abbenay.Persistence.StorageClass
	}

	d.Plugins = resolvePlugins(cr.Spec.Plugins)
	d.ProxyEnv = clusterProxyEnv()
	return d
}

// resolvePlugins assigns stable ports in 50100–50199. Explicit ports win;
// remaining plugins (sorted by name) take the lowest free ports.
func resolvePlugins(in []apmev1alpha1.PluginSpec) []ResolvedPlugin {
	if len(in) == 0 {
		return nil
	}
	used := make(map[int32]struct{}, len(in))
	out := make([]ResolvedPlugin, len(in))
	needAssign := make([]int, 0, len(in))
	for i, p := range in {
		out[i] = ResolvedPlugin{
			Name:          p.Name,
			Image:         p.Image,
			Port:          p.Port,
			ConfigMapName: p.ConfigMapRef.Name,
		}
		if p.SecurityContext != nil {
			out[i].RunAsUser = copyInt64(p.SecurityContext.RunAsUser)
			out[i].RunAsGroup = copyInt64(p.SecurityContext.RunAsGroup)
			out[i].RunAsNonRoot = copyBool(p.SecurityContext.RunAsNonRoot)
		}
		if p.Port != 0 {
			used[p.Port] = struct{}{}
			continue
		}
		needAssign = append(needAssign, i)
	}
	sort.Slice(needAssign, func(a, b int) bool {
		return out[needAssign[a]].Name < out[needAssign[b]].Name
	})
	next := pluginPortMin
	for _, i := range needAssign {
		for {
			if _, taken := used[next]; !taken && next <= pluginPortMax {
				break
			}
			next++
			if next > pluginPortMax {
				// CRD caps list size / uniqueness; leave 0 if exhausted (should not happen).
				break
			}
		}
		if next > pluginPortMax {
			break
		}
		out[i].Port = next
		used[next] = struct{}{}
		next++
	}
	// Deterministic container/env order: sort by name.
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func clusterProxyEnv() []corev1.EnvVar {
	var out []corev1.EnvVar
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		if v := os.Getenv(k); strings.TrimSpace(v) != "" {
			out = append(out, corev1.EnvVar{Name: k, Value: v})
		}
	}
	return out
}

func resolveSecurityContext(spec apmev1alpha1.SecurityContextSpec, openShift bool, defaultUID int64) SecurityContextValues {
	sc := SecurityContextValues{
		RunAsNonRoot: copyBool(spec.RunAsNonRoot),
		RunAsUser:    copyInt64(spec.RunAsUser),
		RunAsGroup:   copyInt64(spec.RunAsGroup),
		FSGroup:      copyInt64(spec.FSGroup),
	}
	if openShift {
		return sc
	}
	uid := defaultUID
	if sc.RunAsUser == nil {
		v := defaultUID
		sc.RunAsUser = &v
	} else {
		uid = *sc.RunAsUser
	}
	if sc.RunAsGroup == nil {
		v := uid
		sc.RunAsGroup = &v
	}
	if sc.FSGroup == nil {
		v := uid
		sc.FSGroup = &v
	}
	if sc.RunAsNonRoot == nil {
		v := true
		sc.RunAsNonRoot = &v
	}
	return sc
}

func copyBool(v *bool) *bool {
	if v == nil {
		return nil
	}
	b := *v
	return &b
}

func copyInt64(v *int64) *int64 {
	if v == nil {
		return nil
	}
	n := *v
	return &n
}

// DatabaseCABundleEnabled reports whether the Gateway needs a merged DB CA bundle.
func (d Desired) DatabaseCABundleEnabled() bool {
	return d.GeneratePostgres || d.ExternalDBCAConfigMap != ""
}

// ValidateExternalDatabaseURL validates the external Postgres URL without
// echoing credentials in errors.
func ValidateExternalDatabaseURL(raw string) error {
	if strings.TrimSpace(raw) != raw {
		return fmt.Errorf("must not contain leading or trailing whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("must be a valid postgresql+asyncpg:// URL")
	}
	if u.Scheme != "postgresql+asyncpg" {
		return fmt.Errorf("must use the postgresql+asyncpg:// scheme")
	}
	if u.Hostname() == "" {
		return fmt.Errorf("must include a database host")
	}
	if strings.Trim(u.Path, "/") == "" {
		return fmt.Errorf("must include a database name in the URL path")
	}
	return nil
}

// ValidateStorageSizes rejects negative explicit storage sizes (zero uses defaults).
func ValidateStorageSizes(d Desired) error {
	check := func(field string, q resource.Quantity) error {
		if q.Sign() <= 0 {
			return fmt.Errorf("%s must be greater than zero", field)
		}
		return nil
	}
	if err := check("spec.storage.sessions.size", d.SessionsSize); err != nil {
		return err
	}
	if err := check("spec.storage.proxyCache.size", d.ProxyCacheSize); err != nil {
		return err
	}
	if d.GeneratePostgres {
		if err := check("spec.database.postgres.storage.size", d.PostgresSize); err != nil {
			return err
		}
	}
	if d.Abbenay && d.AbbenayPersist {
		if err := check("spec.abbenay.persistence.size", d.AbbenayPVCSize); err != nil {
			return err
		}
	}
	return nil
}

// Image returns registry/apme-{component}:version.
func (d Desired) Image(component string) string {
	return d.Registry + "/apme-" + component + ":" + d.Version
}

// GatewayPath preserves the versioned Gateway API alongside the UI's routes.
// The Backstage UI proxies /api/v1 to the Gateway; without a UI the Gateway
// owns the whole origin.
func (d Desired) GatewayPath() string {
	if !d.UI {
		return "/"
	}
	return "/api/v1"
}

// ExposureBaseURL returns the configured browser-facing origin for the active UI/API mode.
func (d Desired) ExposureBaseURL() string {
	if d.UI {
		return d.UIBaseURL
	}
	return d.APIBaseURL
}

// ResolveExposure validates the active browser origin and derives the managed Route/Ingress hosts.
func (d *Desired) ResolveExposure() error {
	originRaw := d.ExposureBaseURL()
	if originRaw == "" {
		return nil
	}
	field := "spec.exposure.uiBaseURL"
	if !d.UI {
		field = "spec.exposure.apiBaseURL"
	}
	origin, err := url.Parse(originRaw)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL", field)
	}
	if port := origin.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return fmt.Errorf("%s port must be between 1 and 65535", field)
		}
		if d.RouteEnabled || d.IngressEnabled {
			defaultPort := "80"
			if origin.Scheme == "https" {
				defaultPort = "443"
			}
			if port != defaultPort {
				return fmt.Errorf("%s uses port %s, but managed Route/Ingress exposure only serves the default %s port (%s); use the default port, or disable Route and Ingress and expose through an external proxy for a custom port", field, port, origin.Scheme, defaultPort)
			}
		}
	}
	origin.Host = strings.ToLower(origin.Host)
	host := origin.Hostname()
	d.RouteHost = ""
	d.IngressHost = ""
	if net.ParseIP(host) == nil {
		if problems := validation.IsDNS1123Subdomain(host); len(problems) != 0 {
			return fmt.Errorf("%s host must be a DNS name or an IP address", field)
		}
		d.RouteHost = host
		d.IngressHost = host
	}
	if d.UI {
		d.UIBaseURL = origin.String()
	} else {
		d.APIBaseURL = origin.String()
	}
	return nil
}

// ParseRouteHostSuffixes parses APME_ALLOWED_ROUTE_HOST_SUFFIXES (comma-separated
// DNS suffixes). Leading dots are accepted and normalized away. An empty value
// returns nil (no host restriction).
func ParseRouteHostSuffixes(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		suffix := strings.ToLower(strings.TrimSpace(part))
		suffix = strings.TrimLeft(suffix, ".")
		if suffix == "" {
			return nil, fmt.Errorf("%s contains an empty host suffix", APMEAllowedRouteHostSuffixesEnv)
		}
		if net.ParseIP(suffix) != nil {
			return nil, fmt.Errorf("%s suffix %q must be a DNS name, not an IP address", APMEAllowedRouteHostSuffixesEnv, suffix)
		}
		if problems := validation.IsDNS1123Subdomain(suffix); len(problems) != 0 {
			return nil, fmt.Errorf("%s suffix %q is not a valid DNS suffix: %s", APMEAllowedRouteHostSuffixesEnv, suffix, strings.Join(problems, "; "))
		}
		if _, ok := seen[suffix]; ok {
			continue
		}
		seen[suffix] = struct{}{}
		out = append(out, suffix)
	}
	return out, nil
}

// ValidateRouteHostSuffixes validates an already parsed suffix list.
func ValidateRouteHostSuffixes(suffixes []string) error {
	for _, suffix := range suffixes {
		if suffix != strings.ToLower(suffix) || strings.HasPrefix(suffix, ".") {
			return fmt.Errorf("invalid allowed Route host suffix %q", suffix)
		}
		if net.ParseIP(suffix) != nil {
			return fmt.Errorf("allowed Route host suffix %q must be a DNS name, not an IP address", suffix)
		}
		if problems := validation.IsDNS1123Subdomain(suffix); len(problems) != 0 {
			return fmt.Errorf("allowed Route host suffix %q is not a valid DNS suffix: %s", suffix, strings.Join(problems, "; "))
		}
	}
	return nil
}

// RouteHostAllowed reports whether host is allowed by the configured suffixes.
// An empty suffix list preserves backwards-compatible behavior (all hosts).
func RouteHostAllowed(host string, suffixes []string) bool {
	if len(suffixes) == 0 {
		return true
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, suffix := range suffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}
