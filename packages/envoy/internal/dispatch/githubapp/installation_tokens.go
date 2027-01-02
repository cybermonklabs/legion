package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

type mintRefusedError struct {
	status      int
	text        string
	statusError *StatusError
}

func (err *mintRefusedError) Error() string {
	return err.text
}

// As exposes the status of a failed mint without changing the error type in refusal logs.
func (err *mintRefusedError) As(target any) bool {
	status, ok := target.(**StatusError)
	if !ok || err.statusError == nil {
		return false
	}
	*status = err.statusError
	return true
}

func (err *mintRefusedError) FailureKind() githubreads.Kind { return kindOfStatus(err.status) }

// RefusalLogFields is the status GitHub answered the token mint with, and never GitHub's body.
func (err *mintRefusedError) RefusalLogFields() []any {
	return []any{"upstream_status", err.status}
}

const tokenExpirySlack = 5 * time.Minute

var readPermissions = map[string]string{
	"actions": "read", "checks": "read", "contents": "read", "issues": "read",
	"metadata": "read", "pull_requests": "read", "statuses": "read",
}

// Source is a successful access check: the installation, its App slug, and the
// repository's default branch when GitHub named one.
type Source struct {
	InstallationID int64
	AppSlug        string
	DefaultBranch  string
}

type cachedToken struct {
	token       string
	expires     time.Time
	permissions auth.AppPerms
	granted     TokenGrants
}

type tokenMintResult struct {
	token      cachedToken
	needsGrant bool
}

type mintedToken struct {
	installation int64
	expires      time.Time
}

// RepositoryToken returns a live installation token for owner/repo. With an App key, it
// caches the repository's installation and forgets it if the mint fails. A repository reader
// obtains its token from the configured source instead.
func (c *Client) RepositoryToken(ctx context.Context, owner, repo string) (string, error) {
	if c != nil && c.repositoryTokens != nil {
		token, installation, expiry, err := c.repositoryTokens(ctx, owner, repo)
		if err != nil {
			return "", err
		}
		if token == "" || installation <= 0 || !expiry.After(c.now()) {
			return "", errors.New("the repository token source returned no live installation token")
		}
		c.mu.Lock()
		if previous, ok := c.installationOf[token]; !ok || previous.installation != installation || !previous.expires.Equal(expiry) {
			c.rememberTokenLocked(token, installation, expiry)
		}
		c.mu.Unlock()
		return token, nil
	}
	token, _, err := c.RepositoryTokenWithStatuses(ctx, owner, repo)
	return token, err
}

// RepositoryTokenWithStatuses returns the token the App key minted and whether GitHub
// granted Commit statuses read on that token. A repository-only reader cannot call it.
//
// The installation's permissions are remembered separately and can change while a token lives.
// The token's own permissions decide whether its caller reads commit statuses. A grant taken
// away while a token lives can still cause a refused status read, costing the head its statuses
// alone.
func (c *Client) RepositoryTokenWithStatuses(ctx context.Context, owner, repo string) (string, bool, error) {
	if c == nil {
		return "", false, ErrNoAppKey
	}
	token, minted, err := c.repositoryTokenGrants(ctx, owner, repo)
	return token, minted.permissions.Statuses == "read", err
}

// TokenGrants is the permissions GitHub granted an installation token, by GitHub's name of each
// (pull_requests, checks, actions, ...), as the mint answered them. It is shared: no caller
// changes it.
type TokenGrants map[string]string

// Reads reports whether the token may read what permission guards.
func (g TokenGrants) Reads(permission string) bool {
	access := g[permission]
	return access == "read" || access == "write"
}

// RepositoryTokenGrants is RepositoryToken with the permissions GitHub granted that token, for a
// caller that answers a read from what Dispatch stores and must hold the grant GitHub's read would
// need. A repository reader's token, whose grants this client never sees, holds none.
func (c *Client) RepositoryTokenGrants(ctx context.Context, owner, repo string) (string, TokenGrants, error) {
	if c != nil && c.repositoryTokens != nil {
		token, err := c.RepositoryToken(ctx, owner, repo)
		return token, nil, err
	}
	if c == nil {
		return "", nil, ErrNoAppKey
	}
	token, minted, err := c.repositoryTokenGrants(ctx, owner, repo)
	return token, minted.granted, err
}

func (c *Client) repositoryTokenGrants(ctx context.Context, owner, repo string) (string, cachedToken, error) {
	name := owner + "/" + repo
	installationID, err := c.installationID(ctx, owner, repo)
	if err != nil {
		return "", cachedToken{}, err
	}
	minted, err := c.token(ctx, installationID)
	if err != nil {
		var refused *restPermitRefusal
		if !errors.As(err, &refused) && refusedWait(ctx, err) == nil {
			c.repositories.forget(name)
		}
		return "", cachedToken{}, err
	}
	return minted.token, minted, nil
}

func (c *Client) installationGrant(ctx context.Context, id int64, jwt string) (map[string]string, error) {
	return readInstallation(ctx, c.grants, id, func(ctx context.Context) (map[string]string, error) {
		target := c.base + "/app/installations/" + strconv.FormatInt(id, 10)
		body, status, _, err := c.readREST(ctx, http.MethodGet, target, jwt, restOptions{scope: c.appScope})
		if err != nil {
			return nil, err
		}
		if err := checkStatus(status, body); err != nil {
			return nil, fmt.Errorf("GET %s: %w", ShownBody(target), err)
		}
		var payload installationPayload
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, fmt.Errorf("decode installation grant: %w", ShownErr(err))
		}
		return payload.Permissions.granted(), nil
	})
}

// Token returns an installation access token, minting one only when the
// cached token is within tokenExpirySlack of GitHub's expiry.
func (c *Client) Token(ctx context.Context, installationID int64) (string, error) {
	minted, err := c.token(ctx, installationID)
	return minted.token, err
}

func (c *Client) token(ctx context.Context, installationID int64) (cachedToken, error) {
	if c == nil || c.key == nil {
		return cachedToken{}, ErrNoAppKey
	}
	c.mu.Lock()
	cached, ok := c.tokens[installationID]
	c.mu.Unlock()
	if ok && c.now().Before(cached.expires.Add(-tokenExpirySlack)) {
		return cached, nil
	}
	if err := ctx.Err(); err != nil {
		return cachedToken{}, err
	}
	ctx, cancel := c.sharedFetchContext(ctx, 2)
	defer cancel()
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	jwt, err := c.appJWT()
	if err != nil {
		return cachedToken{}, err
	}
	installationGranted, prepared := c.grants.fresh(installationID)
	key := strconv.FormatInt(installationID, 10)
	for {
		if err := ctx.Err(); err != nil {
			return cachedToken{}, err
		}
		leaderStarted := make(chan struct{})
		results, joined, leave := c.tokenMints.DoChan(ctx, key, func(shared context.Context) (any, error) {
			close(leaderStarted)
			if cached, ok := c.cachedInstallationToken(installationID); ok {
				return tokenMintResult{token: cached}, nil
			}
			if !prepared {
				return tokenMintResult{needsGrant: true}, nil
			}
			minted, err := c.mintToken(connwait.SharedOf(shared).Carry(ctx), installationID, jwt, installationGranted)
			return tokenMintResult{token: minted}, err
		})
		var result singleflight.Result
		select {
		case result = <-results:
		case <-joined.Done():
			if _, refused := connwait.Refused(joined.Err()); refused {
				end(joined.Err())
				leave()
				return cachedToken{}, joined.Err()
			}
			select {
			case <-leaderStarted:
				// A GitHub refusal still needs to reach its caller after the ledger records it.
				result = <-results
			default:
				leave()
				return cachedToken{}, ctx.Err()
			}
		}
		leave()
		if result.Err == nil {
			mint := result.Val.(tokenMintResult)
			if !mint.needsGrant {
				return mint.token, nil
			}
			if !prepared {
				installationGranted, err = c.installationGrant(ctx, installationID, jwt)
				if err != nil {
					return cachedToken{}, err
				}
				prepared = true
			}
			continue
		}
		select {
		case <-leaderStarted:
			return cachedToken{}, result.Err
		default:
		}
	}
}

// cachedInstallationToken answers the token cached for installationID while it is still fresh.
func (c *Client) cachedInstallationToken(installationID int64) (cachedToken, bool) {
	c.mu.Lock()
	cached, ok := c.tokens[installationID]
	c.mu.Unlock()
	return cached, ok && c.now().Before(cached.expires.Add(-tokenExpirySlack))
}

func (c *Client) mintToken(ctx context.Context, installationID int64, jwt string, installationGranted map[string]string) (cachedToken, error) {
	asked := make(map[string]string, len(readPermissions))
	for permission := range readPermissions {
		if access := installationGranted[permission]; access == "read" || access == "write" {
			asked[permission] = "read"
		}
	}
	if len(asked) == 0 {
		return cachedToken{}, fmt.Errorf("installation %d grants none of the reads Dispatch asks for (%s), so no token is minted: GitHub answers a mint that names no permission with every permission the installation holds", installationID, strings.Join(slices.Sorted(maps.Keys(readPermissions)), ", "))
	}
	target := c.base + "/app/installations/" + strconv.FormatInt(installationID, 10) + "/access_tokens"
	requestBody, err := json.Marshal(struct {
		Permissions map[string]string `json:"permissions"`
	}{asked})
	if err != nil {
		return cachedToken{}, fmt.Errorf("encode installation token permissions: %w", err)
	}
	call, err := c.newRESTRequest(ctx, http.MethodPost, target, jwt,
		restOptions{scope: c.appScope, wantStatus: http.StatusCreated}, requestBody)
	if err != nil {
		return cachedToken{}, err
	}
	defer call.close()
	var payload *struct {
		Token       string          `json:"token"`
		ExpiresAt   time.Time       `json:"expires_at"`
		Permissions json.RawMessage `json:"permissions"`
	}
	response, err := c.rest.Do(call.request, &payload)
	var reply *http.Response
	if response != nil {
		reply = response.Response
		var tooLarge *ResponseTooLargeError
		var readErr *restReadError
		if err != nil && reply.StatusCode == http.StatusCreated && !errors.As(err, &tooLarge) && !errors.As(err, &readErr) {
			return cachedToken{}, fmt.Errorf("decode installation token: %w", ShownErr(err))
		}
	}
	body, status, _, err := call.result(reply, nil, err)
	if err != nil {
		return cachedToken{}, err
	}
	if status != http.StatusCreated {
		c.grants.forget(installationID)
		refusal := &mintRefusedError{status: status, text: StatusText(status, body)}
		if status >= http.StatusInternalServerError {
			refusal.statusError = &StatusError{Status: status, Body: string(body)}
		}
		return cachedToken{}, fmt.Errorf("POST %s: %w", ShownBody(target), refusal)
	}
	if payload == nil {
		return cachedToken{}, errors.New("decode installation token: empty answer")
	}
	var granted map[string]string
	var permissions auth.AppPerms
	if len(payload.Permissions) > 0 {
		if err := json.Unmarshal(payload.Permissions, &granted); err != nil {
			return cachedToken{}, fmt.Errorf("decode installation token permissions: %w", ShownErr(err))
		}
		if err := json.Unmarshal(payload.Permissions, &permissions); err != nil {
			return cachedToken{}, fmt.Errorf("decode installation token permissions: %w", ShownErr(err))
		}
	}
	if past := pastReads(granted, asked); past != "" {
		return cachedToken{}, fmt.Errorf("POST %s: GitHub answered a token wider than the reads asked for: it holds %s", ShownBody(target), past)
	}
	fresh := cachedToken{token: payload.Token, expires: payload.ExpiresAt, permissions: permissions, granted: granted}
	c.mu.Lock()
	c.rememberTokenLocked(payload.Token, installationID, payload.ExpiresAt)
	c.tokens[installationID] = fresh
	c.mu.Unlock()
	return fresh, nil
}

func (c *Client) rememberTokenLocked(token string, installationID int64, expires time.Time) {
	if c.rate != nil {
		c.rate.RegisterInstallation(token, strconv.FormatInt(installationID, 10), c.rateApp)
	}
	now := c.now()
	for remembered, minted := range c.installationOf {
		if !now.Before(minted.expires) {
			delete(c.installationOf, remembered)
		}
	}
	c.installationOf[token] = mintedToken{installation: installationID, expires: expires}
}

var githubPermissionName = regexp.MustCompile(`^[a-z_]{1,64}$`)

func pastReads(permissions, asked map[string]string) string {
	var past string
	found := false
	for permission, access := range permissions {
		if access == "none" || access == "read" && asked[permission] == "read" {
			continue
		}
		if !found || permission < past {
			past, found = permission, true
		}
	}
	if !found {
		return ""
	}
	if !githubPermissionName.MatchString(past) {
		return "a permission whose name GitHub does not give"
	}
	switch access := permissions[past]; access {
	case "read", "write", "admin":
		return past + ": " + access
	default:
		return past + " at an access GitHub does not give"
	}
}

// CheckSource proves end to end that the App can read owner/repo: the
// installation exists with Contents: read, a token mints, and the repository
// resolves under that token. Failures a human can fix are the typed errors in
// client.go; anything else is an upstream failure.
func (c *Client) CheckSource(ctx context.Context, owner, repo string) (Source, error) {
	if c == nil {
		return Source{}, ErrNoAppKey
	}
	installation, err := c.Installation(ctx, owner, repo)
	if err != nil {
		return Source{}, err
	}
	token, err := c.Token(ctx, installation.ID)
	if err != nil {
		return Source{}, err
	}
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: InstallationScope(installation.ID)})
	if err != nil {
		return Source{}, err
	}
	if status == http.StatusNotFound {
		return Source{}, fmt.Errorf("%w: its token cannot read %s/%s", ErrNoInstallation, owner, repo)
	}
	if status != http.StatusOK {
		err := fmt.Errorf("GET %s: %w", ShownBody(target), &StatusError{Status: status, Body: string(body)})
		return Source{}, githubreads.OfKind(kindOfStatus(status), err)
	}
	source := Source{InstallationID: installation.ID, AppSlug: installation.AppSlug}
	var answer RepositoryAnswer
	if json.Unmarshal(body, &answer) == nil {
		source.DefaultBranch = answer.DefaultBranch
	}
	return source, nil
}

// TokenScope is the shared rate-limit scope of a call made with token: its installation's when
// this client minted the token, until the next mint after its expiry forgets it, and empty
// otherwise, since nothing then says whose it is.
func (c *Client) TokenScope(token string) string {
	if minted, ok := c.mintedToken(token); ok {
		return InstallationScope(minted.installation)
	}
	return ""
}

// RegisterInstallationToken makes token, a token of installation that this client did not mint,
// such as a placeholder a credential broker released for that installation's token, scope its
// calls as installation's (TokenScope) and count them under it, as a minted token's are, until
// expires.
func (c *Client) RegisterInstallationToken(token string, installation int64, expires time.Time) {
	if c == nil || token == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rememberTokenLocked(token, installation, expires)
}

// ScopeTokenAs has the calls made with token scoped and counted as those made with newer, a later token of
// the same installation, also once token itself has expired.
func (c *Client) ScopeTokenAs(token, newer string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if minted, ok := c.installationOf[newer]; ok && token != newer {
		c.rememberTokenLocked(token, minted.installation, minted.expires)
	}
}

// SeeInstallation tells the client's counter (WithRateCounter) of app's installation on account,
// whose token the caller registers (RegisterInstallationToken) though no client of it minted it,
// such as a placeholder a credential broker released: an installation no list of the process
// names is in its github_rate set from then (githubrate.Counter.SeeInstallation).
func (c *Client) SeeInstallation(app, installation int64, account string) {
	if c == nil {
		return
	}
	c.rate.SeeInstallation(strconv.FormatInt(app, 10), strconv.FormatInt(installation, 10), account)
}

func (c *Client) mintedToken(token string) (mintedToken, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	minted, ok := c.installationOf[token]
	return minted, ok
}
