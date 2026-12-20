// Package githubappjwt parses a GitHub App's private key and signs the JWT a GitHub App
// authenticates as, for the two callers that act as a GitHub App: Dispatch's GitHub client
// (internal/dispatch/githubapp) and the secrets broker's github-app minters
// (internal/cipher/secrets). Its errors are plain sentinels that never quote the key.
package githubappjwt

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"time"
)

// The ways ParseKey refuses a key. None of them carries any of the key's text.
var (
	// ErrNoPEM is text holding no PEM block.
	ErrNoPEM = errors.New("no PEM block found")
	// ErrNotPrivateKey is a PEM block that is neither a PKCS1 nor a PKCS8 private key.
	ErrNotPrivateKey = errors.New("not a PKCS1 or PKCS8 private key")
	// ErrNotRSA is a PKCS8 private key of another algorithm than RSA, which GitHub does not issue.
	ErrNotRSA = errors.New("private key is not RSA")
)

// ParseKey reads a GitHub App's private key: the PEM GitHub's "Generate a private key" downloads,
// in PKCS1 form, or the same key in PKCS8.
func ParseKey(text string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, ErrNoPEM
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, ErrNotPrivateKey
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, ErrNotRSA
	}
	return key, nil
}

// Expires is the exp a JWT Sign makes at now carries: nine minutes on, inside GitHub's ten-minute
// cap, in whole seconds as the claim holds it.
func Expires(now time.Time) time.Time {
	return time.Unix(now.Add(9*time.Minute).Unix(), 0)
}

// Signer makes the RSASSA-PKCS1-v1_5 signature of a SHA-256 digest with a key it holds, which is
// RS256 once the digest is of a JWT's signing input. A Cloud KMS key version is one: the key never
// leaves it, and SignWith hands it the digest alone.
type Signer interface {
	SignRS256(ctx context.Context, digest [32]byte) ([]byte, error)
}

type keySigner struct{ key *rsa.PrivateKey }

func (s keySigner) SignRS256(_ context.Context, digest [32]byte) ([]byte, error) {
	return rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, digest[:])
}

// Sign makes the RS256 JWT a GitHub App authenticates with, signed with key (SignWith).
func Sign(iss string, key *rsa.PrivateKey, now time.Time) (string, error) {
	return SignWith(context.Background(), iss, keySigner{key: key}, now)
}

// SignWith makes the RS256 JWT a GitHub App authenticates with, signed by s: iss is the App's
// client ID or numeric App ID (GitHub accepts either), iat is backdated a minute against clock
// skew, and exp is Expires(now). It answers no token when s fails, and wraps s's error.
func SignWith(ctx context.Context, iss string, s Signer, now time.Time) (string, error) {
	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-time.Minute).Unix(),
		"exp": Expires(now).Unix(),
		"iss": iss,
	})
	if err != nil {
		return "", fmt.Errorf("encode JWT claims: %w", err)
	}
	signing := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) +
		"." + base64.RawURLEncoding.EncodeToString(claims)
	signature, err := s.SignRS256(ctx, sha256.Sum256([]byte(signing)))
	if err != nil {
		return "", fmt.Errorf("sign app JWT: %w", err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}
