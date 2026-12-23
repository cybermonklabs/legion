package brokertokens

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/serverwait"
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
// (githubapp.Client.RegisterInstallationToken), and tells the client's rate counter of an
// installation on an account (githubapp.Client.SeeInstallation).
type TokenRegistrar interface {
	RegisterInstallationToken(token string, installation int64, expires time.Time)
	SeeInstallation(app, installation int64, account string)
}

// Call starts one GitHub write on owner's repository under profile's grant from grants: it
// registers the grant's placeholder with client as a token of the writer App's installation
// (WriterInstallationID) until PlaceholderExpires, so the client holds, records and counts the write
// under that installation, whose budget every profile spends, and tells client's rate counter of
// that installation on owner (SeeInstallation), since no App Dispatch mints tokens of lists it. It
// answers ctx carrying the grant (WithGrant) and the grant, whose placeholder the write carries as
// its token and whose credentials no error of it may print (Redact). A refused grant registers
// nothing.
func Call(ctx context.Context, grants Granter, client TokenRegistrar, owner, profile string) (context.Context, Grant, error) {
	grant, err := grants.Grant(ctx, profile)
	if err != nil {
		return ctx, Grant{}, err
	}
	client.RegisterInstallationToken(grant.Placeholder, WriterInstallationID, grant.PlaceholderExpires())
	client.SeeInstallation(WriterAppID, WriterInstallationID, owner)
	return WithGrant(ctx, grant), grant, nil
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
// A replayable request is retried only when the proxy confirms it was not forwarded and names
// POLICY_STALE.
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
		refusal := &TunnelRefused{Status: answer.StatusCode, Code: answer.Header.Get("Cipher-Proxy-Code")}
		if cipherclient.IsPolicyStale(refusal.Status, refusal.Code) {
			refusal.retryAfter, _ = serverwait.Read(answer.Header, time.Now())
		}
		return refusal
	}
	return &http.Client{Transport: &policyProxyTransport{Transport: transport, log: c.log}}
}

type policyProxyTransport struct {
	*http.Transport
	log       *slog.Logger
	retryOnce sync.Once
	fresh     *http.Transport
}

func (t *policyProxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The proxy does not rewrite the response markers of a plain HTTP upstream.
	if req.URL.Scheme != "https" {
		return t.Transport.RoundTrip(req)
	}
	retry := cipherclient.NewPolicyRetry()
	resp, err := t.Transport.RoundTrip(req)
	after, stale := proxyPolicyStale(resp, err)
	if !stale {
		return resp, err
	}
	hasBody := req.Body != nil && req.Body != http.NoBody
	if hasBody && req.GetBody == nil {
		return resp, err
	}

	ctx, cancel := retry.Context(req.Context())
	t.retryOnce.Do(func() {
		// A retry needs a new tunnel even if Go drained the stale response into its pool.
		// Leave other grants' connections in the ordinary pool alone.
		t.fresh = t.Transport.Clone()
		t.fresh.DisableKeepAlives = true
	})
	for {
		if resp != nil {
			_ = resp.Body.Close()
		}
		next := req.WithContext(ctx)
		if hasBody {
			body, err := req.GetBody()
			if err != nil {
				cancel()
				return nil, fmt.Errorf("reopen the request body after airlock HTTP 503 POLICY_STALE: %w", err)
			}
			next.Body = body
		}
		if waitErr := retry.Wait(ctx, after, t.log, "send a request through the airlock proxy"); waitErr != nil {
			if hasBody && next.Body != nil {
				_ = next.Body.Close()
			}
			cancel()
			if err != nil {
				return nil, fmt.Errorf("%w: %w", waitErr, err)
			}
			return nil, fmt.Errorf("airlock HTTP 503 POLICY_STALE: %w", waitErr)
		}
		resp, err = t.fresh.RoundTrip(next)
		after, stale = proxyPolicyStale(resp, err)
		if stale {
			continue
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
				cause := context.Cause(ctx)
				cancel()
				return nil, fmt.Errorf("airlock HTTP 503 POLICY_STALE: %w", cause)
			}
			cancel()
			return resp, err
		}
		resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
		return resp, nil
	}
}

// A refused CONNECT carries no request. Inside a tunnel, require the proxy's explicit
// confirmation that the request did not reach GitHub.
func proxyPolicyStale(resp *http.Response, err error) (time.Duration, bool) {
	if err != nil {
		var refused *TunnelRefused
		if errors.As(err, &refused) && cipherclient.IsPolicyStale(refused.Status, refused.Code) {
			return refused.retryAfter, true
		}
		return 0, false
	}
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Cipher-Proxy-Forwarded") != "false" ||
		!cipherclient.IsPolicyStale(resp.StatusCode, resp.Header.Get("Cipher-Proxy-Code")) {
		return 0, false
	}
	delay, _ := serverwait.Read(resp.Header, time.Now())
	return delay, true
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// TunnelRefused is the airlock proxy's answer other than 200 to a CONNECT: it opened no tunnel,
// so no request of the call left for the host the CONNECT names. Code is its Cipher-Proxy-Code,
// such as GRANT_NOT_LIVE once the grant has ended.
type TunnelRefused struct {
	Status     int
	Code       string
	retryAfter time.Duration
}

func (e *TunnelRefused) Error() string {
	text := "the airlock proxy refused the tunnel: " + http.StatusText(e.Status)
	if e.Code != "" {
		text += " (" + e.Code + ")"
	}
	return text
}
