/*
Copyright 2026 Ansible.
*/

package controller

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/manifests"
	"github.com/ansible/apme-operator/internal/manifests/postgres"
	"github.com/ansible/apme-operator/internal/resolve"
)

const (
	condReady         = "Ready"
	condProgressing   = "Progressing"
	condDegraded      = "Degraded"
	condDatabaseReady = "DatabaseReady"
	requeueStatus     = 20 * time.Second
	reasonWorkload    = "WorkloadError"
	reasonImagePull   = "ImagePullError"
	reasonDatabase    = "DatabaseError"
)

// errRetainedPostgresState marks missing managed Postgres credentials while
// retained StatefulSet/PVC state still exists. Reconcile reports it as a
// degraded error and requeues promptly instead of using exponential backoff.
var errRetainedPostgresState = errors.New("managed Postgres credentials secret missing with retained state")

// errRouteAPINotAvailable marks spec.exposure.route.enabled on a cluster that
// does not serve the OpenShift Route API.
var errRouteAPINotAvailable = errors.New("OpenShift Route API is not available")

// errRouteHostNotAllowed marks a managed Route host that is outside the
// operator-configured allowed host suffixes.
var errRouteHostNotAllowed = errors.New("route host is not allowed by operator configuration")

// ApmeReconciler reconciles an Apme object.
type ApmeReconciler struct {
	client.Client
	// APIReader is the uncached reader for reads that must observe writes
	// immediately (Pods, PVCs, Secrets, and objects applied during reconcile).
	APIReader   client.Reader
	Scheme      *runtime.Scheme
	HasRouteAPI bool
	// OpenShift leaves SCC-managed pod security context defaults unset.
	OpenShift bool
	// AllowedRouteHostSuffixes optionally restricts managed Route hosts to the
	// configured DNS suffixes. Empty preserves backwards-compatible behavior.
	AllowedRouteHostSuffixes []string
}

// reader returns the uncached API reader when available, falling back to the
// manager client for tests and minimal setups. Reads that follow a create or
// update in the same reconcile must not go through the eventually consistent
// cache, which can return NotFound or a stale object until it observes the write.
func (r *ApmeReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// +kubebuilder:rbac:groups=apme.ansible.com,resources=apmes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apme.ansible.com,resources=apmes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=apme.ansible.com,resources=apmes/finalizers,verbs=update
// +kubebuilder:rbac:groups=core,resources=serviceaccounts;services;configmaps;secrets;persistentvolumeclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,resources=events,verbs=get;list
// +kubebuilder:rbac:groups=apps,resources=deployments;statefulsets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies;ingresses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes/custom-host,verbs=create

// nolint:gocyclo
func (r *ApmeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	cr := &apmev1alpha1.Apme{}
	if err := r.Get(ctx, req.NamespacedName, cr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	d := resolve.FromWithOptions(cr, resolve.Options{OpenShift: r.OpenShift})
	if err := resolve.ValidateName(d.Name); err != nil {
		return r.fail(ctx, cr, d, err)
	}
	if err := resolve.ValidateStorageSizes(d); err != nil {
		return r.fail(ctx, cr, d, err)
	}
	if d.DatabaseMode == apmev1alpha1.DatabaseManaged && d.ExternalDBCAConfigMap != "" {
		return r.fail(ctx, cr, d, fmt.Errorf("spec.database.caBundleConfigMapRef is only supported with an external database (spec.database.connectionSecretRef.name)"))
	}
	if d.UI && d.UIBaseURL == "" {
		return r.fail(ctx, cr, d, fmt.Errorf("spec.exposure.uiBaseURL is required when components.ui is enabled; set the browser-facing origin, or disable the UI with components.ui: false"))
	}
	if !d.UI && d.APIBaseURL == "" && (d.RouteEnabled || d.IngressEnabled) {
		return r.fail(ctx, cr, d, fmt.Errorf("spec.exposure.apiBaseURL is required when components.ui is false and Route or Ingress exposure is enabled"))
	}
	if d.RouteEnabled && !r.hasRouteAPI() {
		return r.fail(ctx, cr, d, fmt.Errorf("%w: spec.exposure.route.enabled is true but route.openshift.io/v1 is not served by this cluster; use spec.exposure.ingress.enabled for vanilla Kubernetes or set spec.exposure.route.enabled: false", errRouteAPINotAvailable))
	}
	if err := resolve.ValidateRouteHostSuffixes(r.AllowedRouteHostSuffixes); err != nil {
		return r.fail(ctx, cr, d, err)
	}
	if err := d.ResolveExposure(); err != nil {
		d.UIBaseURL = ""
		d.APIBaseURL = ""
		return r.fail(ctx, cr, d, err)
	}
	origin := d.ExposureBaseURL()
	if d.RouteEnabled && d.RouteHost != "" && !resolve.RouteHostAllowed(d.RouteHost, r.AllowedRouteHostSuffixes) {
		field := "spec.exposure.uiBaseURL"
		if !d.UI {
			field = "spec.exposure.apiBaseURL"
		}
		allowed := strings.Join(r.AllowedRouteHostSuffixes, ", ")
		d.UIBaseURL = ""
		d.APIBaseURL = ""
		return r.fail(ctx, cr, d, fmt.Errorf("%w: %s host %q is not under an allowed Route host suffix (allowed: %s; configure via %s or --allowed-route-host-suffixes)", errRouteHostNotAllowed, field, d.RouteHost, allowed, resolve.APMEAllowedRouteHostSuffixesEnv))
	}
	if d.RouteEnabled && r.hasRouteAPI() &&
		(d.RouteHost == "" || !strings.HasPrefix(origin, "https://")) {
		field := "spec.exposure.uiBaseURL"
		label := "a UI Route"
		if !d.UI {
			field = "spec.exposure.apiBaseURL"
			label = "an API Route"
		}
		d.UIBaseURL = ""
		d.APIBaseURL = ""
		return r.fail(ctx, cr, d, fmt.Errorf("%s requires an HTTPS %s and a DNS hostname for the Route", label, field))
	}
	if d.RouteEnabled && d.RouteTLSSecretName != "" {
		if err := r.loadRouteTLS(ctx, &d); err != nil {
			return r.fail(ctx, cr, d, err)
		}
	}
	if err := resolve.ValidateImages(d.Registry, d.PostgresImage, d.AbbenayImage, d.Plugins); err != nil {
		return r.fail(ctx, cr, d, err)
	}
	if err := r.checkGitFetchClaim(ctx, d); err != nil {
		if statusErr := r.patchStatus(ctx, cr, d, false, err); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
		// A standalone PVC does not trigger the owned-resource watch.
		return ctrl.Result{RequeueAfter: requeueStatus}, nil
	}
	leftoverPG, err := r.ensureAll(ctx, cr, d)
	if err != nil {
		if errors.Is(err, errRetainedPostgresState) {
			if statusErr := r.patchStatus(ctx, cr, d, false, err); statusErr != nil {
				return ctrl.Result{}, statusErr
			}
			return ctrl.Result{RequeueAfter: requeueStatus}, nil
		}
		return r.fail(ctx, cr, d, err)
	}

	if err := r.patchStatus(ctx, cr, d, leftoverPG, nil); err != nil {
		log.Error(err, "unable to patch status")
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeueStatus}, nil
}

func (r *ApmeReconciler) checkGitFetchClaim(ctx context.Context, d resolve.Desired) error {
	if d.GitFetchClaimName == "" {
		return nil
	}
	key := types.NamespacedName{Name: d.GitFetchClaimName, Namespace: d.Namespace}
	claim := &corev1.PersistentVolumeClaim{}
	if err := r.reader().Get(ctx, key, claim); err != nil {
		return fmt.Errorf("load PVC %s for spec.storage.gitFetchClaimName: %w", key, err)
	}
	if !claim.DeletionTimestamp.IsZero() {
		return fmt.Errorf("PVC %s for spec.storage.gitFetchClaimName is being deleted", key)
	}
	if claim.Status.Phase == corev1.ClaimLost {
		return fmt.Errorf("PVC %s for spec.storage.gitFetchClaimName has lost its backing volume", key)
	}
	if claim.Spec.VolumeMode != nil && *claim.Spec.VolumeMode != corev1.PersistentVolumeFilesystem {
		return fmt.Errorf("PVC %s for spec.storage.gitFetchClaimName must use Filesystem volume mode", key)
	}
	return nil
}

func (r *ApmeReconciler) ensureAll(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) (bool, error) {
	if err := r.applyCore(ctx, cr, d); err != nil {
		return false, err
	}
	if err := r.cleanupDisabledNetworkPolicies(ctx, cr, d); err != nil {
		return false, err
	}
	tlsHash, leftover, err := r.ensureDatabase(ctx, cr, d)
	if err != nil {
		return leftover, err
	}
	if err := r.ensureAbbenay(ctx, cr, d); err != nil {
		return leftover, err
	}
	if err := r.ensureProxyAdminToken(ctx, cr, d); err != nil {
		return leftover, err
	}
	return leftover, r.applyWorkload(ctx, cr, d, tlsHash)
}

func (r *ApmeReconciler) applyCore(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) error {
	if err := r.apply(ctx, cr, manifests.ServiceAccount(d)); err != nil {
		return err
	}
	if err := r.applyPVC(ctx, cr, manifests.SessionsPVC(d)); err != nil {
		return err
	}
	return r.applyPVC(ctx, cr, manifests.ProxyCachePVC(d))
}

func (r *ApmeReconciler) ensureDatabase(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) (string, bool, error) {
	if d.DatabaseMode != apmev1alpha1.DatabaseManaged {
		if _, err := r.externalDatabaseURL(ctx, d); err != nil {
			return "", false, fmt.Errorf("external database: %w", err)
		}
		leftover, err := r.managedPostgresExists(ctx, cr, d)
		return "", leftover, err
	}
	tlsHash, err := r.ensurePostgresTLS(ctx, cr, d)
	if err != nil {
		return "", false, err
	}
	if err := r.cleanupGeneratedPostgresTLS(ctx, cr, d); err != nil {
		return "", false, err
	}
	credHash, err := r.ensurePostgresSecret(ctx, cr, d)
	if err != nil {
		return "", false, err
	}
	if err := r.apply(ctx, cr, postgres.SSLConfigMap(d)); err != nil {
		return "", false, err
	}
	sts := postgres.StatefulSet(d, tlsHash)
	if credHash != "" {
		if sts.Annotations == nil {
			sts.Annotations = map[string]string{}
		}
		sts.Annotations[postgres.CredentialsHashAnnotation] = credHash
	}
	if err := r.applyStatefulSetStorage(ctx, cr, sts); err != nil {
		return "", false, err
	}
	if err := r.apply(ctx, cr, manifests.PostgresService(d)); err != nil {
		return "", false, err
	}
	if d.NetworkPolicy {
		if err := r.apply(ctx, cr, manifests.PostgresNetworkPolicy(d)); err != nil {
			return "", false, err
		}
	}
	return tlsHash, false, nil
}

func (r *ApmeReconciler) cleanupGeneratedPostgresTLS(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) error {
	if d.GeneratePostgresTLS {
		return nil
	}
	generated := d.Name + "-postgres-tls"
	if d.PostgresTLSSecretName == generated {
		return nil
	}
	return r.deleteOwned(ctx, owner, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: generated, Namespace: d.Namespace}})
}

func (r *ApmeReconciler) ensureAbbenay(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) error {
	defaultToken := d.Name + "-abbenay"
	defaultConfig := d.Name + "-abbenay-config"
	if !d.Abbenay {
		if err := r.deleteOwned(ctx, cr, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: defaultToken, Namespace: d.Namespace}}); err != nil {
			return err
		}
		return r.deleteOwned(ctx, cr, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: defaultConfig, Namespace: d.Namespace}})
	}
	if d.GenerateAbbenayToken {
		if err := r.ensureAbbenayToken(ctx, cr, d); err != nil {
			return err
		}
	} else {
		if _, err := r.requiredSecretContent(ctx, d.Namespace, d.AbbenayTokenName, d.AbbenayTokenKey); err != nil {
			return fmt.Errorf("abbenay token: %w", err)
		}
		if d.AbbenayTokenName != defaultToken {
			if err := r.deleteOwned(ctx, cr, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: defaultToken, Namespace: d.Namespace}}); err != nil {
				return err
			}
		}
	}
	if d.AbbenayConfigMap == "" {
		if err := r.apply(ctx, cr, manifests.DefaultAbbenayConfigMap(d)); err != nil {
			return err
		}
	} else if d.AbbenayConfigMap != defaultConfig {
		if err := r.deleteOwned(ctx, cr, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: defaultConfig, Namespace: d.Namespace}}); err != nil {
			return err
		}
	}
	if d.AbbenayPersist {
		return r.applyPVC(ctx, cr, manifests.AbbenayPVC(d))
	}
	return nil
}

func (r *ApmeReconciler) cleanupDisabledNetworkPolicies(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) error {
	if d.NetworkPolicy {
		return nil
	}
	for _, name := range []string{d.Name + "-engine", d.Name + "-postgres"} {
		if err := r.deleteOwned(ctx, owner, &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: d.Namespace}}); err != nil {
			return err
		}
	}
	return nil
}

func (r *ApmeReconciler) deleteOwned(ctx context.Context, owner *apmev1alpha1.Apme, obj client.Object) error {
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(obj, owner) {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, obj))
}

func (r *ApmeReconciler) applyWorkload(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired, tlsHash string) error {
	// Remove disabled exposure before rolling the UI.
	if !d.IngressEnabled {
		if err := r.deleteOwnedIngress(ctx, cr, d); err != nil {
			return err
		}
	}
	if !d.UI {
		if err := r.deleteOwned(ctx, cr, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: d.Name + "-ui", Namespace: d.Namespace}}); err != nil {
			return err
		}
	}
	var dbURL []byte
	var err error
	if d.DatabaseMode == apmev1alpha1.DatabaseExternal {
		raw, err := r.externalDatabaseURL(ctx, d)
		if err != nil {
			return fmt.Errorf("external database: %w", err)
		}
		dbURL = []byte(raw)
	} else {
		dbURL, err = r.requiredSecretContent(ctx, d.Namespace, d.DatabaseSecretName, d.DatabaseSecretKey)
		if err != nil {
			return fmt.Errorf("database connection: %w", err)
		}
	}
	proxyToken, err := r.requiredSecretContent(ctx, d.Namespace, d.ProxyAdminTokenName, d.ProxyAdminTokenKey)
	if err != nil {
		return fmt.Errorf("proxy admin token: %w", err)
	}
	var abbenayTokenHash string
	if d.Abbenay {
		token, err := r.requiredSecretContent(ctx, d.Namespace, d.AbbenayTokenName, d.AbbenayTokenKey)
		if err != nil {
			return fmt.Errorf("abbenay token: %w", err)
		}
		abbenayTokenHash = manifests.ContentHash(token)
	}
	caBundle := ""
	if d.GalaxyCAConfigMap != "" {
		var err error
		caBundle, err = r.loadCABundle(ctx, d.Namespace, d.GalaxyCAConfigMap, d.GalaxyCAKey, "galaxy proxy CA")
		if err != nil {
			return err
		}
	}
	dbCABundle := ""
	if d.ExternalDBCAConfigMap != "" {
		var err error
		dbCABundle, err = r.loadCABundle(ctx, d.Namespace, d.ExternalDBCAConfigMap, d.ExternalDBCAKey, "external Postgres CA")
		if err != nil {
			return err
		}
	}
	sumParts := []string{
		d.DatabaseSecretName, d.DatabaseSecretKey, manifests.ContentHash(dbURL),
		d.PostgresTLSSecretName, tlsHash,
		d.AbbenayTokenName, d.AbbenayTokenKey, abbenayTokenHash,
		d.ProxyAdminTokenName, d.ProxyAdminTokenKey, manifests.ContentHash(proxyToken),
		d.Version, caBundle,
	}
	if d.ExternalDBCAConfigMap != "" {
		sumParts = append(sumParts, d.ExternalDBCAConfigMap, d.ExternalDBCAKey, dbCABundle)
	}
	sum := manifests.Checksum(sumParts...)
	objs := []client.Object{
		manifests.Deployment(d, sum),
		manifests.EngineService(d),
		manifests.GatewayService(d),
	}
	if d.UI {
		objs = append(objs, manifests.UIService(d))
	}
	if d.IngressEnabled {
		objs = append(objs, manifests.Ingress(d))
	}
	if d.NetworkPolicy {
		objs = append(objs, manifests.APMENetworkPolicy(d))
	}
	for _, obj := range objs {
		if err := r.apply(ctx, cr, obj); err != nil {
			return err
		}
	}
	return r.ensureRoutes(ctx, cr, d)
}

func (r *ApmeReconciler) deleteOwnedIngress(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) error {
	ingress := &networkingv1.Ingress{}
	if err := r.reader().Get(ctx, types.NamespacedName{Name: d.Name, Namespace: d.Namespace}, ingress); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(ingress, cr) {
		return nil
	}
	if err := r.Delete(ctx, ingress); err != nil {
		return client.IgnoreNotFound(err)
	}
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(ingress), ingress); err != nil {
		return client.IgnoreNotFound(err)
	}
	return fmt.Errorf("waiting for the disabled Ingress %q to be deleted before starting the UI", ingress.Name)
}

func (r *ApmeReconciler) fail(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired, err error) (ctrl.Result, error) {
	_ = r.patchStatus(ctx, cr, d, false, err)
	return ctrl.Result{}, err
}

// applyPatch is server-side apply without using the deprecated client.Apply
// patch constant (SA1019 in controller-runtime >=0.23). Prefer this over
// ApplyConfigurationFromUnstructured for typed objects: converting API
// structs to unstructured cannot distinguish unset fields from explicit zeros.
type applyPatch struct{}

func (applyPatch) Type() types.PatchType { return types.ApplyPatchType }

func (applyPatch) Data(obj client.Object) ([]byte, error) {
	return json.Marshal(obj)
}

func (r *ApmeReconciler) apply(ctx context.Context, owner *apmev1alpha1.Apme, obj client.Object) error {
	if err := controllerutil.SetControllerReference(owner, obj, r.Scheme); err != nil {
		return err
	}
	return r.Patch(ctx, obj, applyPatch{}, client.ForceOwnership, client.FieldOwner(apmev1alpha1.FieldManager))
}

func (r *ApmeReconciler) getSecret(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
	sec := &corev1.Secret{}
	if err := r.reader().Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, sec); err != nil {
		return nil, err
	}
	return sec, nil
}

func secretKeyValue(sec *corev1.Secret, key string) ([]byte, bool) {
	if sec == nil || key == "" {
		return nil, false
	}
	if v, ok := sec.Data[key]; ok && len(v) > 0 {
		return v, true
	}
	if s := sec.StringData[key]; s != "" {
		return []byte(s), true
	}
	return nil, false
}

func requireSecretKey(sec *corev1.Secret, key string) ([]byte, error) {
	value, ok := secretKeyValue(sec, key)
	if !ok {
		return nil, fmt.Errorf("secret %q must contain a non-empty %q", sec.Name, key)
	}
	return value, nil
}

func (r *ApmeReconciler) requiredSecretContent(ctx context.Context, namespace, name, key string) ([]byte, error) {
	sec, err := r.getSecret(ctx, namespace, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("secret %q not found", name)
		}
		return nil, fmt.Errorf("load secret %q: %w", name, err)
	}
	return requireSecretKey(sec, key)
}

func (r *ApmeReconciler) loadCABundle(ctx context.Context, namespace, name, key, label string) (string, error) {
	cm := &corev1.ConfigMap{}
	if err := r.reader().Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, cm); err != nil {
		return "", fmt.Errorf("load %s ConfigMap %q: %w", label, name, err)
	}
	bundle := cm.Data[key]
	if strings.TrimSpace(bundle) == "" {
		if v, ok := cm.BinaryData[key]; ok && len(v) > 0 {
			bundle = string(v)
		}
	}
	if strings.TrimSpace(bundle) == "" {
		return "", fmt.Errorf("%s ConfigMap %q must contain nonempty key %q", label, name, key)
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(bundle)) {
		return "", fmt.Errorf("%s ConfigMap %q key %q must contain PEM certificates", label, name, key)
	}
	return bundle, nil
}

var managedPostgresSecretKeys = []string{"username", "password", "database", "database-url"}

func validateManagedPostgresSecret(sec *corev1.Secret) error {
	for _, key := range managedPostgresSecretKeys {
		if _, err := requireSecretKey(sec, key); err != nil {
			return err
		}
	}
	return nil
}

func validateExistingPostgresSecret(owner *apmev1alpha1.Apme, d resolve.Desired, sec *corev1.Secret) error {
	if !metav1.IsControlledBy(sec, owner) {
		return fmt.Errorf("postgres secret %q must be controlled by this Apme instance", d.DatabaseSecretName)
	}
	return validateManagedPostgresSecret(sec)
}

func validateExistingAbbenayTokenSecret(owner *apmev1alpha1.Apme, d resolve.Desired, sec *corev1.Secret) error {
	if !metav1.IsControlledBy(sec, owner) {
		return fmt.Errorf("abbenay token secret %q must be controlled by this Apme instance", d.AbbenayTokenName)
	}
	_, err := requireSecretKey(sec, d.AbbenayTokenKey)
	return err
}

func (r *ApmeReconciler) ensurePostgresSecret(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) (string, error) {
	key := types.NamespacedName{Name: d.DatabaseSecretName, Namespace: d.Namespace}
	existing := &corev1.Secret{}
	err := r.reader().Get(ctx, key, existing)
	if err == nil {
		if err := validateExistingPostgresSecret(owner, d, existing); err != nil {
			return "", err
		}
		return r.reconcileManagedPostgresSecret(ctx, d, existing)
	}
	if !apierrors.IsNotFound(err) {
		return "", err
	}
	retained, err := r.retainedManagedPostgresState(ctx, d)
	if err != nil {
		return "", err
	}
	if retained != "" {
		return "", fmt.Errorf("%w: postgres credentials secret %q is missing but managed Postgres state still exists (%s); refusing to generate a new password that would not match the retained database. Restore the existing Secret or delete the retained Postgres StatefulSet/PVC before retrying", errRetainedPostgresState, d.DatabaseSecretName, retained)
	}
	sec, err := postgres.NewSecret(d)
	if err != nil {
		return "", err
	}
	if err := controllerutil.SetControllerReference(owner, sec, r.Scheme); err != nil {
		return "", err
	}
	if err := r.Create(ctx, sec); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return "", err
		}
		if err := r.reader().Get(ctx, key, existing); err != nil {
			return "", err
		}
		if err := validateExistingPostgresSecret(owner, d, existing); err != nil {
			return "", err
		}
		return r.reconcileManagedPostgresSecret(ctx, d, existing)
	}
	hash := sec.Annotations[postgres.CredentialsHashAnnotation]
	if hash == "" {
		hash, err = postgres.CredentialsHash(sec)
		if err != nil {
			return "", err
		}
	}
	return hash, nil
}

func (r *ApmeReconciler) retainedManagedPostgresState(ctx context.Context, d resolve.Desired) (string, error) {
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	sts := &appsv1.StatefulSet{}
	stsName := d.Name + "-postgres"
	if err := reader.Get(ctx, types.NamespacedName{Name: stsName, Namespace: d.Namespace}, sts); err == nil {
		return fmt.Sprintf("StatefulSet %q", stsName), nil
	} else if !apierrors.IsNotFound(err) {
		return "", err
	}
	pvcName := postgres.DataPVCName(d)
	pvc := &corev1.PersistentVolumeClaim{}
	if err := reader.Get(ctx, types.NamespacedName{Name: pvcName, Namespace: d.Namespace}, pvc); err == nil {
		return fmt.Sprintf("retained PVC %q", pvcName), nil
	} else if !apierrors.IsNotFound(err) {
		return "", err
	}
	return "", nil
}

func (r *ApmeReconciler) reconcileManagedPostgresSecret(ctx context.Context, d resolve.Desired, sec *corev1.Secret) (string, error) {
	raw, err := requireSecretKey(sec, "database-url")
	if err != nil {
		return "", err
	}
	updated, updateErr := postgres.WithVerifyFullTLS(string(raw))
	username, _ := secretKeyValue(sec, "username")
	password, _ := secretKeyValue(sec, "password")
	database, _ := secretKeyValue(sec, "database")
	hash, hashErr := postgres.CredentialsHashValues(string(username), string(password), string(database), updated)
	if updateErr != nil || hashErr != nil {
		retained, retainedErr := r.retainedManagedPostgresState(ctx, d)
		if retainedErr != nil {
			return "", retainedErr
		}
		if retained == "" {
			return r.replaceManagedPostgresSecret(ctx, d, sec)
		}
		if updateErr != nil {
			return "", fmt.Errorf("update postgres database URL in secret %q: %w", sec.Name, updateErr)
		}
		return "", fmt.Errorf("managed postgres secret %q: %w", sec.Name, hashErr)
	}
	storedHash := ""
	if sec.Annotations != nil {
		storedHash = sec.Annotations[postgres.CredentialsHashAnnotation]
	}
	stsHash := ""
	sts := &appsv1.StatefulSet{}
	if err := r.reader().Get(ctx, types.NamespacedName{Name: d.Name + "-postgres", Namespace: d.Namespace}, sts); err == nil {
		if sts.Annotations != nil {
			stsHash = sts.Annotations[postgres.CredentialsHashAnnotation]
		}
	} else if !apierrors.IsNotFound(err) {
		return "", err
	}
	if (storedHash != "" && storedHash != hash) || (stsHash != "" && stsHash != hash) {
		retained, err := r.retainedManagedPostgresState(ctx, d)
		if err != nil {
			return "", err
		}
		if retained != "" {
			return "", fmt.Errorf("managed Postgres credentials secret %q was modified; username, password, database, and database-url are operator-owned and immutable to avoid breaking Gateway/Postgres authentication. Restore the original values, or delete the managed Postgres StatefulSet and retained data PVC to recreate the database", sec.Name)
		}
		// No retained managed Postgres state remains: regenerate fresh credentials
		// so the documented delete-StatefulSet/PVC recovery path is not deadlocked
		// by the stale Secret.
		return r.replaceManagedPostgresSecret(ctx, d, sec)
	}
	changed := false
	if updated != string(raw) {
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		sec.Data["database-url"] = []byte(updated)
		delete(sec.StringData, "database-url")
		changed = true
	}
	if storedHash == "" {
		if sec.Annotations == nil {
			sec.Annotations = map[string]string{}
		}
		sec.Annotations[postgres.CredentialsHashAnnotation] = hash
		changed = true
	}
	if changed {
		if err := r.Update(ctx, sec); err != nil {
			return "", err
		}
	}
	return hash, nil
}

func (r *ApmeReconciler) replaceManagedPostgresSecret(ctx context.Context, d resolve.Desired, sec *corev1.Secret) (string, error) {
	fresh, err := postgres.NewSecret(d)
	if err != nil {
		return "", err
	}
	freshHash := fresh.Annotations[postgres.CredentialsHashAnnotation]
	data := make(map[string][]byte, len(fresh.Data)+len(fresh.StringData))
	for key, value := range fresh.Data {
		data[key] = append([]byte(nil), value...)
	}
	for key, value := range fresh.StringData {
		data[key] = []byte(value)
	}
	sec.StringData = nil
	sec.Data = data
	if sec.Annotations == nil {
		sec.Annotations = map[string]string{}
	}
	sec.Annotations[postgres.CredentialsHashAnnotation] = freshHash
	if err := r.Update(ctx, sec); err != nil {
		return "", err
	}
	return freshHash, nil
}

func (r *ApmeReconciler) externalDatabaseURL(ctx context.Context, d resolve.Desired) (string, error) {
	sec, err := r.getSecret(ctx, d.Namespace, d.DatabaseSecretName)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return "", fmt.Errorf("secret %q not found", d.DatabaseSecretName)
		}
		return "", fmt.Errorf("load secret %q: %w", d.DatabaseSecretName, err)
	}
	if !sec.DeletionTimestamp.IsZero() {
		return "", fmt.Errorf("external database secret %q is being deleted", d.DatabaseSecretName)
	}
	value, err := requireSecretKey(sec, d.DatabaseSecretKey)
	if err != nil {
		return "", err
	}
	raw := string(value)
	if err := resolve.ValidateExternalDatabaseURL(raw); err != nil {
		return "", fmt.Errorf("external database secret %q key %q %w", d.DatabaseSecretName, d.DatabaseSecretKey, err)
	}
	return raw, nil
}

func (r *ApmeReconciler) ensurePostgresTLS(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) (string, error) {
	key := types.NamespacedName{Name: d.PostgresTLSSecretName, Namespace: d.Namespace}
	existing := &corev1.Secret{}
	err := r.reader().Get(ctx, key, existing)
	if err == nil {
		return r.reconcileExistingPostgresTLS(ctx, owner, d, existing)
	}
	if !apierrors.IsNotFound(err) {
		return "", err
	}
	if !d.GeneratePostgresTLS {
		return "", fmt.Errorf("postgres TLS secret %q not found", d.PostgresTLSSecretName)
	}
	sec, err := postgres.NewTLSSecret(d)
	if err != nil {
		return "", err
	}
	if err := controllerutil.SetControllerReference(owner, sec, r.Scheme); err != nil {
		return "", err
	}
	if err := r.Create(ctx, sec); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return "", err
		}
		if err := r.reader().Get(ctx, key, existing); err != nil {
			return "", err
		}
		return r.reconcileExistingPostgresTLS(ctx, owner, d, existing)
	}
	return postgres.TLSMaterialHash(sec), nil
}

func (r *ApmeReconciler) reconcileExistingPostgresTLS(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired, existing *corev1.Secret) (string, error) {
	if !d.GeneratePostgresTLS {
		if _, err := postgres.ValidateTLSSecret(d, existing); err != nil {
			return "", err
		}
		return postgres.TLSMaterialHash(existing), nil
	}
	if !metav1.IsControlledBy(existing, owner) {
		return "", fmt.Errorf("postgres TLS secret %q must be controlled by this Apme instance; refusing to modify or replace a Secret that is not controlled by this Apme instance. Delete the conflicting Secret or set spec.database.postgres.tls.secretName to use your own TLS Secret", d.PostgresTLSSecretName)
	}
	info, validateErr := postgres.ValidateTLSSecret(d, existing)
	if validateErr != nil {
		// Generated material that is invalid for any reason (expired, corrupt,
		// wrong SANs, key mismatch, invalid CA) is replaced with a fresh pair
		// rather than leaving reconcile permanently degraded.
		return r.replaceGeneratedPostgresTLS(ctx, owner, d, existing)
	}
	if info.RenewalDue(time.Now()) {
		return r.replaceGeneratedPostgresTLS(ctx, owner, d, existing)
	}
	allowed := map[string]bool{"tls.crt": true, "tls.key": true, "ca.crt": true}
	cleaned := false
	for key := range existing.Data {
		if !allowed[key] {
			delete(existing.Data, key)
			cleaned = true
		}
	}
	if len(existing.StringData) > 0 {
		existing.StringData = nil
		cleaned = true
	}
	if cleaned {
		if err := r.Update(ctx, existing); err != nil {
			return "", err
		}
	}
	return postgres.TLSMaterialHash(existing), nil
}

func (r *ApmeReconciler) replaceGeneratedPostgresTLS(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired, existing *corev1.Secret) (string, error) {
	sec, err := postgres.NewTLSSecret(d)
	if err != nil {
		return "", err
	}
	if !metav1.IsControlledBy(existing, owner) {
		return "", fmt.Errorf("postgres TLS secret %q must be controlled by this Apme instance; refusing to modify or replace a Secret that is not controlled by this Apme instance", d.PostgresTLSSecretName)
	}
	existing.Type = sec.Type
	existing.StringData = nil
	existing.Data = sec.Data
	if err := r.Update(ctx, existing); err != nil {
		return "", err
	}
	return postgres.TLSMaterialHash(sec), nil
}

func (r *ApmeReconciler) ensureAbbenayToken(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) error {
	key := types.NamespacedName{Name: d.AbbenayTokenName, Namespace: d.Namespace}
	existing := &corev1.Secret{}
	err := r.reader().Get(ctx, key, existing)
	if err == nil {
		return validateExistingAbbenayTokenSecret(owner, d, existing)
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	tok, err := randomToken(32)
	if err != nil {
		return err
	}
	sec := manifests.NewAbbenayTokenSecret(d, tok)
	if err := controllerutil.SetControllerReference(owner, sec, r.Scheme); err != nil {
		return err
	}
	if err := r.Create(ctx, sec); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return err
		}
		if err := r.reader().Get(ctx, key, existing); err != nil {
			return err
		}
		return validateExistingAbbenayTokenSecret(owner, d, existing)
	}
	return nil
}

func validateProxyAdminTokenSecret(owner *apmev1alpha1.Apme, d resolve.Desired, sec *corev1.Secret) error {
	if !metav1.IsControlledBy(sec, owner) {
		return fmt.Errorf("proxy admin secret %q must be controlled by this Apme instance", d.ProxyAdminTokenName)
	}
	if _, ok := secretKeyValue(sec, d.ProxyAdminTokenKey); !ok {
		return fmt.Errorf("proxy admin secret %q must contain a non-empty %q", d.ProxyAdminTokenName, d.ProxyAdminTokenKey)
	}
	return nil
}

func (r *ApmeReconciler) ensureProxyAdminToken(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) error {
	key := types.NamespacedName{Name: d.ProxyAdminTokenName, Namespace: d.Namespace}
	existing := &corev1.Secret{}
	err := r.reader().Get(ctx, key, existing)
	if err == nil {
		return validateProxyAdminTokenSecret(owner, d, existing)
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	tok, err := randomToken(32)
	if err != nil {
		return err
	}
	sec := manifests.NewProxyAdminTokenSecret(d, tok)
	if err := controllerutil.SetControllerReference(owner, sec, r.Scheme); err != nil {
		return err
	}
	if err := r.Create(ctx, sec); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return err
		}
		if err := r.reader().Get(ctx, key, existing); err != nil {
			return err
		}
		return validateProxyAdminTokenSecret(owner, d, existing)
	}
	return nil
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b)[:n], nil
}

func (r *ApmeReconciler) managedPostgresExists(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) (bool, error) {
	base := d.Name + "-postgres"
	checks := []struct {
		name      string
		obj       client.Object
		ownedOnly bool
	}{
		{name: base, obj: &appsv1.StatefulSet{}, ownedOnly: true},
		{name: base, obj: &corev1.Service{}, ownedOnly: true},
		{name: base, obj: &corev1.Secret{}, ownedOnly: true},
		{name: base + "-tls", obj: &corev1.Secret{}, ownedOnly: true},
		{name: base + "-ssl", obj: &corev1.ConfigMap{}, ownedOnly: true},
		{name: base, obj: &networkingv1.NetworkPolicy{}, ownedOnly: true},
		{name: postgres.DataPVCName(d), obj: &corev1.PersistentVolumeClaim{}},
	}
	for _, check := range checks {
		if err := r.reader().Get(ctx, types.NamespacedName{Name: check.name, Namespace: d.Namespace}, check.obj); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return false, fmt.Errorf("check leftover managed Postgres %q: %w", check.name, err)
		}
		if !check.ownedOnly || metav1.IsControlledBy(check.obj, owner) {
			return true, nil
		}
	}
	return false, nil
}

func (r *ApmeReconciler) hasRouteAPI() bool {
	return r.HasRouteAPI
}

// nolint:gocyclo
func (r *ApmeReconciler) patchStatus(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired, leftoverPG bool, recErr error) error {
	orig := cr.DeepCopy()
	now := metav1.Now()
	st := cr.Status.DeepCopy()
	st.ObservedGeneration = cr.Generation
	st.Topology = apmev1alpha1.TopologySimple
	st.Database = d.DatabaseMode
	st.URL = r.publicURL(ctx, d)

	set := func(typ string, status metav1.ConditionStatus, reason, msg string) {
		apimeta.SetStatusCondition(&st.Conditions, metav1.Condition{
			Type:               typ,
			Status:             status,
			Reason:             reason,
			Message:            msg,
			LastTransitionTime: now,
			ObservedGeneration: cr.Generation,
		})
	}

	dbReady, dbMsg, dbReason := r.databaseStatus(ctx, d)
	if dbReady {
		set(condDatabaseReady, metav1.ConditionTrue, "Available", dbMsg)
	} else {
		set(condDatabaseReady, metav1.ConditionFalse, "Pending", dbMsg)
	}

	depReady, depMsg, imagePull, depReason := r.deploymentReady(ctx, d)
	if msg, reason := r.pvcIssue(ctx, d); msg != "" {
		if depReady {
			depReady = false
		}
		depMsg = msg
		depReason = reason
	}
	if d.ExposureBaseURL() != "" && d.RouteEnabled && r.hasRouteAPI() && !r.exposureRoutesAdmitted(ctx, d) {
		st.URL = ""
		depReady = false
		msg := r.routeAdmissionMessage(ctx, d)
		if msg == "" {
			msg = "waiting for the UI and Gateway Routes to be admitted"
		}
		depMsg = joinStatusMessage(depMsg, msg, "deployment ready")
	}
	if d.IngressEnabled && d.ExposureBaseURL() != "" {
		if ok, msg := r.ingressStatus(ctx, d); !ok {
			st.URL = ""
			depReady = false
			depMsg = joinStatusMessage(depMsg, msg, "deployment ready")
		}
	}

	if leftoverPG {
		set(condDegraded, metav1.ConditionTrue, "LeftoverManagedPostgres",
			"connectionSecretRef is set but managed Postgres objects still exist; delete them manually")
	} else if isRoutePermissionErr(recErr) {
		set(condDegraded, metav1.ConditionTrue, "RoutePermissionDenied", recErr.Error())
	} else if isRouteAPINotAvailable(recErr) {
		set(condDegraded, metav1.ConditionTrue, "RouteAPINotAvailable", recErr.Error())
	} else if isRouteHostNotAllowed(recErr) {
		set(condDegraded, metav1.ConditionTrue, "RouteHostNotAllowed", recErr.Error())
	} else if dbReason == reasonDatabase && recErr != nil {
		set(condDegraded, metav1.ConditionTrue, reasonDatabase, recErr.Error())
	} else if recErr != nil {
		set(condDegraded, metav1.ConditionTrue, "ReconcileError", recErr.Error())
	} else if imagePull && depReason == "" {
		set(condDegraded, metav1.ConditionTrue, reasonImagePull, depMsg)
	} else if depReason != "" && !depReady {
		set(condDegraded, metav1.ConditionTrue, depReason, depMsg)
	} else if dbReason != "" && !dbReady {
		set(condDegraded, metav1.ConditionTrue, dbReason, dbMsg)
	} else if imagePull {
		set(condDegraded, metav1.ConditionTrue, reasonImagePull, depMsg)
	} else {
		set(condDegraded, metav1.ConditionFalse, "AsExpected", "no errors")
	}

	if recErr != nil {
		reason := "Error"
		if isRoutePermissionErr(recErr) {
			reason = "RoutePermissionDenied"
		} else if isRouteAPINotAvailable(recErr) {
			reason = "RouteAPINotAvailable"
		} else if isRouteHostNotAllowed(recErr) {
			reason = "RouteHostNotAllowed"
		}
		set(condProgressing, metav1.ConditionTrue, "Retrying", recErr.Error())
		set(condReady, metav1.ConditionFalse, reason, recErr.Error())
	} else if depReady && dbReady && !leftoverPG {
		set(condProgressing, metav1.ConditionFalse, "Stable", "all owned objects ready")
		set(condReady, metav1.ConditionTrue, "Available", "APME Simple topology is ready")
	} else {
		msg := depMsg
		if depReady && !dbReady {
			msg = dbMsg
		} else if !depReady && !dbReady && dbReason != "" {
			msg = joinStatusMessage(depMsg, dbMsg, "waiting for APME deployment")
		}
		if leftoverPG {
			msg = "managed Postgres objects remain after switching to an external database"
		}
		set(condProgressing, metav1.ConditionTrue, "Waiting", msg)
		set(condReady, metav1.ConditionFalse, "Waiting", msg)
	}

	cr.Status = *st
	return r.Status().Patch(ctx, cr, client.MergeFrom(orig))
}

func joinStatusMessage(current, extra, generic string) string {
	current = strings.TrimSpace(current)
	if current == "" || current == generic {
		return extra
	}
	if extra == "" || strings.Contains(current, extra) {
		return current
	}
	return current + "; " + extra
}

func isRouteAPINotAvailable(err error) bool {
	return err != nil && errors.Is(err, errRouteAPINotAvailable)
}

func isRouteHostNotAllowed(err error) bool {
	return err != nil && errors.Is(err, errRouteHostNotAllowed)
}

func (r *ApmeReconciler) databaseReady(ctx context.Context, d resolve.Desired) (bool, string) {
	ready, msg, _ := r.databaseStatus(ctx, d)
	return ready, msg
}

func (r *ApmeReconciler) databaseStatus(ctx context.Context, d resolve.Desired) (bool, string, string) {
	if d.DatabaseMode == apmev1alpha1.DatabaseExternal {
		if _, err := r.externalDatabaseURL(ctx, d); err != nil {
			return false, err.Error(), reasonDatabase
		}
		if d.ExternalDBCAConfigMap != "" {
			if _, err := r.loadCABundle(ctx, d.Namespace, d.ExternalDBCAConfigMap, d.ExternalDBCAKey, "external Postgres CA"); err != nil {
				return false, err.Error(), reasonDatabase
			}
		}
		if !r.deploymentStatusReady(ctx, d) {
			return false, "external database secret and URL are valid; waiting for Gateway deployment readiness", ""
		}
		return true, "external database valid and Gateway ready", ""
	}
	sts := &appsv1.StatefulSet{}
	err := r.reader().Get(ctx, types.NamespacedName{Name: d.Name + "-postgres", Namespace: d.Namespace}, sts)
	if err != nil {
		return false, "postgres StatefulSet not found", ""
	}
	if !sts.DeletionTimestamp.IsZero() {
		return false, "postgres StatefulSet is being deleted", ""
	}
	if sts.Status.ReadyReplicas >= 1 {
		return true, "postgres ready", ""
	}
	if msg, imagePull, reason := r.workloadIssue(ctx, d.Namespace, postgresSelector(d)); msg != "" {
		if imagePull {
			return false, msg, reasonImagePull
		}
		return false, msg, reason
	}
	return false, "waiting for postgres replica", ""
}

func (r *ApmeReconciler) deploymentStatusReady(ctx context.Context, d resolve.Desired) bool {
	dep := &appsv1.Deployment{}
	if err := r.reader().Get(ctx, types.NamespacedName{Name: d.Name, Namespace: d.Namespace}, dep); err != nil {
		return false
	}
	if !dep.DeletionTimestamp.IsZero() {
		return false
	}
	return dep.Status.ObservedGeneration == dep.Generation && dep.Status.UpdatedReplicas >= 1 && dep.Status.ReadyReplicas >= 1
}

func (r *ApmeReconciler) deploymentReady(ctx context.Context, d resolve.Desired) (bool, string, bool, string) {
	dep := &appsv1.Deployment{}
	err := r.reader().Get(ctx, types.NamespacedName{Name: d.Name, Namespace: d.Namespace}, dep)
	if err != nil {
		return false, "deployment not found", false, ""
	}
	if !dep.DeletionTimestamp.IsZero() {
		return false, "deployment is being deleted", false, ""
	}
	if dep.Status.ObservedGeneration == dep.Generation && dep.Status.UpdatedReplicas >= 1 && dep.Status.ReadyReplicas >= 1 {
		return true, "deployment ready", false, ""
	}
	if msg := replicaFailureMessage(dep); msg != "" {
		return false, msg, false, reasonWorkload
	}
	if msg := r.imagePullMessage(ctx, dep); msg != "" {
		return false, msg, true, reasonImagePull
	}
	if dep.Spec.Selector != nil && len(dep.Spec.Selector.MatchLabels) > 0 {
		if msg, imagePull, reason := r.workloadIssue(ctx, dep.Namespace, dep.Spec.Selector.MatchLabels); msg != "" {
			return false, msg, imagePull, reason
		}
	}
	return false, "waiting for APME deployment", false, ""
}

// imagePullMessage scans pods for image pull errors and returns a concise message.
func (r *ApmeReconciler) imagePullMessage(ctx context.Context, dep *appsv1.Deployment) string {
	if dep.Spec.Selector == nil || len(dep.Spec.Selector.MatchLabels) == 0 {
		return ""
	}
	var pods corev1.PodList
	if err := r.reader().List(ctx, &pods, client.InNamespace(dep.Namespace), client.MatchingLabels(dep.Spec.Selector.MatchLabels)); err != nil {
		return ""
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		statuses := append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...)
		statuses = append(statuses, pod.Status.ContainerStatuses...)
		for _, cs := range statuses {
			w := cs.State.Waiting
			if w == nil {
				continue
			}
			switch w.Reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName":
				img := containerImage(pod, cs.Name)
				if img == "" {
					img = cs.Image
				}
				if w.Message != "" {
					return fmt.Sprintf("%s: %s — %s", w.Reason, img, w.Message)
				}
				return fmt.Sprintf("%s: %s", w.Reason, img)
			}
		}
	}
	return ""
}

func containerImage(pod *corev1.Pod, name string) string {
	for _, c := range pod.Spec.InitContainers {
		if c.Name == name {
			return c.Image
		}
	}
	for _, c := range pod.Spec.Containers {
		if c.Name == name {
			return c.Image
		}
	}
	return ""
}

func (r *ApmeReconciler) publicURL(ctx context.Context, d resolve.Desired) string {
	if d.RouteEnabled && r.hasRouteAPI() {
		name := d.Name + "-ui"
		if !d.UI {
			name = d.Name + "-api"
		}
		rt := &unstructured.Unstructured{}
		rt.SetAPIVersion("route.openshift.io/v1")
		rt.SetKind("Route")
		if err := r.reader().Get(ctx, types.NamespacedName{Name: name, Namespace: d.Namespace}, rt); err == nil {
			host, _, _ := unstructured.NestedString(rt.Object, "spec", "host")
			if ingress, found, _ := unstructured.NestedSlice(rt.Object, "status", "ingress"); found && len(ingress) > 0 {
				if m, ok := ingress[0].(map[string]interface{}); ok {
					if h, _ := m["host"].(string); h != "" {
						host = h
					}
				}
			}
			if host != "" {
				if origin := d.ExposureBaseURL(); origin != "" {
					return origin
				}
				return "https://" + host
			}
		}
	}
	if d.IngressEnabled {
		if origin := d.ExposureBaseURL(); origin != "" {
			return origin
		}
		if d.IngressHost != "" {
			return "https://" + d.IngressHost
		}
	}
	return ""
}

func (r *ApmeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&apmev1alpha1.Apme{}).
		Owns(&appsv1.Deployment{}).
		Owns(&appsv1.StatefulSet{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.PersistentVolumeClaim{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Owns(&networkingv1.Ingress{}).
		Named("apme")
	if r.HasRouteAPI {
		rt := newRoute()
		b = b.Owns(rt)
	}
	return b.Complete(r)
}
