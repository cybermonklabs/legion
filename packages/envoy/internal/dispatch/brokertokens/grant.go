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

// PlaceholderExpires is when a registration of g's placeholder as an installation token ends: g's
// own end, or an hour from now for a grant that names none. Each write registers its placeholder
// again, so the registration need only outlast one call, and an hour is the life GitHub gives the
// installation token the proxy swaps in.
func (g Grant) PlaceholderExpires() time.Time {
	if g.ExpiresAt.IsZero() {
		return time.Now().Add(time.Hour)
	}
	return g.ExpiresAt
}

// redacted stands in a message's text for a credential taken out of it.
const redacted = "[redacted]"

// Redact is text with each of g's credentials taken out, and with the start of one that a cut of
// GitHub's text left right before the cut's `…` (githubapp.ShownBody) taken out too.
func (g Grant) Redact(text string) string {
	credentials := g.Credentials()
	for _, credential := range credentials {
		text = strings.ReplaceAll(text, credential, redacted)
	}
	pieces := strings.Split(text, "…")
	for i := range len(pieces) - 1 {
		pieces[i] = redactCredentialStart(pieces[i], credentials)
	}
	return strings.Join(pieces, "…")
}

// redactCredentialStart is head with the longest start of each credential that head ends with
// taken out.
func redactCredentialStart(head string, credentials []string) string {
	for _, credential := range credentials {
		for n := min(len(credential)-1, len(head)); n > 0; n-- {
			if strings.HasSuffix(head, credential[:n]) {
				head = head[:len(head)-n] + redacted
				break
			}
		}
	}
	return head
}

type grantKey struct{}

// WithGrant is ctx carrying g, which a call of the Client's HTTPClient made under it goes through
// the airlock proxy with.
func WithGrant(ctx context.Context, g Grant) context.Context {
	return context.WithValue(ctx, grantKey{}, g)
}

// Granter releases the grant of a profile (Client.Grant).
type Granter interface {
	Grant(ctx context.Context, profile string) (Grant, error)
}

// TokenRegistrar holds a token as one of an installation's until it expires
// (githubapp.Client.RegisterInstallationToken).
type TokenRegistrar interface {
	RegisterInstallationToken(token string, installation int64, expires time.Time)
}

// Call starts one GitHub write under profile's grant from grants: it registers the grant's
// placeholder with client as a token of the writer App's installation (WriterInstallationID) until
// PlaceholderExpires, so the client holds, records and counts the write under that installation,
// whose budget every profile spends, and answers ctx carrying the grant (WithGrant) and the grant,
// whose placeholder the write carries as its token and whose credentials no error of it may print
// (Redact). A refused grant registers nothing.
func Call(ctx context.Context, grants Granter, client TokenRegistrar, profile string) (context.Context, Grant, error) {
	grant, err := grants.Grant(ctx, profile)
	if err != nil {
		return ctx, Grant{}, err
	}
	client.RegisterInstallationToken(grant.Placeholder, WriterInstallationID, grant.PlaceholderExpires())
	return WithGrant(ctx, grant), grant, nil
}

// errNoGrant refuses a call made under no grant (WithGrant), before it is sent anywhere.
var errNoGrant = errors.New("brokertokens: a GitHub call through the airlock proxy carries no grant")

// HTTPClient is the client whose every call goes through the airlock proxy with the password of
// the grant its context carries (WithGrant), and trusts the airlock authority alone: the proxy
// answers each GitHub host with a certificate that authority signed, and no call of this client is
// meant for any other host. A call whose context carries no grant is refused before it is sent.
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
	return &http.Client{Transport: transport}
}
