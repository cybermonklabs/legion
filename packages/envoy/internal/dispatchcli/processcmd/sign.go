package processcmd

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

const mintDeadline = 20 * time.Second

const noCredentialExit = 3

var httpURL = regexp.MustCompile(`(?i)^https?://[^/?#@]+(?:[/?#].*)?$`)

type signRequest struct {
	prefix  string
	method  string
	url     string
	session string
}

func originOf(raw string) (string, bool) {
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || r == '\\' {
			return "", false
		}
	}
	if !httpURL.MatchString(raw) {
		return "", false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := parsed.Port()
	if scheme == "http" && port == "80" || scheme == "https" && port == "443" {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, true
}

func refuse(x dispatchcli.Exec, prefix string, code int, text string) error {
	x.Warn(prefix + text)
	return dispatchcli.ExitCode(code)
}

func sign(ctx context.Context, x dispatchcli.Exec, req signRequest) error {
	asked, ok := originOf(req.url)
	if !ok {
		return refuse(x, req.prefix, clikit.BadUsage, "--url must be an http or https URL")
	}
	lookup := func(name string) (string, bool) {
		value := x.Getenv(name)
		return value, value != ""
	}
	settings, err := envoysettings.Load(lookup, "")
	if err != nil {
		return refuse(x, req.prefix, clikit.BadUsage, "Envoy is off: "+err.Error())
	}
	if !settings.Enabled {
		return refuse(x, req.prefix, clikit.BadUsage, "Envoy is off: "+settings.OffReason)
	}
	if listener, ok := originOf(settings.URL); !ok || listener != asked {
		return refuse(x, req.prefix, clikit.BadUsage, "--url names another origin than the Envoy listener the settings name (ENVOY_URL or envoy.url), and no credential goes to it")
	}
	ctx, cancel := context.WithTimeout(ctx, mintDeadline)
	defer cancel()
	tokenFile := strings.TrimSpace(x.Getenv(cipherclient.IdentityVar)) == cipherclient.IdentityTokenFile
	if !tokenFile {
		bearer, err := settings.Bearer(ctx)
		if err != nil {
			return refuse(x, req.prefix, clikit.BadUsage, "Envoy is off: "+err.Error())
		}
		if bearer != "" {
			return x.Print(clikit.Protocol, nil, "Authorization: Bearer "+bearer+"\n")
		}
		if gap := brokerGap(x); gap != "" {
			return refuse(x, req.prefix, noCredentialExit, "no credential: ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and "+gap)
		}
	}
	headers, err := brokerHeaders(ctx, x, req)
	if err != nil {
		return refuse(x, req.prefix, clikit.Failed, "this machine's Envoy credential could not be minted: "+err.Error())
	}
	return x.Print(clikit.Protocol, nil, headers)
}

func brokerGap(x dispatchcli.Exec) string {
	if strings.TrimSpace(x.Getenv(cipherclient.BrokerURLVar)) == "" {
		return cipherclient.BrokerURLVar + " names no secrets broker to trade it at"
	}
	if strings.TrimSpace(x.Getenv(cipherclient.IdentityVar)) == "" {
		return cipherclient.IdentityVar + " names no identity this machine proves"
	}
	return ""
}

func brokerHeaders(ctx context.Context, x dispatchcli.Exec, req signRequest) (string, error) {
	broker, err := brokerClient(ctx, x, req.session)
	if err != nil {
		return "", err
	}
	captured := &capture{}
	request, err := http.NewRequestWithContext(ctx, req.method, req.url, nil)
	if err != nil {
		return "", errors.New("the request could not be prepared")
	}
	response, err := cipherclient.NewTokenTransport(broker, captured).RoundTrip(request)
	if err != nil {
		return "", err
	}
	_ = response.Body.Close()
	authorization, proof := captured.header.Get("Authorization"), captured.header.Get("DPoP")
	if authorization == "" || proof == "" {
		return "", errors.New("the secrets broker's token gave no DPoP proof")
	}
	return "Authorization: " + authorization + "\nDPoP: " + proof + "\n", nil
}

func brokerClient(ctx context.Context, x dispatchcli.Exec, session string) (*cipherclient.Client, error) {
	if strings.TrimSpace(x.Getenv(cipherclient.IdentityVar)) == cipherclient.IdentityTokenFile {
		return cipherclient.NewTokenFileClient(x.Getenv, false, "")
	}
	subject, err := cipherclient.MachineIdentity(x.Getenv)
	if err != nil {
		return nil, err
	}
	if subject == nil {
		return nil, errors.New(cipherclient.IdentityVar + " names no identity this machine proves")
	}
	key, err := cipherclient.MachineKey(x.Getenv)
	if err != nil {
		return nil, err
	}
	brokerHTTP := cipherclient.HTTPClient()
	brokerHTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	broker, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(x.Getenv(cipherclient.BrokerURLVar)), Key: key, Subject: subject,
		Session: cipherclient.TradeSession(x.Getenv, session), NoLauncherCredential: true, HTTP: brokerHTTP,
	})
	if err != nil {
		return nil, err
	}
	if _, err := broker.Token(ctx); err != nil {
		return nil, err
	}
	return broker, nil
}

type capture struct {
	header http.Header
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.header = r.Header.Clone()
	return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}
