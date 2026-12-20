package controller

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/manifests"
	"github.com/ansible/apme-operator/internal/resolve"
)

// routePermissionError is returned when Route apply fails with Forbidden while
// setting a custom host (typically missing routes/custom-host).
type routePermissionError struct {
	err error
}

func (e *routePermissionError) Error() string {
	return fmt.Sprintf(
		"missing permission to manage Route hosts; grant create on route.openshift.io/routes/custom-host to the operator ServiceAccount: %v",
		e.err,
	)
}

func (e *routePermissionError) Unwrap() error { return e.err }

func isRoutePermissionErr(err error) bool {
	var pe *routePermissionError
	return errors.As(err, &pe)
}

func newRoute() *unstructured.Unstructured {
	rt := &unstructured.Unstructured{}
	rt.SetAPIVersion("route.openshift.io/v1")
	rt.SetKind("Route")
	return rt
}

func (r *ApmeReconciler) ensureRoutes(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) error {
	if !r.hasRouteAPI() {
		return nil
	}

	wantUI := d.RouteEnabled && d.UI
	wantAPI := d.RouteEnabled

	if wantUI {
		if err := r.applyOrRecreateRoute(ctx, cr, manifests.UIRoute(d)); err != nil {
			return wrapRouteApplyErr(err, d.RouteHost)
		}
	} else if err := r.deleteOwnedRoute(ctx, cr, d.Name+"-ui", d.Namespace); err != nil {
		return err
	}

	if wantAPI {
		if err := r.applyOrRecreateRoute(ctx, cr, manifests.APIRoute(d)); err != nil {
			return wrapRouteApplyErr(err, d.RouteHost)
		}
	} else if err := r.deleteOwnedRoute(ctx, cr, d.Name+"-api", d.Namespace); err != nil {
		return err
	}

	return nil
}

func (r *ApmeReconciler) exposureRoutesAdmitted(ctx context.Context, d resolve.Desired) bool {
	for _, desired := range manifests.DesiredRoutes(d) {
		route := newRoute()
		if err := r.reader().Get(ctx, client.ObjectKeyFromObject(desired), route); err != nil || routeNeedsRecreate(route, desired) {
			return false
		}
		if !routeAdmitted(route, d.RouteHost) {
			return false
		}
	}
	return true
}

func routeAdmitted(route *unstructured.Unstructured, host string) bool {
	ingresses, _, _ := unstructured.NestedSlice(route.Object, "status", "ingress")
	for _, value := range ingresses {
		ingress, ok := value.(map[string]interface{})
		if !ok || ingress["host"] != host {
			continue
		}
		conditions, _, _ := unstructured.NestedSlice(ingress, "conditions")
		for _, value := range conditions {
			if condition, ok := value.(map[string]interface{}); ok && condition["type"] == "Admitted" && condition["status"] == "True" {
				return true
			}
		}
	}
	return false
}

func wrapRouteApplyErr(err error, customHost string) error {
	if err == nil {
		return nil
	}
	if !apierrors.IsForbidden(err) {
		return err
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "custom-host") || strings.Contains(msg, "set the host") || strings.Contains(msg, "host field") {
		return &routePermissionError{err: err}
	}
	return fmt.Errorf("forbidden managing OpenShift Route %q (check ClusterRole for route.openshift.io/routes): %w", customHost, err)
}

func (r *ApmeReconciler) applyOrRecreateRoute(ctx context.Context, owner *apmev1alpha1.Apme, desired *unstructured.Unstructured) error {
	existing := newRoute()
	err := r.reader().Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if err == nil {
		if !existing.GetDeletionTimestamp().IsZero() {
			// Wait for GC before recreating.
			return nil
		}
		if metav1.IsControlledBy(existing, owner) && routeNeedsRecreate(existing, desired) {
			return r.Delete(ctx, existing)
		}
		// When the CR omits host, preserve the live host in the apply payload so
		// SSA ForceOwnership does not clear an OpenShift-assigned hostname.
		desiredHost, _, _ := unstructured.NestedString(desired.Object, "spec", "host")
		if desiredHost == "" {
			if existingHost, found, _ := unstructured.NestedString(existing.Object, "spec", "host"); found && existingHost != "" {
				_ = unstructured.SetNestedField(desired.Object, existingHost, "spec", "host")
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	return r.apply(ctx, owner, desired)
}

func routeNeedsRecreate(existing, desired *unstructured.Unstructured) bool {
	existingPath, _, _ := unstructured.NestedString(existing.Object, "spec", "path")
	desiredPath, _, _ := unstructured.NestedString(desired.Object, "spec", "path")
	if existingPath != desiredPath {
		return true
	}

	desiredIntent, _, _ := unstructured.NestedString(desired.Object, "metadata", "annotations", manifests.RouteDesiredHostAnnotation)
	existingIntent, hasIntent, _ := unstructured.NestedString(existing.Object, "metadata", "annotations", manifests.RouteDesiredHostAnnotation)
	if hasIntent {
		return existingIntent != desiredIntent
	}

	// Legacy Routes without the annotation: recreate only when a custom host is
	// desired and differs from the live spec.host. Clearing host on legacy
	// Routes (no annotation yet) needs a one-time delete or waits until the
	// annotation is stamped by a subsequent apply.
	desiredHost, _, _ := unstructured.NestedString(desired.Object, "spec", "host")
	if desiredHost == "" {
		return false
	}
	existingHost, _, _ := unstructured.NestedString(existing.Object, "spec", "host")
	return existingHost != desiredHost
}

func (r *ApmeReconciler) deleteOwnedRoute(ctx context.Context, owner *apmev1alpha1.Apme, name, namespace string) error {
	rt := newRoute()
	err := r.reader().Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, rt)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !metav1.IsControlledBy(rt, owner) {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, rt))
}

// routeAdmissionMessage explains why the desired Routes are not yet admitted,
// including OpenShift router Admitted condition reason/message when available.
func (r *ApmeReconciler) routeAdmissionMessage(ctx context.Context, d resolve.Desired) string {
	for _, item := range manifests.DesiredRoutes(d) {
		name := item.GetName()
		route := newRoute()
		if err := r.reader().Get(ctx, client.ObjectKey{Name: name, Namespace: d.Namespace}, route); err != nil {
			if apierrors.IsNotFound(err) {
				return fmt.Sprintf("Route %q not found yet", name)
			}
			return fmt.Sprintf("unable to read Route %q: %v", name, err)
		}
		if !route.GetDeletionTimestamp().IsZero() {
			return fmt.Sprintf("Route %q is being deleted", name)
		}
		if routeNeedsRecreate(route, item) {
			return fmt.Sprintf("Route %q is being recreated for updated exposure settings", name)
		}
		if routeAdmitted(route, d.RouteHost) {
			continue
		}
		ingresses, _, _ := unstructured.NestedSlice(route.Object, "status", "ingress")
		if len(ingresses) == 0 {
			return fmt.Sprintf("Route %q is not yet admitted by the OpenShift router", name)
		}
		for _, value := range ingresses {
			ingress, ok := value.(map[string]interface{})
			if !ok {
				continue
			}
			conditions, _, _ := unstructured.NestedSlice(ingress, "conditions")
			for _, cv := range conditions {
				condition, ok := cv.(map[string]interface{})
				if !ok || condition["type"] != "Admitted" || condition["status"] == "True" {
					continue
				}
				reason, _ := condition["reason"].(string)
				message, _ := condition["message"].(string)
				detail := strings.TrimSpace(strings.Join([]string{reason, message}, ": "))
				if detail == "" {
					detail = "Admitted condition is not True"
				}
				return fmt.Sprintf("Route %q was not admitted: %s", name, detail)
			}
		}
		return fmt.Sprintf("Route %q has not been admitted by the OpenShift router", name)
	}
	return ""
}

// loadRouteTLS validates the user-provided Route TLS Secret and copies its PEM
// material into the desired state. The Secret is read-only from the operator's
// perspective (never adopted or deleted); Route SSA picks up content changes.
func (r *ApmeReconciler) loadRouteTLS(ctx context.Context, d *resolve.Desired) error {
	sec, err := r.getSecret(ctx, d.Namespace, d.RouteTLSSecretName)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("route TLS secret %q not found in namespace %q", d.RouteTLSSecretName, d.Namespace)
		}
		return fmt.Errorf("load route TLS secret %q: %w", d.RouteTLSSecretName, err)
	}
	if !sec.DeletionTimestamp.IsZero() {
		return fmt.Errorf("route TLS secret %q is being deleted", d.RouteTLSSecretName)
	}
	cert, err := requireSecretKey(sec, "tls.crt")
	if err != nil {
		return fmt.Errorf("route TLS secret: %w", err)
	}
	key, err := requireSecretKey(sec, "tls.key")
	if err != nil {
		return fmt.Errorf("route TLS secret: %w", err)
	}
	if _, err := tls.X509KeyPair(cert, key); err != nil {
		return fmt.Errorf("route TLS secret %q tls.crt/tls.key are not a valid PEM certificate/key pair: %v", d.RouteTLSSecretName, err)
	}
	var ca []byte
	if value, ok := secretKeyValue(sec, "ca.crt"); ok {
		if !x509.NewCertPool().AppendCertsFromPEM(value) {
			return fmt.Errorf("route TLS secret %q key \"ca.crt\" must contain PEM certificate(s)", d.RouteTLSSecretName)
		}
		ca = value
	} else if raw, exists := sec.Data["ca.crt"]; exists && len(raw) == 0 {
		return fmt.Errorf("route TLS secret %q key \"ca.crt\" must contain PEM certificate(s)", d.RouteTLSSecretName)
	}
	if d.RouteTermination != "" && d.RouteTermination != "edge" {
		return fmt.Errorf("route TLS secret is only supported with edge termination, got %q", d.RouteTermination)
	}
	d.RouteTLSCertificate = string(cert)
	d.RouteTLSKey = string(key)
	d.RouteTLSCA = string(ca)
	return nil
}
