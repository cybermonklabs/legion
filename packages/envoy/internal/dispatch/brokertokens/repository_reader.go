package brokertokens

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// Foreground comparisons cannot wait through the broker's policy retry budget.
const repositoryTokenAcquisitionTimeout = 20 * time.Second

// ErrInvalidRepositoryTarget identifies a repository setting the reader cannot use.
var ErrInvalidRepositoryTarget = errors.New("invalid GitHub comparison repository")

// NewRepositoryReader holds one direct installation token for repository. Building the source
// makes no broker call: result reads must be able to fail without holding up Dispatch's boot.
func NewRepositoryReader(brokerURL string, identity cipherclient.ProjectedToken, service, profile, repository string) (githubapp.RepositoryTokenSource, error) {
	if profile == "" {
		return nil, errors.New("a GitHub comparison reader needs a broker profile")
	}
	target, err := cipherclient.NewGitHubRepositoryTarget(repository)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRepositoryTarget, err)
	}
	session, err := cipherclient.NewAccountSession(cipherclient.AccountSessionConfig{
		Broker:     cipheraddr.New(brokerURL),
		PodToken:   identity,
		PodService: service,
		Reason:     "Dispatch reads a GitHub repository to determine where its check results stand",
	})
	if err != nil {
		return nil, err
	}
	if _, _, err := identity.ReadPodIdentity(context.Background()); err != nil {
		return nil, err
	}
	var current cipherclient.GitHubInstallation
	held := make(chan struct{}, 1)
	return func(ctx context.Context, owner, name string) (string, int64, time.Time, error) {
		if !target.Matches(owner, name) {
			return "", 0, time.Time{}, fmt.Errorf("%w: outside the configured comparison repository", githubapp.ErrRepositoryUnreadable)
		}
		ctx, cancel := context.WithTimeout(ctx, repositoryTokenAcquisitionTimeout)
		defer cancel()
		select {
		case held <- struct{}{}:
		case <-ctx.Done():
			return "", 0, time.Time{}, ctx.Err()
		}
		defer func() { <-held }()
		if time.Until(current.ExpiresAt) <= 30*time.Second {
			granted, err := session.GitHubRepositoryGrant(ctx, profile, target)
			if err != nil {
				return "", 0, time.Time{}, fmt.Errorf("read a GitHub comparison token from the secrets broker: %w", err)
			}
			current = granted
		}
		if id := accesslog.LogID(ctx); id != "" {
			slog.InfoContext(ctx, "dispatch: broker-backed GitHub token used",
				"log_id", id, "repository", owner+"/"+name, "grant_id", current.GrantID.String())
		}
		return current.Token, current.ID, current.ExpiresAt, nil
	}, nil
}
