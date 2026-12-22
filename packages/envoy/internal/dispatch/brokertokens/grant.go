package brokertokens

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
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

// Credentials is every credential g carries, in each form a call or its answer may hold it: the
// placeholder, the proxy password, that password as a URL writes it, and the Basic credential a
// call sends the proxy, the longest first. No message may print any of them.
func (g Grant) Credentials() []string {
	credentials := []string{g.Placeholder}
	if g.proxy != nil {
		if password, ok := g.proxy.User.Password(); ok {
			credentials = append(credentials, password, strings.TrimPrefix(url.UserPassword("", password).String(), ":"),
				base64.StdEncoding.EncodeToString([]byte(g.proxy.User.Username()+":"+password)))
		}
	}
	credentials = slices.DeleteFunc(credentials, func(credential string) bool { return credential == "" })
	slices.SortFunc(credentials, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	return slices.Compact(credentials)
}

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
// meant for any other host. A call whose context carries no grant is refused before it is sent. A
// CONNECT the proxy answers other than 200 opens no tunnel, so no request of the call leaves for
// GitHub: the call answers a *TunnelRefused.
// The transport speaks HTTP/1.1 alone and keeps its connections by the proxy's URL, password
// included, so a tunnel one grant opened never carries another grant's call: an HTTP/2
// connection would be pooled by its target host, and taken before the proxy is chosen. Protocols
// and an empty TLSNextProto each turn HTTP/2 off, so neither alone is what keeps it off.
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
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, answer *http.Response) error {
		if answer.StatusCode == http.StatusOK {
			return nil
		}
		return &TunnelRefused{Status: answer.StatusCode, Code: answer.Header.Get("Cipher-Proxy-Code")}
	}
	return &http.Client{Transport: transport}
}

// TunnelRefused is the airlock proxy's answer other than 200 to a CONNECT: it opened no tunnel,
// so no request of the call left for the host the CONNECT names. Code is its Cipher-Proxy-Code,
// such as GRANT_NOT_LIVE once the grant has ended.
type TunnelRefused struct {
	Status int
	Code   string
}

func (e *TunnelRefused) Error() string {
	text := "the airlock proxy refused the tunnel: " + http.StatusText(e.Status)
	if e.Code != "" {
		text += " (" + e.Code + ")"
	}
	return text
}
