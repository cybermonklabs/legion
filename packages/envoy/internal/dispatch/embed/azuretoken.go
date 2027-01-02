package embed

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	entraDefaultAuthority = "https://login.microsoftonline.com"
	DefaultEntraScope     = "https://cognitiveservices.azure.com/.default"
	entraAssertionType    = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	entraRefreshMargin    = 5 * time.Minute
	entraUseMargin        = 30 * time.Second
	entraExchangeTimeout  = 30 * time.Second
	entraResponseLimit    = 64 << 10
)

const entraRefreshFailedLine = "dispatch: the refresh of the model service's Entra token failed; the token it was to replace is still used"

type EntraConfig struct {
	TenantID   string
	ClientID   string
	TokenFile  string
	Scope      string
	Authority  string
	HTTPClient *http.Client
}

// EntraTokenSource signs in to Entra with a workload's federated token and keeps the access token
// until it expires.
type EntraTokenSource struct {
	tokenURL  string
	clientID  string
	tokenFile string
	scope     string
	http      *http.Client
	now       func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time

	exchanges singleflight.Group
}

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
	}, nil
}

// Token answers the token it holds while that token has over 30 s left, and in the token's last five
// minutes starts a refresh beside that answer. With less left it waits for an exchange, or until ctx
// ends. One exchange runs at a time, for every caller. It runs under a bound of its own (30 s) and
// not under ctx, so a caller that leaves does not end it, and the next caller gets its token.
func (s *EntraTokenSource) Token(ctx context.Context) (string, error) {
	token, left := s.held()
	if left > entraRefreshMargin {
		return token, nil
	}
	exchanged := s.startExchange(ctx)
	if left > entraUseMargin {
		return token, nil
	}
	select {
	case result := <-exchanged:
		return result.Val.(string), result.Err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *EntraTokenSource) held() (string, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token, s.expires.Sub(s.now())
}

func (s *EntraTokenSource) startExchange(ctx context.Context) <-chan singleflight.Result {
	asked := s.now()
	return s.exchanges.DoChan("", func() (any, error) {
		if token, left := s.held(); left > entraRefreshMargin {
			return token, nil
		}
		token, lifetime, err := s.exchange(context.WithoutCancel(ctx))
		s.mu.Lock()
		defer s.mu.Unlock()
		if err == nil {
			s.token, s.expires = token, asked.Add(lifetime)
		} else if s.expires.Sub(asked) > entraUseMargin {
			slog.Warn(entraRefreshFailedLine, "error", err)
		}
		return token, err
	})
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
	// arch: sends id=dispatch-azure-auth in="Dispatch server" to="Other outside services" via="HTTPS OAuth" crosses="Workload identity assertion and Microsoft Entra access token for Azure model calls" direction="two-way" when="DISPATCH_AZURE_FEDERATED_TOKEN_FILE for keyless Azure embedding, reranking, Rewrite/Define or ask comparison"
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
