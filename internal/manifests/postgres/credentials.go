package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
)

// CredentialsHashAnnotation records a digest of the operator-generated managed
// Postgres credential fields so edits can be rejected instead of breaking auth.
const CredentialsHashAnnotation = "apme.ansible.com/credentials-hash"

// CredentialsHashValues validates that username/password/database match the
// postgresql+asyncpg URL and returns a digest over the normalized credentials.
// Errors intentionally never include the URL or credential values.
func CredentialsHashValues(username, password, database, databaseURL string) (string, error) {
	normalized, err := WithVerifyFullTLS(databaseURL)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(normalized)
	if err != nil {
		return "", fmt.Errorf("invalid postgres database URL")
	}
	if u.Scheme != "postgresql+asyncpg" {
		return "", fmt.Errorf("database URL must use the postgresql+asyncpg:// scheme")
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("database URL must include a host")
	}
	if u.User == nil || u.User.Username() != username {
		return "", fmt.Errorf("username must match the database-url user")
	}
	urlPassword, ok := u.User.Password()
	if !ok || urlPassword != password {
		return "", fmt.Errorf("password must match the database-url password")
	}
	if strings.TrimPrefix(u.Path, "/") != database {
		return "", fmt.Errorf("database must match the database-url database name")
	}
	parts := []string{username, password, database, normalized}
	h := sha256.New()
	for _, part := range parts {
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
