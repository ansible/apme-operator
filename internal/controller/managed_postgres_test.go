package controller

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

type failingGetClient struct {
	client.Client
	failKind string
	err      error
}

func (c failingGetClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*corev1.Service); ok && c.failKind == "Service" {
		return c.err
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func managedPostgresTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme,
		appsv1.AddToScheme,
		networkingv1.AddToScheme,
		apmev1alpha1.AddToScheme,
	} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestManagedPostgresExistsPropagatesAPIError(t *testing.T) {
	scheme := managedPostgresTestScheme(t)
	apiErr := errors.New("apiserver unavailable")
	base := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &ApmeReconciler{
		Client: failingGetClient{Client: base, failKind: "Service", err: apiErr},
		Scheme: scheme,
	}
	cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default", UID: "uid-1"}}
	d := resolve.From(cr)
	leftover, err := r.managedPostgresExists(context.Background(), cr, d)
	if !errors.Is(err, apiErr) {
		t.Fatalf("error = %v, want wrapped %v", err, apiErr)
	}
	if leftover {
		t.Fatal("leftover must be false on API error")
	}
}

func TestManagedPostgresExistsChecksOwnedObjectsBeyondStatefulSet(t *testing.T) {
	scheme := managedPostgresTestScheme(t)
	cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default", UID: "uid-1"}}
	d := resolve.From(cr)

	unowned := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "apme-postgres", Namespace: "default"}}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(unowned).Build()
	r := &ApmeReconciler{Client: cl, Scheme: scheme}
	leftover, err := r.managedPostgresExists(context.Background(), cr, d)
	if err != nil {
		t.Fatal(err)
	}
	if leftover {
		t.Fatal("unowned same-name Service must not be reported as leftover managed Postgres")
	}

	owned := unowned.DeepCopy()
	if err := controllerutil.SetControllerReference(cr, owned, scheme); err != nil {
		t.Fatal(err)
	}
	cl = fake.NewClientBuilder().WithScheme(scheme).WithObjects(owned).Build()
	r = &ApmeReconciler{Client: cl, Scheme: scheme}
	leftover, err = r.managedPostgresExists(context.Background(), cr, d)
	if err != nil {
		t.Fatal(err)
	}
	if !leftover {
		t.Fatal("owned Postgres Service without StatefulSet must be reported as leftover")
	}
}
