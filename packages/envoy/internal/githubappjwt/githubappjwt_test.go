package githubappjwt_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubappjwt"
)

// keySigner signs a digest with key, as Cloud KMS signs one with a key version it holds, and
// records each digest it was asked to sign.
type keySigner struct {
	key     *rsa.PrivateKey
	digests [][32]byte
}

func (s *keySigner) SignRS256(_ context.Context, digest [32]byte) ([]byte, error) {
	s.digests = append(s.digests, digest)
	return rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, digest[:])
}

type refusingSigner struct{ err error }

func (s refusingSigner) SignRS256(context.Context, [32]byte) ([]byte, error) { return nil, s.err }

// TestSignWithSignsTheJWTSignOfTheSameKeySigns: a Signer is handed the SHA-256 digest of the
// signing input and nothing else, and the JSON Web Token SignWith makes of its signature is the one
// Sign makes with the key itself (RSASSA-PKCS1-v1_5 is deterministic), so GitHub reads the two
// alike. Named revert: sign the signing input's bytes rather than their digest, or hash it twice,
// and the token's signature no longer verifies against the key's public half.
func TestSignWithSignsTheJWTSignOfTheSameKeySigns(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	signer := &keySigner{key: key}
	jwt, err := githubappjwt.SignWith(t.Context(), "5341240", signer, now)
	if err != nil {
		t.Fatalf("SignWith: %v", err)
	}
	want, err := githubappjwt.Sign("5341240", key, now)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if jwt != want {
		t.Fatalf("SignWith = %q; want the token Sign makes with the same key, %q", jwt, want)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("SignWith made %d parts; want 3", len(parts))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(signer.digests) != 1 || signer.digests[0] != digest {
		t.Fatalf("the signer was handed %d digests; want one, the SHA-256 of the signing input", len(signer.digests))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature); err != nil {
		t.Fatalf("the signature does not verify against the key: %v", err)
	}
	var claims struct {
		IssuedAt  int64  `json:"iat"`
		ExpiresAt int64  `json:"exp"`
		Issuer    string `json:"iss"`
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Issuer != "5341240" || claims.IssuedAt != now.Add(-time.Minute).Unix() || !githubappjwt.Expires(now).Equal(time.Unix(claims.ExpiresAt, 0)) {
		t.Fatalf("claims = %+v; want iss 5341240, iat a minute back and exp Expires(now)", claims)
	}
}

// TestSignWithAnswersTheSignersFailureAndNoToken: a signer that fails makes no token, and its
// error is wrapped, so the caller can tell the class of the failure. Named revert: answer a token
// with an empty signature on a failure, and the token row fails.
func TestSignWithAnswersTheSignersFailureAndNoToken(t *testing.T) {
	t.Parallel()
	refusal := errors.New("refused")
	jwt, err := githubappjwt.SignWith(t.Context(), "5341240", refusingSigner{err: refusal}, time.Now())
	if jwt != "" || !errors.Is(err, refusal) {
		t.Fatalf("SignWith over a failing signer = %q, %v; want no token and the signer's error", jwt, err)
	}
}
