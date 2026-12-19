package manifests

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

func TestDeploymentRestrictedPodSecurity(t *testing.T) {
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
	checkRestrictedPodSpec(t, dep.Spec.Template.Spec)
	if dep.Spec.Template.Spec.ServiceAccountName != d.Name {
		t.Fatalf("serviceAccountName = %q, want %q", dep.Spec.Template.Spec.ServiceAccountName, d.Name)
	}
	if len(dep.Spec.Template.Spec.InitContainers) != 3 {
		t.Fatalf("init containers = %d, want 3", len(dep.Spec.Template.Spec.InitContainers))
	}
}

func checkRestrictedPodSpec(t *testing.T, pod corev1.PodSpec) {
	t.Helper()
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("automountServiceAccountToken must be false")
	}
	if pod.SecurityContext == nil {
		t.Fatal("pod SecurityContext must be set")
	}
	if pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot {
		t.Fatal("pod runAsNonRoot must be true")
	}
	if pod.SecurityContext.SeccompProfile == nil || pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatal("pod seccompProfile must be RuntimeDefault")
	}
	for _, c := range append(append([]corev1.Container{}, pod.InitContainers...), pod.Containers...) {
		if err := validateRestrictedContainer(c); err != nil {
			t.Fatalf("container %s: %v", c.Name, err)
		}
	}
}

func validateRestrictedContainer(c corev1.Container) error {
	if c.SecurityContext == nil {
		return fmt.Errorf("nil SecurityContext")
	}
	sc := c.SecurityContext
	if sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot {
		return fmt.Errorf("runAsNonRoot must be true")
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
