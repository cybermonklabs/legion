package auth

import (
	"crypto/rand"
	"encoding/base64"
)

func RandomToken(prefix string, n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return prefix + base64.RawURLEncoding.EncodeToString(buf)
}
