// packages/envoy/internal/googleidentity/googleidentity.go
//
// Package googleidentity reads a machine's own Google identity from the Compute Engine metadata
// server. Token reads the identity token a Google Cloud VM, and a pod on Google Kubernetes
// Engine, presents as the subject of the broker's RFC 8693 exchange. It asks for format=full, so
// a token minted on an instance carries the google.compute_engine claims an exchange entry may
// pin on, and it reads the token alone: nothing here verifies a signature, an issuer, an audience
// or an expiry, which is the broker's work, and nothing here parses a claim. Probe says, within
// ProbeTimeout, whether a Google metadata server answers and which service account it names, and
// AccessTokenSource reads that account's OAuth access token, for a store command's last
// credential source (the GCP store's writer, secretstore/gcp). An answer that does not carry
// Metadata-Flavor: Google is no metadata server to either of them.
//
// The transport has no proxy at all, as cloud.google.com/go/compute/metadata's does.
// http.DefaultClient honours HTTP_PROXY, and the metadata server's address is link-local rather
// than loopback, so the default transport would hand whatever a proxy variable names the
// machine's identity token — a credential that acts as that machine until it expires, fetched
// again before every renewal, so one misread variable would hand over a fresh one each time.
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
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	// MetadataHostVar replaces the metadata server's host (and port), as Google's own client
	// libraries read it. Its value is a host, with no scheme.
	MetadataHostVar     = "GCE_METADATA_HOST"
	defaultMetadataHost = "metadata.google.internal"
	identityPath        = "/computeMetadata/v1/instance/service-accounts/default/identity"
	// TokenTimeout bounds one token fetch. The metadata server is on the host's own link, so a
	// fetch that takes longer than this is a fault, not a slow network.
	TokenTimeout = 10 * time.Second
)

var client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return dial(ctx, network, address)
}}}

var probeTimeout, tokenTimeout = ProbeTimeout, TokenTimeout

var dial = (&net.Dialer{}).DialContext

var expiryClock clock.Clock = clock.Real()

func tokenURL(audience string) string {
	return metadataURL(identityPath) + "?audience=" + url.QueryEscape(audience) + "&format=full"
}

// Token asks the metadata server for this machine's identity token for audience. format=full is
// required: without it Google mints a token carrying no google.compute_engine claims, which names
// no project, zone or instance, so an exchange entry pinned to either refuses it. Every error
// names the server as server() does and never the token.
func Token(ctx context.Context, audience string) (string, error) {
	callURL, at := tokenURL(audience), server()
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
		return "", fmt.Errorf("%s answered HTTP %d", at, resp.StatusCode)
	}
	token := strings.TrimSpace(string(body))
	if token == "" {
		return "", fmt.Errorf("%s answered an empty identity token", at)
	}
	return token, nil
}

// ErrNoMetadataServer is the answer of Probe and of AccessTokenSource's token, on any clock
// (ProbeOn, AccessTokenSourceOn), where no Google listened at its address: its host name did not
// resolve, no connection came within ProbeTimeout, nothing answered within the read's own bound
// (ProbeTimeout for Probe, TokenTimeout for a token), or what answered did not say it is Google's.
// A caller reads it as the absence of a machine identity, not as a fault.
var ErrNoMetadataServer = errors.New("no metadata server")

// ProbeTimeout bounds Probe, and the dial of every read here (client). A machine that has a
// metadata server answers on its own link in milliseconds; a laptop has none, and a dial to
// metadata.google.internal there can hang on a resolver or a captive network, so this is the whole
// wait such a machine pays to learn it has no metadata server.
const ProbeTimeout = 1500 * time.Millisecond

const (
	emailPath = "/computeMetadata/v1/instance/service-accounts/default/email"
	tokenPath = "/computeMetadata/v1/instance/service-accounts/default/token"
)

func metadataURL(path string) string { return "http://" + metadataHost() + path }

func metadataHost() string {
	if host := os.Getenv(MetadataHostVar); host != "" {
		return host
	}
	return defaultMetadataHost
}

func server() string {
	host := metadataHost()
	printed := redact.NotPrinted
	if !strings.Contains(host, "/") {
		printed = redact.URL("http://" + host)
	}
	return "the metadata server at " + printed + " (" + MetadataHostVar + " names its host)"
}

// Probe asks the metadata server which service account this machine runs as, within
// ProbeTimeout, through the package's proxy-free transport. It answers ErrNoMetadataServer
// (wrapped with what it saw) where no Google metadata server answered: a dial error, a host name
// that does not resolve, a timeout, or an answer without the Metadata-Flavor: Google header that
// every answer of Google's carries. A Google metadata server that answers anything but a success,
// or an empty email, is a fault, and its error is not ErrNoMetadataServer. It is ProbeOn on the
// wall clock.
func Probe(ctx context.Context) (string, error) { return ProbeOn(ctx, clock.Real()) }

// ProbeOn is Probe with the read's ProbeTimeout on clk; the dial's stays on the wall clock
// (client). The bound ends the read through the request's context, so a deadline of a fake clock
// (clocktest), which reports no Deadline, ends it once the test moves the fake there, as the wall
// clock's ends it once the time has passed.
func ProbeOn(ctx context.Context, clk clock.Clock) (string, error) {
	callURL, at := metadataURL(emailPath), server()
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
		return "", fmt.Errorf("%s answered HTTP %d", at, resp.StatusCode)
	}
	email := strings.TrimSpace(string(body))
	if email == "" {
		return "", fmt.Errorf("%s names no service account", at)
	}
	return email, nil
}

// AccessTokenSource is the OAuth access token of the instance's default service account, read
// from the metadata server through the package's proxy-free transport, each token expiring when
// the metadata server's expires_in says. It is not cloud.google.com/go/compute/metadata's
// ComputeTokenSource, whose OnGCE answer that library caches for the whole process. A caller
// that asks for several tokens wraps it in oauth2.ReuseTokenSource. It is AccessTokenSourceOn on
// the wall clock.
func AccessTokenSource() oauth2.TokenSource { return AccessTokenSourceOn(clock.Real()) }

// AccessTokenSourceOn is AccessTokenSource with each token read's TokenTimeout on clk, as ProbeOn
// is Probe with its bound on clk. A token's expiry is read on expiryClock, never on clk: it stays
// on the wall clock, which oauth2.Token.Valid reads it against.
func AccessTokenSourceOn(clk clock.Clock) oauth2.TokenSource { return metadataTokenSource{clk: clk} }

type metadataTokenSource struct{ clk clock.Clock }

func (s metadataTokenSource) Token() (*oauth2.Token, error) {
	callURL, at := metadataURL(tokenPath), server()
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
		return nil, fmt.Errorf("%s answered HTTP %d", at, resp.StatusCode)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&answer); err != nil {
		return nil, fmt.Errorf("%s answered something other than an access token", at)
	}
	if answer.AccessToken == "" || answer.ExpiresIn <= 0 {
		return nil, fmt.Errorf("%s answered no access token or no expiry", at)
	}
	return &oauth2.Token{AccessToken: answer.AccessToken, TokenType: answer.TokenType, Expiry: asked.Add(time.Duration(answer.ExpiresIn) * time.Second)}, nil
}
