package githubapp

import (
	"bytes"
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

// ErrNoPullRequestsWrite means the installation lacks the grant needed to close stale pull requests.
var ErrNoPullRequestsWrite = errors.New("the installation lacks pull_requests: write")

// PullRequestsGrantError identifies the installation whose grant lacks pull_requests: write.
type PullRequestsGrantError struct {
	InstallationID int64
}

func (e *PullRequestsGrantError) Error() string {
	return fmt.Sprintf("installation %d lacks pull_requests: write", e.InstallationID)
}

func (e *PullRequestsGrantError) Unwrap() error { return ErrNoPullRequestsWrite }

// RepositoryPullRequestsToken mints the token for closing stale pull requests in one repository.
// It grants pull_requests write and does not enter the ordinary installation token cache.
func (c *Client) RepositoryPullRequestsToken(ctx context.Context, owner, repo string) (string, time.Time, error) {
	return c.repositoryScopedToken(ctx, owner, repo, "pull_requests", "write")
}

func (c *Client) repositoryScopedToken(ctx context.Context, owner, repo, permission, access string) (string, time.Time, error) {
	if c == nil {
		return "", time.Time{}, ErrNoAppKey
	}
	id, err := c.repositories.get(ctx, owner+"/"+repo, installationLookupCalls, func(ctx context.Context) (int64, error) {
		installation, err := c.installation(ctx, owner, repo)
		return installation.ID, err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	jwt, err := c.appJWT()
	if err != nil {
		return "", time.Time{}, err
	}
	if access == "write" {
		granted, err := c.installationGrant(ctx, id, jwt)
		if err != nil {
			return "", time.Time{}, err
		}
		if granted[permission] != "write" {
			if permission == "pull_requests" {
				return "", time.Time{}, &PullRequestsGrantError{InstallationID: id}
			}
			return "", time.Time{}, fmt.Errorf("the installation lacks %s: write", permission)
		}
	}
	reader, err := c.Token(ctx, id)
	if err != nil {
		return "", time.Time{}, err
	}
	body, status, header, err := c.Read(ctx, reader, repoPath(owner, repo))
	if err != nil {
		return "", time.Time{}, err
	}
	if err := checkResponseAt(status, header, body, c.limitNow()); err != nil {
		return "", time.Time{}, fmt.Errorf("read repository for scoped mint: %w", err)
	}
	var intended scopedRepository
	if err := json.Unmarshal(body, &intended); err != nil || intended.ID <= 0 || !strings.EqualFold(intended.FullName, owner+"/"+repo) {
		return "", time.Time{}, errors.New("GitHub did not confirm the configured repository's identity")
	}
	payload, err := json.Marshal(map[string]any{"repository_ids": [1]int64{intended.ID}, "permissions": map[string]string{permission: access}})
	if err != nil {
		return "", time.Time{}, err
	}
	target := c.base + "/app/installations/" + strconv.FormatInt(id, 10) + "/access_tokens"
	body, status, header, err = c.request(ctx, AppScope, http.MethodPost, target, "Bearer "+jwt, mediaTypeJSON, "", bytes.NewReader(payload), responseLimit)
	if err != nil {
		return "", time.Time{}, err
	}
	if limited := rateLimitAt(status, header, body, c.limitNow()); limited != nil {
		return "", time.Time{}, limited
	}
	if status != http.StatusCreated {
		c.grants.forget(id)
		c.repositories.forget(owner + "/" + repo)
		return "", time.Time{}, fmt.Errorf("mint repository token: %w", &StatusError{Status: status, Body: string(body)})
	}
	var answer struct {
		Token        string             `json:"token"`
		Expires      time.Time          `json:"expires_at"`
		Permissions  map[string]string  `json:"permissions"`
		Repositories []scopedRepository `json:"repositories"`
		Selection    string             `json:"repository_selection"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return "", time.Time{}, fmt.Errorf("decode repository token: %w", ShownErr(err))
	}
	if answer.Token == "" || !answer.Expires.After(c.now()) || answer.Permissions[permission] != access {
		return "", time.Time{}, fmt.Errorf("repository token answer lacks a live token with %s: %s", permission, access)
	}
	for name, granted := range answer.Permissions {
		if name != permission && (name != "metadata" || granted != "read") {
			return "", time.Time{}, errors.New("repository token answer holds a permission beyond its request")
		}
	}
	if answer.Selection == "all" {
		return "", time.Time{}, errors.New("GitHub returned an unrestricted repository selection")
	}
	// The mint's repository list is optional. When it omits the list, read the
	// effective set under that token, bounded to two rows, before exposing it.
	repositories := answer.Repositories
	remember := func() {
		c.mu.Lock()
		c.rememberTokenLocked(answer.Token, id, answer.Expires)
		c.mu.Unlock()
	}
	if repositories == nil {
		// The repository check itself must count under the token's installation.
		remember()
		body, status, header, err := c.request(ctx, InstallationScope(id), http.MethodGet,
			c.base+"/installation/repositories?per_page=2", "Bearer "+answer.Token, mediaTypeJSON, "", nil, responseLimit)
		if err != nil {
			return "", time.Time{}, err
		}
		if err := checkResponseAt(status, header, body, c.limitNow()); err != nil {
			return "", time.Time{}, fmt.Errorf("read the scoped token's repositories: %w", err)
		}
		var visible struct {
			Total        int                `json:"total_count"`
			Repositories []scopedRepository `json:"repositories"`
		}
		if err := json.Unmarshal(body, &visible); err != nil || visible.Total != 1 {
			return "", time.Time{}, errors.New("GitHub did not confirm that the token covers one repository")
		}
		repositories = visible.Repositories
	}
	if len(repositories) != 1 || repositories[0].ID != intended.ID || !strings.EqualFold(repositories[0].FullName, intended.FullName) {
		return "", time.Time{}, errors.New("GitHub did not confirm that the token covers only the configured repository")
	}
	if answer.Repositories != nil {
		remember()
	}
	return answer.Token, answer.Expires, nil
}
