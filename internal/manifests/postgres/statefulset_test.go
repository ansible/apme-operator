package postgres

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

func TestStatefulSetHardenedPodSecurity(t *testing.T) {
	cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "apme-dev"}}
	d := resolve.From(cr)
	d.DatabaseSecretName = "apme-postgres"
	d.PostgresImage = apmev1alpha1.DefaultPostgresImage
	sts := StatefulSet(d, "")
	pod := sts.Spec.Template.Spec
	if pod.ServiceAccountName != d.Name {
		t.Fatalf("serviceAccountName = %q, want %q", pod.ServiceAccountName, d.Name)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("automountServiceAccountToken must be false")
	}
	if pod.SecurityContext == nil ||
		pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot ||
		pod.SecurityContext.RunAsUser == nil || *pod.SecurityContext.RunAsUser != 26 ||
		pod.SecurityContext.RunAsGroup == nil || *pod.SecurityContext.RunAsGroup != 26 ||
		pod.SecurityContext.FSGroup == nil || *pod.SecurityContext.FSGroup != 26 ||
		pod.SecurityContext.SeccompProfile == nil ||
		pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatalf("pod security context = %+v", pod.SecurityContext)
	}
	ocp := StatefulSet(resolve.FromWithOptions(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Database: apmev1alpha1.DatabaseSpec{
				Postgres: apmev1alpha1.PostgresSpec{Image: apmev1alpha1.DefaultPostgresImage},
			},
		},
	}, resolve.Options{OpenShift: true}), "")
	ocpSC := ocp.Spec.Template.Spec.SecurityContext
	if ocpSC == nil || ocpSC.RunAsNonRoot != nil || ocpSC.RunAsUser != nil || ocpSC.RunAsGroup != nil || ocpSC.FSGroup != nil {
		t.Fatalf("OpenShift default pod security context must leave SCC fields unset: %+v", ocpSC)
	}
	for _, c := range append(append([]corev1.Container{}, pod.InitContainers...), pod.Containers...) {
		if c.Image != apmev1alpha1.DefaultPostgresImage {
			t.Fatalf("container %s image = %q, want %q", c.Name, c.Image, apmev1alpha1.DefaultPostgresImage)
		}
		if err := validateHardenedContainer(c); err != nil {
			t.Fatalf("container %s: %v", c.Name, err)
		}
	}
}

func TestStatefulSetCustomPostgresImageSecurityContext(t *testing.T) {
	const customImage = "registry.example/team/postgres:16-custom"
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Database: apmev1alpha1.DatabaseSpec{
				Postgres: apmev1alpha1.PostgresSpec{Image: customImage},
			},
		},
	}
	d := resolve.From(cr)
	if d.PostgresImage != customImage {
		t.Fatalf("PostgresImage = %q, want %q", d.PostgresImage, customImage)
	}
	sts := StatefulSet(d, "")
	pod := sts.Spec.Template.Spec
	if pod.SecurityContext == nil || pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot ||
		pod.SecurityContext.RunAsUser == nil || *pod.SecurityContext.RunAsUser != 26 ||
		pod.SecurityContext.RunAsGroup == nil || *pod.SecurityContext.RunAsGroup != 26 ||
		pod.SecurityContext.FSGroup == nil || *pod.SecurityContext.FSGroup != 26 {
		t.Fatalf("vanilla pod security context = %+v", pod.SecurityContext)
	}
	for _, c := range append(append([]corev1.Container{}, pod.InitContainers...), pod.Containers...) {
		if c.Image != customImage {
			t.Fatalf("container %s image = %q, want %q", c.Name, c.Image, customImage)
		}
		if c.SecurityContext == nil || c.SecurityContext.RunAsNonRoot != nil || c.SecurityContext.RunAsUser != nil {
			t.Fatalf("container %s security context = %+v", c.Name, c.SecurityContext)
		}
		if err := validateHardenedContainer(c); err != nil {
			t.Fatalf("container %s: %v", c.Name, err)
		}
	}

	ocp := StatefulSet(resolve.FromWithOptions(cr, resolve.Options{OpenShift: true}), "")
	ocpPod := ocp.Spec.Template.Spec
	if ocpPod.SecurityContext == nil || ocpPod.SecurityContext.RunAsNonRoot != nil || ocpPod.SecurityContext.RunAsUser != nil || ocpPod.SecurityContext.RunAsGroup != nil || ocpPod.SecurityContext.FSGroup != nil {
		t.Fatalf("OpenShift custom image pod security context must leave SCC fields unset: %+v", ocpPod.SecurityContext)
	}
}

func TestStatefulSetSecurityContextOverride(t *testing.T) {
	uid := int64(700)
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Database: apmev1alpha1.DatabaseSpec{
				Postgres: apmev1alpha1.PostgresSpec{
					SecurityContext: apmev1alpha1.SecurityContextSpec{RunAsUser: &uid},
				},
			},
		},
	}
	sc := StatefulSet(resolve.From(cr), "").Spec.Template.Spec.SecurityContext
	if sc.RunAsUser == nil || *sc.RunAsUser != uid || sc.RunAsGroup == nil || *sc.RunAsGroup != uid || sc.FSGroup == nil || *sc.FSGroup != uid {
		t.Fatalf("override security context = %+v", sc)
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

func TestStatefulSetUsesConfiguredPullPolicy(t *testing.T) {
	tests := []struct {
		name string
		cr   *apmev1alpha1.Apme
		want corev1.PullPolicy
	}{
		{
			name: "default",
			cr:   &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"}},
			want: corev1.PullIfNotPresent,
		},
		{
			name: "explicit Always",
			cr: &apmev1alpha1.Apme{
				ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
				Spec: apmev1alpha1.ApmeSpec{
					Image: apmev1alpha1.ImageSpec{PullPolicy: corev1.PullAlways},
				},
			},
			want: corev1.PullAlways,
		},
		{
			name: "explicit Never",
			cr: &apmev1alpha1.Apme{
				ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
				Spec: apmev1alpha1.ApmeSpec{
					Image: apmev1alpha1.ImageSpec{PullPolicy: corev1.PullNever},
				},
			},
			want: corev1.PullNever,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := resolve.From(tt.cr)
			sts := StatefulSet(d, "")
			if got := sts.Spec.Template.Spec.InitContainers[0].ImagePullPolicy; got != tt.want {
				t.Errorf("init container ImagePullPolicy = %q, want %q", got, tt.want)
			}
			if got := sts.Spec.Template.Spec.Containers[0].ImagePullPolicy; got != tt.want {
				t.Errorf("postgres container ImagePullPolicy = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStatefulSetDerivedNamesStayWithinLimits(t *testing.T) {
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: strings.Repeat("a", 43), Namespace: "default"},
	}
	if err := resolve.ValidateName(cr.Name); err != nil {
		t.Fatalf("ValidateName(43 chars) = %v, want nil", err)
	}
	d := resolve.From(cr)
	sts := StatefulSet(d, "")
	pvcName := sts.Spec.VolumeClaimTemplates[0].Name + "-" + sts.Name + "-0"
	derived := map[string]string{
		"StatefulSet name": sts.Name,
		"Service name":     sts.Spec.ServiceName,
		"Pod name":         sts.Name + "-0",
		"Data PVC name":    pvcName,
	}
	for field, value := range derived {
		if len(value) > 63 {
			t.Errorf("%s %q has %d characters, want <= 63", field, value, len(value))
		}
		if errs := validation.IsDNS1123Label(value); len(errs) > 0 {
			t.Errorf("%s %q is invalid: %v", field, value, errs)
		}
	}
	for k, v := range sts.Labels {
		if len(v) > 63 {
			t.Errorf("label %s value %q has %d characters, want <= 63", k, v, len(v))
		}
		if errs := validation.IsValidLabelValue(v); len(errs) > 0 {
			t.Errorf("label %s value %q is invalid: %v", k, v, errs)
		}
	}
}

func TestStatefulSetReadinessProbeIsExec(t *testing.T) {
	sts := StatefulSet(testDesired(), "")
	probe := sts.Spec.Template.Spec.Containers[0].ReadinessProbe
	if probe == nil || probe.Exec == nil {
		t.Fatalf("readiness probe must use exec so NetworkPolicy cannot block kubelet probes: %+v", probe)
	}
	if len(probe.Exec.Command) == 0 || probe.Exec.Command[0] != "/usr/bin/pg_isready" {
		t.Fatalf("readiness probe command = %v", probe.Exec.Command)
	}
}
