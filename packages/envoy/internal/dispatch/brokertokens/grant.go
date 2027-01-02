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

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/sendgate"
	"github.com/sjawhar/envoy/internal/serverwait"
)

type Grant struct {
	Profile     string
	Placeholder string
	ExpiresAt   time.Time

	proxy      *url.URL
	caPEM      []byte
	reuseUntil time.Time
}

func (g Grant) ProxyURL() string { return g.proxy.String() }

func (g Grant) CAPEM() []byte { return g.caPEM }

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

func WithGrant(ctx context.Context, g Grant) context.Context {
	return context.WithValue(ctx, grantKey{}, g)
}

type Granter interface {
	Grant(ctx context.Context, profile string) (Grant, error)
}

type TokenRegistrar interface {
	RegisterInstallationToken(token string, installation int64, expires time.Time)
	SeeInstallation(app, installation int64, account string)
}

func Call(ctx context.Context, grants Granter, client TokenRegistrar, owner, profile string) (context.Context, Grant, error) {
	grant, err := grants.Grant(ctx, profile)
	if err != nil {
		return ctx, Grant{}, err
	}
	client.RegisterInstallationToken(grant.Placeholder, WriterInstallationID, grant.PlaceholderExpires())
	client.SeeInstallation(WriterAppID, WriterInstallationID, owner)
	return WithGrant(ctx, grant), grant, nil
}

var errNoGrant = errors.New("brokertokens: a GitHub call through the airlock proxy carries no grant")

func keepToHTTP1(transport *http.Transport) {
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	if transport.TLSClientConfig != nil {
		transport.TLSClientConfig.NextProtos = nil
	}
}

func overHTTP1(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	transport, ok := base.(*http.Transport)
	if !ok {
		return client
	}
	transport = transport.Clone()
	keepToHTTP1(transport)
	kept := *client
	kept.Transport = transport
	return &kept
}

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
	keepToHTTP1(transport)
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
	wait      func(ctx context.Context, after time.Duration) error
}

func (t *policyProxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := sendgate.Check(req.Context()); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	first := t.Transport
	if sendgate.Gated(req.Context()) {
		first = t.freshTransport()
	}
	if req.URL.Scheme != "https" {
		return first.RoundTrip(req)
	}
	retry := cipherclient.NewPolicyRetry()
	resp, err := first.RoundTrip(req)
	after, stale := proxyPolicyStale(resp, err)
	if !stale {
		return resp, err
	}
	hasBody := req.Body != nil && req.Body != http.NoBody
	if hasBody && req.GetBody == nil {
		return resp, err
	}

	ctx, cancel := retry.Context(req.Context())
	fresh := t.freshTransport()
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
		if waitErr := t.waitToRetry(ctx, &retry, after); waitErr != nil {
			if hasBody && next.Body != nil {
				_ = next.Body.Close()
			}
			cancel()
			if err != nil {
				return nil, fmt.Errorf("%w: %w", waitErr, err)
			}
			return nil, fmt.Errorf("airlock HTTP 503 POLICY_STALE: %w", waitErr)
		}
		if refused := sendgate.Check(ctx); refused != nil {
			if hasBody && next.Body != nil {
				_ = next.Body.Close()
			}
			cancel()
			return nil, refused
		}
		resp, err = fresh.RoundTrip(next)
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

func (t *policyProxyTransport) freshTransport() *http.Transport {
	t.retryOnce.Do(func() {
		t.fresh = t.Transport.Clone()
		t.fresh.DisableKeepAlives = true
	})
	return t.fresh
}

func (t *policyProxyTransport) waitToRetry(ctx context.Context, retry *cipherclient.PolicyRetry, after time.Duration) error {
	if t.wait != nil {
		return t.wait(ctx, after)
	}
	return retry.Wait(ctx, after, t.log, "send a request through the airlock proxy")
}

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
