package brokertokens

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/url"
	"time"
)

// Grant is one profile's grant as released to Dispatch's session: the placeholder GitHub's calls
// carry where the token would be, and the proxy password that admits a call to the proxy that
// swaps the token in.
type Grant struct {
	Profile string
	// Placeholder stands for the profile's token in the Authorization of each GitHub call, and as
	// the password of a git push's Basic credential.
	Placeholder string
	// ExpiresAt is when the grant ends; zero for a grant that lasts as long as its session.
	ExpiresAt time.Time

	proxy      *url.URL
	caPEM      []byte
	reuseUntil time.Time
}

// ProxyURL is the airlock proxy's URL with the grant's password, for a git that pushes through it.
// It holds a credential: no message may print it.
func (g Grant) ProxyURL() string { return g.proxy.String() }

// CAPEM is the airlock authority's certificate, which a git that pushes through the proxy trusts
// alone.
func (g Grant) CAPEM() []byte { return g.caPEM }

// Scope is the scope GitHub budgets this grant's writes under, which no App installation of
// Dispatch's own shares: one per profile, since Dispatch does not read which installation of the
// broker's App the profile's token is.
func (g Grant) Scope() string { return "broker:" + g.Profile }

type grantKey struct{}

// WithGrant is ctx carrying g, which a call of the Client's HTTPClient made under it goes through
// the airlock proxy with.
func WithGrant(ctx context.Context, g Grant) context.Context {
	return context.WithValue(ctx, grantKey{}, g)
}

// errNoGrant refuses a call made under no grant (WithGrant), before it is sent anywhere.
var errNoGrant = errors.New("brokertokens: a GitHub call through the airlock proxy carries no grant")

// HTTPClient is the client whose every call goes through the airlock proxy with the password of
// the grant its context carries (WithGrant), and trusts the airlock authority alone: the proxy
// answers each GitHub host with a certificate that authority signed, and no call of this client is
// meant for any other host. A call whose context carries no grant is refused before it is sent.
// The transport keeps its connections by the proxy's URL, password included, so a tunnel one
// grant opened never carries another grant's call.
func (c *Client) HTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		g, ok := req.Context().Value(grantKey{}).(Grant)
		if !ok || g.proxy == nil {
			return nil, errNoGrant
		}
		return g.proxy, nil
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: c.roots, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: transport}
}
