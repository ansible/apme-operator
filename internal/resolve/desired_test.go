package resolve

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
)

func TestFromManagedDefaults(t *testing.T) {
	d := From(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
	})
	if d.DatabaseMode != apmev1alpha1.DatabaseManaged {
		t.Fatalf("mode=%s", d.DatabaseMode)
	}
	if d.Image("engine") != "quay.io/ansible/apme-engine:2026.12.2" {
		t.Fatalf("image=%s", d.Image("engine"))
	}
	if !d.UI || !d.Gitleaks || d.Abbenay {
		t.Fatalf("components ui=%v gitleaks=%v abbenay=%v", d.UI, d.Gitleaks, d.Abbenay)
	}
	if d.UIBaseURL != "" || d.APIBaseURL != "" {
		t.Fatalf("baseURLs backstage=%q api=%q", d.UIBaseURL, d.APIBaseURL)
	}
	if d.RouteEnabled {
		t.Fatalf("RouteEnabled=%v, Routes are opt-in", d.RouteEnabled)
	}
	if d.DatabaseSecretName != "apme-postgres" {
		t.Fatalf("secret=%s", d.DatabaseSecretName)
	}
	if !d.GeneratePostgresTLS || d.PostgresTLSSecretName != "apme-postgres-tls" {
		t.Fatalf("tls generate=%v secret=%s", d.GeneratePostgresTLS, d.PostgresTLSSecretName)
	}
}

func TestResolveExposure(t *testing.T) {
	tests := []struct {
		origin     string
		headless   bool
		wantOrigin string
		wantHost   string
	}{
		{origin: "http://APME.example.com:8081", wantOrigin: "http://apme.example.com:8081", wantHost: "apme.example.com"},
		{origin: "http://[::1]:8081", wantOrigin: "http://[::1]:8081"},
		{origin: "https://apme.example.com:65536"},
		{origin: "http://[:::]:8081"},
		{origin: "https://api.example.com:8443", headless: true, wantOrigin: "https://api.example.com:8443", wantHost: "api.example.com"},
		{origin: "http://192.0.2.10:8080", headless: true, wantOrigin: "http://192.0.2.10:8080"},
	}
	for _, tt := range tests {
		t.Run(tt.origin, func(t *testing.T) {
			d := Desired{UI: !tt.headless}
			if tt.headless {
				d.APIBaseURL = tt.origin
			} else {
				d.UIBaseURL = tt.origin
			}
			err := d.ResolveExposure()
			if tt.wantOrigin == "" {
				if err == nil {
					t.Fatal("expected the invalid origin to be rejected")
				}
				return
			}
			gotOrigin := d.UIBaseURL
			if tt.headless {
				gotOrigin = d.APIBaseURL
			}
			if err != nil || gotOrigin != tt.wantOrigin || d.RouteHost != tt.wantHost || d.IngressHost != tt.wantHost {
				t.Errorf("origin=%q route host=%q ingress host=%q error=%v", gotOrigin, d.RouteHost, d.IngressHost, err)
			}
		})
	}
}

func TestFromHeadlessAPIBaseURL(t *testing.T) {
	off := false
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
		Spec: apmev1alpha1.ApmeSpec{
			Components: apmev1alpha1.ComponentsSpec{UI: &off},
			Exposure:   apmev1alpha1.ExposureSpec{APIBaseURL: "https://api.example.com"},
		},
	}
	if d := From(cr); d.APIBaseURL != "https://api.example.com" || d.ExposureBaseURL() != "https://api.example.com" {
		t.Fatalf("apiBaseURL=%q active=%q", d.APIBaseURL, d.ExposureBaseURL())
	}
}

func TestFromUIBaseURLOnlyActiveWithUI(t *testing.T) {
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
		Spec:       apmev1alpha1.ApmeSpec{Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "https://apme.example.com"}},
	}
	if d := From(cr); d.ExposureBaseURL() != "https://apme.example.com" {
		t.Fatalf("active=%q", d.ExposureBaseURL())
	}
	off := false
	cr.Spec.Components.UI = &off
	if d := From(cr); d.ExposureBaseURL() != "" {
		t.Fatalf("headless active=%q", d.ExposureBaseURL())
	}
}

func TestFromExternal(t *testing.T) {
	d := From(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
		Spec: apmev1alpha1.ApmeSpec{
			Database: apmev1alpha1.DatabaseSpec{
				ConnectionSecretRef: apmev1alpha1.SecretKeyRef{Name: "ext", Key: "database-url"},
			},
		},
	})
	if d.DatabaseMode != apmev1alpha1.DatabaseExternal || d.GeneratePostgres {
		t.Fatalf("mode=%s generate=%v", d.DatabaseMode, d.GeneratePostgres)
	}
	if d.DatabaseSecretName != "ext" {
		t.Fatalf("secret=%s", d.DatabaseSecretName)
	}
}

func TestFromPluginsEmpty(t *testing.T) {
	d := From(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
	})
	if len(d.Plugins) != 0 {
		t.Fatalf("plugins=%v", d.Plugins)
	}
}

func TestResolvePluginsPorts(t *testing.T) {
	got := resolvePlugins([]apmev1alpha1.PluginSpec{
		{Name: "secscan", Image: "example/secscan:0.1"},
		{Name: "orgpolicy", Image: "example/orgpolicy:1", Port: 50110},
		{Name: "alpha", Image: "example/alpha:1"},
	})
	if len(got) != 3 {
		t.Fatalf("len=%d", len(got))
	}
	// Sorted by name: alpha, orgpolicy, secscan
	if got[0].Name != "alpha" || got[0].Port != 50100 {
		t.Fatalf("alpha=%+v", got[0])
	}
	if got[1].Name != "orgpolicy" || got[1].Port != 50110 {
		t.Fatalf("orgpolicy=%+v", got[1])
	}
	if got[2].Name != "secscan" || got[2].Port != 50101 {
		t.Fatalf("secscan=%+v want port 50101 (skip 50110)", got[2])
	}
}

func TestResolvePluginsStable(t *testing.T) {
	in := []apmev1alpha1.PluginSpec{
		{Name: "b", Image: "b:1"},
		{Name: "a", Image: "a:1"},
	}
	first := resolvePlugins(in)
	second := resolvePlugins(in)
	if first[0].Port != second[0].Port || first[1].Port != second[1].Port {
		t.Fatalf("unstable: %+v vs %+v", first, second)
	}
	if first[0].Name != "a" || first[0].Port != 50100 || first[1].Port != 50101 {
		t.Fatalf("got=%+v", first)
	}
}

func TestResolvePluginsConfigMap(t *testing.T) {
	got := resolvePlugins([]apmev1alpha1.PluginSpec{
		{
			Name:         "orgpolicy",
			Image:        "example/p:1",
			ConfigMapRef: apmev1alpha1.LocalObjectRef{Name: "orgpolicy-data"},
		},
	})
	if got[0].ConfigMapName != "orgpolicy-data" || got[0].Port != 50100 {
		t.Fatalf("got=%+v", got[0])
	}
}

func TestValidateName(t *testing.T) {
	valid := []string{"a", "apme", strings.Repeat("a", 43)}
	for _, name := range valid {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) = %v, want nil", name, err)
		}
	}
	invalid := []string{
		strings.Repeat("a", 44),
		strings.Repeat("a", 55),
		strings.Repeat("a", 60),
		strings.Repeat("a", 70),
		"apme.prod",
		"1apme",
		"-apme",
		"apme-",
		"Apme",
	}
	for _, name := range invalid {
		err := ValidateName(name)
		if err == nil {
			t.Errorf("ValidateName(%q) = nil, want error", name)
			continue
		}
		if !strings.Contains(err.Error(), "metadata.name") {
			t.Errorf("ValidateName(%q) error %q does not mention metadata.name", name, err)
		}
	}
	err := ValidateName(strings.Repeat("a", 44))
	if err == nil || !strings.Contains(err.Error(), "at most 43 characters") {
		t.Errorf("ValidateName(44 chars) = %v, want length limit error naming 43 characters", err)
	}
}

func TestRegistryNormalizationAndValidation(t *testing.T) {
	d := From(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
		Spec: apmev1alpha1.ApmeSpec{
			Image: apmev1alpha1.ImageSpec{Registry: "quay.io/ansible/"},
		},
	})
	if d.Registry != "quay.io/ansible" {
		t.Fatalf("Registry = %q, want normalized quay.io/ansible", d.Registry)
	}
	if got := d.Image("engine"); got != "quay.io/ansible/apme-engine:2026.12.2" {
		t.Fatalf("Image(engine) = %q", got)
	}
	t.Setenv(APMEAllowedRegistriesEnv, "quay.io/ansible,quay.io/sclorg")
	if err := ValidateImages(d.Registry, d.PostgresImage, d.AbbenayImage, d.Plugins); err != nil {
		t.Fatalf("ValidateImages(normalized registry) = %v", err)
	}

	for _, valid := range []string{
		"quay.io/ansible",
		"registry.example.com:5000/team",
		"localhost:5000",
		"team/foo--bar",
		"quay.io/team/foo--bar",
		"quay.io/team__foo",
		"quay.io/my_team/foo.bar/team__sub/a---b",
	} {
		if err := ValidateRegistry(valid); err != nil {
			t.Errorf("ValidateRegistry(%q) = %v, want nil", valid, err)
		}
	}
	invalid := []string{
		"quay.io//ansible",
		"https://quay.io/ansible",
		"quay.io/ansible/",
		" quay.io/ansible",
		"quay.io/Ansible",
		"quay.io/ansible:tag",
		"registry..com",
		"-bad.example.com",
		"bad-.example.com",
		".example.com/team",
		"example.com./team",
		"registry.example.com:abc/team",
		"registry.example.com:0/team",
		"registry.example.com:70000/team",
		"registry.example.com:/team",
		"quay.io/ansible/foo___bar",
		"quay.io/ansible/foo..bar",
		"quay.io/ansible/-foo",
		"quay.io/ansible/foo-",
	}
	for _, registry := range invalid {
		if err := ValidateRegistry(registry); err == nil {
			t.Errorf("ValidateRegistry(%q) = nil, want error", registry)
		}
	}
	if err := ValidateImages("quay.io/ansible/", "", "", nil); err == nil {
		t.Fatal("ValidateImages accepted a trailing-slash registry directly")
	}
}

func TestValidateImagesOnlyUsedComponents(t *testing.T) {
	t.Setenv(APMEAllowedRegistriesEnv, "quay.io/ansible,quay.io/sclorg")

	t.Run("disabled Abbenay ignores its image", func(t *testing.T) {
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
			Spec: apmev1alpha1.ApmeSpec{
				Abbenay: apmev1alpha1.AbbenaySpec{Enabled: false, Image: "disallowed.example.com/abbenay:1"},
			},
		}
		d := From(cr)
		if d.AbbenayImage != "" {
			t.Fatalf("disabled AbbenayImage = %q, want empty", d.AbbenayImage)
		}
		if err := ValidateImages(d.Registry, d.PostgresImage, d.AbbenayImage, d.Plugins); err != nil {
			t.Fatalf("ValidateImages(disabled Abbenay) = %v", err)
		}
		if err := ValidateImages(d.Registry, d.PostgresImage, "disallowed.example.com/abbenay:1", d.Plugins); err == nil {
			t.Fatal("ValidateImages did not reject a used disallowed Abbenay image")
		}
	})

	t.Run("enabled Abbenay validates its image", func(t *testing.T) {
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
			Spec: apmev1alpha1.ApmeSpec{
				Abbenay: apmev1alpha1.AbbenaySpec{Enabled: true, Image: "disallowed.example.com/abbenay:1"},
			},
		}
		d := From(cr)
		err := ValidateImages(d.Registry, d.PostgresImage, d.AbbenayImage, d.Plugins)
		if err == nil || !strings.Contains(err.Error(), "spec.abbenay.image") {
			t.Fatalf("ValidateImages(enabled Abbenay) = %v, want allowlist error", err)
		}
	})

	t.Run("external database ignores Postgres image", func(t *testing.T) {
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					ConnectionSecretRef: apmev1alpha1.SecretKeyRef{Name: "ext-db"},
					Postgres:            apmev1alpha1.PostgresSpec{Image: "disallowed.example.com/postgres:1"},
				},
			},
		}
		d := From(cr)
		if d.PostgresImage != "" || d.GeneratePostgres {
			t.Fatalf("external PostgresImage = %q, GeneratePostgres=%v", d.PostgresImage, d.GeneratePostgres)
		}
		if err := ValidateImages(d.Registry, d.PostgresImage, d.AbbenayImage, d.Plugins); err != nil {
			t.Fatalf("ValidateImages(external DB) = %v", err)
		}
		if err := ValidateImages(d.Registry, "disallowed.example.com/postgres:1", "", nil); err == nil {
			t.Fatal("ValidateImages did not reject a used disallowed Postgres image")
		}
	})

	t.Run("plugins are always validated", func(t *testing.T) {
		d := From(&apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
			Spec: apmev1alpha1.ApmeSpec{
				Plugins: []apmev1alpha1.PluginSpec{{Name: "orgpolicy", Image: "disallowed.example.com/plugin:1"}},
			},
		})
		err := ValidateImages(d.Registry, d.PostgresImage, d.AbbenayImage, d.Plugins)
		if err == nil || !strings.Contains(err.Error(), "spec.plugins[orgpolicy].image") {
			t.Fatalf("ValidateImages(plugin) = %v, want plugin allowlist error", err)
		}
		d.Plugins[0].Image = "quay.io/ansible/plugin:1"
		if err := ValidateImages(d.Registry, d.PostgresImage, d.AbbenayImage, d.Plugins); err != nil {
			t.Fatalf("ValidateImages(allowed plugin) = %v", err)
		}
	})
}

func assertSecurityContext(t *testing.T, label string, sc SecurityContextValues, wantUID int64, wantNonRoot bool) {
	t.Helper()
	if sc.RunAsUser == nil || *sc.RunAsUser != wantUID {
		t.Errorf("%s runAsUser = %v, want %d", label, sc.RunAsUser, wantUID)
	}
	if sc.RunAsGroup == nil || *sc.RunAsGroup != wantUID {
		t.Errorf("%s runAsGroup = %v, want %d", label, sc.RunAsGroup, wantUID)
	}
	if sc.FSGroup == nil || *sc.FSGroup != wantUID {
		t.Errorf("%s fsGroup = %v, want %d", label, sc.FSGroup, wantUID)
	}
	if sc.RunAsNonRoot == nil || *sc.RunAsNonRoot != wantNonRoot {
		t.Errorf("%s runAsNonRoot = %v, want %v", label, sc.RunAsNonRoot, wantNonRoot)
	}
}

func TestSecurityContextDefaultsAndOverrides(t *testing.T) {
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
	}
	vanilla := From(cr)
	assertSecurityContext(t, "vanilla APME", vanilla.PodSecurityContext, 1001, true)
	assertSecurityContext(t, "vanilla Postgres", vanilla.PostgresSecurityContext, 26, true)

	ocp := FromWithOptions(cr, Options{OpenShift: true})
	for name, sc := range map[string]SecurityContextValues{
		"apme":     ocp.PodSecurityContext,
		"postgres": ocp.PostgresSecurityContext,
	} {
		if sc.RunAsUser != nil || sc.RunAsGroup != nil || sc.FSGroup != nil || sc.RunAsNonRoot != nil {
			t.Fatalf("OpenShift %s defaults must leave SCC fields unset: %+v", name, sc)
		}
	}

	uid := int64(2000)
	cr.Spec.SecurityContext = apmev1alpha1.SecurityContextSpec{RunAsUser: &uid}
	assertSecurityContext(t, "vanilla APME override", From(cr).PodSecurityContext, uid, true)
	ocpCustom := FromWithOptions(cr, Options{OpenShift: true}).PodSecurityContext
	if ocpCustom.RunAsUser == nil || *ocpCustom.RunAsUser != uid {
		t.Fatalf("OpenShift explicit runAsUser lost: %+v", ocpCustom)
	}
	if ocpCustom.RunAsGroup != nil || ocpCustom.FSGroup != nil || ocpCustom.RunAsNonRoot != nil {
		t.Fatalf("OpenShift unspecified override fields must stay nil: %+v", ocpCustom)
	}
}

func TestExternalDatabaseURLValidation(t *testing.T) {
	for _, valid := range []string{
		"postgresql+asyncpg://apme:pw@db:5432/apme",
		"postgresql+asyncpg://apme:pw@db/apme?ssl=verify-full",
	} {
		if err := ValidateExternalDatabaseURL(valid); err != nil {
			t.Errorf("ValidateExternalDatabaseURL(%q) = %v, want nil", valid, err)
		}
	}
	const secret = "topsecret-password"
	for _, invalid := range []string{
		"mysql://apme:" + secret + "@db:5432/apme",
		"postgresql+asyncpg://apme:" + secret + "@db:5432",
		"postgresql+asyncpg://apme:" + secret + "%zz@db:5432/apme",
		" postgresql+asyncpg://apme:" + secret + "@db:5432/apme",
	} {
		err := ValidateExternalDatabaseURL(invalid)
		if err == nil {
			t.Errorf("ValidateExternalDatabaseURL(%q) = nil, want error", invalid)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error %q leaked secret", err)
		}
	}
}

func TestValidateStorageSizes(t *testing.T) {
	d := From(&apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"}})
	if err := ValidateStorageSizes(d); err != nil {
		t.Fatalf("default sizes rejected: %v", err)
	}
	d = From(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
		Spec: apmev1alpha1.ApmeSpec{
			Storage: apmev1alpha1.StorageSpec{
				Sessions: apmev1alpha1.PVCSpec{Size: resource.MustParse("-1Gi")},
			},
		},
	})
	if err := ValidateStorageSizes(d); err == nil || !strings.Contains(err.Error(), "spec.storage.sessions.size") {
		t.Fatalf("negative size error = %v", err)
	}
}

func TestExternalDatabaseCABundleDefaults(t *testing.T) {
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
		Spec: apmev1alpha1.ApmeSpec{
			Database: apmev1alpha1.DatabaseSpec{
				ConnectionSecretRef:  apmev1alpha1.SecretKeyRef{Name: "ext-db"},
				CABundleConfigMapRef: &apmev1alpha1.ConfigMapKeyRef{Name: "db-ca"},
			},
		},
	}
	d := From(cr)
	if d.ExternalDBCAConfigMap != "db-ca" || d.ExternalDBCAKey != defaultCABundleKey || !d.DatabaseCABundleEnabled() {
		t.Fatalf("external CA defaults = %q/%q enabled=%v", d.ExternalDBCAConfigMap, d.ExternalDBCAKey, d.DatabaseCABundleEnabled())
	}
}

func TestResolveExposureManagedPorts(t *testing.T) {
	tests := []struct {
		name           string
		origin         string
		headless       bool
		routeEnabled   bool
		ingressEnabled bool
		wantErr        string
	}{
		{name: "unexposed custom port allowed", origin: "http://apme.example.com:8081"},
		{name: "unexposed https custom port allowed", origin: "https://apme.example.com:8443"},
		{name: "route default https port allowed", origin: "https://apme.example.com", routeEnabled: true},
		{name: "route explicit default https port allowed", origin: "https://apme.example.com:443", routeEnabled: true},
		{name: "route custom https port rejected", origin: "https://apme.example.com:8443", routeEnabled: true, wantErr: "managed Route/Ingress exposure only serves the default https port (443)"},
		{name: "ingress custom http port rejected", origin: "http://apme.example.com:8080", ingressEnabled: true, wantErr: "managed Route/Ingress exposure only serves the default http port (80)"},
		{name: "headless ingress default port allowed", origin: "https://api.example.com:443", headless: true, ingressEnabled: true},
		{name: "headless route custom port rejected", origin: "https://api.example.com:8443", headless: true, routeEnabled: true, wantErr: "spec.exposure.apiBaseURL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Desired{
				UI:             !tt.headless,
				RouteEnabled:   tt.routeEnabled,
				IngressEnabled: tt.ingressEnabled,
			}
			if tt.headless {
				d.APIBaseURL = tt.origin
			} else {
				d.UIBaseURL = tt.origin
			}
			err := d.ResolveExposure()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ResolveExposure() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ResolveExposure() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestRouteHostSuffixes(t *testing.T) {
	got, err := ParseRouteHostSuffixes(" .apps.example.com , apps.other.example ")
	if err != nil {
		t.Fatalf("ParseRouteHostSuffixes() = %v", err)
	}
	if len(got) != 2 || got[0] != "apps.example.com" || got[1] != "apps.other.example" {
		t.Fatalf("suffixes = %#v", got)
	}
	if got, err := ParseRouteHostSuffixes("  "); err != nil || got != nil {
		t.Fatalf("empty parse = %#v, %v; want nil, nil", got, err)
	}
	for _, invalid := range []string{"apps.example.com,,other.example", "bad_suffix", "192.0.2.10", "."} {
		if _, err := ParseRouteHostSuffixes(invalid); err == nil {
			t.Errorf("ParseRouteHostSuffixes(%q) = nil, want error", invalid)
		}
	}
	if err := ValidateRouteHostSuffixes(got); err != nil {
		t.Fatalf("ValidateRouteHostSuffixes(valid) = %v", err)
	}
	if err := ValidateRouteHostSuffixes([]string{".apps.example.com"}); err == nil {
		t.Fatal("ValidateRouteHostSuffixes accepted an unnormalized leading dot")
	}

	cases := []struct {
		host     string
		suffixes []string
		want     bool
	}{
		{host: "apme.apps.example.com", suffixes: []string{"apps.example.com"}, want: true},
		{host: "apme.apps.example.com", suffixes: []string{".apps.example.com"}, want: false},
		{host: "apps.example.com", suffixes: []string{"apps.example.com"}, want: true},
		{host: "APME.APPS.EXAMPLE.COM", suffixes: []string{"apps.example.com"}, want: true},
		{host: "evil-apps.example.com", suffixes: []string{"apps.example.com"}, want: false},
		{host: "apme.apps.other.example", suffixes: []string{"apps.example.com"}, want: false},
		{host: "anything.example.com", suffixes: nil, want: true},
	}
	for _, tt := range cases {
		if got := RouteHostAllowed(tt.host, tt.suffixes); got != tt.want {
			t.Errorf("RouteHostAllowed(%q, %#v) = %v, want %v", tt.host, tt.suffixes, got, tt.want)
		}
	}
}

func TestResolvePluginSecurityContext(t *testing.T) {
	uid := int64(2002)
	gid := int64(3003)
	nonRoot := false
	d := From(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "ns"},
		Spec: apmev1alpha1.ApmeSpec{
			Plugins: []apmev1alpha1.PluginSpec{
				{
					Name:  "override",
					Image: "example/override:1",
					SecurityContext: &apmev1alpha1.ContainerSecurityContextSpec{
						RunAsUser:    &uid,
						RunAsGroup:   &gid,
						RunAsNonRoot: &nonRoot,
					},
				},
				{Name: "inherits", Image: "example/inherits:1"},
			},
		},
	})
	if len(d.Plugins) != 2 {
		t.Fatalf("plugins = %#v", d.Plugins)
	}
	byName := map[string]ResolvedPlugin{}
	for _, p := range d.Plugins {
		byName[p.Name] = p
	}
	override := byName["override"]
	if override.RunAsUser == nil || *override.RunAsUser != uid ||
		override.RunAsGroup == nil || *override.RunAsGroup != gid ||
		override.RunAsNonRoot == nil || *override.RunAsNonRoot != false {
		t.Fatalf("override security context = %+v", override)
	}
	inherits := byName["inherits"]
	if inherits.RunAsUser != nil || inherits.RunAsGroup != nil || inherits.RunAsNonRoot != nil {
		t.Fatalf("inherits security context = %+v, want nil overrides", inherits)
	}
}
