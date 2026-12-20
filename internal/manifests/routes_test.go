package manifests

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestRouteOmitsEmptyHost(t *testing.T) {
	ui := true
	d := resolve.From(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Components: apmev1alpha1.ComponentsSpec{UI: &ui},
			Exposure:   apmev1alpha1.ExposureSpec{Route: apmev1alpha1.RouteSpec{Enabled: true}},
		},
	})
	rt := UIRoute(d)
	_, found, err := unstructured.NestedString(rt.Object, "spec", "host")
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatalf("expected empty host to be omitted from Route spec")
	}
	intent, _, _ := unstructured.NestedString(rt.Object, "metadata", "annotations", RouteDesiredHostAnnotation)
	if intent != "" {
		t.Fatalf("desired-host annotation=%q, want empty", intent)
	}
}

func TestRouteSetsHostFromOrigin(t *testing.T) {
	ui := true
	d := resolve.From(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Components: apmev1alpha1.ComponentsSpec{UI: &ui},
			Exposure: apmev1alpha1.ExposureSpec{
				UIBaseURL: "https://apme.apps.example.com",
				Route:     apmev1alpha1.RouteSpec{Enabled: true},
			},
		},
	})
	if err := d.ResolveExposure(); err != nil {
		t.Fatal(err)
	}
	rt := APIRoute(d)
	host, found, err := unstructured.NestedString(rt.Object, "spec", "host")
	if err != nil || !found {
		t.Fatalf("host found=%v err=%v", found, err)
	}
	if host != "apme.apps.example.com" {
		t.Fatalf("host=%s", host)
	}
	path, _, _ := unstructured.NestedString(rt.Object, "spec", "path")
	if path != "/api/v1" {
		t.Fatalf("path=%s", path)
	}
}

func TestRouteIncludesCustomTLSMaterial(t *testing.T) {
	ui := true
	d := resolve.From(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Components: apmev1alpha1.ComponentsSpec{UI: &ui},
			Exposure: apmev1alpha1.ExposureSpec{
				UIBaseURL: "https://apme.apps.example.com",
				Route: apmev1alpha1.RouteSpec{
					Enabled: true,
					TLS:     apmev1alpha1.RouteTLSSpec{SecretName: "route-tls"},
				},
			},
		},
	})
	if err := d.ResolveExposure(); err != nil {
		t.Fatal(err)
	}
	d.RouteTLSCertificate = "CERT-PEM"
	d.RouteTLSKey = "KEY-PEM"
	d.RouteTLSCA = "CA-PEM"
	rt := UIRoute(d)
	for key, want := range map[string]string{
		"termination":                   "edge",
		"insecureEdgeTerminationPolicy": "Redirect",
		"certificate":                   "CERT-PEM",
		"key":                           "KEY-PEM",
		"caCertificate":                 "CA-PEM",
	} {
		got, found, err := unstructured.NestedString(rt.Object, "spec", "tls", key)
		if err != nil || !found || got != want {
			t.Errorf("spec.tls.%s = %q found=%v err=%v, want %q", key, got, found, err, want)
		}
	}
	d.RouteTLSCertificate, d.RouteTLSKey, d.RouteTLSCA = "", "", ""
	rt = UIRoute(d)
	for _, key := range []string{"certificate", "key", "caCertificate"} {
		if _, found, _ := unstructured.NestedString(rt.Object, "spec", "tls", key); found {
			t.Errorf("spec.tls.%s should be omitted without custom TLS material", key)
		}
	}
}
