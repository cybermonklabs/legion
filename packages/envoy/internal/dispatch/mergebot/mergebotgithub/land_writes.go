package mergebotgithub

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LandGrants is the secrets broker's session LandWrites takes each write's token from: the grant
// of the write's profile, whose placeholder the call carries through the broker's airlock proxy.
type LandGrants interface {
	Grant(ctx context.Context, profile string) (brokertokens.Grant, error)
}

// LandWrites posts the merge-bot check with GITHUB_DISPATCH_CHECKS and writes GitHub's merge
// queue with GITHUB_MERGE_BOT_QUEUE, or GITHUB_MERGE_BOT_QUEUE_WORKFLOWS for an entry that
// changes a workflow file. client's calls must go through the proxy with each call's grant
// (brokertokens.Client.HTTPClient), which every write puts on its context (brokertokens.WithGrant).
type LandWrites struct {
	client *githubapp.Client
	pool   *store.Pool
	grants LandGrants
}

var _ mergebot.LandWrites = LandWrites{}

func NewLandWrites(client *githubapp.Client, pool *store.Pool, grants LandGrants) LandWrites {
	return LandWrites{client: client, pool: pool, grants: grants}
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

// checksWrite is a check write's context, carrying GITHUB_DISPATCH_CHECKS's grant, and its token,
// once the check-write budget of that grant's scope has room for it.
func (w LandWrites) checksWrite(ctx context.Context, repo string) (context.Context, string, string, string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return ctx, "", "", "", err
	}
	ctx, token, scope, err := w.grant(ctx, brokertokens.GITHUB_DISPATCH_CHECKS)
	if err != nil {
		return ctx, "", "", "", err
	}
	id, _, err := mergewindow.ReserveCheckWrite(ctx, w.pool, scope)
	if err != nil {
		return ctx, "", "", "", err
	}
	if id == 0 {
		return ctx, "", "", "", mergebot.ErrCheckWriteBudget
	}
	return ctx, owner, name, token, nil
}

// grant is ctx carrying profile's grant, the placeholder a call carries as its token, and the
// scope GitHub budgets its writes under.
func (w LandWrites) grant(ctx context.Context, profile string) (context.Context, string, string, error) {
	grant, err := w.grants.Grant(ctx, profile)
	if err != nil {
		return ctx, "", "", err
	}
	return brokertokens.WithGrant(ctx, grant), grant.Placeholder, grant.Scope(), nil
}
