// Package githuboauth is Dispatch's client of GitHub's web application flow for a GitHub App's
// user access tokens: the code exchange and the refresh at the web origin's
// /login/oauth/access_token
// (https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-user-access-token-for-a-github-app,
// https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/refreshing-user-access-tokens),
// the GitHub account a user token acts for (GET /user), and the revocation of one access token
// (DELETE /applications/{client_id}/token, https://docs.github.com/en/rest/apps/oauth-applications).
//
// The answers it reads are the shapes of the provider fixtures under
// packages/dispatch/e2e/testdata/github-provider/oauth/: a token answer with or without the expiry
// fields (oauth-expiring, oauth-nonexpiring, refresh-rotated), an OAuth error in a 200 answer
// (oauth-error, refresh-invalid), GitHub's 404 for an unknown client, and /user's account or its
// 401. No error it returns holds a token, a code, a verifier or the client secret.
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
	"github.com/sjawhar/envoy/internal/redact"
)

// Timeout bounds each request to GitHub, the whole of its answer's body included.
const Timeout = 30 * time.Second

// maxAnswer bounds the bytes read of an answer: GitHub's token and /user answers are a few KiB.
const maxAnswer = 1 << 20

// defaultAPIBase is GitHub's own API origin, which an empty API base names.
const defaultAPIBase = "https://api.github.com"

var (
	// ErrRefused is GitHub refusing the grant or the token itself: an OAuth error for the code or
	// the refresh token (bad_verification_code, bad_refresh_token and the rest), or 401 at /user.
	// The same grant never succeeds again.
	ErrRefused = errors.New("GitHub refused the grant")
	// ErrClient is GitHub refusing this client: a client id it does not know (404) or a client
	// secret it does not take (incorrect_client_credentials). GitHub checks the client before the
	// grant, so the grant is not spent; the deployment's settings are what is wrong.
	ErrClient = errors.New("GitHub refused the client credentials")
	// ErrUnsent is a request that never reached GitHub: no connection to it could be made, so
	// nothing it carried was spent.
	ErrUnsent = errors.New("the request did not reach GitHub")
)

// Client asks GitHub for one App's user tokens. Each value is the deployment's, never a
// request's: clientID and clientSecret the App's OAuth client, webOrigin the GitHub web origin of
// /login/oauth/* and apiBase the GitHub API base of /user and /applications.
type Client struct {
	clientID, clientSecret string
	webOrigin, apiBase     string
	http                   *http.Client
}

// New is the client of the App whose OAuth client is clientID and clientSecret, at the GitHub web
// origin webOrigin and the API base apiBase (GitHub's own, https://api.github.com, when empty). It
// follows no redirect, so no answer can carry the client secret or a token to another address.
// Each request it sends counts on the access line of the request whose context it is sent on
// (accesslog.GitHubTransport), as every request of Dispatch's to GitHub does. That transport is no
// *http.Transport, so a request that outlives Timeout ends through net/http's Request.Cancel path
// (net/http's knownRoundTripperImpl): its error reads "net/http: request canceled (Client.Timeout
// exceeded ...)" or "context deadline exceeded (Client.Timeout exceeded ...)", where a client on
// http.DefaultTransport itself reads only the second. Either is context.DeadlineExceeded to
// errors.Is.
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

// Tokens is a user token pair GitHub issued. RefreshToken is empty, and both lifetimes zero, for a
// token that does not expire (oauth-nonexpiring); AccessExpiresIn and RefreshExpiresIn are how
// long each token lives from GitHub's answer, zero for one that does not expire.
type Tokens struct {
	AccessToken      string
	RefreshToken     string
	AccessExpiresIn  time.Duration
	RefreshExpiresIn time.Duration
}

// User is the GitHub account a user token acts for: its numeric id, which never changes, and its
// login, which can.
type User struct {
	ID    int64
	Login string
}

// Exchange trades code, the authorization code GitHub's callback carried, for the user's token
// pair: with the App's client id and secret, the PKCE verifier whose S256 challenge the
// authorization named, and redirectURI, the one callback the authorization named.
func (c *Client) Exchange(ctx context.Context, code, verifier, redirectURI string) (Tokens, error) {
	return c.token(ctx, url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
	})
}

// Refresh trades refreshToken, which GitHub spends, for a new token pair.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	return c.token(ctx, url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

// token posts form to the token endpoint and reads its answer (parseTokens).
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

// tokenAnswer is the token endpoint's JSON answer: a token pair, or an OAuth error.
type tokenAnswer struct {
	AccessToken           string `json:"access_token"`
	ExpiresIn             int64  `json:"expires_in"`
	RefreshToken          string `json:"refresh_token"`
	RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
	TokenType             string `json:"token_type"`
	Error                 string `json:"error"`
}

// parseTokens reads the token endpoint's answer, status and body. GitHub answers a refusal of the
// App's own client 200 with a JSON error (oauth/README.md, "What they show"): the error
// incorrect_client_credentials is ErrClient, and a 404, GitHub's answer to a client id it does not
// know (with the body {"error":"Not Found"}), is ErrClient too. Every other OAuth error is
// ErrRefused, named by its error code alone. A 200 with an access token is the pair, with its
// lifetimes where the answer names them. Any other answer is an error of neither kind: GitHub may
// or may not have spent the grant.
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

// errorCode is code as an error message may quote it: its ASCII letters, digits and underscores
// alone, cut to the first 40 of them, so an answer cannot put arbitrary text into a log line.
// GitHub's OAuth error codes, short words of lowercase letters and underscores, pass whole.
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

// User reads the GitHub account accessToken acts for. GitHub's 401 (github-user-bad-credentials)
// is ErrRefused; an answer that names no numeric id or no login, and every other status, a rate
// limit's 403 among them, is an error of its own.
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

// parseUser reads /user's answer, status and body.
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

// Revoke revokes accessToken alone at GitHub, authenticated as the App's OAuth client: never the
// App's whole grant for the user (DELETE /applications/{client_id}/grant), which would end every
// other token of that user too. GitHub answers 204 when it revoked the token.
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
		return fmt.Errorf("GitHub's token revocation answered %d", status)
	}
	return nil
}

// do sends request and reads its whole answer, up to maxAnswer. A request whose connection could
// not be made is ErrUnsent; an answer whose body is cut off, or that passes maxAnswer, is an error
// of its own, since GitHub may have acted on the request. No error quotes the request's address or
// body.
func (c *Client) do(request *http.Request) (int, []byte, error) {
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
	body, err := io.ReadAll(redact.StreamAnswer(response, maxAnswer))
	if errors.Is(err, redact.ErrAnswerTooLarge) {
		return response.StatusCode, nil, fmt.Errorf("GitHub's answer to %s %s passes %d bytes", request.Method, request.URL.Path, maxAnswer)
	}
	if err != nil {
		return response.StatusCode, nil, fmt.Errorf("GitHub's answer to %s %s was cut off: %w", request.Method, request.URL.Path, err)
	}
	return response.StatusCode, body, nil
}
