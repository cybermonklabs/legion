package delivery

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
)

func RepositoryHoldsCommit(ctx context.Context, client *githubapp.Client, repoFull, sha string) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return false, err
	}
	return client.HasCommit(ctx, token, owner, repo, sha)
}

func PullRequestOpenOrMerged(ctx context.Context, client *githubapp.Client, repoFull string, number int) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return false, err
	}
	payload, err := fetchPullRequestPayload(ctx, clock.Real(), client, token, owner, repo, number)
	if err != nil {
		return false, err
	}
	return PullRequestHeadState(payload.State, payload.Merged || payload.MergedAt != nil) != "closed", nil
}
