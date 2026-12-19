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
)

// ApmeReconciler reconciles an Apme object.
type ApmeReconciler struct {
	client.Client
	// APIReader is the uncached reader for Pod diagnostics and PVC rollout checks.
	APIReader   client.Reader
	Scheme      *runtime.Scheme
	HasRouteAPI bool
}

// +kubebuilder:rbac:groups=apme.ansible.com,resources=apmes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apme.ansible.com,resources=apmes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=apme.ansible.com,resources=apmes/finalizers,verbs=update
// +kubebuilder:rbac:groups=core,resources=serviceaccounts;services;configmaps;secrets;persistentvolumeclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments;statefulsets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies;ingresses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes/custom-host,verbs=create

func (r *ApmeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	cr := &apmev1alpha1.Apme{}
	if err := r.Get(ctx, req.NamespacedName, cr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	d := resolve.From(cr)
	if d.UI && d.UIBaseURL == "" {
		return r.fail(ctx, cr, d, fmt.Errorf("spec.exposure.uiBaseURL is required when components.ui is enabled; set the browser-facing origin, or disable the UI with components.ui: false"))
	}
	if !d.UI && d.APIBaseURL == "" && (d.RouteEnabled || d.IngressEnabled) {
		return r.fail(ctx, cr, d, fmt.Errorf("spec.exposure.apiBaseURL is required when components.ui is false and Route or Ingress exposure is enabled"))
	}
	if err := d.ResolveExposure(); err != nil {
		d.UIBaseURL = ""
		d.APIBaseURL = ""
		return r.fail(ctx, cr, d, err)
	}
	origin := d.ExposureBaseURL()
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
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	if err := reader.Get(ctx, key, claim); err != nil {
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
	for _, obj := range []client.Object{
		manifests.ServiceAccount(d),
		manifests.SessionsPVC(d),
		manifests.ProxyCachePVC(d),
	} {
		if err := r.apply(ctx, cr, obj); err != nil {
			return err
		}
	}
	return nil
}

func (r *ApmeReconciler) ensureDatabase(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) (string, bool, error) {
	if d.DatabaseMode != apmev1alpha1.DatabaseManaged {
		return "", r.managedPostgresExists(ctx, d), nil
	}
	tlsHash, err := r.ensurePostgresTLS(ctx, cr, d)
	if err != nil {
		return "", false, err
	}
	if err := r.ensurePostgresSecret(ctx, cr, d); err != nil {
		return "", false, err
	}
	if err := r.apply(ctx, cr, postgres.SSLConfigMap(d)); err != nil {
		return "", false, err
	}
	if err := r.apply(ctx, cr, postgres.StatefulSet(d, tlsHash)); err != nil {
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

func (r *ApmeReconciler) ensureAbbenay(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired) error {
	if !d.Abbenay {
		return nil
	}
	if d.GenerateAbbenayToken {
		if err := r.ensureAbbenayToken(ctx, cr, d); err != nil {
			return err
		}
	}
	if d.AbbenayConfigMap == "" {
		if err := r.apply(ctx, cr, manifests.DefaultAbbenayConfigMap(d)); err != nil {
			return err
		}
	}
	if d.AbbenayPersist {
		return r.apply(ctx, cr, manifests.AbbenayPVC(d))
	}
	return nil
}

func (r *ApmeReconciler) applyWorkload(ctx context.Context, cr *apmev1alpha1.Apme, d resolve.Desired, tlsHash string) error {
	// Remove disabled exposure before rolling the UI.
	if !d.IngressEnabled {
		if err := r.deleteOwnedIngress(ctx, cr, d); err != nil {
			return err
		}
	}
	proxyToken := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: d.ProxyAdminTokenName, Namespace: d.Namespace}, proxyToken); err != nil {
		return err
	}
	caBundle := ""
	if d.GalaxyCAConfigMap != "" {
		cm := &corev1.ConfigMap{}
		if err := r.Get(ctx, types.NamespacedName{Name: d.GalaxyCAConfigMap, Namespace: d.Namespace}, cm); err != nil {
			return fmt.Errorf("load Galaxy Proxy CA ConfigMap: %w", err)
		}
		caBundle = cm.Data[d.GalaxyCAKey]
		if strings.TrimSpace(caBundle) == "" {
			return fmt.Errorf("galaxy proxy CA ConfigMap %q must contain nonempty key %q", d.GalaxyCAConfigMap, d.GalaxyCAKey)
		}
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(caBundle)) {
			return fmt.Errorf("galaxy proxy CA ConfigMap %q key %q must contain PEM certificates", d.GalaxyCAConfigMap, d.GalaxyCAKey)
		}
	}
	checksumParts := []string{d.DatabaseSecretName, d.DatabaseSecretKey, d.PostgresTLSSecretName,
		d.AbbenayTokenName, d.ProxyAdminTokenName, string(proxyToken.Data[d.ProxyAdminTokenKey]), d.Version, caBundle}
	if tlsHash != "" {
		checksumParts = append(checksumParts, tlsHash)
	}
	sum := manifests.Checksum(checksumParts...)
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
	if err := r.Get(ctx, types.NamespacedName{Name: d.Name, Namespace: d.Namespace}, ingress); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(ingress, cr) {
		return nil
	}
	if err := r.Delete(ctx, ingress); err != nil {
		return client.IgnoreNotFound(err)
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(ingress), ingress); err != nil {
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

func (r *ApmeReconciler) ensurePostgresSecret(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) error {
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: d.DatabaseSecretName, Namespace: d.Namespace}, existing)
	if err == nil {
		return r.ensurePostgresURLTLS(ctx, existing)
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	retained, err := r.retainedManagedPostgresState(ctx, d)
	if err != nil {
		return err
	}
	if retained != "" {
		return fmt.Errorf("postgres credentials secret %q is missing but managed Postgres state still exists (%s); refusing to generate a new password that would not match the retained database. Restore the existing Secret or delete the retained Postgres StatefulSet/PVC before retrying", d.DatabaseSecretName, retained)
	}
	sec, err := postgres.NewSecret(d)
	if err != nil {
		return err
	}
	if err := controllerutil.SetControllerReference(owner, sec, r.Scheme); err != nil {
		return err
	}
	return r.Create(ctx, sec)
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
	pvcName := "data-" + d.Name + "-postgres-0"
	pvc := &corev1.PersistentVolumeClaim{}
	if err := reader.Get(ctx, types.NamespacedName{Name: pvcName, Namespace: d.Namespace}, pvc); err == nil {
		return fmt.Sprintf("retained PVC %q", pvcName), nil
	} else if !apierrors.IsNotFound(err) {
		return "", err
	}
	return "", nil
}

func (r *ApmeReconciler) ensurePostgresURLTLS(ctx context.Context, sec *corev1.Secret) error {
	raw, ok := sec.Data["database-url"]
	if !ok || len(raw) == 0 {
		return nil
	}
	updated, err := postgres.WithVerifyFullTLS(string(raw))
	if err != nil {
		return err
	}
	if updated == string(raw) {
		return nil
	}
	if sec.StringData == nil {
		sec.StringData = map[string]string{}
	}
	sec.StringData["database-url"] = updated
	return r.Update(ctx, sec)
}

func (r *ApmeReconciler) ensurePostgresTLS(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) (string, error) {
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: d.PostgresTLSSecretName, Namespace: d.Namespace}, existing)
	if err == nil {
		now := time.Now()
		info, validateErr := postgres.ValidateTLSSecret(d, existing)
		if validateErr == nil {
			if d.GeneratePostgresTLS && info.RenewalDue(now) {
				return r.replaceGeneratedPostgresTLS(ctx, owner, d, existing)
			}
			if d.GeneratePostgresTLS {
				if _, ok := existing.Data["ca.key"]; ok {
					delete(existing.Data, "ca.key")
					existing.StringData = nil
					if err := r.Update(ctx, existing); err != nil {
						return "", err
					}
				}
			}
			return postgres.TLSMaterialHash(existing), nil
		}
		if d.GeneratePostgresTLS && errors.Is(validateErr, postgres.ErrTLSExpired) {
			return r.replaceGeneratedPostgresTLS(ctx, owner, d, existing)
		}
		return "", validateErr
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
		return "", err
	}
	return postgres.TLSMaterialHash(sec), nil
}

func (r *ApmeReconciler) replaceGeneratedPostgresTLS(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired, existing *corev1.Secret) (string, error) {
	sec, err := postgres.NewTLSSecret(d)
	if err != nil {
		return "", err
	}
	if err := controllerutil.SetControllerReference(owner, existing, r.Scheme); err != nil {
		return "", err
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
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: d.AbbenayTokenName, Namespace: d.Namespace}, existing)
	if err == nil {
		return nil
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
	return r.Create(ctx, sec)
}

func (r *ApmeReconciler) ensureProxyAdminToken(ctx context.Context, owner *apmev1alpha1.Apme, d resolve.Desired) error {
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: d.ProxyAdminTokenName, Namespace: d.Namespace}, existing)
	if err == nil {
		if !metav1.IsControlledBy(existing, owner) {
			return fmt.Errorf("proxy admin secret %q must be controlled by this Apme instance", d.ProxyAdminTokenName)
		}
		if len(existing.Data[d.ProxyAdminTokenKey]) == 0 {
			return fmt.Errorf("proxy admin secret %q must contain a non-empty %q", d.ProxyAdminTokenName, d.ProxyAdminTokenKey)
		}
		return nil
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
	return r.Create(ctx, sec)
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b)[:n], nil
}

func (r *ApmeReconciler) managedPostgresExists(ctx context.Context, d resolve.Desired) bool {
	sts := &appsv1.StatefulSet{}
	err := r.Get(ctx, types.NamespacedName{Name: d.Name + "-postgres", Namespace: d.Namespace}, sts)
	return err == nil
}

func (r *ApmeReconciler) hasRouteAPI() bool {
	return r.HasRouteAPI
}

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

	dbReady, dbMsg := r.databaseReady(ctx, d)
	if dbReady {
		set(condDatabaseReady, metav1.ConditionTrue, "Available", dbMsg)
	} else {
		set(condDatabaseReady, metav1.ConditionFalse, "Pending", dbMsg)
	}

	depReady, depMsg, imagePull := r.deploymentReady(ctx, d)
	if d.ExposureBaseURL() != "" && d.RouteEnabled && r.hasRouteAPI() && !r.exposureRoutesAdmitted(ctx, d) {
		st.URL = ""
		if depReady {
			depReady, depMsg = false, "waiting for the UI and Gateway Routes to be admitted"
		}
	}

	if leftoverPG {
		set(condDegraded, metav1.ConditionTrue, "LeftoverManagedPostgres",
			"connectionSecretRef is set but managed Postgres objects still exist; delete them manually")
	} else if isRoutePermissionErr(recErr) {
		set(condDegraded, metav1.ConditionTrue, "RoutePermissionDenied", recErr.Error())
	} else if recErr != nil {
		set(condDegraded, metav1.ConditionTrue, "ReconcileError", recErr.Error())
	} else if imagePull {
		set(condDegraded, metav1.ConditionTrue, "ImagePullError", depMsg)
	} else {
		set(condDegraded, metav1.ConditionFalse, "AsExpected", "no errors")
	}

	if recErr != nil {
		reason := "Error"
		if isRoutePermissionErr(recErr) {
			reason = "RoutePermissionDenied"
		}
		set(condProgressing, metav1.ConditionTrue, "Retrying", recErr.Error())
		set(condReady, metav1.ConditionFalse, reason, recErr.Error())
	} else if depReady && dbReady && !leftoverPG {
		set(condProgressing, metav1.ConditionFalse, "Stable", "all owned objects ready")
		set(condReady, metav1.ConditionTrue, "Available", "APME Simple topology is ready")
	} else {
		set(condProgressing, metav1.ConditionTrue, "Waiting", depMsg)
		set(condReady, metav1.ConditionFalse, "Waiting", depMsg)
	}

	cr.Status = *st
	return r.Status().Patch(ctx, cr, client.MergeFrom(orig))
}

func (r *ApmeReconciler) databaseReady(ctx context.Context, d resolve.Desired) (bool, string) {
	if d.DatabaseMode == apmev1alpha1.DatabaseExternal {
		sec := &corev1.Secret{}
		err := r.Get(ctx, types.NamespacedName{Name: d.DatabaseSecretName, Namespace: d.Namespace}, sec)
		if err != nil {
			return false, fmt.Sprintf("external database secret %q not found", d.DatabaseSecretName)
		}
		return true, "external secret present"
	}
	sts := &appsv1.StatefulSet{}
	err := r.Get(ctx, types.NamespacedName{Name: d.Name + "-postgres", Namespace: d.Namespace}, sts)
	if err != nil {
		return false, "postgres StatefulSet not found"
	}
	if sts.Status.ReadyReplicas >= 1 {
		return true, "postgres ready"
	}
	return false, "waiting for postgres replica"
}

func (r *ApmeReconciler) deploymentReady(ctx context.Context, d resolve.Desired) (bool, string, bool) {
	dep := &appsv1.Deployment{}
	err := r.Get(ctx, types.NamespacedName{Name: d.Name, Namespace: d.Namespace}, dep)
	if err != nil {
		return false, "deployment not found", false
	}
	if dep.Status.ObservedGeneration == dep.Generation && dep.Status.UpdatedReplicas >= 1 && dep.Status.ReadyReplicas >= 1 {
		return true, "deployment ready", false
	}
	if msg := r.imagePullMessage(ctx, dep); msg != "" {
		return false, msg, true
	}
	return false, "waiting for APME deployment", false
}

func (r *ApmeReconciler) imagePullMessage(ctx context.Context, dep *appsv1.Deployment) string {
	if dep.Spec.Selector == nil || len(dep.Spec.Selector.MatchLabels) == 0 {
		return ""
	}
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	var pods corev1.PodList
	if err := reader.List(ctx, &pods, client.InNamespace(dep.Namespace), client.MatchingLabels(dep.Spec.Selector.MatchLabels)); err != nil {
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
		if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: d.Namespace}, rt); err == nil {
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
