// Package githubapptest holds what a test of a GitHub App client takes: the key the client signs
// with, the reading of the App JWT it sends and of an Authorization header a fake refused, the
// rate limits a test moves past or holds, and the deadline a test client gives each call.
package githubapptest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"strings"
	"testing"
)

// Key returns a fresh RSA key and its PEM, the credential an App client under test signs with.
func Key(t testing.TB) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate App key: %v", err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// describableSchemes are the authentication schemes DescribeAuthorization names. The list is the
// whole of what a failure's text may quote, and each entry is written out here, so the text is
// this package's own words and never the caller's bytes.
var describableSchemes = []string{"Bearer", "Basic", "Digest", "DPoP", "Negotiate", "token"}

// DescribeAuthorization says what an Authorization header carried, for a test fake whose check of
// it failed: the scheme alone, never the credential behind it. Such a check is about the scheme,
// and a failure's text is kept by CI and pasted into issues.
//
// The first word of a header is the scheme only when the sender wrote one. A sender that wrote
// none sends the credential as that first word, with a trailing space or a second word after it
// as readily as alone, so a word this package does not know by name is counted rather than
// printed, in bytes, which is what a reader of a failure can compare against what it sent.
//
// A scheme the package knows is answered with the spelling in the list above, and a header that
// spells it in another case is said to do so: HTTP reads a scheme without regard to case, but
// the checks that call this read `Bearer ` exactly, so `bearer x` fails a check whose text would
// otherwise name the very scheme the sender appears to have used.
func DescribeAuthorization(header string) string {
	if header == "" {
		return "no Authorization header"
	}
	first, _, _ := strings.Cut(header, " ")
	for _, scheme := range describableSchemes {
		if first == scheme {
			return fmt.Sprintf("the %q scheme", scheme)
		}
		if strings.EqualFold(first, scheme) {
			return fmt.Sprintf("the %q scheme spelled in another case", scheme)
		}
	}
	return fmt.Sprintf("a header of %d bytes whose first word is no scheme this fake knows", len(header))
}

// JWTIssuer is the iss of token, an App JWT, and true where the token is an RS256 JWT that
// verifies against key and whose claims decode; false otherwise.
func JWTIssuer(token string, key *rsa.PublicKey) (iss string, ok bool) {
	claims, err := appJWTClaims(token, key)
	return claims.Iss, err == nil
}

// appJWT is the claims of an App JWT a fake reads.
type appJWT struct {
	Iss string `json:"iss"`
}

// appJWTClaims is the claims of token after its RS256 signature verifies against key.
func appJWTClaims(token string, key *rsa.PublicKey) (appJWT, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return appJWT{}, fmt.Errorf("%d segments, want 3", len(parts))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return appJWT{}, fmt.Errorf("decode the signature: %w", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		return appJWT{}, fmt.Errorf("does not verify against the App key: %w", err)
	}
	claimsJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return appJWT{}, fmt.Errorf("decode the claims: %w", err)
	}
	var claims appJWT
	if err := json.Unmarshal(claimsJSON, &claims); err != nil {
		return appJWT{}, fmt.Errorf("parse the claims: %w", err)
	}
	return claims, nil
}
