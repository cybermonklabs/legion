package verify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Github verifies a GitHub webhook's sha256= HMAC signature. An empty secret checks nothing, so it
// answers false for every signature.
func Github(secret string, body []byte, signature string) bool {
	if secret == "" || !strings.HasPrefix(signature, "sha256=") {
		return false
	}
	return hmac.Equal([]byte(GithubSignature(secret, body)), []byte(signature))
}

// GithubSignature is the X-Hub-Signature-256 value GitHub sends with body under secret: sha256=
// and the hex HMAC-SHA256 of the body. A sender of test deliveries signs with it, so the signature
// it writes is the one Github checks.
func GithubSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
