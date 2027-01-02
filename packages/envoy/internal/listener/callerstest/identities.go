package callerstest

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	GoogleAudience     = "https://listener.example"
	GoogleAccount      = "example-sink@example-project.iam.gserviceaccount.com"
	GoogleOtherAccount = "example-other@example-project.iam.gserviceaccount.com"

	ListedSubject   = "system:serviceaccount:dispatch:envoy-broker"
	UnlistedSubject = "system:serviceaccount:legion:legion-worker"
)

// GoogleIssuer stands in for Google's issuer of identity tokens. Verifier takes GoogleAudience.
type GoogleIssuer struct {
	Issuer   *oidctest.Issuer
	Key      *oidctest.Key
	Verifier *oidc.LazyVerifier
}

// NewGoogleIssuer starts an issuer whose discovery and keys answer at once.
func NewGoogleIssuer(t *testing.T) GoogleIssuer {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-signing-key")
	return GoogleIssuer{Issuer: issuer, Key: key, Verifier: oidc.NewLazyVerifier(issuer.URL(), GoogleAudience, oidc.WithWaitArm(testwait.BoundArm(t)))}
}

// Token returns a token of account. It names no address where account is empty.
func (g GoogleIssuer) Token(t *testing.T, account string, verified any, audience string) string {
	t.Helper()
	claims := g.Issuer.Claims("118000000000000000001", audience)
	if account != "" {
		claims["email"] = account
		claims["email_verified"] = verified
	}
	return g.Issuer.Mint(t, g.Key, claims)
}

// ClusterIssuer stands in for a cluster's issuer of projected service-account tokens. Verifier takes
// Audience.
type ClusterIssuer struct {
	Issuer   *oidctest.Issuer
	Key      *oidctest.Key
	Verifier *oidc.LazyVerifier
}

// NewClusterIssuer starts an issuer whose discovery and keys answer at once.
func NewClusterIssuer(t *testing.T) ClusterIssuer {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "listener-test-key")
	return ClusterIssuer{Issuer: issuer, Key: key, Verifier: oidc.NewLazyVerifier(issuer.URL(), Audience, oidc.WithWaitArm(testwait.BoundArm(t)))}
}

// Token returns a token of a service-account subject.
func (c ClusterIssuer) Token(t *testing.T, subject string) string {
	t.Helper()
	return c.Issuer.Mint(t, c.Key, c.Issuer.Claims(subject, Audience))
}

// BearerRequest returns a GET from loopback with the Authorization header authorize, or without one
// where that is empty.
func BearerRequest(path, authorize string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Host = "127.0.0.1:9020"
	if authorize != "" {
		request.Header.Set("Authorization", authorize)
	}
	return request
}

// NoContent answers each request that reaches it 204.
var NoContent = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

const (
	Audience = "envoy"
	Subject  = "system:serviceaccount:legion:legion-worker"
)

// BalancerAddress is the last entry that a load balancer puts on X-Forwarded-For.
const BalancerAddress = "34.120.0.1"

// ForwardedFor is the X-Forwarded-For line of a load balancer for a caller at address.
func ForwardedFor(address string) string { return address + ", " + BalancerAddress }

// ProxyRange holds the proxies that the tests trust.
var ProxyRange = netip.MustParsePrefix("10.129.0.0/23")
