package manifests

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

func TestDeploymentHardenedPodSecurity(t *testing.T) {
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Abbenay:  apmev1alpha1.AbbenaySpec{Enabled: true},
			Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "https://apme.apps.example.com"},
			GalaxyProxy: apmev1alpha1.GalaxyProxySpec{
				TLS: apmev1alpha1.GalaxyProxyTLSSpec{
					CABundleConfigMapRef: &apmev1alpha1.ConfigMapKeyRef{Name: "hub-ca"},
				},
			},
		},
	}
	d := resolve.From(cr)
	dep := Deployment(d, "checksum")
	checkHardenedPodSpec(t, dep.Spec.Template.Spec)
	if dep.Spec.Template.Spec.ServiceAccountName != d.Name {
		t.Fatalf("serviceAccountName = %q, want %q", dep.Spec.Template.Spec.ServiceAccountName, d.Name)
	}
	if len(dep.Spec.Template.Spec.InitContainers) != 3 {
		t.Fatalf("init containers = %d, want 3", len(dep.Spec.Template.Spec.InitContainers))
	}
}

func TestDeploymentDefaultAbbenaySecurityContext(t *testing.T) {
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Abbenay:  apmev1alpha1.AbbenaySpec{Enabled: true},
			Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "https://apme.apps.example.com"},
		},
	}
	d := resolve.From(cr)
	if d.AbbenayImage != apmev1alpha1.DefaultAbbenayImage {
		t.Fatalf("AbbenayImage = %q, want default %q", d.AbbenayImage, apmev1alpha1.DefaultAbbenayImage)
	}
	dep := Deployment(d, "checksum")
	pod := dep.Spec.Template.Spec
	checkHardenedPodSpec(t, pod)
	abbenay := findContainer(t, pod.Containers, "abbenay")
	if abbenay.Image != apmev1alpha1.DefaultAbbenayImage {
		t.Fatalf("abbenay image = %q, want %q", abbenay.Image, apmev1alpha1.DefaultAbbenayImage)
	}
	if abbenay.SecurityContext.RunAsNonRoot != nil {
		t.Fatal("default Abbenay container must not force runAsNonRoot: image USER is non-numeric")
	}
	if abbenay.SecurityContext.RunAsUser != nil {
		t.Fatal("default Abbenay container must not force runAsUser")
	}
}

func TestDeploymentCustomPluginImageSecurityContext(t *testing.T) {
	const pluginImage = "registry.example/team/apme-plugin-orgpolicy:1.2.3"
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "https://apme.apps.example.com"},
			Plugins: []apmev1alpha1.PluginSpec{{
				Name:  "orgpolicy",
				Image: pluginImage,
			}},
		},
	}
	d := resolve.From(cr)
	dep := Deployment(d, "checksum")
	pod := dep.Spec.Template.Spec
	checkHardenedPodSpec(t, pod)
	plugin := findContainer(t, pod.Containers, "plugin-orgpolicy")
	if plugin.Image != pluginImage {
		t.Fatalf("plugin image = %q, want %q", plugin.Image, pluginImage)
	}
	if plugin.SecurityContext.RunAsNonRoot != nil {
		t.Fatal("custom plugin container must not force runAsNonRoot")
	}
	if plugin.SecurityContext.RunAsUser != nil {
		t.Fatal("custom plugin container must not force runAsUser")
	}
}

func findContainer(t *testing.T, containers []corev1.Container, name string) *corev1.Container {
	t.Helper()
	for i := range containers {
		if containers[i].Name == name {
			return &containers[i]
		}
	}
	t.Fatalf("container %q not found", name)
	return nil
}

func checkHardenedPodSpec(t *testing.T, pod corev1.PodSpec) {
	t.Helper()
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("automountServiceAccountToken must be false")
	}
	if pod.SecurityContext == nil {
		t.Fatal("pod SecurityContext must be set")
	}
	if pod.SecurityContext.RunAsNonRoot != nil {
		t.Fatal("pod runAsNonRoot must not be forced without a numeric non-root UID")
	}
	if pod.SecurityContext.RunAsUser != nil {
		t.Fatal("pod runAsUser must not be forced")
	}
	if pod.SecurityContext.SeccompProfile == nil || pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatal("pod seccompProfile must be RuntimeDefault")
	}
	for _, c := range append(append([]corev1.Container{}, pod.InitContainers...), pod.Containers...) {
		if err := validateHardenedContainer(c); err != nil {
			t.Fatalf("container %s: %v", c.Name, err)
		}
	}
}

func validateHardenedContainer(c corev1.Container) error {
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
