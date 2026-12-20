package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/manifests/postgres"
	"github.com/ansible/apme-operator/internal/resolve"
)

func issueTLSData(d resolve.Desired, caNotBefore, caNotAfter, leafNotBefore, leafNotAfter time.Time, dnsNames []string) map[string][]byte {
	GinkgoHelper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Expect(err).NotTo(HaveOccurred())
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Expect(err).NotTo(HaveOccurred())
	caSerial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	Expect(err).NotTo(HaveOccurred())
	caTpl := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: d.Name + "-postgres-ca"},
		NotBefore:             caNotBefore,
		NotAfter:              caNotAfter,
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	Expect(err).NotTo(HaveOccurred())
	caCert, err := x509.ParseCertificate(caDER)
	Expect(err).NotTo(HaveOccurred())
	leafSerial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	Expect(err).NotTo(HaveOccurred())
	leafTpl := &x509.Certificate{
		SerialNumber: leafSerial,
		Subject:      pkix.Name{CommonName: d.Name + "-postgres"},
		NotBefore:    leafNotBefore,
		NotAfter:     leafNotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTpl, caCert, &serverKey.PublicKey, caKey)
	Expect(err).NotTo(HaveOccurred())
	serverKeyDER, err := x509.MarshalECPrivateKey(serverKey)
	Expect(err).NotTo(HaveOccurred())
	return map[string][]byte{
		"tls.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		"tls.key": pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: serverKeyDER}),
		"ca.crt":  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
	}
}

func postgresAnnotations(dep *appsv1.Deployment, sts *appsv1.StatefulSet) (string, string) {
	return dep.Spec.Template.Annotations["apme.ansible.com/config-checksum"],
		sts.Spec.Template.Annotations[postgres.ChecksumAnnotation]
}

var _ = Describe("Managed Postgres TLS lifecycle", func() {
	ctx := context.Background()

	It("rolls Gateway and Postgres when TLS Secret content changes", func() {
		nn := types.NamespacedName{Name: "apme-tls-roll", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-tls-roll.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cr) })
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		dep := &appsv1.Deployment{}
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		depSum, stsSum := postgresAnnotations(dep, sts)
		Expect(depSum).NotTo(BeEmpty())
		Expect(stsSum).NotTo(BeEmpty())

		tlsKey := types.NamespacedName{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}
		tlsSec := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, tlsKey, tlsSec)).To(Succeed())
		Expect(tlsSec.Data).NotTo(HaveKey("ca.key"))
		By("stripping legacy ca.key and extra keys from the operator-generated Secret")
		tlsSec.Data["ca.key"] = []byte("legacy-ca-key")
		tlsSec.Data["unexpected"] = []byte("extra")
		Expect(k8sClient.Update(ctx, tlsSec)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, tlsKey, tlsSec)).To(Succeed())
		Expect(tlsSec.Data).NotTo(HaveKey("ca.key"))
		Expect(tlsSec.Data).NotTo(HaveKey("unexpected"))
		d := resolve.From(cr)
		replacement, err := postgres.NewTLSSecret(d)
		Expect(err).NotTo(HaveOccurred())
		tlsSec.Data = replacement.Data
		tlsSec.StringData = nil
		Expect(k8sClient.Update(ctx, tlsSec)).To(Succeed())
		reconcileN(ctx, r, nn, 1)

		dep2 := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep2)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		newDepSum, newStsSum := postgresAnnotations(dep2, sts)
		Expect(newDepSum).NotTo(Equal(depSum))
		Expect(newStsSum).NotTo(Equal(stsSum))
		Expect(newStsSum).To(Equal(postgres.TLSMaterialHash(replacement)))
		for _, ann := range []string{newDepSum, newStsSum} {
			Expect(ann).NotTo(ContainSubstring(string(tlsSec.Data["tls.key"])))
		}
	})

	It("renews generated Postgres TLS before expiry and regenerates expired material", func() {
		nn := types.NamespacedName{Name: "apme-tls-renew", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-tls-renew.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cr) })
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		dep := &appsv1.Deployment{}
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		initialDepSum, initialStsSum := postgresAnnotations(dep, sts)

		key := types.NamespacedName{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}
		tlsSec := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, tlsSec)).To(Succeed())
		d := resolve.From(cr)
		now := time.Now()
		expiring := issueTLSData(d,
			now.Add(-time.Hour), now.Add(365*24*time.Hour),
			now.Add(-time.Hour), now.Add(5*24*time.Hour),
			postgres.ServiceHostnames(d))
		tlsSec.Data = expiring
		tlsSec.StringData = nil
		Expect(k8sClient.Update(ctx, tlsSec)).To(Succeed())
		reconcileN(ctx, r, nn, 1)

		renewed := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, renewed)).To(Succeed())
		Expect(renewed.Data).NotTo(HaveKey("ca.key"))
		info, err := postgres.ValidateTLSSecret(d, renewed)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.LeafExpiresAt.After(time.Now().Add(300 * 24 * time.Hour))).To(BeTrue())
		Expect(postgres.TLSMaterialHash(renewed)).NotTo(Equal(postgres.TLSMaterialHash(&corev1.Secret{Data: expiring})))
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		renewedDepSum, renewedStsSum := postgresAnnotations(dep, sts)
		Expect(renewedDepSum).NotTo(Equal(initialDepSum))
		Expect(renewedStsSum).NotTo(Equal(initialStsSum))

		expired := issueTLSData(d,
			now.Add(-2*time.Hour), now.Add(365*24*time.Hour),
			now.Add(-2*time.Hour), now.Add(-time.Hour),
			postgres.ServiceHostnames(d))
		Expect(k8sClient.Get(ctx, key, tlsSec)).To(Succeed())
		tlsSec.Data = expired
		tlsSec.StringData = nil
		Expect(k8sClient.Update(ctx, tlsSec)).To(Succeed())
		reconcileN(ctx, r, nn, 1)

		regenerated := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, regenerated)).To(Succeed())
		info, err = postgres.ValidateTLSSecret(d, regenerated)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.LeafExpiresAt.After(time.Now().Add(300 * 24 * time.Hour))).To(BeTrue())
		Expect(postgres.TLSMaterialHash(regenerated)).NotTo(Equal(postgres.TLSMaterialHash(renewed)))
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		expiredDepSum, expiredStsSum := postgresAnnotations(dep, sts)
		Expect(expiredDepSum).NotTo(Equal(renewedDepSum))
		Expect(expiredStsSum).NotTo(Equal(renewedStsSum))
	})

	It("accepts valid expiring user-provided Postgres TLS Secret and rolls on rotation", func() {
		nn := types.NamespacedName{Name: "apme-tls-custom-ok", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-tls-custom-ok.example.com"},
			},
		}
		cr.Spec.Database.Postgres.TLS.SecretName = "custom-ok-postgres-tls"
		d := resolve.From(cr)
		now := time.Now()
		initial := issueTLSData(d,
			now.Add(-time.Hour), now.Add(365*24*time.Hour),
			now.Add(-time.Hour), now.Add(5*24*time.Hour),
			postgres.ServiceHostnames(d))
		custom := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "custom-ok-postgres-tls", Namespace: nn.Namespace},
			Type:       corev1.SecretTypeTLS,
			Data:       initial,
		}
		Expect(k8sClient.Create(ctx, custom)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, custom) })
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cr) })
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		dep := &appsv1.Deployment{}
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		depSum, stsSum := postgresAnnotations(dep, sts)
		Expect(depSum).NotTo(BeEmpty())
		Expect(stsSum).To(Equal(postgres.TLSMaterialHash(custom)))

		rotated := issueTLSData(d,
			now.Add(-time.Hour), now.Add(365*24*time.Hour),
			now.Add(-time.Hour), now.Add(200*24*time.Hour),
			postgres.ServiceHostnames(d))
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: custom.Name, Namespace: custom.Namespace}, custom)).To(Succeed())
		custom.Data = rotated
		custom.StringData = nil
		Expect(k8sClient.Update(ctx, custom)).To(Succeed())
		reconcileN(ctx, r, nn, 1)

		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		newDepSum, newStsSum := postgresAnnotations(dep, sts)
		Expect(newDepSum).NotTo(Equal(depSum))
		Expect(newStsSum).NotTo(Equal(stsSum))
		Expect(newStsSum).To(Equal(postgres.TLSMaterialHash(custom)))
	})

	It("rejects expired user-provided Postgres TLS Secret material", func() {
		nn := types.NamespacedName{Name: "apme-tls-custom", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-tls-custom.example.com"},
			},
		}
		cr.Spec.Database.Postgres.TLS.SecretName = "custom-postgres-tls"
		d := resolve.From(cr)
		now := time.Now()
		expired := issueTLSData(d,
			now.Add(-2*time.Hour), now.Add(365*24*time.Hour),
			now.Add(-2*time.Hour), now.Add(-time.Hour),
			postgres.ServiceHostnames(d))
		custom := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "custom-postgres-tls", Namespace: nn.Namespace},
			Type:       corev1.SecretTypeTLS,
			Data:       expired,
		}
		Expect(k8sClient.Create(ctx, custom)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, custom) })
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cr) })
		r := newReconciler()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("expired"))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &appsv1.StatefulSet{}))).To(BeTrue())
		got := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "custom-postgres-tls", Namespace: nn.Namespace}, got)).To(Succeed())
		Expect(got.Data).To(Equal(expired))
	})

	It("regenerates invalid operator-generated Postgres TLS Secret material", func() {
		nn := types.NamespacedName{Name: "apme-tls-corrupt", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-tls-corrupt.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cr) })
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		key := types.NamespacedName{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}
		tlsSec := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, tlsSec)).To(Succeed())
		originalHash := postgres.TLSMaterialHash(tlsSec)
		d := resolve.From(cr)

		By("corrupting generated tls.crt")
		tlsSec.Data["tls.crt"] = []byte("not a pem")
		tlsSec.StringData = nil
		Expect(k8sClient.Update(ctx, tlsSec)).To(Succeed())
		reconcileN(ctx, r, nn, 1)

		repaired := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, repaired)).To(Succeed())
		info, err := postgres.ValidateTLSSecret(d, repaired)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.LeafExpiresAt.After(time.Now().Add(300 * 24 * time.Hour))).To(BeTrue())
		Expect(postgres.TLSMaterialHash(repaired)).NotTo(Equal(originalHash))

		By("replacing generated material with a certificate missing required SANs")
		now := time.Now()
		badSAN := issueTLSData(d,
			now.Add(-time.Hour), now.Add(365*24*time.Hour),
			now.Add(-time.Hour), now.Add(200*24*time.Hour),
			postgres.ServiceHostnames(d)[:1])
		Expect(k8sClient.Get(ctx, key, repaired)).To(Succeed())
		repaired.Data = badSAN
		repaired.StringData = nil
		Expect(k8sClient.Update(ctx, repaired)).To(Succeed())
		reconcileN(ctx, r, nn, 1)

		regenerated := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, regenerated)).To(Succeed())
		_, err = postgres.ValidateTLSSecret(d, regenerated)
		Expect(err).NotTo(HaveOccurred())
		Expect(postgres.TLSMaterialHash(regenerated)).NotTo(Equal(postgres.TLSMaterialHash(&corev1.Secret{Data: badSAN})))
	})

	It("leaves a non-owned Secret at the generated Postgres TLS name untouched", func() {
		nn := types.NamespacedName{Name: "apme-tls-foreign", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-tls-foreign.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cr) })
		d := resolve.From(cr)
		now := time.Now()
		foreignData := issueTLSData(d,
			now.Add(-time.Hour), now.Add(365*24*time.Hour),
			now.Add(-time.Hour), now.Add(5*24*time.Hour),
			postgres.ServiceHostnames(d))
		foreignData["ca.key"] = []byte("legacy-ca-key")
		key := types.NamespacedName{Name: d.PostgresTLSSecretName, Namespace: nn.Namespace}
		foreign := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Type:       corev1.SecretTypeTLS,
			Data:       foreignData,
		}
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, foreign) })

		r := newReconciler()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("not controlled by this Apme instance"))

		got := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		Expect(got.OwnerReferences).To(BeEmpty())
		Expect(got.Data).To(HaveKeyWithValue("ca.key", []byte("legacy-ca-key")))
		Expect(got.Data).To(Equal(foreignData))
		err = k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &appsv1.StatefulSet{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		By("also refusing to replace corrupt non-owned material")
		corrupt := map[string][]byte{
			"tls.crt": []byte("not a pem"),
			"tls.key": []byte("bad"),
			"ca.crt":  []byte("bad"),
			"ca.key":  []byte("legacy-ca-key"),
		}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		got.Data = corrupt
		got.StringData = nil
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("not controlled by this Apme instance"))
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		Expect(got.Data).To(Equal(corrupt))
		err = k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &appsv1.StatefulSet{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})
})

var _ = Describe("Managed Postgres credential retention", func() {
	ctx := context.Background()

	It("refuses to regenerate credentials when the StatefulSet still exists", func() {
		nn := types.NamespacedName{Name: "apme-cred-sts", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-cred-sts.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, cr) })
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		credKey := types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}
		cred := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, credKey, cred)).To(Succeed())
		Expect(cred.Data["password"]).NotTo(BeEmpty())
		Expect(k8sClient.Delete(ctx, cred)).To(Succeed())

		result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(requeueStatus))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, credKey, &corev1.Secret{}))).To(BeTrue())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, &appsv1.StatefulSet{})).To(Succeed())
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(got.Status.Conditions).To(ContainElement(And(
			HaveField("Type", "Degraded"),
			HaveField("Status", metav1.ConditionTrue),
			HaveField("Message", And(ContainSubstring("refusing to generate a new password"), ContainSubstring("StatefulSet"))),
		)))
	})

	It("refuses to regenerate credentials when only a retained data PVC remains", func() {
		nn := types.NamespacedName{Name: "apme-cred-pvc", Namespace: "default"}
		makeCR := func() *apmev1alpha1.Apme {
			return &apmev1alpha1.Apme{
				ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
				Spec: apmev1alpha1.ApmeSpec{
					Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-cred-pvc.example.com"},
				},
			}
		}
		cr := makeCR()
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		credKey := types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}
		Expect(k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: credKey.Name, Namespace: credKey.Namespace}})).To(Succeed())
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		Expect(k8sClient.Delete(ctx, sts)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cr)).To(Succeed())
		tlsSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: nn.Name + "-postgres-tls", Namespace: nn.Namespace}}
		Expect(k8sClient.Delete(ctx, tlsSecret)).To(Succeed())

		pvcName := "data-" + nn.Name + "-postgres-0"
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: pvcName, Namespace: nn.Namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		}
		Expect(k8sClient.Create(ctx, pvc)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, pvc) })

		Expect(k8sClient.Create(ctx, makeCR())).To(Succeed())
		result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(requeueStatus))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, credKey, &corev1.Secret{}))).To(BeTrue())
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(got.Status.Conditions).To(ContainElement(And(
			HaveField("Type", "Degraded"),
			HaveField("Status", metav1.ConditionTrue),
			HaveField("Message", And(ContainSubstring("refusing to generate a new password"), ContainSubstring("retained PVC"))),
		)))
	})
})
