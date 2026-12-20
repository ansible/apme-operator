package controller

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/manifests/postgres"
	"github.com/ansible/apme-operator/internal/resolve"
)

func markWorkloadReady(nn types.NamespacedName) {
	GinkgoHelper()
	dep := &appsv1.Deployment{}
	Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
	dep.Status.ObservedGeneration = dep.Generation
	dep.Status.Replicas = 1
	dep.Status.UpdatedReplicas = 1
	dep.Status.ReadyReplicas = 1
	Expect(k8sClient.Status().Update(ctx, dep)).To(Succeed())
	sts := &appsv1.StatefulSet{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts); err == nil {
		sts.Status.Replicas = 1
		sts.Status.ReadyReplicas = 1
		Expect(k8sClient.Status().Update(ctx, sts)).To(Succeed())
	}
}

func markPVCsBound(nn types.NamespacedName) {
	GinkgoHelper()
	for _, name := range []string{nn.Name + "-sessions", nn.Name + "-proxy-cache"} {
		pvc := &corev1.PersistentVolumeClaim{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: nn.Namespace}, pvc); err == nil {
			pvc.Status.Phase = corev1.ClaimBound
			Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())
		}
	}
}

func statusConditionOf(cr *apmev1alpha1.Apme, typ string) *metav1.Condition {
	for i := range cr.Status.Conditions {
		if cr.Status.Conditions[i].Type == typ {
			return &cr.Status.Conditions[i]
		}
	}
	return nil
}

var _ = Describe("Vanilla Kubernetes and OpenShift parity", func() {
	ctx := context.Background()
	AfterEach(func() {
		list := &apmev1alpha1.ApmeList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace("default"))).To(Succeed())
		for i := range list.Items {
			_ = k8sClient.Delete(ctx, &list.Items[i])
		}
	})

	It("applies vanilla security defaults and leaves OCP SCC fields unset", func() {
		vanillaNN := types.NamespacedName{Name: "apme-vanilla-sc", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: vanillaNN.Name, Namespace: vanillaNN.Namespace},
			Spec:       apmev1alpha1.ApmeSpec{Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-vanilla-sc.example.com"}},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		reconcileN(ctx, newReconciler(), vanillaNN, 1)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, vanillaNN, dep)).To(Succeed())
		psc := dep.Spec.Template.Spec.SecurityContext
		Expect(psc).NotTo(BeNil())
		Expect(psc.RunAsNonRoot).NotTo(BeNil())
		Expect(*psc.RunAsNonRoot).To(BeTrue())
		Expect(*psc.RunAsUser).To(Equal(int64(1001)))
		Expect(*psc.RunAsGroup).To(Equal(int64(1001)))
		Expect(*psc.FSGroup).To(Equal(int64(1001)))
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: vanillaNN.Name + "-postgres", Namespace: vanillaNN.Namespace}, sts)).To(Succeed())
		pgSC := sts.Spec.Template.Spec.SecurityContext
		Expect(*pgSC.RunAsUser).To(Equal(int64(26)))
		Expect(*pgSC.RunAsGroup).To(Equal(int64(26)))
		Expect(*pgSC.FSGroup).To(Equal(int64(26)))
		Expect(*pgSC.RunAsNonRoot).To(BeTrue())

		ocpNN := types.NamespacedName{Name: "apme-ocp-sc", Namespace: "default"}
		ocpCR := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: ocpNN.Name, Namespace: ocpNN.Namespace},
			Spec:       apmev1alpha1.ApmeSpec{Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-ocp-sc.example.com"}},
		}
		Expect(k8sClient.Create(ctx, ocpCR)).To(Succeed())
		ocpReconciler := &ApmeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), OpenShift: true}
		reconcileN(ctx, ocpReconciler, ocpNN, 1)
		ocpDep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, ocpNN, ocpDep)).To(Succeed())
		ocpSC := ocpDep.Spec.Template.Spec.SecurityContext
		Expect(ocpSC.RunAsNonRoot).To(BeNil())
		Expect(ocpSC.RunAsUser).To(BeNil())
		Expect(ocpSC.RunAsGroup).To(BeNil())
		Expect(ocpSC.FSGroup).To(BeNil())
		Expect(ocpSC.SeccompProfile).NotTo(BeNil())
	})

	It("supports explicit securityContext overrides", func() {
		nn := types.NamespacedName{Name: "apme-custom-sc", Namespace: "default"}
		uid := int64(2000)
		fsGroup := int64(4000)
		pgUID := int64(700)
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure:        apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-custom-sc.example.com"},
				SecurityContext: apmev1alpha1.SecurityContextSpec{RunAsUser: &uid, FSGroup: &fsGroup},
				Database: apmev1alpha1.DatabaseSpec{
					Postgres: apmev1alpha1.PostgresSpec{
						SecurityContext: apmev1alpha1.SecurityContextSpec{RunAsUser: &pgUID},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		reconcileN(ctx, newReconciler(), nn, 1)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		sc := dep.Spec.Template.Spec.SecurityContext
		Expect(*sc.RunAsUser).To(Equal(uid))
		Expect(*sc.RunAsGroup).To(Equal(uid))
		Expect(*sc.FSGroup).To(Equal(fsGroup))
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		Expect(*sts.Spec.Template.Spec.SecurityContext.RunAsUser).To(Equal(pgUID))
	})

	It("fails clearly when route is enabled without the Route API", func() {
		nn := types.NamespacedName{Name: "apme-no-route-api", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{
					UIBaseURL: "https://apme.apps.example.com",
					Route:     apmev1alpha1.RouteSpec{Enabled: true},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		_, err := newReconciler().Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("route.openshift.io/v1"))
		Expect(err.Error()).To(ContainSubstring("ingress"))
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "Ready").Status).To(Equal(metav1.ConditionFalse))
		Expect(statusConditionOf(got, "Ready").Reason).To(Equal("RouteAPINotAvailable"))
		Expect(statusConditionOf(got, "Degraded").Status).To(Equal(metav1.ConditionTrue))
		Expect(statusConditionOf(got, "Degraded").Reason).To(Equal("RouteAPINotAvailable"))
		Expect(statusConditionOf(got, "Degraded").Message).To(ContainSubstring("ingress"))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, nn, &appsv1.Deployment{}))).To(BeTrue())
	})

	It("requires Ingress load balancer admission before Ready", func() {
		nn := types.NamespacedName{Name: "apme-ingress-ready", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{
					UIBaseURL: "https://apme.ingress.example.com",
					Ingress:   apmev1alpha1.IngressSpec{Enabled: true, ClassName: "nginx"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		markWorkloadReady(nn)
		markPVCsBound(nn)
		reconcileN(ctx, r, nn, 1)
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "Ready").Status).To(Equal(metav1.ConditionFalse))
		Expect(statusConditionOf(got, "Ready").Message).To(ContainSubstring("Ingress"))
		Expect(statusConditionOf(got, "Ready").Message).To(ContainSubstring("load balancer"))
		Expect(got.Status.URL).To(BeEmpty())

		ing := &networkingv1.Ingress{}
		Expect(k8sClient.Get(ctx, nn, ing)).To(Succeed())
		ing.Status.LoadBalancer.Ingress = []networkingv1.IngressLoadBalancerIngress{{Hostname: "lb.example.com"}}
		Expect(k8sClient.Status().Update(ctx, ing)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "Ready").Status).To(Equal(metav1.ConditionTrue))
		Expect(got.Status.URL).To(Equal("https://apme.ingress.example.com"))
	})

	It("surfaces deployment PSA/ReplicaFailure diagnostics", func() {
		nn := types.NamespacedName{Name: "apme-diag-psa", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec:       apmev1alpha1.ApmeSpec{Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-diag-psa.example.com"}},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		markPVCsBound(nn)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		dep.Status.Conditions = []appsv1.DeploymentCondition{{
			Type:    appsv1.DeploymentReplicaFailure,
			Status:  corev1.ConditionTrue,
			Reason:  "FailedCreate",
			Message: `Error creating: pods "apme-diag-psa-abc" is forbidden: violates PodSecurity "restricted:latest": runAsNonRoot != true`,
		}}
		Expect(k8sClient.Status().Update(ctx, dep)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		ready := statusConditionOf(got, "Ready")
		Expect(ready.Status).To(Equal(metav1.ConditionFalse))
		Expect(ready.Message).To(ContainSubstring("PodSecurity"))
		Expect(statusConditionOf(got, "Degraded").Status).To(Equal(metav1.ConditionTrue))
		Expect(statusConditionOf(got, "Degraded").Reason).To(Equal("WorkloadError"))
	})

	It("surfaces pod container configuration and event failures", func() {
		nn := types.NamespacedName{Name: "apme-diag-pod", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec:       apmev1alpha1.ApmeSpec{Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-diag-pod.example.com"}},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		markPVCsBound(nn)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-diag-pod-abc", Namespace: nn.Namespace, Labels: dep.Spec.Selector.MatchLabels},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "engine", Image: "quay.io/ansible/apme-engine:2026.12.2"}}},
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: "engine",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
				Reason:  "CreateContainerConfigError",
				Message: `secret "apme-diag-pod-postgres" not found`,
			}},
		}}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "Ready").Message).To(ContainSubstring("CreateContainerConfigError"))
		Expect(statusConditionOf(got, "Degraded").Reason).To(Equal("WorkloadError"))

		By("reporting FailedMount pod events")
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  "engine",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}},
		}}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		ev := &corev1.Event{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-diag-pod.mount", Namespace: nn.Namespace},
			InvolvedObject: corev1.ObjectReference{
				Kind: "Pod", Name: pod.Name, Namespace: nn.Namespace,
			},
			Reason:  "FailedMount",
			Message: "MountVolume.SetUp failed for volume sessions",
			Type:    corev1.EventTypeWarning,
		}
		Expect(k8sClient.Create(ctx, ev)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "Ready").Message).To(ContainSubstring("FailedMount"))
	})

	It("surfaces Pending PVCs", func() {
		nn := types.NamespacedName{Name: "apme-diag-pvc", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec:       apmev1alpha1.ApmeSpec{Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-diag-pvc.example.com"}},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		pvc := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-sessions", Namespace: nn.Namespace}, pvc)).To(Succeed())
		pvc.Status.Phase = corev1.ClaimPending
		Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "Ready").Message).To(ContainSubstring("Pending"))
		Expect(statusConditionOf(got, "Degraded").Status).To(Equal(metav1.ConditionTrue))
		Expect(statusConditionOf(got, "Degraded").Reason).To(Equal("StoragePending"))
	})

	It("validates external Postgres URLs and mounts private CA bundles", func() {
		nn := types.NamespacedName{Name: "apme-ext-ca", Namespace: "default"}
		const password = "secret-password-123"
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-ext-ca-db", Namespace: nn.Namespace},
			StringData: map[string]string{"database-url": "mysql://apme:" + password + "@db:5432/apme"},
		}
		Expect(k8sClient.Create(ctx, sec)).To(Succeed())
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					ConnectionSecretRef: apmev1alpha1.SecretKeyRef{Name: sec.Name, Key: "database-url"},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-ext-ca.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("postgresql+asyncpg"))
		Expect(err.Error()).NotTo(ContainSubstring(password))
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "DatabaseReady").Status).To(Equal(metav1.ConditionFalse))
		Expect(statusConditionOf(got, "DatabaseReady").Message).To(ContainSubstring("postgresql+asyncpg"))
		for _, c := range got.Status.Conditions {
			Expect(c.Message).NotTo(ContainSubstring(password))
		}

		By("accepting a valid URL and mounting a private CA")
		current := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sec), current)).To(Succeed())
		current.Data["database-url"] = []byte("postgresql+asyncpg://apme:" + password + "@db:5432/apme?ssl=verify-full")
		Expect(k8sClient.Update(ctx, current)).To(Succeed())
		caData := newCABundle()
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-ext-ca-bundle", Namespace: nn.Namespace},
			Data:       map[string]string{"ca-bundle.crt": string(caData)},
		}
		Expect(k8sClient.Create(ctx, cm)).To(Succeed())
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Database.CABundleConfigMapRef = &apmev1alpha1.ConfigMapKeyRef{Name: cm.Name}
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		foundInit := false
		for _, c := range dep.Spec.Template.Spec.InitContainers {
			if c.Name == "init-db-ca" {
				foundInit = true
			}
		}
		Expect(foundInit).To(BeTrue())
		gateway := containerByName(dep, "gateway")
		Expect(envValue(gateway.Env, "PGSSLROOTCERT")).To(Equal("/etc/apme/db-ca/ca-bundle.crt"))
		Expect(envValue(gateway.Env, "SSL_CERT_FILE")).To(Equal("/etc/apme/db-ca/ca-bundle.crt"))
		foundVol := false
		for _, v := range dep.Spec.Template.Spec.Volumes {
			if v.Name == "db-ca" {
				foundVol = true
				Expect(v.VolumeSource.ConfigMap).NotTo(BeNil())
				Expect(v.VolumeSource.ConfigMap.Name).To(Equal(cm.Name))
			}
		}
		Expect(foundVol).To(BeTrue())

		By("rolling when CA content changes and rejecting invalid PEM")
		before := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		cm.Data["ca-bundle.crt"] = string(newCABundle())
		Expect(k8sClient.Update(ctx, cm)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).NotTo(Equal(before))

		cm.Data["ca-bundle.crt"] = "not-a-pem"
		Expect(k8sClient.Update(ctx, cm)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("PEM"))
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "Degraded").Reason).To(Equal("DatabaseError"))
	})

	It("rejects caBundleConfigMapRef in managed Postgres mode", func() {
		nn := types.NamespacedName{Name: "apme-managed-ca-ref", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					CABundleConfigMapRef: &apmev1alpha1.ConfigMapKeyRef{Name: "db-ca"},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-managed-ca-ref.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		_, err := newReconciler().Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("caBundleConfigMapRef"))
	})

	It("rejects managed Postgres credential edits without rolling workloads", func() {
		nn := types.NamespacedName{Name: "apme-cred-immutable", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec:       apmev1alpha1.ApmeSpec{Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-cred-immutable.example.com"}},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		depSum := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		sts := &appsv1.StatefulSet{}
		stsKey := types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		stsSum := sts.Spec.Template.Annotations[postgres.ChecksumAnnotation]
		secret := &corev1.Secret{}
		secretKey := types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}
		Expect(k8sClient.Get(ctx, secretKey, secret)).To(Succeed())
		Expect(secret.Annotations).To(HaveKey(postgres.CredentialsHashAnnotation))
		oldPassword := string(secret.Data["password"])
		oldURL := string(secret.Data["database-url"])
		const newPassword = "rotated-secret-password"
		secret.Data["password"] = []byte(newPassword)
		secret.Data["database-url"] = []byte(strings.Replace(oldURL, ":"+oldPassword+"@", ":"+newPassword+"@", 1))
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("operator-owned and immutable"))
		Expect(err.Error()).NotTo(ContainSubstring(newPassword))
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "Degraded").Status).To(Equal(metav1.ConditionTrue))
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).To(Equal(depSum))
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		Expect(sts.Spec.Template.Annotations[postgres.ChecksumAnnotation]).To(Equal(stsSum))

		By("rejecting partial credential edits that disagree with database-url")
		Expect(k8sClient.Get(ctx, secretKey, secret)).To(Succeed())
		secret.Data["database-url"] = []byte(oldURL)
		secret.Data["password"] = []byte(newPassword)
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("password must match"))

		By("restoring original credentials and re-stamping a stripped secret annotation")
		Expect(k8sClient.Get(ctx, secretKey, secret)).To(Succeed())
		secret.Data["password"] = []byte(oldPassword)
		secret.Data["database-url"] = []byte(oldURL)
		delete(secret.Annotations, postgres.CredentialsHashAnnotation)
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, secretKey, secret)).To(Succeed())
		Expect(secret.Annotations).To(HaveKey(postgres.CredentialsHashAnnotation))

		By("rejecting credential edits even if the secret annotation is removed")
		secret.Data["password"] = []byte(newPassword)
		secret.Data["database-url"] = []byte(strings.Replace(oldURL, ":"+oldPassword+"@", ":"+newPassword+"@", 1))
		delete(secret.Annotations, postgres.CredentialsHashAnnotation)
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("operator-owned and immutable"))

		By("regenerating credentials after retained managed Postgres state is deleted")
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		Expect(k8sClient.Delete(ctx, sts)).To(Succeed())
		reconcileN(ctx, r, nn, 2)
		Expect(k8sClient.Get(ctx, secretKey, secret)).To(Succeed())
		Expect(secret.Annotations).To(HaveKey(postgres.CredentialsHashAnnotation))
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())

		By("regenerating credentials after retained state is gone even for an inconsistent edit")
		Expect(k8sClient.Get(ctx, secretKey, secret)).To(Succeed())
		secret.Data["password"] = []byte("partial-edit-only")
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		Expect(k8sClient.Delete(ctx, sts)).To(Succeed())
		reconcileN(ctx, r, nn, 2)
		Expect(k8sClient.Get(ctx, secretKey, secret)).To(Succeed())
		Expect(string(secret.Data["password"])).NotTo(Equal("partial-edit-only"))
	})

	It("surfaces managed Postgres pod failures in DatabaseReady and Degraded", func() {
		nn := types.NamespacedName{Name: "apme-pg-diag", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec:       apmev1alpha1.ApmeSpec{Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-pg-diag.example.com"}},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		dep.Status.ObservedGeneration = dep.Generation
		dep.Status.Replicas = 1
		dep.Status.UpdatedReplicas = 1
		dep.Status.ReadyReplicas = 1
		Expect(k8sClient.Status().Update(ctx, dep)).To(Succeed())
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-postgres-0", Namespace: nn.Namespace, Labels: sts.Spec.Selector.MatchLabels},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres", Image: apmev1alpha1.DefaultPostgresImage}}},
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: "postgres",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
				Reason:  "ImagePullBackOff",
				Message: "Back-off pulling Postgres image",
			}},
		}}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		markPVCsBound(nn)
		reconcileN(ctx, r, nn, 1)
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusConditionOf(got, "DatabaseReady").Status).To(Equal(metav1.ConditionFalse))
		Expect(statusConditionOf(got, "DatabaseReady").Message).To(ContainSubstring("ImagePullBackOff"))
		Expect(statusConditionOf(got, "Degraded").Reason).To(Equal(reasonImagePull))
		Expect(statusConditionOf(got, "Ready").Message).To(ContainSubstring("ImagePullBackOff"))
	})
})

func newCABundle() []byte {
	GinkgoHelper()
	sec, err := postgres.NewTLSSecret(resolve.Desired{Name: "apme-ext-ca", Namespace: "default"})
	Expect(err).NotTo(HaveOccurred())
	return sec.Data["ca.crt"]
}
