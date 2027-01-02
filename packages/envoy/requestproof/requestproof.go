// Package requestproof reads a DPoP proof (RFC 9449) that signs one HTTP request and goes with no access
// token. It needs no OAuth server library, so a program that only checks who sent a request stays small.
package requestproof

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
)

const maxIdentifier = 255

// Proof is what the proof of one HTTP request says, once its signature holds.
type Proof struct {
	Thumbprint string
	ID         string
	Nonce      string
	IssuedAt   time.Time
}

// ClaimError names the part of a proof for which Read refused it.
type ClaimError struct{ Claim string }

func (e *ClaimError) Error() string { return "the DPoP proof is not valid: " + e.Claim }

// Read reads a proof that was signed for a request of this method and URL, and that stands alone: it goes
// with no access token. The caller decides whose key it is, whether the proof is recent, whether it answers
// the caller's own nonce, and whether it was used before.
func Read(proof, method, target string) (Proof, error) {
	refused := func(claim string) (Proof, error) { return Proof{}, &ClaimError{Claim: claim} }
	signed, err := jose.ParseSignedCompact(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		return refused("jws")
	}
	header := signed.Signatures[0].Header
	if typ, _ := header.ExtraHeaders[jose.HeaderType].(string); typ != "dpop+jwt" {
		return refused("typ")
	}
	jwk := header.JSONWebKey
	if jwk == nil || !jwk.Valid() || !jwk.IsPublic() {
		return refused("jwk")
	}
	if key, ok := jwk.Key.(*ecdsa.PublicKey); !ok || key.Curve != elliptic.P256() {
		return refused("jwk")
	}
	payload, err := signed.Verify(jwk)
	if err != nil {
		return refused("signature")
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return refused("jws")
	}
	text := func(name string) string {
		value, _ := claims[name].(string)
		return value
	}
	id, nonce := text("jti"), text("nonce")
	issuedAt, dated := claims["iat"].(float64)
	_, bound := claims["ath"]
	switch {
	case id == "" || len(id) > maxIdentifier:
		return refused("jti")
	case text("htm") != method:
		return refused("htm")
	case !sameTarget(text("htu"), target):
		return refused("htu")
	case !dated:
		return refused("iat")
	case len(nonce) > maxIdentifier:
		return refused("nonce")
	case bound:
		return refused("ath")
	}
	sum, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		return refused("jwk")
	}
	return Proof{
		Thumbprint: base64.RawURLEncoding.EncodeToString(sum),
		ID:         id,
		Nonce:      nonce,
		IssuedAt:   time.Unix(int64(issuedAt), 0).UTC(),
	}, nil
}

func sameTarget(signed, target string) bool {
	a, aErr := url.Parse(signed)
	b, bErr := url.Parse(target)
	if aErr != nil || bErr != nil || a.Host == "" || a.RawQuery != "" || a.Fragment != "" || a.User != nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && a.EscapedPath() == b.EscapedPath() && strings.EqualFold(hostPort(a), hostPort(b))
}

func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return net.JoinHostPort(u.Hostname(), port)
}
