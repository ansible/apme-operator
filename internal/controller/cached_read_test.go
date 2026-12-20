package controller

import (
	"context"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

// laggingClient simulates an eventually consistent informer cache: objects
// written through the client stay invisible to its Get until the cache catches
// up, while the uncached APIReader sees them immediately.
type laggingClient struct {
	client.Client
	stale map[string]bool
}

func newLaggingClient(c client.Client) *laggingClient {
	return &laggingClient{Client: c, stale: map[string]bool{}}
}

func cacheKey(obj client.Object, namespace, name string) string {
	return fmt.Sprintf("%T/%s/%s", obj, namespace, name)
}

func (l *laggingClient) markStale(obj client.Object) {
	l.stale[cacheKey(obj, obj.GetNamespace(), obj.GetName())] = true
}

func (l *laggingClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	err := l.Client.Create(ctx, obj, opts...)
	if err == nil {
		l.markStale(obj)
	}
	return err
}

func (l *laggingClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	err := l.Client.Update(ctx, obj, opts...)
	if err == nil {
		l.markStale(obj)
	}
	return err
}

func (l *laggingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	err := l.Client.Patch(ctx, obj, patch, opts...)
	if err == nil {
		l.markStale(obj)
	}
	return err
}

func (l *laggingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if l.stale[cacheKey(obj, key.Namespace, key.Name)] {
		return apierrors.NewNotFound(schema.GroupResource{Resource: "lagged-cache"}, key.Name)
	}
	return l.Client.Get(ctx, key, obj, opts...)
}

// alreadyExistsClient creates the object but reports AlreadyExists, simulating
// a racing writer between the reconciler's read and create.
type alreadyExistsClient struct {
	client.Client
	returnAlreadyExists bool
}

func (c *alreadyExistsClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if err := c.Client.Create(ctx, obj, opts...); err != nil {
		return err
	}
	if c.returnAlreadyExists {
		c.returnAlreadyExists = false
		return apierrors.NewAlreadyExists(schema.GroupResource{Resource: "secrets"}, obj.GetName())
	}
	return nil
}

type ensureSecretCase struct {
	name       string
	ensure     func(*ApmeReconciler, context.Context, *apmev1alpha1.Apme, resolve.Desired) error
	secretName func(resolve.Desired) string
	prepare    func(*apmev1alpha1.Apme)
}

func ensurePostgresTLSAdapter(r *ApmeReconciler, ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) error {
	_, err := r.ensurePostgresTLS(ctx, cr, d)
	return err
}

func ensurePostgresSecretAdapter(r *ApmeReconciler, ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) error {
	_, err := r.ensurePostgresSecret(ctx, cr, d)
	return err
}

func ensureSecretCases() []ensureSecretCase {
	return []ensureSecretCase{
		{
			name:       "proxy admin token",
			ensure:     (*ApmeReconciler).ensureProxyAdminToken,
			secretName: func(d resolve.Desired) string { return d.ProxyAdminTokenName },
		},
		{
			name:       "postgres secret",
			ensure:     ensurePostgresSecretAdapter,
			secretName: func(d resolve.Desired) string { return d.DatabaseSecretName },
		},
		{
			name:       "postgres TLS",
			ensure:     ensurePostgresTLSAdapter,
			secretName: func(d resolve.Desired) string { return d.PostgresTLSSecretName },
		},
		{
			name:       "abbenay token",
			ensure:     (*ApmeReconciler).ensureAbbenayToken,
			secretName: func(d resolve.Desired) string { return d.AbbenayTokenName },
			prepare: func(cr *apmev1alpha1.Apme) {
				cr.Spec.Abbenay.Enabled = true
			},
		},
	}
}

func newSecretTestState(t *testing.T, tc ensureSecretCase) (*ApmeReconciler, *apmev1alpha1.Apme, resolve.Desired, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := apmev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "test-ns", UID: "test-owner"},
	}
	if tc.prepare != nil {
		tc.prepare(cr)
	}
	backend := fake.NewClientBuilder().WithScheme(scheme).Build()
	return &ApmeReconciler{Client: newLaggingClient(backend), APIReader: backend, Scheme: scheme}, cr, resolve.From(cr), backend
}

func TestEnsureSecretsSeeCreatesThroughUncachedReader(t *testing.T) {
	ctx := context.Background()
	for _, tc := range ensureSecretCases() {
		t.Run(tc.name, func(t *testing.T) {
			r, cr, d, backend := newSecretTestState(t, tc)
			if err := tc.ensure(r, ctx, cr, d); err != nil {
				t.Fatalf("first ensure: %v", err)
			}
			if err := tc.ensure(r, ctx, cr, d); err != nil {
				t.Fatalf("second ensure with lagging cached read: %v", err)
			}
			got := &corev1.Secret{}
			key := types.NamespacedName{Name: tc.secretName(d), Namespace: cr.Namespace}
			if err := backend.Get(ctx, key, got); err != nil {
				t.Fatalf("secret %s missing: %v", key, err)
			}
		})
	}
}

func TestEnsureSecretsRecoverFromAlreadyExists(t *testing.T) {
	ctx := context.Background()
	for _, tc := range ensureSecretCases() {
		t.Run(tc.name, func(t *testing.T) {
			r, cr, d, _ := newSecretTestState(t, tc)
			race := &alreadyExistsClient{Client: r.Client, returnAlreadyExists: true}
			r.Client = race
			if err := tc.ensure(r, ctx, cr, d); err != nil {
				t.Fatalf("ensure after AlreadyExists: %v", err)
			}
			if race.returnAlreadyExists {
				t.Fatal("test did not trigger Create")
			}
			if err := tc.ensure(r, ctx, cr, d); err != nil {
				t.Fatalf("follow-up ensure: %v", err)
			}
		})
	}
}

// missGetReader returns NotFound for one key once, simulating a cached read
// that missed an object another actor created before this create attempt.
type missGetReader struct {
	client.Reader
	key    types.NamespacedName
	missed bool
}

func (m *missGetReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if !m.missed && key == m.key {
		m.missed = true
		return apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, key.Name)
	}
	return m.Reader.Get(ctx, key, obj, opts...)
}

func TestEnsureProxyAdminTokenRejectsForeignAlreadyExistsSecret(t *testing.T) {
	ctx := context.Background()
	tc := ensureSecretCases()[0]
	r, cr, d, backend := newSecretTestState(t, tc)
	key := types.NamespacedName{Name: d.ProxyAdminTokenName, Namespace: cr.Namespace}
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
		Data:       map[string][]byte{d.ProxyAdminTokenKey: []byte("foreign")},
	}
	if err := backend.Create(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	r.APIReader = &missGetReader{Reader: backend, key: key}
	if err := r.ensureProxyAdminToken(ctx, cr, d); err == nil {
		t.Fatal("expected foreign owned secret to fail validation")
	}
}
