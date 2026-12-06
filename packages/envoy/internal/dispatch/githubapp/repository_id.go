package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrRepositoryUnverified means GitHub did not prove that the requested name
	// still names this repository. No id from that read may authorize a write.
	ErrRepositoryUnverified = errors.New("GitHub did not verify the repository identity")
	// ErrRepositoryUnavailable means the identity read did not answer. It is not
	// evidence that a repository is absent or that its name has changed.
	ErrRepositoryUnavailable = errors.New("GitHub repository identity is unavailable")
)

// RepositoryID reads GitHub's current positive id of precisely owner/name. The
// installation and token use the existing repository-token lookup. The identity
// itself is never cached: every admission decision needs a fresh comparison.
// Redirects off the requested name are refused before the target is contacted.
func (c *Client) RepositoryID(ctx context.Context, owner, name string) (int64, error) {
	ctx = HoldToRepository(ctx, owner, name)
	token, err := c.RepositoryToken(ctx, owner, name)
	if err == nil {
		var repository scopedRepository
		repository, err = c.readRepositoryIdentity(ctx, token, owner, name)
		if err == nil {
			return repository.ID, nil
		}
	}
	kind := ErrRepositoryUnavailable
	if errors.Is(err, ErrNoAppKey) || errors.Is(err, ErrNoInstallation) || errors.Is(err, ErrRepositoryUnreadable) || errors.Is(err, ErrRepositoryUnverified) || errors.Is(err, ErrRedirectedOffRepository) {
		kind = ErrRepositoryUnverified
	}
	return 0, fmt.Errorf("%w for %s/%s: %w", kind, owner, name, err)
}

// readRepositoryIdentity is shared with scoped token minting, so an admission and
// a token mint can never disagree about the identity GitHub actually answered.
func (c *Client) readRepositoryIdentity(ctx context.Context, token, owner, name string) (scopedRepository, error) {
	path := repoPath(owner, name)
	body, status, header, err := c.Read(HoldToRepository(ctx, owner, name), token, path)
	if err != nil {
		return scopedRepository{}, err
	}
	if err := checkRepositoryResponseAt(status, header, body, owner+"/"+name, path, c.limitNow()); err != nil {
		return scopedRepository{}, err
	}
	var repository scopedRepository
	if err := json.Unmarshal(body, &repository); err != nil || repository.ID <= 0 || !strings.EqualFold(repository.FullName, owner+"/"+name) {
		return scopedRepository{}, ErrRepositoryUnverified
	}
	return repository, nil
}
