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

var (
	ErrNoPEM         = errors.New("no PEM block found")
	ErrNotPrivateKey = errors.New("not a PKCS1 or PKCS8 private key")
	ErrNotRSA        = errors.New("private key is not RSA")
)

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

func Expires(now time.Time) time.Time {
	return time.Unix(now.Add(9*time.Minute).Unix(), 0)
}

type Signer interface {
	SignRS256(ctx context.Context, digest [32]byte) ([]byte, error)
}

type keySigner struct{ key *rsa.PrivateKey }

func (s keySigner) SignRS256(_ context.Context, digest [32]byte) ([]byte, error) {
	return rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, digest[:])
}

func Sign(iss string, key *rsa.PrivateKey, now time.Time) (string, error) {
	return SignWith(context.Background(), iss, keySigner{key: key}, now)
}

func SignWith(ctx context.Context, iss string, s Signer, now time.Time) (string, error) {
	return SignClaimsWith(ctx, Header{Typ: "JWT"}, map[string]any{
		"iat": now.Add(-time.Minute).Unix(),
		"exp": Expires(now).Unix(),
		"iss": iss,
	}, s)
}

// algRS256 is the one algorithm this package signs with, named in every protected header it
// writes: Signer has the one method, SignRS256, so a token of another algorithm would carry a
// header its own signature disagrees with. It is the package's to write, never a caller's to
// supply, which is why Header has no field for it.
const algRS256 = "RS256"

// Header is the part of a protected header the caller of SignClaimsWith chooses: the App JWT's
// typ, and the key id a verifier picks a public key by. A field left empty is left out.
type Header struct {
	Typ string `json:"typ,omitempty"`
	Kid string `json:"kid,omitempty"`
}

// protected is the header SignClaimsWith encodes: this package's algorithm, then the caller's
// fields. The field order is the order encoding/json writes them in, and the bytes each caller's
// tokens carry: {"alg":"RS256","typ":"JWT"} for an App's JWT and {"alg":"RS256","kid":<kid>} for
// a Google session assertion.
type protected struct {
	Alg string `json:"alg"`
	Header
}

// SignClaimsWith encodes the protected header and claims as a compact RS256 JWT and
// gives s the hash of the signing input.
func SignClaimsWith(ctx context.Context, header Header, claims any, s Signer) (string, error) {
	headerJSON, err := json.Marshal(protected{Alg: algRS256, Header: header})
	if err != nil {
		return "", fmt.Errorf("encode JWT header: %w", err)
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("encode JWT claims: %w", err)
	}
	signing := base64.RawURLEncoding.EncodeToString(headerJSON) +
		"." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	signature, err := s.SignRS256(ctx, sha256.Sum256([]byte(signing)))
	if err != nil {
		return "", fmt.Errorf("sign JWT: %w", err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}
