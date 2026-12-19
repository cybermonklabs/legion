package auth

import (
	"crypto/rand"
	"encoding/base64"
)

// RandomToken returns prefix followed by n random bytes encoded as unpadded base64url. It is the
// server's one minter of such tokens, so each caller states the reason for its n. crypto/rand.Read
// answers no error: since Go 1.24 it ends the process when the system's source fails.
func RandomToken(prefix string, n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return prefix + base64.RawURLEncoding.EncodeToString(buf)
}
