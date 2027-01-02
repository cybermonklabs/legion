package dispatchcli

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
)

func (f *runtimeFrame) DispatchURL() string {
	base, _ := f.dispatchURL()
	return base
}

func (f *runtimeFrame) dispatchURL() (string, error) {
	return checkedAddress(f.Getenv("DISPATCH_URL"))
}

func checkedAddress(address string) (string, error) {
	address = strings.TrimRight(strings.TrimSpace(address), "/")
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", clikit.Failure(clikit.Problem{Code: "INVALID_DISPATCH_URL", Detail: "Set DISPATCH_URL to an HTTP or HTTPS address without credentials, a query or a fragment."})
	}
	return address, nil
}

func oneExchangeHTTP() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type doExchange func(*http.Request) (*http.Response, error)

func (do doExchange) Do(req *http.Request) (*http.Response, error) { return do(req) }

type lazyCredential struct {
	once sync.Once
	load func(context.Context) (dispatchclient.Doer, error)
	doer dispatchclient.Doer
	err  error
}

func (c *lazyCredential) resolve(ctx context.Context) (dispatchclient.Doer, error) {
	c.once.Do(func() { c.doer, c.err = c.load(ctx) })
	return c.doer, c.err
}

func (c *lazyCredential) Do(req *http.Request) (*http.Response, error) {
	doer, err := c.resolve(req.Context())
	if err != nil {
		return nil, err
	}
	return doer.Do(req)
}

func (f *runtimeFrame) DispatchDoer(session string) dispatchclient.Doer {
	return f.credentialFor(session)
}

func (f *runtimeFrame) credentialFor(session string) *lazyCredential {
	if existing, ok := f.transports.Load(session); ok {
		return existing.(*lazyCredential)
	}
	fresh := &lazyCredential{load: func(ctx context.Context) (dispatchclient.Doer, error) { return f.credential(ctx, session) }}
	shared, _ := f.transports.LoadOrStore(session, fresh)
	return shared.(*lazyCredential)
}

func (f *runtimeFrame) credential(ctx context.Context, session string) (dispatchclient.Doer, error) {
	if f.resolveCredential != nil {
		return f.resolveCredential(ctx, session)
	}
	return notSignedIn()
}

func (f *runtimeFrame) productionCredential(_ context.Context, _ string) (dispatchclient.Doer, error) {
	if token := strings.TrimSpace(f.Getenv("DISPATCH_TOKEN")); token != "" {
		return authorizedDoer("Bearer " + token), nil
	}
	return notSignedIn()
}

func authorizedDoer(authorization string) dispatchclient.Doer {
	client := oneExchangeHTTP()
	return doExchange(func(req *http.Request) (*http.Response, error) {
		request := req.Clone(req.Context())
		request.Header.Set("Authorization", authorization)
		return client.Do(request)
	})
}

func notSignedIn() (dispatchclient.Doer, error) {
	return nil, &dispatchclient.Error{Problem: dispatchwire.Problem{
		Code: clikit.CodeNotSignedIn, Detail: "No Dispatch credential is available for this call.",
	}, Outcome: dispatchclient.NotApplied}
}
