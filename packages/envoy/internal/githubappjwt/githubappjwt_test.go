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
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubappjwt"
)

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

func TestSignWithAnswersTheSignersFailureAndNoToken(t *testing.T) {
	t.Parallel()
	refusal := errors.New("refused")
	jwt, err := githubappjwt.SignWith(t.Context(), "5341240", refusingSigner{err: refusal}, time.Now())
	if jwt != "" || !errors.Is(err, refusal) {
		t.Fatalf("SignWith over a failing signer = %q, %v; want no token and the signer's error", jwt, err)
	}
}

type fixtureSigner struct {
	publicKey rsa.PublicKey
	signature []byte
}

func (s fixtureSigner) SignRS256(_ context.Context, digest [32]byte) ([]byte, error) {
	return s.signature, rsa.VerifyPKCS1v15(&s.publicKey, crypto.SHA256, digest[:], s.signature)
}

// Control: change a header field or reorder the claims in the legacy encoding.
func TestSignWithKeepsTheGitHubAppJWTBytes(t *testing.T) {
	t.Parallel()
	// The signature belongs to a throwaway fixture key. Its public half lets the
	// fixture signer return it only for the digest it actually signs.
	const modulus = "f1fe098f8726c1f33cd9a34f1da5f2fb5754c5fd0012a252f7e8889420b1af28300b2a6e1de3f5555966acb153dda4449ca50735d5f40b9d631bef4cff936829466095632e51f4ec26f919235e99c24a6533a67671190938c3c8fc458a1e737bd1c41a37d440d2b63a8f6872de9c6d6ffbd41952da466e1c89d1ef90795e4e30567af6df99e3c912c7532a01efe7806e28471daa07c866f8523c557d405baf2b85c644b31c827a7092c6964c080066cd4ff807e3ee754ce7953994ba12f562be0d612aedab630a9c4b7985dee235be0bc3a4843f7a5e0b132bd8412bda80fe72854cd19f547e683e816477775db27cfc97fe62f85d8a13bb290dfc9cfa1318e5"
	const signature = "5sge_Kbdp4Jdjbfscvkebp7GhVXJ6WVZwCbmFEnBJOe7CZ8TXhWR4lyzw_Tbu-BjZRExvg2yr-EI6itPXtpovr-X6VpxDHDVa61hKuRr-4di-qtaF1qVDIr6phqVQ0nsxjZl20x8CQLpjvsdIyMhq7wIXPbL7KawBmqDeqxq73AyPLf9vrVTBzqSG0mx_DTdpgVbp9tz-eZ02qPsfvJyDxNkXCe9W6lxPOy5xz1_gkHuiN36bWA5wjVKk3mTgH6XdN9Mg638gWTDwbuXg8KJFk9ZFc95ymCORQfyE6GdDB0NVMoCLIhjX4i74W-suAp7iyQserFhIJsfPmioOR1ZfA"
	const want = "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJleHAiOjE4MDAwMDA1NDAsImlhdCI6MTc5OTk5OTk0MCwiaXNzIjoiZml4dHVyZS1hcHAifQ." + signature
	n, ok := new(big.Int).SetString(modulus, 16)
	if !ok {
		t.Fatal("invalid RSA fixture modulus")
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		t.Fatal(err)
	}
	signer := fixtureSigner{publicKey: rsa.PublicKey{N: n, E: 65537}, signature: sig}
	got, err := githubappjwt.SignWith(t.Context(), "fixture-app", signer, time.Unix(1_800_000_000, 0))
	if err != nil || got != want {
		t.Fatalf("SignWith did not reproduce the original JWT bytes: %v", err)
	}
}
