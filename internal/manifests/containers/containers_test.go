package containers

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

func TestEngineGalaxyProxyAndGatewayShareAdminToken(t *testing.T) {
	for _, abbenay := range []bool{false, true} {
		cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "test-ns"}}
		cr.Spec.Abbenay.Enabled = abbenay
		d := resolve.From(cr)
		for _, c := range []corev1.Container{Engine(d), GalaxyProxy(d), Gateway(d)} {
			found := false
			for _, e := range c.Env {
				if e.Name == "APME_PROXY_ALLOW_UNAUTH_ADMIN" {
					t.Fatal("operator must not disable proxy admin authentication")
				}
				if e.Name != "APME_PROXY_ADMIN_TOKEN" {
					continue
				}
				found = true
				if e.Value != "" || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil {
					t.Fatalf("%s admin token must use a Secret reference", c.Name)
				}
				ref := e.ValueFrom.SecretKeyRef
				if ref.Name != "test-proxy-admin" || ref.Key != "token" {
					t.Fatalf("%s admin token reference = %s/%s", c.Name, ref.Name, ref.Key)
				}
			}
			if !found {
				t.Fatalf("%s is missing proxy admin authentication (abbenay=%t)", c.Name, abbenay)
			}
		}
	}
}

func TestAbbenayProbesUseBinaryStatus(t *testing.T) {
	c := Abbenay(resolve.Desired{
		AbbenayImage:     "ghcr.io/redhat-developer/abbenay:v2026.9.0",
		AbbenayTokenName: "tok",
		AbbenayTokenKey:  "token",
	})
	want := []string{"/opt/abbenay/abbenay", "status"}
	for _, p := range []*struct {
		name string
		cmd  []string
	}{
		{"readiness", c.ReadinessProbe.Exec.Command},
		{"liveness", c.LivenessProbe.Exec.Command},
	} {
		if len(p.cmd) != len(want) || p.cmd[0] != want[0] || p.cmd[1] != want[1] {
			t.Fatalf("%s probe = %v, want %v (Abbenay image has no node binary)", p.name, p.cmd, want)
		}
		for _, arg := range p.cmd {
			if arg == "node" {
				t.Fatalf("%s probe must not invoke node: %v", p.name, p.cmd)
			}
		}
	}
}

func TestGalaxyTLSConfiguration(t *testing.T) {
	yes, no := true, false
	for _, verify := range []*bool{nil, &yes, &no} {
		cr := &apmev1alpha1.Apme{}
		cr.Spec.GalaxyProxy.TLS.Verify = verify
		cr.Spec.GalaxyProxy.TLS.CABundleConfigMapRef = &apmev1alpha1.ConfigMapKeyRef{Name: "hub-ca"}
		d := resolve.From(cr)
		if d.GalaxyCAConfigMap != "hub-ca" || d.GalaxyCAKey != "ca-bundle.crt" {
			t.Fatalf("CA reference defaults = %s/%s", d.GalaxyCAConfigMap, d.GalaxyCAKey)
		}
		c := GalaxyProxy(d)
		seen := false
		for _, e := range c.Env {
			if e.Name == "ANSIBLE_GALAXY_IGNORE" {
				seen = true
				if verify == nil || e.Value != map[bool]string{true: "false", false: "true"}[*verify] {
					t.Fatalf("unexpected TLS env: %v", e)
				}
			}
			if e.Name == "SSL_CERT_FILE" && e.Value != "/etc/apme/galaxy-ca/ca-bundle.crt" {
				t.Fatalf("unexpected CA path: %s", e.Value)
			}
		}
		if seen != (verify != nil) {
			t.Fatalf("TLS default override presence=%t", seen)
		}
		if len(InitGalaxyCABundle(d).VolumeMounts) != 2 {
			t.Fatal("CA initializer must mount source and destination")
		}
	}
}

func TestEnginePluginEnv(t *testing.T) {
	c := Engine(resolve.Desired{
		Plugins: []resolve.ResolvedPlugin{
			{Name: "orgpolicy", Image: "example/p:1", Port: 50100},
		},
	})
	found := false
	for _, e := range c.Env {
		if e.Name == "APME_PLUGIN_ORGPOLICY_ADDRESS" {
			found = true
			if e.Value != "127.0.0.1:50100" {
				t.Fatalf("value=%s", e.Value)
			}
		}
		if len(e.Name) > 12 && e.Name[:12] == "APME_PLUGIN_" && e.Name != "APME_PLUGIN_ORGPOLICY_ADDRESS" {
			t.Fatalf("unexpected plugin env %s", e.Name)
		}
	}
	if !found {
		t.Fatal("missing APME_PLUGIN_ORGPOLICY_ADDRESS")
	}
}

func TestEngineNoPluginEnvWhenEmpty(t *testing.T) {
	c := Engine(resolve.Desired{})
	for _, e := range c.Env {
		if len(e.Name) >= 12 && e.Name[:12] == "APME_PLUGIN_" {
			t.Fatalf("unexpected %s", e.Name)
		}
	}
}

func TestPluginContainer(t *testing.T) {
	p := resolve.ResolvedPlugin{
		Name:          "orgpolicy",
		Image:         "registry.example.com/apme-plugin-orgpolicy:1.0",
		Port:          50100,
		ConfigMapName: "orgpolicy-data",
	}
	c := Plugin(resolve.Desired{}, p)
	if c.Name != "plugin-orgpolicy" || c.Image != p.Image {
		t.Fatalf("container=%+v", c)
	}
	if c.ReadinessProbe.TCPSocket.Port.IntVal != 50100 {
		t.Fatalf("probe port=%v", c.ReadinessProbe.TCPSocket.Port)
	}
	listen := false
	for _, e := range c.Env {
		if e.Name == "APME_PLUGIN_LISTEN" && e.Value == "0.0.0.0:50100" {
			listen = true
		}
	}
	if !listen {
		t.Fatalf("missing listen env: %v", c.Env)
	}
	if len(c.VolumeMounts) != 1 || c.VolumeMounts[0].MountPath != "/etc/apme-plugin" || !c.VolumeMounts[0].ReadOnly {
		t.Fatalf("mounts=%v", c.VolumeMounts)
	}
	if c.VolumeMounts[0].Name != PluginConfigVolumeName("orgpolicy") {
		t.Fatalf("vol=%s", c.VolumeMounts[0].Name)
	}
}

func TestContainersUseHardenedSecurityContext(t *testing.T) {
	d := resolve.Desired{
		Name:             "apme",
		Namespace:        "default",
		Registry:         "quay.io/ansible",
		Version:          "test",
		AbbenayImage:     "ghcr.io/redhat-developer/abbenay:test",
		AbbenayTokenName: "apme-abbenay",
		AbbenayTokenKey:  "token",
	}
	cases := []corev1.Container{
		Engine(d),
		Native(d),
		OPA(d),
		Ansible(d),
		Gitleaks(d),
		CollectionHealth(d),
		DepAudit(d),
		Plugin(d, resolve.ResolvedPlugin{Name: "sample", Image: "example/plugin:1", Port: 50100}),
		GalaxyProxy(d),
		Gateway(d),
		UI(d),
		Abbenay(d),
		InitGalaxyCABundle(d),
		InitDBCABundle(d),
		InitAbbenayConfig(d),
	}
	for _, c := range cases {
		if err := ValidateHardenedContainer(c); err != nil {
			t.Fatalf("container %s: %v", c.Name, err)
		}
	}
}

// ValidateHardenedContainer checks the shared operand hardening fields and
// verifies that runAsNonRoot is not forced without a numeric UID.
func ValidateHardenedContainer(c corev1.Container) error {
	if c.SecurityContext == nil {
		return fmt.Errorf("nil SecurityContext")
	}
	sc := c.SecurityContext
	if sc.RunAsNonRoot != nil {
		return fmt.Errorf("runAsNonRoot must not be forced without a numeric non-root UID")
	}
	if sc.RunAsUser != nil {
		return fmt.Errorf("runAsUser must not be forced")
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		return fmt.Errorf("allowPrivilegeEscalation must be false")
	}
	if sc.Capabilities == nil || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" {
		return fmt.Errorf("capabilities.drop must be [ALL], got %v", sc.Capabilities)
	}
	if sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		return fmt.Errorf("seccompProfile must be RuntimeDefault")
	}
	return nil
}

func TestBuiltInTCPProbesUseLoopbackExec(t *testing.T) {
	d := resolve.Desired{Registry: "quay.io/ansible", Version: "test"}
	cases := map[string]struct {
		container corev1.Container
		port      string
	}{
		"50051": {Engine(d), "50051"},
		"50055": {Native(d), "50055"},
		"50054": {OPA(d), "50054"},
		"50053": {Ansible(d), "50053"},
		"50056": {Gitleaks(d), "50056"},
		"50058": {CollectionHealth(d), "50058"},
		"50059": {DepAudit(d), "50059"},
		"8765":  {GalaxyProxy(d), "8765"},
	}
	for _, tc := range cases {
		c := tc.container
		for name, probe := range map[string]*corev1.Probe{"readiness": c.ReadinessProbe, "liveness": c.LivenessProbe} {
			if probe == nil || probe.Exec == nil {
				t.Fatalf("container %s %s probe must use loopback exec: %+v", c.Name, name, probe)
			}
			if probe.TCPSocket != nil {
				t.Fatalf("container %s %s probe must not use TCPSocket under restrictive NetworkPolicy", c.Name, name)
			}
			if len(probe.Exec.Command) != 3 || probe.Exec.Command[0] != "/usr/bin/bash" ||
				!strings.Contains(probe.Exec.Command[2], "127.0.0.1/"+tc.port) {
				t.Fatalf("container %s %s probe command = %v, want loopback port %s", c.Name, name, probe.Exec.Command, tc.port)
			}
		}
	}
	plugin := Plugin(d, resolve.ResolvedPlugin{Name: "orgpolicy", Image: "example/plugin:1", Port: 50100})
	if plugin.ReadinessProbe == nil || plugin.ReadinessProbe.TCPSocket == nil {
		t.Fatalf("custom plugin probe remains TCP (image may not have a shell): %+v", plugin.ReadinessProbe)
	}
}
