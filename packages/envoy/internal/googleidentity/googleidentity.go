package googleidentity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	MetadataHostVar     = "GCE_METADATA_HOST"
	defaultMetadataHost = "metadata.google.internal"
	identityPath        = "/computeMetadata/v1/instance/service-accounts/default/identity"
	TokenTimeout        = 10 * time.Second
)

var client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return dial(ctx, network, address)
}}}

var probeTimeout, tokenTimeout = ProbeTimeout, TokenTimeout

var dial = (&net.Dialer{}).DialContext

var expiryClock clock.Clock = clock.Real()

<<<<<<< HEAD
// TokenWithEnv reads the identity token from the metadata host that getenv gives for
// MetadataHostVar. Each program passes its own settings reader; the envoy program passes the
// clikit accessor.
=======
func Token(ctx context.Context, audience string) (string, error) {
	return TokenWithEnv(ctx, audience, os.Getenv)
}

// TokenWithEnv reads the identity token from the metadata host selected by getenv.
>>>>>>> b79892a6e63e4e59d184ec3ba02194f9eebe43dd
func TokenWithEnv(ctx context.Context, audience string, getenv func(string) string) (string, error) {
	host := metadataHost(getenv)
	callURL := metadataURL(host, identityPath) + "?audience=" + url.QueryEscape(audience) + "&format=full"
	at := server(host)
	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, callURL, nil)
	if err != nil {
		return "", fmt.Errorf("ask %s: %w", at, redact.Class(err))
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s could not be reached: %w", at, redact.Class(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read the answer of %s: %w", at, redact.Class(err))
	}
	if resp.StatusCode/100 != 2 {
		return "", &StatusError{Status: resp.StatusCode, Text: fmt.Sprintf("%s answered HTTP %d", at, resp.StatusCode)}
	}
	token := strings.TrimSpace(string(body))
	if token == "" {
		return "", fmt.Errorf("%s answered an empty identity token", at)
	}
	return token, nil
}

var ErrNoMetadataServer = errors.New("no metadata server")

// StatusError is an answer of the metadata server or of one of Google's identity services whose
// status is no success.
type StatusError struct {
	Status int
	Text   string
}

func (e *StatusError) Error() string { return e.Text }

const ProbeTimeout = 1500 * time.Millisecond

const (
	emailPath = "/computeMetadata/v1/instance/service-accounts/default/email"
	tokenPath = "/computeMetadata/v1/instance/service-accounts/default/token"
)

func metadataURL(host, path string) string { return "http://" + host + path }

func metadataHost(getenv func(string) string) string {
	if host := getenv(MetadataHostVar); host != "" {
		return host
	}
	return defaultMetadataHost
}

func server(host string) string {
	printed := redact.NotPrinted
	if !strings.Contains(host, "/") {
		printed = redact.URL("http://" + host)
	}
	return "the metadata server at " + printed + " (" + MetadataHostVar + " names its host)"
}

// ProbeWithEnv reads the default service account from the metadata host that getenv gives.
func ProbeWithEnv(ctx context.Context, getenv func(string) string) (string, error) {
	return ProbeOnWithEnv(ctx, clock.Real(), getenv)
}

<<<<<<< HEAD
func ProbeOnWithEnv(ctx context.Context, clk clock.Clock, getenv func(string) string) (string, error) {
=======
// ProbeWithEnv reads the default service account from the metadata host selected by getenv.
func ProbeWithEnv(ctx context.Context, getenv func(string) string) (string, error) {
	return probe(ctx, clock.Real(), getenv)
}

func ProbeOn(ctx context.Context, clk clock.Clock) (string, error) {
	return probe(ctx, clk, os.Getenv)
}

func probe(ctx context.Context, clk clock.Clock, getenv func(string) string) (string, error) {
>>>>>>> b79892a6e63e4e59d184ec3ba02194f9eebe43dd
	host := metadataHost(getenv)
	callURL, at := metadataURL(host, emailPath), server(host)
	probeCtx, cancel := clk.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, callURL, nil)
	if err != nil {
		return "", fmt.Errorf("ask %s: %w", at, redact.Class(err))
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("ask %s: %w", at, ctx.Err())
		}
		return "", fmt.Errorf("%w: nothing answered as %s within %s: %w", ErrNoMetadataServer, at, probeTimeout, redact.Class(err))
	}
	defer resp.Body.Close()
	if resp.Header.Get("Metadata-Flavor") != "Google" {
		return "", fmt.Errorf("%w: what answered as %s is not a Google metadata server (its answer carries no Metadata-Flavor: Google)", ErrNoMetadataServer, at)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return "", fmt.Errorf("read the answer of %s: %w", at, redact.Class(err))
	}
	if resp.StatusCode/100 != 2 {
		return "", &StatusError{Status: resp.StatusCode, Text: fmt.Sprintf("%s answered HTTP %d", at, resp.StatusCode)}
	}
	email := strings.TrimSpace(string(body))
	if email == "" {
		return "", fmt.Errorf("%s names no service account", at)
	}
	return email, nil
}

// AccessTokenSourceWithEnv reads access tokens from the metadata host that getenv gives at each
// read.
func AccessTokenSourceWithEnv(getenv func(string) string) oauth2.TokenSource {
	return AccessTokenSourceOnWithEnv(clock.Real(), getenv)
}

func AccessTokenSourceOnWithEnv(clk clock.Clock, getenv func(string) string) oauth2.TokenSource {
	return metadataTokenSource{clk: clk, getenv: getenv}
}

type metadataTokenSource struct {
	clk    clock.Clock
	getenv func(string) string
}

func (s metadataTokenSource) Token() (*oauth2.Token, error) {
<<<<<<< HEAD
	host := metadataHost(s.getenv)
=======
	host := metadataHost(os.Getenv)
>>>>>>> b79892a6e63e4e59d184ec3ba02194f9eebe43dd
	callURL, at := metadataURL(host, tokenPath), server(host)
	ctx, cancel := s.clk.WithTimeout(context.Background(), tokenTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, callURL, nil)
	if err != nil {
		return nil, fmt.Errorf("ask %s: %w", at, redact.Class(err))
	}
	req.Header.Set("Metadata-Flavor", "Google")
	asked := expiryClock.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s could not be reached: %w", ErrNoMetadataServer, at, redact.Class(err))
	}
	defer resp.Body.Close()
	if resp.Header.Get("Metadata-Flavor") != "Google" {
		return nil, fmt.Errorf("%w: what answered as %s is not a Google metadata server (its answer carries no Metadata-Flavor: Google)", ErrNoMetadataServer, at)
	}
	if resp.StatusCode/100 != 2 {
		return nil, &StatusError{Status: resp.StatusCode, Text: fmt.Sprintf("%s answered HTTP %d", at, resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read the answer of %s: %w", at, redact.Class(err))
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return nil, fmt.Errorf("%s answered something other than an access token", at)
	}
	if answer.AccessToken == "" || answer.ExpiresIn <= 0 {
		return nil, fmt.Errorf("%s answered no access token or no expiry", at)
	}
	return &oauth2.Token{AccessToken: answer.AccessToken, TokenType: answer.TokenType, Expiry: asked.Add(time.Duration(answer.ExpiresIn) * time.Second)}, nil
}
