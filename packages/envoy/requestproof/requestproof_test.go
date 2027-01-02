package requestproof_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"
	oauthjose "authelia.com/provider/oauth2/token/jose"
	"github.com/go-jose/go-jose/v4"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/requestproof"
)

const target = "http://daemon.example:8080/legion/v1/plans/register"

func newKey(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func sign(t *testing.T, key *ecdsa.PrivateKey, algorithm jose.SignatureAlgorithm, typ string, embed bool, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: algorithm, Key: key},
		(&jose.SignerOptions{EmbedJWK: embed}).WithType(jose.ContentType(typ)))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return compact
}

func TestAProofHoldsForItsOwnMethodAndURLAlone(t *testing.T) {
	key := newKey(t, elliptic.P256())
	thumbprint, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	signed := func(method, url, ath string) string {
		proof, err := ciphertest.SignDPoP(key, method, url, "", ath)
		if err != nil {
			t.Fatal(err)
		}
		return proof
	}
	cases := []struct{ name, proof, target, claim string }{
		{"its own request", signed("POST", target, ""), target, ""},
		{"the scheme's own port written out", signed("POST", "http://daemon.example/x", ""), "http://DAEMON.example:80/x", ""},
		{"another method", signed("GET", target, ""), target, "htm"},
		{"another path", signed("POST", "http://daemon.example:8080/legion/v1/roots/close", ""), target, "htu"},
		{"another port", signed("POST", "http://daemon.example:8081/legion/v1/plans/register", ""), target, "htu"},
		{"another scheme", signed("POST", "https://daemon.example:8080/legion/v1/plans/register", ""), target, "htu"},
		{"a query", signed("POST", target+"?a=b", ""), target, "htu"},
		{"the proof of an access token", signed("POST", target, "aGFzaA"), target, "ath"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			read, err := requestproof.Read(tc.proof, "POST", tc.target)
			if tc.claim != "" {
				wantRefused(t, err, tc.claim)
				return
			}
			if err != nil || read.Thumbprint != thumbprint || read.ID == "" || time.Since(read.IssuedAt).Abs() > time.Minute {
				t.Fatalf("read %+v, %v; want the key %s, an ID and the present time", read, err, thumbprint)
			}
		})
	}
}

func TestAProofIsReadAsTheBrokersOAuthLibraryReadsIt(t *testing.T) {
	key := newKey(t, elliptic.P256())
	signed := func(change map[string]any) string {
		claims := map[string]any{"jti": "one", "htm": "POST", "htu": target, "iat": 1798832000, "nonce": "given"}
		maps.Copy(claims, change)
		maps.DeleteFunc(claims, func(_ string, value any) bool { return value == nil })
		return sign(t, key, jose.ES256, "dpop+jwt", true, claims)
	}
	whole := map[string]any{"jti": "one", "htm": "POST", "htu": target, "iat": 1798832000}
	good := strings.Split(signed(nil), ".")
	changed := strings.Split(signed(map[string]any{"jti": "two"}), ".")
	other := strings.Split(sign(t, newKey(t, elliptic.P256()), jose.ES256, "dpop+jwt", true, whole), ".")
	long := strings.Repeat("a", 256)
	cases := []struct{ name, proof, claim string }{
		{"a good proof", strings.Join(good, "."), ""},
		{"no nonce", signed(map[string]any{"nonce": nil}), ""},
		{"no proof", "", "jws"},
		{"no compact form", "a.b", "jws"},
		{"another algorithm", sign(t, newKey(t, elliptic.P384()), jose.ES384, "dpop+jwt", true, whole), "jws"},
		{"another type", sign(t, key, jose.ES256, "JWT", true, whole), "typ"},
		{"no key", sign(t, key, jose.ES256, "dpop+jwt", false, whole), "jwk"},
		{"the key of somebody else", other[0] + "." + good[1] + "." + good[2], "signature"},
		{"claims that were not signed", good[0] + "." + changed[1] + "." + good[2], "signature"},
		{"no ID", signed(map[string]any{"jti": nil}), "jti"},
		{"a long ID", signed(map[string]any{"jti": long}), "jti"},
		{"no method", signed(map[string]any{"htm": nil}), "htm"},
		{"no URL", signed(map[string]any{"htu": nil}), "htu"},
		{"no time", signed(map[string]any{"iat": nil}), "iat"},
		{"a time in words", signed(map[string]any{"iat": "now"}), "iat"},
		{"a long nonce", signed(map[string]any{"nonce": long}), "nonce"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			read, err := requestproof.Read(tc.proof, "POST", target)
			measure, measureErr := rfc9449.ParseProof(tc.proof, []oauthjose.SignatureAlgorithm{oauthjose.ES256})
			if (err == nil) != (measureErr == nil) {
				t.Fatalf("the proof was answered %v, and the library answers %v", err, measureErr)
			}
			if tc.claim != "" {
				wantRefused(t, err, tc.claim)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := requestproof.Proof{Thumbprint: measure.Thumbprint, ID: measure.ID, Nonce: measure.Nonce, IssuedAt: measure.IssuedAt}
			if read != want {
				t.Fatalf("read %+v; the library reads %+v", read, want)
			}
		})
	}
}

func wantRefused(t *testing.T, err error, claim string) {
	t.Helper()
	var refused *requestproof.ClaimError
	if !errors.As(err, &refused) || refused.Claim != claim {
		t.Fatalf("the proof was answered %v; want it refused for %s", err, claim)
	}
}
