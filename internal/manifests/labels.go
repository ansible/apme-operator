package manifests

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ansible/apme-operator/internal/resolve"
)

const (
	appNameLabel      = "app.kubernetes.io/name"
	appInstanceLabel  = "app.kubernetes.io/instance"
	appManagedByLabel = "app.kubernetes.io/managed-by"
	appComponentLabel = "app.kubernetes.io/component"
	managedBy         = "apme-operator"
	componentEngine   = "engine"
	componentGateway  = "gateway"
	componentUI       = "ui"
	componentPostgres = "postgres"
	componentAbbenay  = "abbenay"
)

func meta(name, ns, component string, d resolve.Desired) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:      name,
		Namespace: ns,
		Labels:    labels(d, component),
	}
}

func labels(d resolve.Desired, component string) map[string]string {
	return map[string]string{
		appNameLabel:      "apme",
		appInstanceLabel:  d.Name,
		appManagedByLabel: managedBy,
		appComponentLabel: component,
	}
}

func selectorLabels(d resolve.Desired, component string) map[string]string {
	return map[string]string{
		appNameLabel:      "apme",
		appInstanceLabel:  d.Name,
		appComponentLabel: component,
	}
}

// Checksum is a stable annotation value so the Deployment rolls when inputs change.
// Uses FNV-1a for change detection over names/keys/version strings and secret
// content digests; callers must pass secret content through ContentHash.
func Checksum(parts ...string) string {
	h := fnv.New64a()
	for _, p := range parts {
		_, _ = fmt.Fprintln(h, p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ContentHash returns a SHA-256 hex digest of referenced Secret content so it
// can be included in a change-detection checksum without exposing the value.
func ContentHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ContentHashes returns a deterministic SHA-256 hex digest over named content.
// Keys are sorted so map iteration order cannot change the digest.
func ContentHashes(entries map[string][]byte) string {
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		_ = binary.Write(h, binary.BigEndian, uint64(len(k)))
		_, _ = h.Write([]byte(k))
		_ = binary.Write(h, binary.BigEndian, uint64(len(entries[k])))
		_, _ = h.Write(entries[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}
