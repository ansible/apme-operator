package postgres

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ansible/apme-operator/internal/resolve"
)

const (
	tlsCRT = "tls.crt"
	tlsKey = "tls.key"
	caCRT  = "ca.crt"

	// GeneratedServerCertLifetime is the validity period of generated Postgres
	// server certificates. CA certificates are valid for ten years.
	GeneratedServerCertLifetime = 365 * 24 * time.Hour
	// GeneratedRenewBefore is how long before expiry the operator renews its
	// generated Postgres CA and server certificate pair.
	GeneratedRenewBefore = 30 * 24 * time.Hour
)

// ErrTLSExpired marks TLS material whose certificate or CA is no longer valid.
var ErrTLSExpired = errors.New("postgres TLS certificate expired")

// TLSInfo describes validated managed Postgres TLS material.
type TLSInfo struct {
	LeafExpiresAt time.Time
	CAExpiresAt   time.Time
}

// RenewalDue reports whether generated TLS material should be renewed before expiry.
func (i TLSInfo) RenewalDue(now time.Time) bool {
	return !i.LeafExpiresAt.After(now.Add(GeneratedRenewBefore))
}

// ServiceHostnames returns DNS names that must appear on the Postgres server certificate.
func ServiceHostnames(d resolve.Desired) []string {
	base := fmt.Sprintf("%s-postgres", d.Name)
	return []string{
		base,
		fmt.Sprintf("%s.%s", base, d.Namespace),
		fmt.Sprintf("%s.%s.svc", base, d.Namespace),
		fmt.Sprintf("%s.%s.svc.cluster.local", base, d.Namespace),
	}
}

// NewTLSSecret generates a self-signed CA and a server certificate for managed Postgres.
// The CA private key is used only while signing and is never persisted in the Secret.
func NewTLSSecret(d resolve.Desired) (*corev1.Secret, error) {
	now := time.Now()
	caKeyPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}
	serverKeyPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate server key: %w", err)
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("CA serial: %w", err)
	}
	notBefore := now.Add(-time.Hour)
	caTpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: fmt.Sprintf("%s-postgres-ca", d.Name)},
		NotBefore:             notBefore,
		NotAfter:              notBefore.Add(10 * 365 * 24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKeyPriv.PublicKey, caKeyPriv)
	if err != nil {
		return nil, fmt.Errorf("create CA cert: %w", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, fmt.Errorf("parse CA cert: %w", err)
	}

	serial, err = rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("server serial: %w", err)
	}
	hosts := ServiceHostnames(d)
	serverTpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: hosts[2]}, // name-postgres.ns.svc
		NotBefore:    notBefore,
		NotAfter:     notBefore.Add(GeneratedServerCertLifetime),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     hosts,
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTpl, caCert, &serverKeyPriv.PublicKey, caKeyPriv)
	if err != nil {
		return nil, fmt.Errorf("create server cert: %w", err)
	}

	serverKeyPEM, err := pemEncodeECKey(serverKeyPriv)
	if err != nil {
		return nil, err
	}

	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      d.PostgresTLSSecretName,
			Namespace: d.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":       "apme",
				"app.kubernetes.io/instance":   d.Name,
				"app.kubernetes.io/managed-by": "apme-operator",
				"app.kubernetes.io/component":  "postgres",
			},
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			tlsCRT: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER}),
			tlsKey: serverKeyPEM,
			caCRT:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		},
	}, nil
}

func pemEncodeECKey(key *ecdsa.PrivateKey) ([]byte, error) {
	b, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal EC key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b}), nil
}

// HasTLSMaterial reports whether secret has tls.crt, tls.key, and ca.crt.
func HasTLSMaterial(sec *corev1.Secret) bool {
	if sec == nil {
		return false
	}
	return len(sec.Data[tlsCRT]) > 0 && len(sec.Data[tlsKey]) > 0 && len(sec.Data[caCRT]) > 0
}

// ValidateTLSSecret validates the managed Postgres TLS Secret against the
// current time and required Service hostnames.
func ValidateTLSSecret(d resolve.Desired, sec *corev1.Secret) (TLSInfo, error) {
	return validateTLSSecretAt(d, sec, time.Now())
}

func validateTLSSecretAt(d resolve.Desired, sec *corev1.Secret, now time.Time) (TLSInfo, error) {
	name := d.PostgresTLSSecretName
	if sec == nil {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q is missing", name)
	}
	if !HasTLSMaterial(sec) {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q must contain tls.crt, tls.key, and ca.crt", name)
	}

	leaf, intermediates, err := parseCertificateChainPEM(sec.Data[tlsCRT])
	if err != nil {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q tls.crt: %w", name, err)
	}
	key, err := parsePrivateKeyPEM(sec.Data[tlsKey])
	if err != nil {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q tls.key: %w", name, err)
	}
	if err := checkKeyMatchesCertificate(key, leaf); err != nil {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q: %w", name, err)
	}
	caCerts, err := parseCertificatesPEM(sec.Data[caCRT])
	if err != nil {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q ca.crt: %w", name, err)
	}

	info := TLSInfo{LeafExpiresAt: leaf.NotAfter}
	for _, ca := range caCerts {
		if info.CAExpiresAt.IsZero() || ca.NotAfter.Before(info.CAExpiresAt) {
			info.CAExpiresAt = ca.NotAfter
		}
	}

	if now.After(leaf.NotAfter) {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q tls.crt: %w at %s", name, ErrTLSExpired, leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	if now.Before(leaf.NotBefore) {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q tls.crt is not valid before %s", name, leaf.NotBefore.UTC().Format(time.RFC3339))
	}
	earliestCAExpiry := info.CAExpiresAt
	if now.After(earliestCAExpiry) {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q ca.crt: %w at %s", name, ErrTLSExpired, earliestCAExpiry.UTC().Format(time.RFC3339))
	}

	hosts := ServiceHostnames(d)
	if missing := missingSANs(leaf, hosts); len(missing) > 0 {
		return TLSInfo{}, fmt.Errorf("postgres TLS secret %q tls.crt is missing required SANs: %s", name, strings.Join(missing, ", "))
	}

	roots := x509.NewCertPool()
	for _, ca := range caCerts {
		roots.AddCert(ca)
	}
	intermediatePool := x509.NewCertPool()
	for _, cert := range intermediates {
		intermediatePool.AddCert(cert)
	}
	for _, host := range hosts {
		if _, err := leaf.Verify(x509.VerifyOptions{
			DNSName:       host,
			Roots:         roots,
			Intermediates: intermediatePool,
			CurrentTime:   now,
			KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			return TLSInfo{}, fmt.Errorf("postgres TLS secret %q tls.crt does not verify against ca.crt: %w", name, err)
		}
	}
	return info, nil
}

func missingSANs(cert *x509.Certificate, hosts []string) []string {
	var missing []string
	for _, host := range hosts {
		found := false
		for _, dns := range cert.DNSNames {
			if strings.EqualFold(dns, host) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, host)
		}
	}
	sort.Strings(missing)
	return missing
}

// parseCertificateChainPEM parses a PEM certificate chain. The first
// CERTIFICATE block is the leaf and any remaining blocks are treated as
// intermediates. Non-certificate blocks, malformed certificates, and trailing
// non-PEM data are rejected.
func parseCertificateChainPEM(data []byte) (*x509.Certificate, []*x509.Certificate, error) {
	var certs []*x509.Certificate
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return nil, nil, fmt.Errorf("must contain only PEM CERTIFICATE blocks (found %q)", block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, nil, fmt.Errorf("parse certificate: %w", err)
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return nil, nil, fmt.Errorf("must contain a PEM CERTIFICATE")
	}
	if strings.TrimSpace(string(rest)) != "" {
		return nil, nil, fmt.Errorf("contains non-PEM trailing data")
	}
	return certs[0], certs[1:], nil
}

func parseCertificatesPEM(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse certificate: %w", err)
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return nil, fmt.Errorf("must contain at least one PEM CERTIFICATE")
	}
	if strings.TrimSpace(string(rest)) != "" {
		return nil, fmt.Errorf("contains non-PEM trailing data")
	}
	for _, cert := range certs {
		if !cert.IsCA {
			return nil, fmt.Errorf("certificate %q is not a CA", cert.Subject.CommonName)
		}
	}
	return certs, nil
}

func parsePrivateKeyPEM(data []byte) (any, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("must contain a PEM private key")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	return nil, fmt.Errorf("unsupported or invalid private key")
}

func checkKeyMatchesCertificate(key any, cert *x509.Certificate) error {
	signer, ok := key.(crypto.Signer)
	if !ok {
		return fmt.Errorf("tls.key does not expose a public key")
	}
	keyDER, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil {
		return fmt.Errorf("marshal tls.key public key: %w", err)
	}
	certDER, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err != nil {
		return fmt.Errorf("marshal tls.crt public key: %w", err)
	}
	if !bytes.Equal(keyDER, certDER) {
		return fmt.Errorf("tls.key does not match tls.crt")
	}
	return nil
}

// TLSMaterialHash returns a content hash of the TLS material (CA, server cert,
// and server key) used to roll workloads when Secret content changes. Only the
// digest is exposed in pod template annotations, never raw key material.
func TLSMaterialHash(sec *corev1.Secret) string {
	h := sha256.New()
	if sec != nil {
		for _, key := range []string{caCRT, tlsCRT, tlsKey} {
			value := sec.Data[key]
			_, _ = fmt.Fprintf(h, "%s:%d:", key, len(value))
			_, _ = h.Write(value)
			_, _ = h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
