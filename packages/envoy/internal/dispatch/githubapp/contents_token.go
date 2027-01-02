package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type scopedRepository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

type scopedMintBody struct {
	Permissions   map[string]string `json:"permissions"`
	RepositoryIDs []int64           `json:"repository_ids"`
}

// scopedToken is a repository-scoped token GitHub minted and the mint's answer proved holds only
// what it asked for (mintScoped), with GitHub's expiry for it.
type scopedToken struct {
	token        string
	expires      time.Time
	repositoryID int64
}

// ErrNoChecksWrite means the installation has not granted the merge window Checks write.
var ErrNoChecksWrite = errors.New("the installation lacks Checks: write")

// RepositoryContentsToken mints a token restricted to one repository and Contents read.
func (c *Client) RepositoryContentsToken(ctx context.Context, owner, repo string) (string, time.Time, error) {
	return c.repositoryScopedToken(ctx, owner, repo, "contents", "read", nil)
}

// RepositoryContentsAccess returns the repository ID proved by the same contents-read token mint.
func (c *Client) RepositoryContentsAccess(ctx context.Context, owner, repo string) (string, int64, error) {
	minted, err := c.repositoryScopedAccess(ctx, owner, repo, "contents", "read", nil)
	return minted.token, minted.repositoryID, err
}

// RepositoryChecksToken mints the merge-window writer's token with Checks write on one
// repository. It never enters the ordinary installation token cache.
func (c *Client) RepositoryChecksToken(ctx context.Context, owner, repo string) (string, time.Time, error) {
	return c.repositoryScopedToken(ctx, owner, repo, "checks", "write", func(int64) error { return ErrNoChecksWrite })
}

// RepositoryInstallation resolves the repository's installation without minting a token.
// It shares the scoped token mint's installation cache.
func (c *Client) RepositoryInstallation(ctx context.Context, owner, repo string) (int64, error) {
	if c == nil {
		return 0, ErrNoAppKey
	}
	return c.installationID(ctx, owner, repo)
}

// KnownRepositoryInstallation is RepositoryInstallation's answer while its cache holds one, read
// without a request to GitHub; known is false where the cache holds none or the client has no App
// key.
func (c *Client) KnownRepositoryInstallation(owner, repo string) (id int64, known bool) {
	if c == nil || c.key == nil {
		return 0, false
	}
	return c.repositories.fresh(owner + "/" + repo)
}

// repositoryScopedToken mints a token restricted to owner/repo and permission at access, on the
// installation that covers the repository.
func (c *Client) repositoryScopedToken(ctx context.Context, owner, repo, permission, access string, missingGrant func(int64) error) (string, time.Time, error) {
	minted, err := c.repositoryScopedAccess(ctx, owner, repo, permission, access, missingGrant)
	return minted.token, minted.expires, err
}

func (c *Client) repositoryScopedAccess(ctx context.Context, owner, repo, permission, access string, missingGrant func(int64) error) (scopedToken, error) {
	id, err := c.RepositoryInstallation(ctx, owner, repo)
	if err != nil {
		return scopedToken{}, err
	}
	return c.installationScopedToken(ctx, id, owner, repo, permission, access, missingGrant)
}

// installationScopedToken is repositoryScopedAccess's mint on installation id.
func (c *Client) installationScopedToken(ctx context.Context, id int64, owner, repo, permission, access string, missingGrant func(int64) error) (scopedToken, error) {
	jwt, err := c.appJWT()
	if err != nil {
		return scopedToken{}, err
	}
	if access == "write" {
		granted, err := c.installationGrant(ctx, id, jwt)
		if err != nil {
			return scopedToken{}, err
		}
		if granted[permission] != "write" {
			return scopedToken{}, missingGrant(id)
		}
	}
	reader, err := c.Token(ctx, id)
	if err != nil {
		return scopedToken{}, err
	}
	body, status, _, err := c.readREST(ctx, http.MethodGet, c.base+RepoPath(owner, repo), reader,
		restOptions{scope: InstallationScope(id)})
	if err != nil {
		return scopedToken{}, err
	}
	if err := checkStatus(status, body); err != nil {
		return scopedToken{}, fmt.Errorf("read repository for scoped mint: %w", err)
	}
	var intended scopedRepository
	if err := json.Unmarshal(body, &intended); err != nil || intended.ID <= 0 || !strings.EqualFold(intended.FullName, owner+"/"+repo) {
		return scopedToken{}, errors.New("GitHub did not confirm the configured repository's identity")
	}
	minted, err := c.mintScoped(ctx, id, jwt, owner+"/"+repo, permission, access, intended)
	if err != nil {
		return scopedToken{}, err
	}
	minted.repositoryID = intended.ID
	return minted, nil
}

// mintScoped hands out a token only once GitHub's answer proves that it holds permission at access,
// on intended alone. GitHub grants metadata: read beside every permission, so that one is no excess.
// repository is the "owner/repo" that installation id was resolved for: a refused mint can mean that
// the installation or its grant changed, so it forgets both and the next mint reads them again.
func (c *Client) mintScoped(ctx context.Context, id int64, jwt, repository, permission, access string, intended scopedRepository) (scopedToken, error) {
	encoded, err := json.Marshal(scopedMintBody{Permissions: map[string]string{permission: access}, RepositoryIDs: []int64{intended.ID}})
	if err != nil {
		return scopedToken{}, err
	}
	target := c.base + "/app/installations/" + strconv.FormatInt(id, 10) + "/access_tokens"
	body, status, _, _, err := c.readRESTResponse(ctx, http.MethodPost, target, jwt, restOptions{scope: c.appScope}, encoded)
	if err != nil {
		return scopedToken{}, err
	}
	if status != http.StatusCreated {
		c.grants.forget(id)
		c.repositories.forget(repository)
		return scopedToken{}, fmt.Errorf("mint repository token: %w", &StatusError{Status: status, Body: string(body)})
	}
	var answer struct {
		Token        string             `json:"token"`
		Expires      time.Time          `json:"expires_at"`
		Permissions  map[string]string  `json:"permissions"`
		Repositories []scopedRepository `json:"repositories"`
		Selection    string             `json:"repository_selection"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return scopedToken{}, fmt.Errorf("decode repository token: %w", ShownErr(err))
	}
	if answer.Token == "" || !answer.Expires.After(c.now()) || answer.Permissions[permission] != access {
		return scopedToken{}, fmt.Errorf("repository token answer lacks a live token with %s: %s", permission, access)
	}
	for name, granted := range answer.Permissions {
		if name != permission && (name != "metadata" || granted != "read") {
			return scopedToken{}, errors.New("repository token answer holds a permission beyond its request")
		}
	}
	if answer.Selection == "all" {
		return scopedToken{}, errors.New("GitHub returned an unrestricted repository selection")
	}
	// The mint's repository list is optional. When it omits the list, read the
	// effective set under that token, bounded to two rows, before exposing it.
	repositories := answer.Repositories
	// An installation that no list of the process names is in its github_rate set only once the
	// counter sees it here.
	remember := func() {
		c.mu.Lock()
		c.rememberTokenLocked(answer.Token, id, answer.Expires)
		c.mu.Unlock()
		owner, _, _ := strings.Cut(repository, "/")
		c.rate.SeeInstallation(c.rateApp, strconv.FormatInt(id, 10), owner)
	}
	forget := func() {
		c.mu.Lock()
		delete(c.installationOf, answer.Token)
		c.mu.Unlock()
	}
	if repositories == nil {
		// Register the token before its first request so both counters attribute the request.
		remember()
		repositories, err = c.scopedTokenRepositories(ctx, id, answer.Token)
		if err != nil {
			forget()
			return scopedToken{}, err
		}
	}
	if len(repositories) != 1 || repositories[0].ID != intended.ID || !strings.EqualFold(repositories[0].FullName, intended.FullName) {
		forget()
		return scopedToken{}, errors.New("GitHub did not confirm that the token covers only the configured repository")
	}
	if answer.Repositories != nil {
		remember()
	}
	return scopedToken{token: answer.Token, expires: answer.Expires}, nil
}

// scopedTokenRepositories is the repositories token, a scoped token of installation id whose mint
// answered no list, reads as its own (GET /installation/repositories, two rows at most), when
// GitHub counts exactly one.
func (c *Client) scopedTokenRepositories(ctx context.Context, id int64, token string) ([]scopedRepository, error) {
	body, status, _, err := c.readREST(ctx, http.MethodGet,
		c.base+"/installation/repositories?per_page=2", token, restOptions{scope: InstallationScope(id)})
	if err != nil {
		return nil, err
	}
	if err := checkStatus(status, body); err != nil {
		return nil, fmt.Errorf("read the scoped token's repositories: %w", err)
	}
	var visible struct {
		Total        int                `json:"total_count"`
		Repositories []scopedRepository `json:"repositories"`
	}
	if err := json.Unmarshal(body, &visible); err != nil || visible.Total != 1 {
		return nil, errors.New("GitHub did not confirm that the token covers one repository")
	}
	return visible.Repositories, nil
}
