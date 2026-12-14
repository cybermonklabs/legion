package mergebotgithub

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LandWrites supplies check writes and workflow dispatches.
type LandWrites struct {
	client *githubapp.Client
	reads  Reads
	pool   *store.Pool
}

var _ mergebot.LandWrites = LandWrites{}
var _ mergebot.StagingDispatch = LandWrites{}

func NewLandWrites(client *githubapp.Client, pool *store.Pool) LandWrites {
	return LandWrites{client: client, pool: pool, reads: New(client)}
}
func (w LandWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	ctx, owner, name, token, err := w.checksWrite(ctx, repo)
	if err != nil {
		return 0, err
	}
	return w.client.CreateCheckRun(ctx, token, owner, name, post)
}
func (w LandWrites) CompleteCheck(ctx context.Context, repo string, id int64, conclusion, title, summary string) error {
	ctx, owner, name, token, err := w.checksWrite(ctx, repo)
	if err != nil {
		return err
	}
	return w.client.CompleteCheckRun(ctx, token, owner, name, id, conclusion, title, summary)
}
func (w LandWrites) StartCI(ctx context.Context, repo, ref, migrationBase, intent string) error {
	ctx, owner, name, token, err := w.actionsWrite(ctx, repo)
	if err != nil {
		return err
	}
	return w.client.DispatchWorkflow(ctx, token, owner, name, ref, migrationBase, intent)
}
func (w LandWrites) Start(ctx context.Context, repo, ref, migrationBase, intent string) (int64, error) {
	ctx, owner, name, token, err := w.actionsWrite(ctx, repo)
	if err != nil {
		return 0, err
	}
	return w.client.DispatchStagingWorkflow(ctx, token, owner, name, ref, migrationBase, intent)
}

func (w LandWrites) Runs(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	return w.reads.DispatchRuns(ctx, repo, sha)
}

func (w LandWrites) CancelCI(ctx context.Context, repo string, run int64) error {
	ctx, owner, name, token, err := w.actionsWrite(ctx, repo)
	if err != nil {
		return err
	}
	return w.client.CancelWorkflowRun(ctx, token, owner, name, run)
}

// checksWrite names repo and mints its checks-write token, with one check write reserved on it.
func (w LandWrites) checksWrite(ctx context.Context, repo string) (context.Context, string, string, string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return ctx, "", "", "", err
	}
	token, _, err := w.client.RepositoryChecksToken(ctx, owner, name)
	if err != nil {
		return ctx, "", "", "", err
	}
	id, _, err := mergewindow.ReserveCheckWrite(ctx, w.pool, w.client.TokenScope(token))
	if err != nil {
		return ctx, "", "", "", err
	}
	if id == 0 {
		return ctx, "", "", "", mergebot.ErrCheckWriteBudget
	}
	return ctx, owner, name, token, nil
}

// actionsWrite names repo and mints its actions-write token.
func (w LandWrites) actionsWrite(ctx context.Context, repo string) (context.Context, string, string, string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return ctx, "", "", "", err
	}
	token, _, err := w.client.RepositoryActionsWriteToken(ctx, owner, name)
	return ctx, owner, name, token, err
}
