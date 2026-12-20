package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/manifests/postgres"
	"github.com/ansible/apme-operator/internal/resolve"
)

func reconcileN(ctx context.Context, r *ApmeReconciler, nn types.NamespacedName, n int) {
	GinkgoHelper()
	for i := 0; i < n; i++ {
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())
	}
}

func newReconciler() *ApmeReconciler {
	return &ApmeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), HasRouteAPI: false}
}

func gatewayEnv(dep *appsv1.Deployment) []corev1.EnvVar {
	for i := range dep.Spec.Template.Spec.Containers {
		c := dep.Spec.Template.Spec.Containers[i]
		if c.Name == "gateway" {
			return c.Env
		}
	}
	return nil
}

func hasContainer(dep *appsv1.Deployment, name string) bool {
	for _, c := range dep.Spec.Template.Spec.Containers {
		if c.Name == name {
			return true
		}
	}
	return false
}

func containerByName(dep *appsv1.Deployment, name string) *corev1.Container {
	for i := range dep.Spec.Template.Spec.Containers {
		if dep.Spec.Template.Spec.Containers[i].Name == name {
			return &dep.Spec.Template.Spec.Containers[i]
		}
	}
	return &corev1.Container{}
}

func envValue(env []corev1.EnvVar, name string) string {
	for _, e := range env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

var _ = Describe("Apme Controller", func() {
	ctx := context.Background()

	AfterEach(func() {
		By("removing leftover Apme CRs in default")
		list := &apmev1alpha1.ApmeList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace("default"))).To(Succeed())
		for i := range list.Items {
			_ = k8sClient.Delete(ctx, &list.Items[i])
		}
	})

	It("requires spec.exposure.uiBaseURL when the UI is enabled", func() {
		nn := types.NamespacedName{Name: "apme-nourl", Namespace: "default"}
		cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace}}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("spec.exposure.uiBaseURL"))
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		for _, c := range got.Status.Conditions {
			if c.Type == "Ready" {
				Expect(c.Status).To(Equal(metav1.ConditionFalse))
				Expect(c.Message).To(ContainSubstring("spec.exposure.uiBaseURL"))
			}
			if c.Type == "Degraded" {
				Expect(c.Status).To(Equal(metav1.ConditionTrue))
			}
		}

		By("recovering once the origin is set")
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Exposure.UIBaseURL = "http://apme-nourl.example.com"
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 2)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(hasContainer(dep, "ui")).To(BeTrue())
	})
	It("requires spec.exposure.apiBaseURL when headless exposure is enabled", func() {
		nn := types.NamespacedName{Name: "apme-headless-nourl", Namespace: "default"}
		off := false
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Components: apmev1alpha1.ComponentsSpec{UI: &off},
				Exposure:   apmev1alpha1.ExposureSpec{Route: apmev1alpha1.RouteSpec{Enabled: true}},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("spec.exposure.apiBaseURL"))
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Exposure.APIBaseURL = "https://api-headless.example.com"
		cr.Spec.Exposure.Route.Enabled = false
		cr.Spec.Exposure.Ingress.Enabled = true
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 2)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(hasContainer(dep, "ui")).To(BeFalse())
	})
	It("mounts an optional Git fetch claim only in the Gateway", func() {
		const gatewayName = "gateway"
		const volumeName = "git-fetch"
		const mountPath = "/run/apme-git"
		const claimName = "git-fetch.scratch"
		const envName = "APME_GIT_FETCH_ROOT"
		nn := types.NamespacedName{Name: "apme-git-fetch", Namespace: "default"}
		cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace}}
		cr.Spec.Exposure.UIBaseURL = "http://apme-git-fetch.example.com"
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		initialGeneration := dep.Generation

		By("preserving the current Deployment when the configured claim is missing")
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Storage.GitFetchClaimName = claimName
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(requeueStatus))
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		Expect(cr.Status.Conditions).To(ContainElement(HaveField("Message", ContainSubstring("spec.storage.gitFetchClaimName"))))
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Generation).To(Equal(initialGeneration))

		By("preserving the current Deployment if the claim lost its volume")
		claim := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: claimName, Namespace: nn.Namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("64Mi")},
				},
			},
		}
		Expect(k8sClient.Create(ctx, claim)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, claim)
		claim.Status.Phase = corev1.ClaimLost
		Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Generation).To(Equal(initialGeneration))

		By("accepting a filesystem claim before it binds")
		claim.Status.Phase = corev1.ClaimPending
		Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		pod := dep.Spec.Template.Spec
		Expect(pod.Volumes).To(ContainElement(corev1.Volume{
			Name: volumeName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claimName},
			},
		}))
		Expect(gatewayEnv(dep)).To(ContainElement(corev1.EnvVar{Name: envName, Value: mountPath}))
		Expect(containerByName(dep, gatewayName).VolumeMounts).To(ContainElement(corev1.VolumeMount{
			Name: volumeName, MountPath: mountPath,
		}))
		for _, c := range append(pod.InitContainers, pod.Containers...) {
			if c.Name != gatewayName {
				Expect(c.VolumeMounts).NotTo(ContainElement(HaveField("Name", volumeName)), c.Name)
				Expect(c.Env).NotTo(ContainElement(HaveField("Name", envName)), c.Name)
			}
		}
		By("removing Git fetch storage when the claim reference is cleared")
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Storage.GitFetchClaimName = ""
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Spec.Volumes).NotTo(ContainElement(HaveField("Name", volumeName)))
		Expect(containerByName(dep, gatewayName).VolumeMounts).NotTo(ContainElement(HaveField("Name", volumeName)))
		Expect(gatewayEnv(dep)).NotTo(ContainElement(HaveField("Name", envName)))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(claim), claim)).To(Succeed())
		Expect(claim.OwnerReferences).To(BeEmpty())
	})
	It("rolls the proxy when Hub CA content changes and rejects invalid bundles", func() {
		nn := types.NamespacedName{Name: "apme-hub-ca", Namespace: "default"}
		cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace}}
		cr.Spec.Exposure.UIBaseURL = "http://apme-hub-ca.example.com"
		cr.Spec.GalaxyProxy.TLS.CABundleConfigMapRef = &apmev1alpha1.ConfigMapKeyRef{Name: "test-hub-ca"}
		cert, err := postgres.NewTLSSecret(resolve.From(cr))
		Expect(err).NotTo(HaveOccurred())
		cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "test-hub-ca", Namespace: nn.Namespace}, Data: map[string]string{"ca-bundle.crt": string(cert.Data["ca.crt"])}}
		Expect(k8sClient.Create(ctx, cm)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cm) })
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		sum := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(envValue(containerByName(dep, "galaxy-proxy").Env, "SSL_CERT_FILE")).To(Equal("/etc/apme/galaxy-ca/ca-bundle.crt"))
		cert, err = postgres.NewTLSSecret(resolve.From(cr))
		Expect(err).NotTo(HaveOccurred())
		cm.Data["ca-bundle.crt"] = string(cert.Data["ca.crt"])
		Expect(k8sClient.Update(ctx, cm)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).NotTo(Equal(sum))
		cm.Data["ca-bundle.crt"] = "invalid PEM"
		Expect(k8sClient.Update(ctx, cm)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
	})
	It("creates managed Postgres and wires APME_DATABASE_URL", func() {
		nn := types.NamespacedName{Name: "apme-managed", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-managed.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &appsv1.StatefulSet{})).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &corev1.Service{})).To(Succeed())
		sec := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sec)).To(Succeed())
		Expect(sec.Data["database-url"]).NotTo(BeEmpty())
		Expect(string(sec.Data["database-url"])).To(ContainSubstring("ssl=verify-full"))
		Expect(string(sec.Data["database-url"])).NotTo(ContainSubstring("sslmode="))
		tlsSec := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}, tlsSec)).To(Succeed())
		Expect(tlsSec.Data["tls.crt"]).NotTo(BeEmpty())
		Expect(tlsSec.Data["tls.key"]).NotTo(BeEmpty())
		Expect(tlsSec.Data["ca.crt"]).NotTo(BeEmpty())
		Expect(tlsSec.Data).NotTo(HaveKey("ca.key"))
		pgSts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, pgSts)).To(Succeed())
		Expect(pgSts.Spec.Template.Annotations).To(HaveKey(postgres.ChecksumAnnotation))
		cm := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres-ssl", Namespace: nn.Namespace}, cm)).To(Succeed())

		pvc := &corev1.PersistentVolumeClaim{}
		err := k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-gateway-data", Namespace: nn.Namespace}, pvc)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		proxyToken := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-proxy-admin", Namespace: nn.Namespace}, proxyToken)).To(Succeed())
		Expect(proxyToken.Data["token"]).NotTo(BeEmpty())
		Expect(proxyToken.OwnerReferences).To(HaveLen(1))
		Expect(proxyToken.OwnerReferences[0].UID).To(Equal(cr.UID))
		for _, c := range dep.Spec.Template.Spec.Containers {
			if c.Name != "gateway" && c.Name != "galaxy-proxy" && c.Name != "engine" {
				continue
			}
			tokenFound := false
			for _, e := range c.Env {
				if e.Name == "APME_PROXY_ADMIN_TOKEN" {
					tokenFound = true
					Expect(e.ValueFrom.SecretKeyRef.Name).To(Equal(proxyToken.Name))
					Expect(e.ValueFrom.SecretKeyRef.Key).To(Equal("token"))
				}
			}
			Expect(tokenFound).To(BeTrue(), c.Name)
		}
		Expect(*dep.Spec.Replicas).To(Equal(int32(1)))
		Expect(dep.Spec.Strategy.Type).To(Equal(appsv1.RecreateDeploymentStrategyType))
		found := false
		for _, e := range gatewayEnv(dep) {
			if e.Name == "APME_DATABASE_URL" {
				found = true
				Expect(e.ValueFrom.SecretKeyRef.Name).To(Equal(nn.Name + "-postgres"))
				Expect(e.ValueFrom.SecretKeyRef.Key).To(Equal("database-url"))
			}
			Expect(e.Name).NotTo(Equal("APME_DB_PATH"))
		}
		Expect(found).To(BeTrue())
		Expect(hasContainer(dep, "abbenay")).To(BeFalse())

		By("preserving the proxy token and deployment template across reconciles")
		initialAnnotations := dep.Spec.Template.Annotations
		reconcileN(ctx, r, nn, 1)
		preserved := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(proxyToken), preserved)).To(Succeed())
		Expect(preserved.Data).To(Equal(proxyToken.Data))
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations).To(Equal(initialAnnotations))

		By("rolling out both proxy clients when the admin token changes")
		proxyToken.Data["token"] = []byte("replacement-token")
		Expect(k8sClient.Update(ctx, proxyToken)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations).NotTo(Equal(initialAnnotations))

		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(got.Status.Topology).To(Equal(apmev1alpha1.TopologySimple))
		Expect(got.Status.Database).To(Equal(apmev1alpha1.DatabaseManaged))
		Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))
	})

	It("adds Abbenay when enabled and skips it when disabled", func() {
		nn := types.NamespacedName{Name: "apme-ai", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Abbenay:  apmev1alpha1.AbbenaySpec{Enabled: true},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-ai.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(hasContainer(dep, "abbenay")).To(BeTrue())
		var abbenay *corev1.Container
		for i := range dep.Spec.Template.Spec.Containers {
			if dep.Spec.Template.Spec.Containers[i].Name == "abbenay" {
				abbenay = &dep.Spec.Template.Spec.Containers[i]
				break
			}
		}
		Expect(abbenay).NotTo(BeNil())
		Expect(abbenay.ReadinessProbe.Exec.Command).To(Equal([]string{"/opt/abbenay/abbenay", "status"}))
		Expect(abbenay.LivenessProbe.Exec.Command).To(Equal([]string{"/opt/abbenay/abbenay", "status"}))
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-abbenay", Namespace: nn.Namespace}, &corev1.Secret{})).To(Succeed())

		off := types.NamespacedName{Name: "apme-noai", Namespace: "default"}
		cr2 := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: off.Name, Namespace: off.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-noai.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr2)).To(Succeed())
		reconcileN(ctx, r, off, 1)
		dep2 := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, off, dep2)).To(Succeed())
		Expect(hasContainer(dep2, "abbenay")).To(BeFalse())
		err := k8sClient.Get(ctx, types.NamespacedName{Name: off.Name + "-abbenay", Namespace: off.Namespace}, &corev1.Secret{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("creates no Postgres objects in external mode", func() {
		nn := types.NamespacedName{Name: "apme-ext", Namespace: "default"}
		userSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "ext-db", Namespace: nn.Namespace},
			StringData: map[string]string{"database-url": "postgresql+asyncpg://apme:x@db:5432/apme"},
		}
		Expect(k8sClient.Create(ctx, userSec)).To(Succeed())
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					ConnectionSecretRef: apmev1alpha1.SecretKeyRef{Name: "ext-db", Key: "database-url"},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-ext.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		err := k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &appsv1.StatefulSet{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		err = k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &corev1.Service{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		found := false
		for _, e := range gatewayEnv(dep) {
			if e.Name == "APME_DATABASE_URL" {
				found = true
				Expect(e.ValueFrom.SecretKeyRef.Name).To(Equal("ext-db"))
			}
		}
		Expect(found).To(BeTrue())

		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(got.Status.Database).To(Equal(apmev1alpha1.DatabaseExternal))
	})

	It("injects plugin sidecars and Engine env from spec.plugins", func() {
		nn := types.NamespacedName{Name: "apme-plugins", Namespace: "default"}
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "orgpolicy-data", Namespace: nn.Namespace},
			Data:       map[string]string{"policy.yaml": "rules: []\n"},
		}
		Expect(k8sClient.Create(ctx, cm)).To(Succeed())

		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-plugins.example.com"},
				Plugins: []apmev1alpha1.PluginSpec{
					{
						Name:         "orgpolicy",
						Image:        "registry.example.com/apme-plugin-orgpolicy:1.0",
						ConfigMapRef: apmev1alpha1.LocalObjectRef{Name: "orgpolicy-data"},
					},
					{Name: "secscan", Image: "registry.example.com/apme-plugin-secscan:0.1", Port: 50110},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(hasContainer(dep, "plugin-orgpolicy")).To(BeTrue())
		Expect(hasContainer(dep, "plugin-secscan")).To(BeTrue())

		var engine *corev1.Container
		var orgpolicy *corev1.Container
		var opa *corev1.Container
		for i := range dep.Spec.Template.Spec.Containers {
			c := &dep.Spec.Template.Spec.Containers[i]
			switch c.Name {
			case "engine":
				engine = c
			case "plugin-orgpolicy":
				orgpolicy = c
			case "opa":
				opa = c
			}
		}
		Expect(engine).NotTo(BeNil())
		Expect(orgpolicy).NotTo(BeNil())
		Expect(opa).NotTo(BeNil())

		Expect(envValue(engine.Env, "APME_PLUGIN_ORGPOLICY_ADDRESS")).To(Equal("127.0.0.1:50100"))
		Expect(envValue(engine.Env, "APME_PLUGIN_SECSCAN_ADDRESS")).To(Equal("127.0.0.1:50110"))
		Expect(orgpolicy.Image).To(Equal("registry.example.com/apme-plugin-orgpolicy:1.0"))
		Expect(orgpolicy.ReadinessProbe.TCPSocket.Port.IntVal).To(Equal(int32(50100)))
		Expect(envValue(orgpolicy.Env, "APME_PLUGIN_LISTEN")).To(Equal("0.0.0.0:50100"))

		mounted := false
		for _, m := range orgpolicy.VolumeMounts {
			if m.MountPath == "/etc/apme-plugin" && m.ReadOnly {
				mounted = true
			}
		}
		Expect(mounted).To(BeTrue())
		for _, m := range opa.VolumeMounts {
			Expect(m.MountPath).NotTo(Equal("/etc/apme-plugin"))
		}
		volFound := false
		for _, v := range dep.Spec.Template.Spec.Volumes {
			if v.Name == "plugin-orgpolicy-config" {
				volFound = true
				Expect(v.ConfigMap.Name).To(Equal("orgpolicy-data"))
			}
		}
		Expect(volFound).To(BeTrue())

		// Second reconcile is a no-op (SSA / no drift).
		sum := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(sum).NotTo(BeEmpty())
		reconcileN(ctx, r, nn, 1)
		dep2 := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep2)).To(Succeed())
		Expect(dep2.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).To(Equal(sum))
		Expect(hasContainer(dep2, "plugin-orgpolicy")).To(BeTrue())

		// Removing plugins garbage-collects sidecars on the next roll.
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Plugins = nil
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		dep3 := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep3)).To(Succeed())
		Expect(hasContainer(dep3, "plugin-orgpolicy")).To(BeFalse())
		Expect(hasContainer(dep3, "plugin-secscan")).To(BeFalse())
		Expect(envValue(containerByName(dep3, "engine").Env, "APME_PLUGIN_ORGPOLICY_ADDRESS")).To(Equal(""))
	})

	It("does not delete managed Postgres on mode switch", func() {
		nn := types.NamespacedName{Name: "apme-switch", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-switch.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &appsv1.StatefulSet{})).To(Succeed())

		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "switch-db", Namespace: nn.Namespace},
			StringData: map[string]string{"database-url": "postgresql+asyncpg://apme:x@db:5432/apme"},
		})).To(Succeed())

		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Database.ConnectionSecretRef = apmev1alpha1.SecretKeyRef{Name: "switch-db", Key: "database-url"}
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &appsv1.StatefulSet{})).To(Succeed())
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(got.Status.Database).To(Equal(apmev1alpha1.DatabaseExternal))
	})

	It("reconciles fresh Secrets through the uncached reader when the cache lags", func() {
		nn := types.NamespacedName{Name: "apme-cache-lag", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Abbenay:  apmev1alpha1.AbbenaySpec{Enabled: true},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-cache-lag.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		lag := newLaggingClient(k8sClient)
		r := &ApmeReconciler{Client: lag, APIReader: k8sClient, Scheme: k8sClient.Scheme()}
		reconcileN(ctx, r, nn, 2)

		proxyToken := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-proxy-admin", Namespace: nn.Namespace}, proxyToken)).To(Succeed())
		Expect(proxyToken.Data["token"]).NotTo(BeEmpty())
		abbenayToken := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-abbenay", Namespace: nn.Namespace}, abbenayToken)).To(Succeed())
		dbSecret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, dbSecret)).To(Succeed())
		tlsSecret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}, tlsSecret)).To(Succeed())

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations).To(HaveKey("apme.ansible.com/config-checksum"))

		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		for _, c := range got.Status.Conditions {
			Expect(c.Reason).NotTo(Equal("ReconcileError"))
		}
	})

	It("deletes owned NetworkPolicies when disabled but preserves foreign policies", func() {
		nn := types.NamespacedName{Name: "apme-np-toggle", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-np-toggle.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		engineNP := &networkingv1.NetworkPolicy{}
		postgresNP := &networkingv1.NetworkPolicy{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-engine", Namespace: nn.Namespace}, engineNP)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, postgresNP)).To(Succeed())

		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		off := false
		cr.Spec.NetworkPolicy.Enabled = &off
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-engine", Namespace: nn.Namespace}, engineNP))).To(BeTrue())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, postgresNP))).To(BeTrue())

		foreignNN := types.NamespacedName{Name: "apme-np-foreign", Namespace: "default"}
		foreignEngine := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: foreignNN.Name + "-engine", Namespace: foreignNN.Namespace}}
		foreignPG := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: foreignNN.Name + "-postgres", Namespace: foreignNN.Namespace}}
		Expect(k8sClient.Create(ctx, foreignEngine)).To(Succeed())
		Expect(k8sClient.Create(ctx, foreignPG)).To(Succeed())
		DeferCleanup(func() {
			_ = k8sClient.Delete(ctx, foreignEngine)
			_ = k8sClient.Delete(ctx, foreignPG)
		})
		cr2 := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: foreignNN.Name, Namespace: foreignNN.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure:      apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-np-foreign.example.com"},
				NetworkPolicy: apmev1alpha1.NetworkPolicySpec{Enabled: &off},
			},
		}
		Expect(k8sClient.Create(ctx, cr2)).To(Succeed())
		reconcileN(ctx, r, foreignNN, 1)
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(foreignEngine), foreignEngine)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(foreignPG), foreignPG)).To(Succeed())
	})

	It("deletes the owned UI Service when the UI is disabled", func() {
		nn := types.NamespacedName{Name: "apme-ui-cleanup", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-ui-cleanup.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		uiService := &corev1.Service{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-ui", Namespace: nn.Namespace}, uiService)).To(Succeed())

		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		off := false
		cr.Spec.Components.UI = &off
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-ui", Namespace: nn.Namespace}, uiService))).To(BeTrue())
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(hasContainer(dep, "ui")).To(BeFalse())
	})

	It("cleans generated Abbenay resources on disable while preserving PVCs and user references", func() {
		nn := types.NamespacedName{Name: "apme-abbenay-cleanup", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Abbenay:  apmev1alpha1.AbbenaySpec{Enabled: true},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-abbenay-cleanup.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(hasContainer(dep, "abbenay")).To(BeTrue())
		token := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-abbenay", Namespace: nn.Namespace}, token)).To(Succeed())
		config := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-abbenay-config", Namespace: nn.Namespace}, config)).To(Succeed())
		pvc := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-abbenay-config", Namespace: nn.Namespace}, pvc)).To(Succeed())

		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Abbenay.Enabled = false
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(hasContainer(dep, "abbenay")).To(BeFalse())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-abbenay", Namespace: nn.Namespace}, token))).To(BeTrue())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-abbenay-config", Namespace: nn.Namespace}, config))).To(BeTrue())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-abbenay-config", Namespace: nn.Namespace}, pvc)).To(Succeed())

		userNN := types.NamespacedName{Name: "apme-abbenay-user", Namespace: "default"}
		userToken := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "user-abbenay-token", Namespace: nn.Namespace},
			StringData: map[string]string{"token": "user-token"},
		}
		userConfig := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "user-abbenay-config", Namespace: nn.Namespace},
			Data:       map[string]string{"config.yaml": "providers: []\n"},
		}
		Expect(k8sClient.Create(ctx, userToken)).To(Succeed())
		Expect(k8sClient.Create(ctx, userConfig)).To(Succeed())
		DeferCleanup(func() {
			_ = k8sClient.Delete(ctx, userToken)
			_ = k8sClient.Delete(ctx, userConfig)
		})
		cr2 := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: userNN.Name, Namespace: userNN.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Abbenay: apmev1alpha1.AbbenaySpec{
					Enabled:        true,
					TokenSecretRef: apmev1alpha1.SecretKeyRef{Name: userToken.Name, Key: "token"},
					ConfigMapRef:   apmev1alpha1.LocalObjectRef{Name: userConfig.Name},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-abbenay-user.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr2)).To(Succeed())
		reconcileN(ctx, r, userNN, 1)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: userNN.Name + "-abbenay", Namespace: userNN.Namespace}, &corev1.Secret{}))).To(BeTrue())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: userNN.Name + "-abbenay-config", Namespace: userNN.Namespace}, &corev1.ConfigMap{}))).To(BeTrue())
		Expect(k8sClient.Get(ctx, userNN, cr2)).To(Succeed())
		cr2.Spec.Abbenay.Enabled = false
		Expect(k8sClient.Update(ctx, cr2)).To(Succeed())
		reconcileN(ctx, r, userNN, 1)
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(userToken), userToken)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(userConfig), userConfig)).To(Succeed())
	})

	It("deletes the generated Postgres TLS Secret when switching to a provided Secret", func() {
		nn := types.NamespacedName{Name: "apme-tls-switch", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-tls-switch.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		generated := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}, generated)).To(Succeed())
		provided := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "provided-postgres-tls", Namespace: nn.Namespace},
			Type:       corev1.SecretTypeTLS,
			Data: map[string][]byte{
				"tls.crt": append([]byte(nil), generated.Data["tls.crt"]...),
				"tls.key": append([]byte(nil), generated.Data["tls.key"]...),
				"ca.crt":  append([]byte(nil), generated.Data["ca.crt"]...),
			},
		}
		Expect(k8sClient.Create(ctx, provided)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, provided) })

		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Database.Postgres.TLS.SecretName = provided.Name
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}, generated))).To(BeTrue())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(provided), provided)).To(Succeed())
		Expect(provided.OwnerReferences).To(BeEmpty())

		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		found := false
		for _, v := range sts.Spec.Template.Spec.Volumes {
			if v.Name == "postgres-tls-src" {
				found = true
				Expect(v.Secret).NotTo(BeNil())
				Expect(v.Secret.SecretName).To(Equal(provided.Name))
			}
		}
		Expect(found).To(BeTrue())
	})

	It("keeps the leftover Postgres warning until every managed Postgres object is gone", func() {
		nn := types.NamespacedName{Name: "apme-leftover", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-leftover.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 1)
		external := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "leftover-external-db", Namespace: nn.Namespace},
			StringData: map[string]string{"database-url": "postgresql+asyncpg://apme:x@db:5432/apme"},
		}
		Expect(k8sClient.Create(ctx, external)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, external) })
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Database.ConnectionSecretRef = apmev1alpha1.SecretKeyRef{Name: external.Name, Key: "database-url"}
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())

		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		Expect(k8sClient.Delete(ctx, sts)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(got.Status.Conditions).To(ContainElement(And(
			HaveField("Type", "Degraded"),
			HaveField("Status", metav1.ConditionTrue),
			HaveField("Reason", "LeftoverManagedPostgres"),
		)))

		for _, obj := range []client.Object{
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-postgres", Namespace: nn.Namespace}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-postgres", Namespace: nn.Namespace}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-postgres-ssl", Namespace: nn.Namespace}},
			&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-postgres", Namespace: nn.Namespace}},
		} {
			Expect(k8sClient.Delete(ctx, obj)).To(Succeed())
		}
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		for _, c := range got.Status.Conditions {
			if c.Type == "Degraded" {
				Expect(c.Reason).NotTo(Equal("LeftoverManagedPostgres"))
			}
		}
	})
})
