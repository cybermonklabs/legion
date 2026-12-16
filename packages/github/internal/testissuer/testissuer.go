// Package testissuer is a stand-in for a Kubernetes cluster's service-account token issuer, for
// this module's tests: it serves OIDC discovery and its key set over TLS, as a GKE cluster issuer
// does, and signs projected service-account tokens for any workload and audience.
package testissuer

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Issuer is a running issuer.
type Issuer struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	kid    string
}

var shared struct {
	once sync.Once
	key  *rsa.PrivateKey
	err  error
	n    int
	mu   sync.Mutex
}

// Start serves an issuer on a loopback port for t, closed when t ends. Every issuer of the process
// signs with one key, made once, under a key id of its own: a key of its own would cost each start
// a key generation, and an issuer is told from another by its URL, which each token names.
func Start(t testing.TB) *Issuer {
	t.Helper()
	shared.once.Do(func() { shared.key, shared.err = rsa.GenerateKey(rand.Reader, 2048) })
	if shared.err != nil {
		t.Fatalf("testissuer: make the signing key: %v", shared.err)
	}
	shared.mu.Lock()
	shared.n++
	kid := "testissuer-" + strconv.Itoa(shared.n)
	shared.mu.Unlock()
	i := &Issuer{key: shared.key, kid: kid}
	i.server = httptest.NewTLSServer(http.HandlerFunc(i.serve))
	t.Cleanup(i.server.Close)
	return i
}

// URL is the issuer's URL, which every token it signs names as its iss.
func (i *Issuer) URL() string { return i.server.URL }

// Client is an HTTP client that trusts the issuer's certificate alone.
func (i *Issuer) Client() *http.Client { return i.server.Client() }

// CertificatePEM is the issuer's TLS certificate, for a child process that reads its trust anchors
// from the file SSL_CERT_FILE names.
func (i *Issuer) CertificatePEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: i.server.Certificate().Raw})
}

// Token is a projected token of namespace/serviceAccount for audience, issued now and living an
// hour, the longest a verifier of projected tokens takes.
func (i *Issuer) Token(t testing.TB, namespace, serviceAccount, audience string) string {
	t.Helper()
	now := time.Now()
	return i.Sign(t, map[string]any{
		"iss": i.URL(),
		"sub": "system:serviceaccount:" + namespace + ":" + serviceAccount,
		"aud": []string{audience},
		"iat": now.Unix(),
		"nbf": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
		"kubernetes.io": map[string]any{
			"namespace":      namespace,
			"serviceaccount": map[string]string{"name": serviceAccount},
			"pod":            map[string]string{"name": serviceAccount + "-0"},
		},
	})
}

// Sign signs claims as one RS256 JWT under the issuer's key, for a test of a token no cluster
// would issue.
func (i *Issuer) Sign(t testing.TB, claims map[string]any) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": i.kid})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, i.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func (i *Issuer) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		writeJSON(w, map[string]any{
			"issuer":                                i.URL(),
			"jwks_uri":                              i.URL() + "/openid/v1/jwks",
			"response_types_supported":              []string{"id_token"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	case "/openid/v1/jwks":
		public := i.key.PublicKey
		writeJSON(w, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": i.kid,
			"n": base64.RawURLEncoding.EncodeToString(public.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(public.E)).Bytes()),
		}}})
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
