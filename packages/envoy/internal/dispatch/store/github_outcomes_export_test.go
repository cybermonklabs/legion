package store

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

// The writes of a refresh's outcome and the reads that settle a lost COMMIT, which only a GitHub
// answer or a lost COMMIT reaches, for the external tests of their waits.

func (s *GitHubConnections) WriteRefreshForTest(ctx context.Context, claimed GitHubConnection, claimant, access string, tokens githuboauth.Tokens) (bool, error) {
	return s.writeRefresh(ctx, claimed, claimant, access, nil, tokens)
}

func (s *GitHubConnections) EndRefreshForTest(ctx context.Context, claimed GitHubConnection, claimant string, cause error) (GitHubConnection, error) {
	return s.endRefresh(ctx, claimed, claimant, cause)
}

func (s *GitHubConnections) ReleaseRefreshForTest(ctx context.Context, claimed GitHubConnection, claimant string, cause error) (GitHubConnection, error) {
	return s.releaseRefresh(ctx, claimed, claimant, cause)
}

func (s *GitHubConnections) RefreshStandsForTest(ctx context.Context, principal auth.Principal, access string) (bool, error) {
	return s.refreshStands(ctx, principal, access)
}

func (s *GitHubConnections) CompletionStandsForTest(ctx context.Context, claim GitHubLinkClaim, access string) (bool, error) {
	return s.completionStands(ctx, claim, access)
}
