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

func (c *lazyCredential) Do(req *http.Request) (*http.Response, error) {
	c.once.Do(func() { c.doer, c.err = c.load(req.Context()) })
	if c.err != nil {
		return nil, c.err
	}
	return c.doer.Do(req)
}

func (f *runtimeFrame) DispatchDoer(session string) dispatchclient.Doer {
	if existing, ok := f.transports.Load(session); ok {
		return existing.(dispatchclient.Doer)
	}
	fresh := &lazyCredential{load: func(ctx context.Context) (dispatchclient.Doer, error) { return f.credential(ctx, session) }}
	shared, _ := f.transports.LoadOrStore(session, fresh)
	return shared.(dispatchclient.Doer)
}

func (f *runtimeFrame) credential(ctx context.Context, session string) (dispatchclient.Doer, error) {
	if f.resolveCredential != nil {
		return f.resolveCredential(ctx, session)
	}
	return nil, &dispatchclient.Error{Problem: dispatchwire.Problem{
		Code: clikit.CodeNotSignedIn, Detail: "No Dispatch credential is available for this call.",
	}, Outcome: dispatchclient.NotApplied}
}
