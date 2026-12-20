package controller

import (
	"context"
	"testing"

	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/manifests"
	"github.com/ansible/apme-operator/internal/resolve"
)

func routeScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	g := NewWithT(t)
	g.Expect(apmev1alpha1.AddToScheme(s)).To(Succeed())
	g.Expect(corev1.AddToScheme(s)).To(Succeed())
	g.Expect(appsv1.AddToScheme(s)).To(Succeed())
	return s
}

func testDesired() resolve.Desired {
	ui := true
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Components: apmev1alpha1.ComponentsSpec{UI: &ui},
			Exposure: apmev1alpha1.ExposureSpec{
				UIBaseURL: "https://apme.apps.example.com",
				Route:     apmev1alpha1.RouteSpec{Enabled: true},
			},
		},
	}
	d := resolve.From(cr)
	if err := d.ResolveExposure(); err != nil {
		panic(err)
	}
	return d
}

func TestPublicURLPreservesExposureOrigin(t *testing.T) {
	const origin = "http://apme.example.com:8081"
	d := testDesired()
	d.IngressEnabled = true
	d.UIBaseURL = origin
	r := &ApmeReconciler{}
	if got := r.publicURL(context.Background(), d); got != origin {
		t.Errorf("public URL = %q, want %q", got, origin)
	}
}

func TestDeleteOwnedIngress(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	d := testDesired()
	scheme := routeScheme(t)
	g.Expect(networkingv1.AddToScheme(scheme)).To(Succeed())
	cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: d.Name, Namespace: d.Namespace, UID: "apme-uid"}}
	ingress := manifests.Ingress(d)
	r := &ApmeReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(ingress).Build(), Scheme: scheme}
	key := client.ObjectKeyFromObject(ingress)

	g.Expect(r.deleteOwnedIngress(ctx, cr, d)).To(Succeed())
	g.Expect(r.Get(ctx, key, ingress)).To(Succeed())
	g.Expect(controllerutil.SetControllerReference(cr, ingress, scheme)).To(Succeed())
	g.Expect(r.Update(ctx, ingress)).To(Succeed())
	g.Expect(r.deleteOwnedIngress(ctx, cr, d)).To(Succeed())
	g.Expect(apierrors.IsNotFound(r.Get(ctx, key, ingress))).To(BeTrue())
}

func TestExposureRequiresBothNewRoutesToBeAdmitted(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	d := testDesired()
	d.UIBaseURL = "https://" + d.RouteHost
	uiRoute := manifests.UIRoute(d)
	apiRoute := manifests.APIRoute(d)
	admitted := []interface{}{map[string]interface{}{
		"host": d.RouteHost,
		"conditions": []interface{}{map[string]interface{}{
			"type": "Admitted", "status": "True",
		}},
	}}
	for _, route := range []*unstructured.Unstructured{uiRoute, apiRoute} {
		g.Expect(unstructured.SetNestedSlice(route.Object, admitted, "status", "ingress")).To(Succeed())
	}
	scheme := routeScheme(t)
	r := &ApmeReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(uiRoute).Build(), Scheme: scheme}
	g.Expect(r.exposureRoutesAdmitted(ctx, d)).To(BeFalse())
	g.Expect(r.Create(ctx, apiRoute)).To(Succeed())
	g.Expect(r.exposureRoutesAdmitted(ctx, d)).To(BeTrue())

	// A stale API Route shape (e.g. pre-UI path) still blocks readiness.
	stale := apiRoute.DeepCopy()
	g.Expect(unstructured.SetNestedField(stale.Object, "/api", "spec", "path")).To(Succeed())
	g.Expect(r.Update(ctx, stale)).To(Succeed())
	g.Expect(r.exposureRoutesAdmitted(ctx, d)).To(BeFalse())
}

func TestEnsureRoutesGarbageCollects(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	scheme := routeScheme(t)

	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default", UID: "uid-1"},
	}
	d := testDesired()
	uiRoute := manifests.UIRoute(d)
	apiRoute := manifests.APIRoute(d)
	g.Expect(controllerutil.SetControllerReference(cr, uiRoute, scheme)).To(Succeed())
	g.Expect(controllerutil.SetControllerReference(cr, apiRoute, scheme)).To(Succeed())

	foreign := manifests.UIRoute(d)
	foreign.SetName("unrelated-route")
	foreign.SetLabels(map[string]string{"app": "other"})

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, uiRoute, apiRoute, foreign).Build()
	r := &ApmeReconciler{Client: cl, Scheme: scheme, HasRouteAPI: true}

	d.RouteEnabled = false
	d.UI = false
	g.Expect(r.ensureRoutes(ctx, cr, d)).To(Succeed())

	got := newRoute()
	err := cl.Get(ctx, client.ObjectKey{Name: "apme-ui", Namespace: "default"}, got)
	g.Expect(err).To(HaveOccurred())
	g.Expect(client.IgnoreNotFound(err)).To(Succeed())

	err = cl.Get(ctx, client.ObjectKey{Name: "apme-api", Namespace: "default"}, got)
	g.Expect(err).To(HaveOccurred())
	g.Expect(client.IgnoreNotFound(err)).To(Succeed())

	err = cl.Get(ctx, client.ObjectKey{Name: "unrelated-route", Namespace: "default"}, got)
	g.Expect(err).NotTo(HaveOccurred())
}

func TestEnsureRoutesRemovesUIOnly(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	scheme := routeScheme(t)

	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default", UID: "uid-1"},
	}
	d := testDesired()
	uiRoute := manifests.UIRoute(d)
	apiRoute := manifests.APIRoute(d)
	g.Expect(controllerutil.SetControllerReference(cr, uiRoute, scheme)).To(Succeed())
	g.Expect(controllerutil.SetControllerReference(cr, apiRoute, scheme)).To(Succeed())

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, uiRoute, apiRoute).Build()
	r := &ApmeReconciler{Client: cl, Scheme: scheme, HasRouteAPI: true}

	d.UI = false
	g.Expect(r.ensureRoutes(ctx, cr, d)).To(Succeed())

	got := newRoute()
	err := cl.Get(ctx, client.ObjectKey{Name: "apme-ui", Namespace: "default"}, got)
	g.Expect(err).To(HaveOccurred())
	g.Expect(client.IgnoreNotFound(err)).To(Succeed())

	// Path changed (/api → ""); first pass deletes, second recreates.
	g.Expect(r.ensureRoutes(ctx, cr, d)).To(Succeed())
	err = cl.Get(ctx, client.ObjectKey{Name: "apme-api", Namespace: "default"}, got)
	g.Expect(err).NotTo(HaveOccurred())
	path, _, _ := unstructured.NestedString(got.Object, "spec", "path")
	g.Expect(path).To(Equal(""))
}

func TestEnsureRoutesRecreatesOnHostChange(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	scheme := routeScheme(t)

	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default", UID: "uid-1"},
	}
	d := testDesired()
	apiRoute := manifests.APIRoute(d)
	g.Expect(controllerutil.SetControllerReference(cr, apiRoute, scheme)).To(Succeed())

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, apiRoute).Build()
	r := &ApmeReconciler{Client: cl, Scheme: scheme, HasRouteAPI: true}

	d.RouteHost = "new.apps.example.com"
	g.Expect(r.ensureRoutes(ctx, cr, d)).To(Succeed())
	got := newRoute()
	err := cl.Get(ctx, client.ObjectKey{Name: "apme-api", Namespace: "default"}, got)
	g.Expect(err).To(HaveOccurred())

	g.Expect(r.ensureRoutes(ctx, cr, d)).To(Succeed())
	err = cl.Get(ctx, client.ObjectKey{Name: "apme-api", Namespace: "default"}, got)
	g.Expect(err).NotTo(HaveOccurred())
	host, _, _ := unstructured.NestedString(got.Object, "spec", "host")
	g.Expect(host).To(Equal("new.apps.example.com"))
	intent, _, _ := unstructured.NestedString(got.Object, "metadata", "annotations", manifests.RouteDesiredHostAnnotation)
	g.Expect(intent).To(Equal("new.apps.example.com"))
}

func TestRouteNeedsRecreate(t *testing.T) {
	g := NewWithT(t)
	d := testDesired()
	desired := manifests.APIRoute(d)

	existing := desired.DeepCopy()
	g.Expect(routeNeedsRecreate(existing, desired)).To(BeFalse())

	_ = unstructured.SetNestedField(existing.Object, "other.example.com", "spec", "host")
	_ = unstructured.SetNestedField(existing.Object, "other.example.com", "metadata", "annotations", manifests.RouteDesiredHostAnnotation)
	g.Expect(routeNeedsRecreate(existing, desired)).To(BeTrue())

	existing = desired.DeepCopy()
	_ = unstructured.SetNestedField(existing.Object, "", "spec", "path")
	g.Expect(routeNeedsRecreate(existing, desired)).To(BeTrue())
}

func TestImagePullMessage(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	scheme := routeScheme(t)

	labels := map[string]string{
		"app.kubernetes.io/name":      "apme",
		"app.kubernetes.io/instance":  "apme",
		"app.kubernetes.io/component": "engine",
	}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "apme-abc",
			Namespace: "default",
			Labels:    labels,
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:  "engine",
				Image: "quay.io/ansible/apme-engine:missing",
			}},
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "engine",
				State: corev1.ContainerState{
					Waiting: &corev1.ContainerStateWaiting{
						Reason:  "ImagePullBackOff",
						Message: "Back-off pulling image",
					},
				},
			}},
		},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dep, pod).Build()
	r := &ApmeReconciler{Client: cl, Scheme: scheme}
	msg := r.imagePullMessage(ctx, dep)
	g.Expect(msg).To(ContainSubstring("ImagePullBackOff"))
	g.Expect(msg).To(ContainSubstring("quay.io/ansible/apme-engine:missing"))
}

func TestWrapRouteApplyErrForbidden(t *testing.T) {
	g := NewWithT(t)
	forbidden := apierrors.NewForbidden(
		schema.GroupResource{Group: "route.openshift.io", Resource: "routes/custom-host"},
		"",
		nil,
	)
	err := wrapRouteApplyErr(forbidden, "apme.apps.example.com")
	g.Expect(isRoutePermissionErr(err)).To(BeTrue())
	g.Expect(err.Error()).To(ContainSubstring("routes/custom-host"))

	plain := wrapRouteApplyErr(apierrors.NewForbidden(
		schema.GroupResource{Group: "route.openshift.io", Resource: "routes"},
		"",
		nil,
	), "")
	g.Expect(isRoutePermissionErr(plain)).To(BeFalse())
	g.Expect(plain.Error()).To(ContainSubstring("route.openshift.io/routes"))

	plainWithHost := wrapRouteApplyErr(apierrors.NewForbidden(
		schema.GroupResource{Group: "route.openshift.io", Resource: "routes"},
		"",
		nil,
	), "apme.apps.example.com")
	g.Expect(isRoutePermissionErr(plainWithHost)).To(BeFalse())
}

func TestApplyOrRecreateRoutePreservesAssignedHost(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	scheme := routeScheme(t)

	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default", UID: "uid-1"},
	}
	d := testDesired()
	d.RouteHost = ""
	existing := manifests.APIRoute(d)
	g.Expect(controllerutil.SetControllerReference(cr, existing, scheme)).To(Succeed())
	_ = unstructured.SetNestedField(existing.Object, "apme-api-default.apps.cluster", "spec", "host")

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, existing).Build()
	r := &ApmeReconciler{Client: cl, Scheme: scheme, HasRouteAPI: true}

	desired := manifests.APIRoute(d)
	g.Expect(r.applyOrRecreateRoute(ctx, cr, desired)).To(Succeed())

	got := newRoute()
	g.Expect(cl.Get(ctx, client.ObjectKey{Name: "apme-api", Namespace: "default"}, got)).To(Succeed())
	host, _, _ := unstructured.NestedString(got.Object, "spec", "host")
	g.Expect(host).To(Equal("apme-api-default.apps.cluster"))
}

func TestRouteAdmissionMessageIncludesRouterReason(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	scheme := routeScheme(t)
	d := testDesired()
	d.UI = false
	route := manifests.APIRoute(d)
	ingress := []interface{}{map[string]interface{}{
		"host": d.RouteHost,
		"conditions": []interface{}{map[string]interface{}{
			"type":    "Admitted",
			"status":  "False",
			"reason":  "HostAlreadyClaimed",
			"message": "route host is already claimed by another Route",
		}},
	}}
	g.Expect(unstructured.SetNestedSlice(route.Object, ingress, "status", "ingress")).To(Succeed())
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(route).Build()
	r := &ApmeReconciler{Client: cl, Scheme: scheme, HasRouteAPI: true}
	msg := r.routeAdmissionMessage(ctx, d)
	g.Expect(msg).To(ContainSubstring("HostAlreadyClaimed"))
	g.Expect(msg).To(ContainSubstring("already claimed"))
}

func TestPatchStatusSurfacesRouteAdmissionFailure(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	scheme := routeScheme(t)
	d := testDesired()
	cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: d.Name, Namespace: d.Namespace, UID: "uid-1"}}
	ui := manifests.UIRoute(d)
	admitted := []interface{}{map[string]interface{}{
		"host": d.RouteHost,
		"conditions": []interface{}{map[string]interface{}{
			"type": "Admitted", "status": "True",
		}},
	}}
	g.Expect(unstructured.SetNestedSlice(ui.Object, admitted, "status", "ingress")).To(Succeed())
	g.Expect(controllerutil.SetControllerReference(cr, ui, scheme)).To(Succeed())
	api := manifests.APIRoute(d)
	notAdmitted := []interface{}{map[string]interface{}{
		"host": d.RouteHost,
		"conditions": []interface{}{map[string]interface{}{
			"type": "Admitted", "status": "False", "reason": "HostAlreadyClaimed",
			"message": "host is claimed by another Route",
		}},
	}}
	g.Expect(unstructured.SetNestedSlice(api.Object, notAdmitted, "status", "ingress")).To(Succeed())
	g.Expect(controllerutil.SetControllerReference(cr, api, scheme)).To(Succeed())
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, ui, api).WithStatusSubresource(cr).Build()
	r := &ApmeReconciler{Client: cl, Scheme: scheme, HasRouteAPI: true}
	g.Expect(r.patchStatus(ctx, cr, d, false, nil)).To(Succeed())
	got := &apmev1alpha1.Apme{}
	g.Expect(cl.Get(ctx, client.ObjectKeyFromObject(cr), got)).To(Succeed())
	g.Expect(got.Status.URL).To(BeEmpty())
	ready := statusCondition(got, "Ready")
	g.Expect(ready).NotTo(BeNil())
	g.Expect(ready.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(ready.Message).To(ContainSubstring("HostAlreadyClaimed"))
}
