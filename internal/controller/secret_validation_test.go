package controller

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/manifests/postgres"
	"github.com/ansible/apme-operator/internal/resolve"
)

var _ = Describe("Secret rotation and validation", func() {
	ctx := context.Background()

	AfterEach(func() {
		list := &apmev1alpha1.ApmeList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace("default"))).To(Succeed())
		for i := range list.Items {
			_ = k8sClient.Delete(ctx, &list.Items[i])
		}
	})

	It("rolls the Deployment when referenced Secret content changes and is a no-op when unchanged", func() {
		nn := types.NamespacedName{Name: "apme-sec-rotate", Namespace: "default"}
		dbSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-sec-rotate-db", Namespace: nn.Namespace},
			StringData: map[string]string{
				"database-url": "postgresql+asyncpg://apme:one@db:5432/apme",
			},
		}
		Expect(k8sClient.Create(ctx, dbSecret)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, dbSecret) })

		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					ConnectionSecretRef: apmev1alpha1.SecretKeyRef{Name: dbSecret.Name, Key: "database-url"},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-rotate.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		initial := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]

		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).To(Equal(initial))

		current := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(dbSecret), current)).To(Succeed())
		current.Data["database-url"] = []byte("postgresql+asyncpg://apme:two@db:5432/apme")
		Expect(k8sClient.Update(ctx, current)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).NotTo(Equal(initial))
	})

	It("rolls both Deployment and managed Postgres StatefulSet when generated TLS Secret content changes", func() {
		nn := types.NamespacedName{Name: "apme-sec-mtls", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-mtls.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := &ApmeReconciler{Client: newLaggingClient(k8sClient), APIReader: k8sClient, Scheme: k8sClient.Scheme()}
		reconcileN(ctx, r, nn, 2)

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		depInitial := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(depInitial).NotTo(BeEmpty())
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		stsInitial := sts.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(stsInitial).NotTo(BeEmpty())

		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).To(Equal(depInitial))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sts), sts)).To(Succeed())
		Expect(sts.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).To(Equal(stsInitial))

		tlsSec := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}, tlsSec)).To(Succeed())
		tlsSec.Data["tls.crt"] = []byte("rotated-certificate")
		Expect(k8sClient.Update(ctx, tlsSec)).To(Succeed())

		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		depRotated := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(depRotated).NotTo(Equal(depInitial))
		Expect(depRotated).NotTo(ContainSubstring("rotated-certificate"))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sts), sts)).To(Succeed())
		stsRotated := sts.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(stsRotated).NotTo(Equal(stsInitial))
		Expect(stsRotated).NotTo(ContainSubstring("rotated-certificate"))
	})

	It("rolls both Deployment and managed Postgres StatefulSet when provided TLS Secret content changes", func() {
		nn := types.NamespacedName{Name: "apme-sec-btls", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					Postgres: apmev1alpha1.PostgresSpec{
						TLS: apmev1alpha1.PostgresTLSSpec{SecretName: "apme-sec-btls-provided"},
					},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-btls.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		d := resolve.From(cr)
		now := time.Now()
		initial := issueTLSData(d, now.Add(-time.Hour), now.Add(365*24*time.Hour),
			now.Add(-time.Hour), now.Add(200*24*time.Hour), postgres.ServiceHostnames(d))
		tlsSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-sec-btls-provided", Namespace: nn.Namespace},
			Data:       initial,
		}
		Expect(k8sClient.Create(ctx, tlsSec)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, tlsSec) })
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		depInitial := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(depInitial).NotTo(BeEmpty())
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		stsInitial := sts.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(stsInitial).NotTo(BeEmpty())

		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).To(Equal(depInitial))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sts), sts)).To(Succeed())
		Expect(sts.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).To(Equal(stsInitial))

		current := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tlsSec), current)).To(Succeed())
		rotated := issueTLSData(d, now.Add(-time.Hour), now.Add(365*24*time.Hour),
			now.Add(-time.Hour), now.Add(250*24*time.Hour), postgres.ServiceHostnames(d))
		current.Data = rotated
		current.StringData = nil
		Expect(k8sClient.Update(ctx, current)).To(Succeed())

		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		depRotated := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(depRotated).NotTo(Equal(depInitial))
		Expect(depRotated).NotTo(ContainSubstring(string(rotated["tls.key"])))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sts), sts)).To(Succeed())
		stsRotated := sts.Spec.Template.Annotations["apme.ansible.com/config-checksum"]
		Expect(stsRotated).NotTo(Equal(stsInitial))
		Expect(stsRotated).NotTo(ContainSubstring(string(rotated["tls.key"])))
	})

	It("rolls the Deployment when a provided Abbenay token key changes", func() {
		nn := types.NamespacedName{Name: "apme-sec-abb", Namespace: "default"}
		tokenSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-sec-abb-token", Namespace: nn.Namespace},
			StringData: map[string]string{"api-token": "first-token"},
		}
		Expect(k8sClient.Create(ctx, tokenSecret)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, tokenSecret) })

		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Abbenay: apmev1alpha1.AbbenaySpec{
					Enabled:        true,
					TokenSecretRef: apmev1alpha1.SecretKeyRef{Name: tokenSecret.Name, Key: "api-token"},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-abb.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		initial := dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]

		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).To(Equal(initial))

		current := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tokenSecret), current)).To(Succeed())
		current.Data["api-token"] = []byte("second-token")
		Expect(k8sClient.Update(ctx, current)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"]).NotTo(Equal(initial))
	})

	It("rejects unowned generated Secrets instead of adopting or mutating them", func() {
		By("rejecting an unowned managed Postgres Secret")
		nn := types.NamespacedName{Name: "apme-sec-pgcoll", Namespace: "default"}
		collidingPG := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-postgres", Namespace: nn.Namespace},
			StringData: map[string]string{
				"username":     "apme",
				"password":     "pw",
				"database":     "apme",
				"database-url": "postgresql+asyncpg://apme:pw@db:5432/apme?sslmode=require",
			},
		}
		Expect(k8sClient.Create(ctx, collidingPG)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, collidingPG) })

		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-pgcoll.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("postgres secret"))
		Expect(err.Error()).To(ContainSubstring("must be controlled by this Apme instance"))

		got := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: collidingPG.Name, Namespace: nn.Namespace}, got)).To(Succeed())
		Expect(string(got.Data["database-url"])).To(ContainSubstring("sslmode=require"))
		Expect(string(got.Data["database-url"])).NotTo(ContainSubstring("ssl=verify-full"))

		By("generating an owned managed Postgres Secret once the collision is removed")
		Expect(k8sClient.Delete(ctx, collidingPG)).To(Succeed())
		reconcileN(ctx, r, nn, 2)
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: collidingPG.Name, Namespace: nn.Namespace}, got)).To(Succeed())
		Expect(got.OwnerReferences).To(HaveLen(1))
		Expect(got.OwnerReferences[0].UID).To(Equal(cr.UID))
		Expect(string(got.Data["database-url"])).To(ContainSubstring("ssl=verify-full"))

		By("rejecting an unowned generated Abbenay token Secret")
		nnAbb := types.NamespacedName{Name: "apme-sec-abbcoll", Namespace: "default"}
		collidingAbb := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: nnAbb.Name + "-abbenay", Namespace: nnAbb.Namespace},
			StringData: map[string]string{"token": "pre-existing"},
		}
		Expect(k8sClient.Create(ctx, collidingAbb)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, collidingAbb) })
		crAbb := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nnAbb.Name, Namespace: nnAbb.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Abbenay:  apmev1alpha1.AbbenaySpec{Enabled: true},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-abbcoll.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, crAbb)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nnAbb})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("abbenay token secret"))
		Expect(err.Error()).To(ContainSubstring("must be controlled by this Apme instance"))

		By("rejecting an unowned generated Postgres TLS Secret")
		nnTLS := types.NamespacedName{Name: "apme-sec-tlscoll", Namespace: "default"}
		collidingTLS := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: nnTLS.Name + "-postgres-tls", Namespace: nnTLS.Namespace},
			Data: map[string][]byte{
				"tls.crt": []byte("cert"),
				"tls.key": []byte("key"),
				"ca.crt":  []byte("ca"),
			},
		}
		Expect(k8sClient.Create(ctx, collidingTLS)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, collidingTLS) })
		crTLS := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nnTLS.Name, Namespace: nnTLS.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-tlscoll.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, crTLS)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nnTLS})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("postgres TLS secret"))
		Expect(err.Error()).To(ContainSubstring("must be controlled by this Apme instance"))
	})

	It("validates required keys on managed and provided Secrets", func() {
		By("rejecting an owned managed Postgres Secret with a missing key")
		nn := types.NamespacedName{Name: "apme-sec-missing", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-missing.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)
		pgSec := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, pgSec)).To(Succeed())
		delete(pgSec.Data, "password")
		Expect(k8sClient.Update(ctx, pgSec)).To(Succeed())
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("password"))
		Expect(err.Error()).To(ContainSubstring("non-empty"))

		By("rejecting an external database Secret with a missing or empty configured key")
		nnExt := types.NamespacedName{Name: "apme-sec-extmissing", Namespace: "default"}
		extSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-sec-extmissing-db", Namespace: nnExt.Namespace},
			StringData: map[string]string{"other": "value"},
		}
		Expect(k8sClient.Create(ctx, extSec)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, extSec) })
		crExt := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nnExt.Name, Namespace: nnExt.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					ConnectionSecretRef: apmev1alpha1.SecretKeyRef{Name: extSec.Name, Key: "database-url"},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-extmissing.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, crExt)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nnExt})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(extSec.Name))
		Expect(err.Error()).To(ContainSubstring("database-url"))
		Expect(err.Error()).To(ContainSubstring("non-empty"))

		currentExt := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(extSec), currentExt)).To(Succeed())
		currentExt.Data["database-url"] = []byte("")
		Expect(k8sClient.Update(ctx, currentExt)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nnExt})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("database-url"))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(extSec), currentExt)).To(Succeed())
		currentExt.Data["database-url"] = []byte("postgresql+asyncpg://apme:x@db:5432/apme")
		Expect(k8sClient.Update(ctx, currentExt)).To(Succeed())
		reconcileN(ctx, r, nnExt, 2)

		By("rejecting a provided Abbenay token Secret with a missing configured key")
		nnAbb := types.NamespacedName{Name: "apme-sec-abbmissing", Namespace: "default"}
		abbSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-sec-abbmissing-token", Namespace: nnAbb.Namespace},
			StringData: map[string]string{"wrong-key": "value"},
		}
		Expect(k8sClient.Create(ctx, abbSec)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, abbSec) })
		crAbb := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nnAbb.Name, Namespace: nnAbb.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Abbenay: apmev1alpha1.AbbenaySpec{
					Enabled:        true,
					TokenSecretRef: apmev1alpha1.SecretKeyRef{Name: abbSec.Name, Key: "api-token"},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-abbmissing.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, crAbb)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nnAbb})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(abbSec.Name))
		Expect(err.Error()).To(ContainSubstring("api-token"))
		Expect(err.Error()).To(ContainSubstring("non-empty"))

		currentAbb := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(abbSec), currentAbb)).To(Succeed())
		currentAbb.Data["api-token"] = []byte("token-value")
		Expect(k8sClient.Update(ctx, currentAbb)).To(Succeed())
		reconcileN(ctx, r, nnAbb, 2)
	})

	It("validates provided Postgres TLS Secret keys without requiring ownership", func() {
		nn := types.NamespacedName{Name: "apme-sec-tls", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					Postgres: apmev1alpha1.PostgresSpec{
						TLS: apmev1alpha1.PostgresTLSSpec{SecretName: "apme-sec-tls-provided"},
					},
				},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-tls.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		d := resolve.From(cr)
		now := time.Now()
		valid := issueTLSData(d, now.Add(-time.Hour), now.Add(365*24*time.Hour),
			now.Add(-time.Hour), now.Add(200*24*time.Hour), postgres.ServiceHostnames(d))
		tlsSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-sec-tls-provided", Namespace: nn.Namespace},
			Data:       map[string][]byte{"tls.crt": valid["tls.crt"]},
		}
		Expect(k8sClient.Create(ctx, tlsSec)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, tlsSec) })
		r := newReconciler()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("must contain tls.crt, tls.key, and ca.crt"))

		current := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tlsSec), current)).To(Succeed())
		current.Data = valid
		current.StringData = nil
		Expect(k8sClient.Update(ctx, current)).To(Succeed())
		reconcileN(ctx, r, nn, 2)
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tlsSec), current)).To(Succeed())
		Expect(current.OwnerReferences).To(BeEmpty())
	})

	It("redacts database URL credentials from reconcile errors and status conditions", func() {
		nn := types.NamespacedName{Name: "apme-sec-redact", Namespace: "default"}
		const password = "topsecret-db-password-42"
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-sec-redact.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		sec := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sec)).To(Succeed())
		sec.Data["database-url"] = []byte("postgresql+asyncpg://apme:" + password + "%zz@db:5432/apme")
		Expect(k8sClient.Update(ctx, sec)).To(Succeed())

		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("invalid postgres database URL"))
		Expect(err.Error()).NotTo(ContainSubstring(password))

		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		for _, c := range got.Status.Conditions {
			Expect(c.Message).NotTo(ContainSubstring(password), c.Type)
		}
	})

	It("reports DatabaseReady for external databases only with a live, non-empty configured key", func() {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-sec-l10-db", Namespace: "default"},
			StringData: map[string]string{
				"database-url": "postgresql+asyncpg://apme:x@db:5432/apme",
			},
		}
		Expect(k8sClient.Create(ctx, sec)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, sec) })

		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-sec-l10", Namespace: "default"},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					ConnectionSecretRef: apmev1alpha1.SecretKeyRef{Name: sec.Name, Key: "database-url"},
				},
			},
		}
		d := resolve.From(cr)
		r := newReconciler()

		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: cr.Name, Namespace: cr.Namespace},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "apme-sec-l10"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "apme-sec-l10"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "gateway", Image: "example/gateway:test"}}},
				},
			},
		}
		Expect(k8sClient.Create(ctx, dep)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, dep) })
		dep.Status.ObservedGeneration = dep.Generation
		dep.Status.Replicas = 1
		dep.Status.UpdatedReplicas = 1
		dep.Status.ReadyReplicas = 1
		Expect(k8sClient.Status().Update(ctx, dep)).To(Succeed())

		ready, msg := r.databaseReady(ctx, d)
		Expect(ready).To(BeTrue(), msg)
		Expect(msg).To(ContainSubstring("external database"))

		current := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sec), current)).To(Succeed())
		delete(current.Data, "database-url")
		Expect(k8sClient.Update(ctx, current)).To(Succeed())
		ready, msg = r.databaseReady(ctx, d)
		Expect(ready).To(BeFalse())
		Expect(msg).To(ContainSubstring("must contain a non-empty"))
		Expect(msg).To(ContainSubstring("database-url"))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sec), current)).To(Succeed())
		current.Data = map[string][]byte{"database-url": []byte("")}
		Expect(k8sClient.Update(ctx, current)).To(Succeed())
		ready, msg = r.databaseReady(ctx, d)
		Expect(ready).To(BeFalse())
		Expect(msg).To(ContainSubstring("database-url"))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sec), current)).To(Succeed())
		current.Data["database-url"] = []byte("postgresql+asyncpg://apme:x@db:5432/apme")
		current.Finalizers = []string{"test.apme/finalizer"}
		Expect(k8sClient.Update(ctx, current)).To(Succeed())
		Expect(k8sClient.Delete(ctx, current)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sec), current)).To(Succeed())
		Expect(current.DeletionTimestamp.IsZero()).To(BeFalse())
		ready, msg = r.databaseReady(ctx, d)
		Expect(ready).To(BeFalse())
		Expect(msg).To(ContainSubstring("being deleted"))

		current.Finalizers = nil
		Expect(k8sClient.Update(ctx, current)).To(Succeed())

		missing := resolve.From(&apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: "apme-sec-l10", Namespace: "default"},
			Spec: apmev1alpha1.ApmeSpec{
				Database: apmev1alpha1.DatabaseSpec{
					ConnectionSecretRef: apmev1alpha1.SecretKeyRef{Name: "apme-sec-l10-absent", Key: "database-url"},
				},
			},
		})
		ready, msg = r.databaseReady(ctx, missing)
		Expect(ready).To(BeFalse())
		Expect(msg).To(ContainSubstring("not found"))
	})
})
