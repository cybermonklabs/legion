package githuboauth

import (
	"bytes"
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

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const Timeout = 30 * time.Second

const maxAnswer = 1 << 20

const defaultAPIBase = "https://api.github.com"

var (
	ErrRefused = errors.New("GitHub refused the grant")
	ErrClient  = errors.New("GitHub refused the client credentials")
	ErrUnsent  = errors.New("the request did not reach GitHub")
)

type revocationRefusedError struct{ status int }

func (e *revocationRefusedError) Error() string {
	return fmt.Sprintf("GitHub's token revocation answered %d", e.status)
}

func (e *revocationRefusedError) RefusalLogFields() []any {
	return []any{"upstream_status", e.status}
}

type Client struct {
	clientID, clientSecret string
	webOrigin, apiBase     string
	http                   *http.Client
}

func New(clientID, clientSecret, webOrigin, apiBase string) *Client {
	if apiBase == "" {
		apiBase = defaultAPIBase
	}
	return &Client{
		clientID:     clientID,
		clientSecret: clientSecret,
		webOrigin:    strings.TrimSuffix(webOrigin, "/"),
		apiBase:      strings.TrimSuffix(apiBase, "/"),
		http: &http.Client{
			Transport:     accesslog.GitHubTransport(nil),
			Timeout:       Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type Tokens struct {
	AccessToken      string
	RefreshToken     string
	AccessExpiresIn  time.Duration
	RefreshExpiresIn time.Duration
}

type User struct {
	ID    int64
	Login string
}

func (c *Client) Exchange(ctx context.Context, code, verifier, redirectURI string) (Tokens, error) {
	return c.token(ctx, url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
	})
}

func (c *Client) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	return c.token(ctx, url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

func (c *Client) token(ctx context.Context, form url.Values) (Tokens, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webOrigin+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return Tokens{}, fmt.Errorf("build GitHub's token request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, body, err := c.do(request)
	if err != nil {
		return Tokens{}, err
	}
	return parseTokens(status, body)
}

type tokenAnswer struct {
	AccessToken           string `json:"access_token"`
	ExpiresIn             int64  `json:"expires_in"`
	RefreshToken          string `json:"refresh_token"`
	RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
	TokenType             string `json:"token_type"`
	Error                 string `json:"error"`
}

func parseTokens(status int, body []byte) (Tokens, error) {
	var answer tokenAnswer
	decoded := json.Unmarshal(body, &answer) == nil
	switch {
	case decoded && answer.Error == "incorrect_client_credentials":
		return Tokens{}, fmt.Errorf("%w: %s", ErrClient, answer.Error)
	case status == http.StatusNotFound:
		return Tokens{}, fmt.Errorf("%w: GitHub's token endpoint answered 404", ErrClient)
	case decoded && answer.Error != "":
		return Tokens{}, fmt.Errorf("%w: %s", ErrRefused, errorCode(answer.Error))
	case status != http.StatusOK:
		return Tokens{}, fmt.Errorf("GitHub's token endpoint answered %d", status)
	case !decoded:
		return Tokens{}, errors.New("GitHub's token answer is not JSON")
	case answer.AccessToken == "":
		return Tokens{}, errors.New("GitHub's token answer holds no access token")
	case answer.TokenType != "" && !strings.EqualFold(answer.TokenType, "bearer"):
		return Tokens{}, fmt.Errorf("GitHub's token answer names the token type %q, not bearer", errorCode(answer.TokenType))
	case answer.ExpiresIn < 0 || answer.RefreshTokenExpiresIn < 0:
		return Tokens{}, errors.New("GitHub's token answer names a negative lifetime")
	}
	return Tokens{
		AccessToken:      answer.AccessToken,
		RefreshToken:     answer.RefreshToken,
		AccessExpiresIn:  time.Duration(answer.ExpiresIn) * time.Second,
		RefreshExpiresIn: time.Duration(answer.RefreshTokenExpiresIn) * time.Second,
	}, nil
}

func errorCode(code string) string {
	kept := strings.Map(func(r rune) rune {
		if r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, code)
	if len(kept) > 40 {
		kept = kept[:40]
	}
	return kept
}

func (c *Client) User(ctx context.Context, accessToken string) (User, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+"/user", nil)
	if err != nil {
		return User{}, fmt.Errorf("build GitHub's /user request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	status, body, err := c.do(request)
	if err != nil {
		return User{}, err
	}
	return parseUser(status, body)
}

func parseUser(status int, body []byte) (User, error) {
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return User{}, fmt.Errorf("%w: GitHub's /user answered 401", ErrRefused)
	default:
		return User{}, fmt.Errorf("GitHub's /user answered %d", status)
	}
	var answer struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return User{}, errors.New("GitHub's /user answer is not JSON")
	}
	if answer.ID <= 0 || answer.Login == "" {
		return User{}, errors.New("GitHub's /user answer names no numeric id or no login")
	}
	return User(answer), nil
}

func (c *Client) Revoke(ctx context.Context, accessToken string) error {
	body, _ := json.Marshal(map[string]string{"access_token": accessToken})
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.apiBase+"/applications/"+url.PathEscape(c.clientID)+"/token", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build GitHub's revocation: %w", err)
	}
	request.SetBasicAuth(c.clientID, c.clientSecret)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	status, _, err := c.do(request)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return &revocationRefusedError{status: status}
	}
	return nil
}

func (c *Client) do(request *http.Request) (int, []byte, error) {
	// arch: sends id=dispatch-github-oauth in="Dispatch server" to="GitHub" via="HTTP or HTTPS OAuth and REST" crosses="GitHub authorization code exchange, token refresh, user profile, and token revocation" direction="two-way" when="DISPATCH_GITHUB_LINK_CLIENT_SECRET"
	response, err := c.http.Do(request)
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err
		}
		var dial *net.OpError
		if errors.As(err, &dial) && dial.Op == "dial" {
			return 0, nil, fmt.Errorf("%w: %v", ErrUnsent, dial.Err)
		}
		return 0, nil, fmt.Errorf("GitHub did not answer %s %s: %w", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer+1))
	if err != nil {
		return response.StatusCode, nil, fmt.Errorf("GitHub's answer to %s %s was cut off: %w", request.Method, request.URL.Path, err)
	}
	if len(body) > maxAnswer {
		return response.StatusCode, nil, fmt.Errorf("GitHub's answer to %s %s passes %d bytes", request.Method, request.URL.Path, maxAnswer)
	}
	return response.StatusCode, body, nil
}
