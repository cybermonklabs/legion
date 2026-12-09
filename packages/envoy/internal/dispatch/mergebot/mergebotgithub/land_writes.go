package mergebotgithub

import (
	"context"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// LandWrites holds only the check writer and CI starter; the bot calls it only in land mode.
type LandWrites struct{ client *githubapp.Client }

var _ mergebot.LandWrites = LandWrites{}

func NewLandWrites(client *githubapp.Client) LandWrites { return LandWrites{client: client} }
func (w LandWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return 0, err
	}
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	token, _, err := w.client.RepositoryChecksToken(ctx, owner, name)
	if err != nil {
		return 0, err
	}
	return w.client.CreateCheckRun(ctx, token, owner, name, post)
}
func (w LandWrites) CompleteCheck(ctx context.Context, repo string, id int64, conclusion, title, summary string) error {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return err
	}
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	token, _, err := w.client.RepositoryChecksToken(ctx, owner, name)
	if err != nil {
		return err
	}
	return w.client.CompleteCheckRun(ctx, token, owner, name, id, conclusion, title, summary)
}
func (w LandWrites) StartCI(ctx context.Context, repo, ref, migrationBase, intent string) error {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return err
	}
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	token, _, err := w.client.RepositoryActionsWriteToken(ctx, owner, name)
	if err != nil {
		return err
	}
	return w.client.DispatchWorkflow(ctx, token, owner, name, ref, migrationBase, intent)
}

func (w LandWrites) CancelCI(ctx context.Context, repo string, run int64) error {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return err
	}
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	token, _, err := w.client.RepositoryActionsWriteToken(ctx, owner, name)
	if err != nil {
		return err
	}
	return w.client.CancelWorkflowRun(ctx, token, owner, name, run)
}
