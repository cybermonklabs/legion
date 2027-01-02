package dispatchcli

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dpopproof"
)

func (f *runtimeFrame) DispatchURL() string {
	base, _ := f.dispatchURL()
	return base
}

func (f *runtimeFrame) dispatchURL() (string, error) {
	config, err := f.dispatchConfig()
	return config.baseURL, err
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
	return notSignedIn("No Dispatch credential is available for this call.")
}

func (f *runtimeFrame) productionCredential(ctx context.Context, session string) (dispatchclient.Doer, error) {
	files, usingFiles, err := cipherclient.DispatchTokenFiles(f.setting)
	if err != nil {
		return nil, credentialSetting(err.Error())
	}
	forced, read, err := f.brokerTradeSetting()
	if err != nil {
		return nil, err
	}
	config, err := f.dispatchConfig()
	if err != nil {
		return nil, err
	}
	if usingFiles {
		for _, file := range [...]dispatchSettingsFile{config.chosen, config.checkout} {
			if file.Token != nil {
				return nil, credentialSetting("Dispatch broker token files must be the only credential, and dispatch.token is set in " + file.path + ".")
			}
		}
		transport, err := cipherclient.NewTokenFilesSnapshotTransport(files, nil, f.clock.Now)
		if err != nil {
			return nil, credentialSetting(err.Error())
		}
		client := oneExchangeHTTP()
		client.Transport = transport
		return client, nil
	}
	if !forced {
		token, err := f.bearer(ctx, config)
		if err != nil {
			return nil, err
		}
		if token != "" {
			return authorizedDoer(config.baseURL, "Bearer "+token, nil), nil
		}
	}
	return f.brokerCredential(ctx, session, config.baseURL, read)
}

func (f *runtimeFrame) brokerCredential(ctx context.Context, session, address string, read *cipherclient.ReadTrade) (dispatchclient.Doer, error) {
	ctx, cancel := withClockTimeout(ctx, f.clock, 30*time.Second)
	defer cancel()
	sessionClient, err := cipherclient.NewSessionClient(ctx, f.Getenv, session, read, cipherclient.SessionClientOptions{
		UserAgent: f.UserAgent("dispatch"),
	})
	if err != nil {
		return notSignedIn("No Dispatch broker credential is available. " + err.Error())
	}
	token, err := sessionClient.Client.Token(ctx)
	if err != nil {
		return notSignedIn("Could not obtain a Dispatch broker credential. " + err.Error())
	}
	key := sessionClient.Client.Key()
	origin := dispatchOrigin(address)
	tokenHash := dpopproof.TokenHash(token.AccessToken)
	return authorizedDoer(address, "DPoP "+token.AccessToken, func(req *http.Request) (string, error) {
		path := req.URL.EscapedPath()
		if path == "" {
			path = "/"
		}
		return dpopproof.SignAt(key, strings.ToUpper(req.Method), origin+path, "", tokenHash, f.clock.Now())
	}), nil
}

var brokerCutForm = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,6})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func (f *runtimeFrame) brokerTradeSetting() (bool, *cipherclient.ReadTrade, error) {
	broker, read := f.setting("DISPATCH_TOKEN_BROKER"), f.setting("DISPATCH_TOKEN_BROKER_READ")
	for _, setting := range [...]struct{ name, value string }{
		{"DISPATCH_TOKEN_BROKER", broker},
		{"DISPATCH_TOKEN_BROKER_READ", read},
	} {
		if setting.value != "" && setting.value != "1" {
			return false, nil, credentialSetting(setting.name + " takes 1 or can be left unset.")
		}
	}
	cut := f.setting("DISPATCH_TOKEN_BROKER_AS_OF")
	if cut != "" {
		if read == "" {
			return false, nil, credentialSetting("DISPATCH_TOKEN_BROKER_AS_OF requires DISPATCH_TOKEN_BROKER_READ=1.")
		}
		instant, err := time.Parse(time.RFC3339Nano, cut)
		if !brokerCutForm.MatchString(cut) || err != nil || instant.IsZero() {
			return false, nil, credentialSetting("DISPATCH_TOKEN_BROKER_AS_OF must be an RFC 3339 time with at most six fractional digits.")
		}
	}
	if read == "1" {
		return true, &cipherclient.ReadTrade{AsOf: cut}, nil
	}
	return broker == "1" || f.setting(cipherclient.IdentityVar) == cipherclient.IdentityTokenFile, nil, nil
}

func (f *runtimeFrame) brokerOnly() bool {
	return f.setting("DISPATCH_TOKEN_BROKER") == "1" || f.setting("DISPATCH_TOKEN_BROKER_READ") == "1" ||
		f.setting(cipherclient.IdentityVar) == cipherclient.IdentityTokenFile
}

func (f *runtimeFrame) projectCredential() (string, dispatchclient.Doer, error) {
	const setting = "DISPATCH_RESULTS_TOKEN"
	baseURL, err := checkedAddress(f.setting("DISPATCH_URL"))
	if err != nil {
		return "", nil, clikit.Usage("Set DISPATCH_URL to the Dispatch address for this project result.")
	}
	token, err := validatedToken(setting, f.setting(setting))
	if err != nil {
		return "", nil, clikit.Usage("Run under agent-secrets result-grant to supply a valid DISPATCH_RESULTS_TOKEN.")
	}
	return baseURL, authorizedDoer(baseURL, "DPoP "+token, nil), nil
}

func authorizedDoer(address, authorization string, proof func(*http.Request) (string, error)) dispatchclient.Doer {
	origin := dispatchOrigin(address)
	client := oneExchangeHTTP()
	return doExchange(func(req *http.Request) (*http.Response, error) {
		if dispatchOrigin(req.URL.String()) != origin || req.Host != "" && dispatchOrigin(req.URL.Scheme+"://"+req.Host) != origin {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, fmt.Errorf("Dispatch credential is for %s only", origin)
		}
		request := req.Clone(req.Context())
		request.Header.Set("Authorization", authorization)
		if proof != nil {
			signed, err := proof(request)
			if err != nil {
				if request.Body != nil {
					_ = request.Body.Close()
				}
				return nil, err
			}
			request.Header.Set("DPoP", signed)
		}
		if request.Header.Get("Idempotency-Key") != "" || request.Header.Get("X-Idempotency-Key") != "" {
			request.GetBody = nil
		}
		return client.Do(request)
	})
}

func notSignedIn(detail string) (dispatchclient.Doer, error) {
	return nil, &dispatchclient.Error{Problem: dispatchwire.Problem{
		Code: clikit.CodeNotSignedIn, Detail: detail,
	}, Outcome: dispatchclient.NotApplied}
}
