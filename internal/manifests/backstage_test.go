package manifests

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

// The UI is the RHDH Local Backstage host; the legacy nginx SPA is gone.
func TestUIDeploymentAndExposure(t *testing.T) {
	const origin = "https://apme.apps.example.com"
	tests := []struct {
		name        string
		ui          *bool
		route       bool
		uiImage     string
		gatewayPath string
		routePath   string
	}{
		{name: "backstage", uiImage: "quay.io/ansible/apme-ui:release", gatewayPath: "/api/v1", routePath: "/api/v1"},
		{name: "route", route: true, uiImage: "quay.io/ansible/apme-ui:release", gatewayPath: "/api/v1", routePath: "/api/v1"},
		{name: "headless", ui: ptr.To(false), gatewayPath: "/", routePath: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := resolve.From(&apmev1alpha1.Apme{
				ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
				Spec: apmev1alpha1.ApmeSpec{
					Version:    "release",
					Backstage:  &apmev1alpha1.BackstageSpec{BaseURL: origin},
					Components: apmev1alpha1.ComponentsSpec{UI: tt.ui},
					Exposure:   apmev1alpha1.ExposureSpec{Route: apmev1alpha1.RouteSpec{Enabled: tt.route}},
				},
			})
			if err := d.ResolveBackstageExposure(); err != nil {
				t.Fatal(err)
			}
			if d.RouteEnabled != tt.route {
				t.Fatalf("RouteEnabled = %t, want %t (Routes are opt-in)", d.RouteEnabled, tt.route)
			}
			pod := Deployment(d, "").Spec.Template.Spec
			uiIndex := slices.IndexFunc(pod.Containers, func(c corev1.Container) bool { return c.Name == "ui" })
			if tt.uiImage == "" {
				if uiIndex >= 0 {
					t.Fatal("UI should be disabled")
				}
			} else {
				if uiIndex < 0 || pod.Containers[uiIndex].Image != tt.uiImage {
					t.Fatalf("expected UI image %q", tt.uiImage)
				}
				for _, name := range []string{"APP_CONFIG_app_baseUrl", "APP_CONFIG_backend_baseUrl", "APP_CONFIG_backend_cors_origin"} {
					if !slices.Contains(pod.Containers[uiIndex].Env, corev1.EnvVar{Name: name, Value: origin}) {
						t.Errorf("missing %s=%s", name, origin)
					}
				}
			}
			if slices.ContainsFunc(pod.InitContainers, func(c corev1.Container) bool { return c.Name == "init-nginx-conf" }) {
				t.Error("the nginx init container is gone")
			}
			if slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == "nginx-conf" }) {
				t.Error("the nginx config volume is gone")
			}
			path, _, err := unstructured.NestedString(APIRoute(d).Object, "spec", "path")
			if err != nil || path != tt.routePath {
				t.Errorf("Gateway Route path = %q, want %q (error %v)", path, tt.routePath, err)
			}
			paths := Ingress(d).Spec.Rules[0].HTTP.Paths
			gateway := paths[len(paths)-1]
			if gateway.Path != tt.gatewayPath || gateway.Backend.Service.Name != "apme-gateway" {
				t.Errorf("Gateway Ingress = %q to %q, want %q to apme-gateway", gateway.Path, gateway.Backend.Service.Name, tt.gatewayPath)
			}
			if tt.uiImage != "" {
				const wantHost = "apme.apps.example.com"
				if len(paths) != 2 || paths[0].Path != "/" || paths[0].Backend.Service.Name != "apme-ui" {
					t.Errorf("Ingress should route / to apme-ui, got %+v", paths)
				}
				for _, route := range []*unstructured.Unstructured{UIRoute(d), APIRoute(d)} {
					host, _, err := unstructured.NestedString(route.Object, "spec", "host")
					if err != nil || host != wantHost {
						t.Errorf("%s Route host = %q, want %q (error %v)", route.GetName(), host, wantHost, err)
					}
				}
				if host := Ingress(d).Spec.Rules[0].Host; host != wantHost {
					t.Errorf("Ingress host = %q, want %q", host, wantHost)
				}
			}
		})
	}
}
