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
	checkNoContainerRunASOverrides(t, dep.Spec.Template.Spec)
	checkVanillaPodSecurity(t, dep.Spec.Template.Spec)
	if dep.Spec.Template.Spec.ServiceAccountName != d.Name {
		t.Fatalf("serviceAccountName = %q, want %q", dep.Spec.Template.Spec.ServiceAccountName, d.Name)
	}
	if len(dep.Spec.Template.Spec.InitContainers) != 3 {
		t.Fatalf("init containers = %d, want 3", len(dep.Spec.Template.Spec.InitContainers))
	}

	ocp := resolve.FromWithOptions(cr, resolve.Options{OpenShift: true})
	ocpDep := Deployment(ocp, "checksum")
	checkHardenedPodSpec(t, ocpDep.Spec.Template.Spec)
	checkOpenShiftPodSecurity(t, ocpDep.Spec.Template.Spec)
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
	checkVanillaPodSecurity(t, pod)
	abbenay := findContainer(t, pod.Containers, "abbenay")
	if abbenay.Image != apmev1alpha1.DefaultAbbenayImage {
		t.Fatalf("abbenay image = %q, want %q", abbenay.Image, apmev1alpha1.DefaultAbbenayImage)
	}
	if abbenay.SecurityContext.RunAsNonRoot != nil || abbenay.SecurityContext.RunAsUser != nil {
		t.Fatal("default Abbenay container must not force container-level runAsNonRoot/runAsUser; pod defaults or SCC supply numeric UID")
	}

	ocp := resolve.FromWithOptions(cr, resolve.Options{OpenShift: true})
	ocpPod := Deployment(ocp, "checksum").Spec.Template.Spec
	checkHardenedPodSpec(t, ocpPod)
	checkOpenShiftPodSecurity(t, ocpPod)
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
	checkVanillaPodSecurity(t, pod)
	plugin := findContainer(t, pod.Containers, "plugin-orgpolicy")
	if plugin.Image != pluginImage {
		t.Fatalf("plugin image = %q, want %q", plugin.Image, pluginImage)
	}
	if plugin.SecurityContext.RunAsNonRoot != nil || plugin.SecurityContext.RunAsUser != nil {
		t.Fatal("custom plugin container must not force container-level runAsNonRoot/runAsUser")
	}

	ocp := resolve.FromWithOptions(cr, resolve.Options{OpenShift: true})
	ocpPod := Deployment(ocp, "checksum").Spec.Template.Spec
	checkHardenedPodSpec(t, ocpPod)
	checkOpenShiftPodSecurity(t, ocpPod)
}

func TestDeploymentSecurityContextOverrides(t *testing.T) {
	uid := int64(2000)
	fsGroup := int64(3000)
	nonRoot := false
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "https://apme.apps.example.com"},
			SecurityContext: apmev1alpha1.SecurityContextSpec{
				RunAsUser:    &uid,
				FSGroup:      &fsGroup,
				RunAsNonRoot: &nonRoot,
			},
		},
	}
	pod := Deployment(resolve.From(cr), "checksum").Spec.Template.Spec
	sc := pod.SecurityContext
	if sc.RunAsUser == nil || *sc.RunAsUser != uid {
		t.Fatalf("runAsUser = %v, want %d", sc.RunAsUser, uid)
	}
	if sc.RunAsGroup == nil || *sc.RunAsGroup != uid {
		t.Fatalf("runAsGroup = %v, want default from runAsUser %d", sc.RunAsGroup, uid)
	}
	if sc.FSGroup == nil || *sc.FSGroup != fsGroup {
		t.Fatalf("fsGroup = %v, want %d", sc.FSGroup, fsGroup)
	}
	if sc.RunAsNonRoot == nil || *sc.RunAsNonRoot {
		t.Fatalf("runAsNonRoot = %v, want false override", sc.RunAsNonRoot)
	}

	// On OpenShift explicit values are preserved, unset fields remain nil for SCC.
	ocp := resolve.FromWithOptions(cr, resolve.Options{OpenShift: true})
	ocpSC := Deployment(ocp, "checksum").Spec.Template.Spec.SecurityContext
	if ocpSC.RunAsGroup != nil {
		t.Fatalf("unset OpenShift runAsGroup must remain nil, got %v", *ocpSC.RunAsGroup)
	}
	if ocpSC.RunAsUser == nil || *ocpSC.RunAsUser != uid || ocpSC.FSGroup == nil || *ocpSC.FSGroup != fsGroup {
		t.Fatalf("explicit OpenShift securityContext values lost: %+v", ocpSC)
	}
}

func TestDeploymentPluginSecurityContextOverride(t *testing.T) {
	uid := int64(2002)
	gid := int64(2003)
	nonRoot := false
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "https://apme.apps.example.com"},
			Plugins: []apmev1alpha1.PluginSpec{
				{
					Name:  "custom",
					Image: "registry.example/team/apme-plugin-custom:1.0",
					SecurityContext: &apmev1alpha1.ContainerSecurityContextSpec{
						RunAsUser:    &uid,
						RunAsGroup:   &gid,
						RunAsNonRoot: &nonRoot,
					},
				},
				{Name: "inherits", Image: "registry.example/team/apme-plugin-inherits:1.0"},
			},
		},
	}

	vanillaPod := Deployment(resolve.From(cr), "checksum").Spec.Template.Spec
	checkHardenedPodSpec(t, vanillaPod)
	checkVanillaPodSecurity(t, vanillaPod)
	custom := findContainer(t, vanillaPod.Containers, "plugin-custom")
	if custom.SecurityContext.RunAsUser == nil || *custom.SecurityContext.RunAsUser != uid {
		t.Fatalf("plugin-custom runAsUser = %v, want %d", custom.SecurityContext.RunAsUser, uid)
	}
	if custom.SecurityContext.RunAsGroup == nil || *custom.SecurityContext.RunAsGroup != gid {
		t.Fatalf("plugin-custom runAsGroup = %v, want %d", custom.SecurityContext.RunAsGroup, gid)
	}
	if custom.SecurityContext.RunAsNonRoot == nil || *custom.SecurityContext.RunAsNonRoot {
		t.Fatalf("plugin-custom runAsNonRoot = %v, want false override", custom.SecurityContext.RunAsNonRoot)
	}
	inherits := findContainer(t, vanillaPod.Containers, "plugin-inherits")
	checkContainerInheritsRunAs(t, *inherits)
	for _, name := range []string{"engine", "native", "gateway"} {
		checkContainerInheritsRunAs(t, *findContainer(t, vanillaPod.Containers, name))
	}

	ocpPod := Deployment(resolve.FromWithOptions(cr, resolve.Options{OpenShift: true}), "checksum").Spec.Template.Spec
	checkHardenedPodSpec(t, ocpPod)
	checkOpenShiftPodSecurity(t, ocpPod)
	ocpCustom := findContainer(t, ocpPod.Containers, "plugin-custom")
	if ocpCustom.SecurityContext.RunAsUser == nil || *ocpCustom.SecurityContext.RunAsUser != uid ||
		ocpCustom.SecurityContext.RunAsGroup == nil || *ocpCustom.SecurityContext.RunAsGroup != gid ||
		ocpCustom.SecurityContext.RunAsNonRoot == nil || *ocpCustom.SecurityContext.RunAsNonRoot {
		t.Fatalf("OpenShift explicit plugin override lost: %+v", ocpCustom.SecurityContext)
	}
	ocpInherits := findContainer(t, ocpPod.Containers, "plugin-inherits")
	if ocpInherits.SecurityContext.RunAsUser != nil || ocpInherits.SecurityContext.RunAsGroup != nil || ocpInherits.SecurityContext.RunAsNonRoot != nil {
		t.Fatalf("OpenShift plugin without override must stay SCC-managed: %+v", ocpInherits.SecurityContext)
	}
}

func checkContainerInheritsRunAs(t *testing.T, c corev1.Container) {
	t.Helper()
	sc := c.SecurityContext
	if sc == nil {
		t.Fatalf("container %s has nil SecurityContext", c.Name)
	}
	if sc.RunAsUser != nil || sc.RunAsGroup != nil || sc.RunAsNonRoot != nil {
		t.Fatalf("container %s must inherit pod-level runAs fields or SCC, got %+v", c.Name, sc)
	}
}

func checkNoContainerRunASOverrides(t *testing.T, pod corev1.PodSpec) {
	t.Helper()
	for _, c := range append(append([]corev1.Container{}, pod.InitContainers...), pod.Containers...) {
		checkContainerInheritsRunAs(t, c)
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
	if pod.SecurityContext.SeccompProfile == nil || pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatal("pod seccompProfile must be RuntimeDefault")
	}
	for _, c := range append(append([]corev1.Container{}, pod.InitContainers...), pod.Containers...) {
		if err := validateHardenedContainer(c); err != nil {
			t.Fatalf("container %s: %v", c.Name, err)
		}
	}
}

func checkVanillaPodSecurity(t *testing.T, pod corev1.PodSpec) {
	t.Helper()
	const uid int64 = 1001
	sc := pod.SecurityContext
	if sc == nil {
		t.Fatal("nil pod SecurityContext")
	}
	if sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot {
		t.Fatalf("vanilla runAsNonRoot = %v, want true", sc.RunAsNonRoot)
	}
	if sc.RunAsUser == nil || *sc.RunAsUser != uid {
		t.Fatalf("vanilla runAsUser = %v, want %d", sc.RunAsUser, uid)
	}
	if sc.RunAsGroup == nil || *sc.RunAsGroup != uid {
		t.Fatalf("vanilla runAsGroup = %v, want %d", sc.RunAsGroup, uid)
	}
	if sc.FSGroup == nil || *sc.FSGroup != uid {
		t.Fatalf("vanilla fsGroup = %v, want %d", sc.FSGroup, uid)
	}
}

func checkOpenShiftPodSecurity(t *testing.T, pod corev1.PodSpec) {
	t.Helper()
	sc := pod.SecurityContext
	if sc == nil {
		t.Fatal("nil pod SecurityContext")
	}
	if sc.RunAsNonRoot != nil || sc.RunAsUser != nil || sc.RunAsGroup != nil || sc.FSGroup != nil {
		t.Fatalf("OpenShift defaults must leave SCC-managed fields unset, got %+v", sc)
	}
}

func validateHardenedContainer(c corev1.Container) error {
	if c.SecurityContext == nil {
		return fmt.Errorf("nil SecurityContext")
	}
	sc := c.SecurityContext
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
