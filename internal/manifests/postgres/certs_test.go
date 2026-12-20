package postgres

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ansible/apme-operator/internal/resolve"
)

func testDesired() resolve.Desired {
	return resolve.Desired{
		Name:                  "apme",
		Namespace:             "apme-dev",
		PostgresTLSSecretName: "apme-postgres-tls",
		PostgresSize:          resource.MustParse("1Gi"),
	}
}

func TestNewTLSSecretSANs(t *testing.T) {
	sec, err := NewTLSSecret(testDesired())
	if err != nil {
		t.Fatal(err)
	}
	if !HasTLSMaterial(sec) {
		t.Fatal("missing tls material")
	}
	block, _ := pem.Decode(sec.Data["tls.crt"])
	if block == nil {
		t.Fatal("tls.crt not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"apme-postgres",
		"apme-postgres.apme-dev",
		"apme-postgres.apme-dev.svc",
		"apme-postgres.apme-dev.svc.cluster.local",
	}
	for _, h := range want {
		found := false
		for _, dns := range cert.DNSNames {
			if dns == h {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing SAN %q in %v", h, cert.DNSNames)
		}
	}
}

func TestWithVerifyFullTLS(t *testing.T) {
	got, err := WithVerifyFullTLS("postgresql+asyncpg://apme:x@apme-postgres.apme-dev.svc:5432/apme")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "ssl=verify-full") {
		t.Fatalf("expected ssl=verify-full in %q", got)
	}
	if strings.Contains(got, "sslmode=") {
		t.Fatalf("did not expect sslmode in %q", got)
	}
	got2, err := WithVerifyFullTLS(got)
	if err != nil {
		t.Fatal(err)
	}
	if got2 != got {
		t.Fatalf("idempotent expected, got %q vs %q", got2, got)
	}
	fromLibpq, err := WithVerifyFullTLS("postgresql+asyncpg://apme:x@apme-postgres.apme-dev.svc:5432/apme?sslmode=verify-full")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fromLibpq, "ssl=verify-full") || strings.Contains(fromLibpq, "sslmode=") {
		t.Fatalf("expected sslmode remapped to ssl only, got %q", fromLibpq)
	}
}

func TestWithVerifyFullTLSRedactsCredentials(t *testing.T) {
	const password = "super-secret-password"
	_, err := WithVerifyFullTLS("postgresql+asyncpg://apme:" + password + "%zz@db:5432/apme")
	if err == nil {
		t.Fatal("expected malformed URL to return an error")
	}
	if strings.Contains(err.Error(), password) {
		t.Fatalf("parse error leaked password: %q", err.Error())
	}
}

func TestNewSecretIncludesVerifyFull(t *testing.T) {
	d := testDesired()
	d.DatabaseSecretName = "apme-postgres"
	sec, err := NewSecret(d)
	if err != nil {
		t.Fatal(err)
	}
	u := sec.StringData["database-url"]
	if !strings.Contains(u, "ssl=verify-full") {
		t.Fatalf("url missing ssl=: %s", u)
	}
	if strings.Contains(u, "sslmode=") {
		t.Fatalf("did not expect sslmode in %s", u)
	}
}

func TestNewTLSSecretDoesNotPersistCAKey(t *testing.T) {
	sec, err := NewTLSSecret(testDesired())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sec.Data["ca.key"]; ok {
		t.Fatal("generated workload Secret must not include ca.key")
	}
	if _, ok := sec.StringData["ca.key"]; ok {
		t.Fatal("generated workload Secret StringData must not include ca.key")
	}
	info, err := ValidateTLSSecret(testDesired(), sec)
	if err != nil {
		t.Fatalf("generated Secret failed validation: %v", err)
	}
	if !info.LeafExpiresAt.After(time.Now().Add(300 * 24 * time.Hour)) {
		t.Fatalf("unexpected generated leaf expiry %s", info.LeafExpiresAt)
	}
}

func TestTLSMaterialHashChangesWithContent(t *testing.T) {
	d := testDesired()
	a, err := NewTLSSecret(d)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewTLSSecret(d)
	if err != nil {
		t.Fatal(err)
	}
	ha := TLSMaterialHash(a)
	if ha != TLSMaterialHash(a) {
		t.Fatal("hash must be stable for identical content")
	}
	if ha == TLSMaterialHash(b) {
		t.Fatal("hash must change for a new certificate/key pair")
	}
	for _, key := range []string{"ca.crt", "tls.crt", "tls.key"} {
		changed := a.DeepCopy()
		changed.Data[key] = append([]byte{}, changed.Data[key]...)
		changed.Data[key] = append(changed.Data[key], '\n')
		if TLSMaterialHash(changed) == ha {
			t.Fatalf("hash did not change after %s changed", key)
		}
	}
	if strings.Contains(ha, string(a.Data["tls.key"])) {
		t.Fatal("hash must not expose private key material")
	}
}

func TestValidateTLSSecretRejectsInvalidMaterial(t *testing.T) {
	d := testDesired()
	valid, err := NewTLSSecret(d)
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewTLSSecret(d)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		mutate func(*corev1.Secret)
		want   string
	}{
		{"missing ca", func(s *corev1.Secret) { delete(s.Data, "ca.crt") }, "must contain tls.crt, tls.key, and ca.crt"},
		{"invalid cert", func(s *corev1.Secret) { s.Data["tls.crt"] = []byte("not a pem") }, "tls.crt"},
		{"invalid key", func(s *corev1.Secret) { s.Data["tls.key"] = []byte("not a pem") }, "tls.key"},
		{"mismatched key", func(s *corev1.Secret) { s.Data["tls.key"] = other.Data["tls.key"] }, "does not match"},
		{"invalid ca", func(s *corev1.Secret) { s.Data["ca.crt"] = []byte("not a pem") }, "ca.crt"},
		{"wrong ca", func(s *corev1.Secret) { s.Data["ca.crt"] = other.Data["ca.crt"] }, "does not verify"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sec := valid.DeepCopy()
			tc.mutate(sec)
			if _, err := ValidateTLSSecret(d, sec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateTLSSecret error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestValidateTLSSecretExpiryAndSANs(t *testing.T) {
	d := testDesired()
	now := time.Now().Truncate(time.Second)
	fullHosts := ServiceHostnames(d)
	caStart := now.Add(-time.Hour)
	caEnd := now.Add(365 * 24 * time.Hour)

	t.Run("missing SAN", func(t *testing.T) {
		sec := issueTestTLSSecret(t, d, caStart, caEnd, now.Add(-time.Hour), now.Add(time.Hour), fullHosts[:1])
		if _, err := validateTLSSecretAt(d, sec, now); err == nil || !strings.Contains(err.Error(), "missing required SANs") {
			t.Fatalf("error = %v, want missing SAN error", err)
		}
	})
	t.Run("expired leaf", func(t *testing.T) {
		sec := issueTestTLSSecret(t, d, caStart, caEnd, now.Add(-2*time.Hour), now.Add(-time.Hour), fullHosts)
		_, err := validateTLSSecretAt(d, sec, now)
		if !errors.Is(err, ErrTLSExpired) {
			t.Fatalf("error = %v, want ErrTLSExpired", err)
		}
	})
	t.Run("not yet valid", func(t *testing.T) {
		sec := issueTestTLSSecret(t, d, caStart, caEnd, now.Add(time.Hour), now.Add(24*time.Hour), fullHosts)
		if _, err := validateTLSSecretAt(d, sec, now); err == nil || !strings.Contains(err.Error(), "not valid before") {
			t.Fatalf("error = %v, want not valid before", err)
		}
	})
	t.Run("expired CA", func(t *testing.T) {
		sec := issueTestTLSSecret(t, d, now.Add(-2*time.Hour), now.Add(-time.Hour), now.Add(-time.Hour), now.Add(time.Hour), fullHosts)
		_, err := validateTLSSecretAt(d, sec, now)
		if !errors.Is(err, ErrTLSExpired) {
			t.Fatalf("error = %v, want ErrTLSExpired", err)
		}
	})
	t.Run("expiring but not expired", func(t *testing.T) {
		sec := issueTestTLSSecret(t, d, caStart, caEnd, now.Add(-time.Hour), now.Add(5*24*time.Hour), fullHosts)
		info, err := validateTLSSecretAt(d, sec, now)
		if err != nil {
			t.Fatalf("unexpected error for unexpired cert: %v", err)
		}
		if !info.RenewalDue(now) {
			t.Fatal("expected renewal due inside renewal window")
		}
		far := issueTestTLSSecret(t, d, caStart, caEnd, now.Add(-time.Hour), now.Add(90*24*time.Hour), fullHosts)
		info, err = validateTLSSecretAt(d, far, now)
		if err != nil {
			t.Fatal(err)
		}
		if info.RenewalDue(now) {
			t.Fatal("did not expect renewal due outside renewal window")
		}
	})
}

func TestValidateTLSSecretAcceptsIntermediateCertificateChain(t *testing.T) {
	d := testDesired()
	now := time.Now().Truncate(time.Second)
	hosts := ServiceHostnames(d)
	newSerial := func() *big.Int {
		t.Helper()
		s, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootTpl := &x509.Certificate{
		SerialNumber:          newSerial(),
		Subject:               pkix.Name{CommonName: d.Name + "-postgres-root-ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTpl, rootTpl, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	rootCert, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}

	interKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	interTpl := &x509.Certificate{
		SerialNumber:          newSerial(),
		Subject:               pkix.Name{CommonName: d.Name + "-postgres-intermediate-ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	interDER, err := x509.CreateCertificate(rand.Reader, interTpl, rootCert, &interKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	interCert, err := x509.ParseCertificate(interDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTpl := &x509.Certificate{
		SerialNumber: newSerial(),
		Subject:      pkix.Name{CommonName: d.Name + "-postgres"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(90 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     hosts,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTpl, interCert, &leafKey.PublicKey, interKey)
	if err != nil {
		t.Fatal(err)
	}
	serverKeyPEM, err := pemEncodeECKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	interPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: interDER})
	rootPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER})
	chainPEM := append(append([]byte{}, leafPEM...), interPEM...)

	valid := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: d.PostgresTLSSecretName, Namespace: d.Namespace},
		Type:       corev1.SecretTypeTLS,
		Data: map[string][]byte{
			"tls.crt": chainPEM,
			"tls.key": serverKeyPEM,
			"ca.crt":  rootPEM,
		},
	}
	info, err := validateTLSSecretAt(d, valid, now)
	if err != nil {
		t.Fatalf("validateTLSSecretAt rejected intermediate chain: %v", err)
	}
	if !info.LeafExpiresAt.After(now) {
		t.Fatalf("unexpected leaf expiry %s", info.LeafExpiresAt)
	}

	t.Run("rejects missing intermediate", func(t *testing.T) {
		sec := valid.DeepCopy()
		sec.Data["tls.crt"] = leafPEM
		if _, err := validateTLSSecretAt(d, sec, now); err == nil || !strings.Contains(err.Error(), "does not verify") {
			t.Fatalf("error = %v, want verification failure", err)
		}
	})
	t.Run("rejects trailing garbage", func(t *testing.T) {
		sec := valid.DeepCopy()
		sec.Data["tls.crt"] = append(append([]byte{}, chainPEM...), []byte("garbage")...)
		if _, err := validateTLSSecretAt(d, sec, now); err == nil || !strings.Contains(err.Error(), "trailing") {
			t.Fatalf("error = %v, want trailing data error", err)
		}
	})
	t.Run("rejects non-certificate PEM block", func(t *testing.T) {
		sec := valid.DeepCopy()
		nonCert := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")})
		sec.Data["tls.crt"] = append(nonCert, chainPEM...)
		if _, err := validateTLSSecretAt(d, sec, now); err == nil || !strings.Contains(err.Error(), "CERTIFICATE") {
			t.Fatalf("error = %v, want non-certificate block error", err)
		}
	})
}

func TestStatefulSetChecksumAnnotation(t *testing.T) {
	d := testDesired()
	plain := StatefulSet(d)
	if len(plain.Spec.Template.Annotations) != 0 {
		t.Fatalf("unexpected annotations without checksum: %v", plain.Spec.Template.Annotations)
	}
	summed := StatefulSet(d, "abc123")
	if got := summed.Spec.Template.Annotations[ChecksumAnnotation]; got != "abc123" {
		t.Fatalf("checksum annotation = %q", got)
	}
}

func issueTestTLSSecret(t *testing.T, d resolve.Desired, caNotBefore, caNotAfter, leafNotBefore, leafNotAfter time.Time, dnsNames []string) *corev1.Secret {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caSerial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafSerial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	serverKeyPEM, err := pemEncodeECKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: d.PostgresTLSSecretName, Namespace: d.Namespace},
		Type:       corev1.SecretTypeTLS,
		Data: map[string][]byte{
			"tls.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
			"tls.key": serverKeyPEM,
			"ca.crt":  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		},
	}
}
