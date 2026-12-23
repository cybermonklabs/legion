package embed

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	entraDefaultAuthority = "https://login.microsoftonline.com"
	// DefaultEntraScope is the scope Azure AI services accept, and the scope the embedder asks
	// for; cmd/dispatch names it as the answerer's default too, so a deployment that configures
	// no scope of its own keeps asking for this one.
	DefaultEntraScope    = "https://cognitiveservices.azure.com/.default"
	entraAssertionType   = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	entraRefreshMargin   = 5 * time.Minute
	entraExchangeTimeout = 30 * time.Second
	entraResponseLimit   = 64 << 10
)

// EntraConfig configures an EntraTokenSource: Microsoft Entra's client-credentials grant with a
// federated assertion, the keyless form of sign-in, so no Azure key is ever stored.
type EntraConfig struct {
	TenantID   string
	ClientID   string
	TokenFile  string
	Scope      string
	Authority  string
	HTTPClient *http.Client
}

// EntraTokenSource exchanges the federated token for an Azure access token and caches it until
// entraRefreshMargin before its expiry. At most one exchange runs at a time: callers that arrive
// during one wait for it and take its token, rather than each signing in again.
type EntraTokenSource struct {
	tokenURL  string
	clientID  string
	tokenFile string
	scope     string
	http      *http.Client
	now       func() time.Time

	slot    chan struct{}
	token   string
	expires time.Time
}

// NewEntraTokenSource checks cfg's shape and returns an EntraTokenSource; it makes no call and
// does not read the token file yet, so a missing file fails the first Embed, not boot.
func NewEntraTokenSource(cfg EntraConfig) (*EntraTokenSource, error) {
	if cfg.TenantID == "" || cfg.ClientID == "" || cfg.TokenFile == "" || cfg.Scope == "" {
		return nil, errors.New("embed: entra sign-in needs a tenant id, a client id, a token file and a scope")
	}
	authority := cmp.Or(cfg.Authority, entraDefaultAuthority)
	base, err := url.Parse(authority)
	if err != nil {
		return nil, fmt.Errorf("embed: entra authority: %w", err)
	}
	if !base.IsAbs() || base.Host == "" {
		return nil, errors.New("embed: entra authority must be an absolute URL with a host")
	}
	client := redirects.Refused(cmp.Or(cfg.HTTPClient, http.DefaultClient))
	return &EntraTokenSource{
		tokenURL:  strings.TrimRight(authority, "/") + "/" + url.PathEscape(cfg.TenantID) + "/oauth2/v2.0/token",
		clientID:  cfg.ClientID,
		tokenFile: cfg.TokenFile,
		scope:     cfg.Scope,
		http:      client,
		now:       time.Now,
		slot:      make(chan struct{}, 1),
	}, nil
}

// Token returns the cached access token while it has more than entraRefreshMargin left, and
// otherwise exchanges the federated token for a new one. A failure is never a throttle: the
// caller's batch is retried as any other infrastructure failure is.
func (s *EntraTokenSource) Token(ctx context.Context) (string, error) {
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-s.slot }()
	if s.token != "" && s.now().Before(s.expires.Add(-entraRefreshMargin)) {
		return s.token, nil
	}
	token, lifetime, err := s.exchange(ctx)
	if err != nil {
		return "", err
	}
	s.token, s.expires = token, s.now().Add(lifetime)
	return token, nil
}

type entraTokenResponse struct {
	AccessToken string          `json:"access_token"`
	ExpiresIn   json.RawMessage `json:"expires_in"`
	Error       string          `json:"error"`
}

func (s *EntraTokenSource) exchange(ctx context.Context) (string, time.Duration, error) {
	raw, err := os.ReadFile(s.tokenFile)
	if err != nil {
		return "", 0, fmt.Errorf("embed: entra read token file: %w", err)
	}
	assertion := strings.TrimSpace(string(raw))
	if assertion == "" {
		return "", 0, fmt.Errorf("embed: entra token file %s is empty", s.tokenFile)
	}
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {s.clientID},
		"client_assertion_type": {entraAssertionType},
		"client_assertion":      {assertion},
		"scope":                 {s.scope},
	}
	ctx, cancel := context.WithTimeout(ctx, entraExchangeTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("embed: entra build request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	response, err := s.http.Do(request)
	if err != nil {
		return "", 0, fmt.Errorf("embed: entra token exchange: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, entraResponseLimit))
	if err != nil {
		return "", 0, fmt.Errorf("embed: entra read response: %w", err)
	}
	var decoded entraTokenResponse
	decodeErr := json.Unmarshal(body, &decoded)
	if response.StatusCode < 200 || response.StatusCode > 299 {
		if decoded.Error != "" {
			return "", 0, fmt.Errorf("embed: entra token exchange: HTTP %s, error %q", response.Status, decoded.Error)
		}
		return "", 0, fmt.Errorf("embed: entra token exchange: HTTP %s", response.Status)
	}
	if decodeErr != nil {
		return "", 0, fmt.Errorf("embed: entra decode response: %w", decodeErr)
	}
	if decoded.AccessToken == "" {
		return "", 0, errors.New("embed: entra answered no access_token")
	}
	lifetime, err := entraLifetime(decoded.ExpiresIn)
	if err != nil {
		return "", 0, err
	}
	return decoded.AccessToken, lifetime, nil
}

func entraLifetime(raw json.RawMessage) (time.Duration, error) {
	value := strings.Trim(string(raw), `"`)
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds <= 0 {
		return 0, fmt.Errorf("embed: entra answered expires_in %q, want a positive number of seconds", value)
	}
	return time.Duration(seconds) * time.Second, nil
}
