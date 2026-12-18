package mergebotgithub

import (
	"context"
	"errors"
	"net/http"
	"time"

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

// LandWrites posts the merge-bot check with GITHUB_DISPATCH_CHECKS and merges with
// GITHUB_MERGE_BOT_LAND, or GITHUB_MERGE_BOT_LAND_WORKFLOWS for a unit that changes a workflow
// file. client's calls must go through the proxy with each call's grant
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

// checksScope is the scope the check-write budget holds the merge-bot check's writes under: no
// installation of Dispatch's own App shares it, since another App's token posts them.
const checksScope = "broker:" + brokertokens.GITHUB_DISPATCH_CHECKS

// checksWrite is a check write's context, carrying GITHUB_DISPATCH_CHECKS's grant, and its token,
// once the check-write budget has room for it.
func (w LandWrites) checksWrite(ctx context.Context, repo string) (context.Context, string, string, string, error) {
	ctx, owner, name, token, err := w.write(ctx, repo, brokertokens.GITHUB_DISPATCH_CHECKS)
	if err != nil {
		return ctx, "", "", "", err
	}
	id, _, err := mergewindow.ReserveCheckWrite(ctx, w.pool, checksScope)
	if err != nil {
		return ctx, "", "", "", err
	}
	if id == 0 {
		return ctx, "", "", "", mergebot.ErrCheckWriteBudget
	}
	return ctx, owner, name, token, nil
}

// SquashMerge merges through the merge API with the land profile, which holds the Contents: write
// GitHub's permission table names for it.
func (w LandWrites) SquashMerge(ctx context.Context, repo string, number int, head string, workflows bool) (string, error) {
	ctx, owner, name, token, err := w.write(ctx, repo, landProfile(workflows))
	if err != nil {
		return "", err
	}
	commit, err := w.client.SquashMergePullRequest(ctx, token, owner, name, number, head)
	return commit, mergeRefusal(err)
}

func (w LandWrites) MergeStack(ctx context.Context, repo string, top int, head string, workflows bool) (string, error) {
	ctx, owner, name, token, err := w.write(ctx, repo, landProfile(workflows))
	if err != nil {
		return "", err
	}
	request, err := w.client.MergePullRequestAsync(ctx, token, owner, name, top, head)
	return request, mergeRefusal(err)
}

// StackMerge reads the request with the plain land profile: a read needs no workflows write.
func (w LandWrites) StackMerge(ctx context.Context, repo string, top int, request string) (mergebot.StackMerge, error) {
	ctx, owner, name, token, err := w.write(ctx, repo, brokertokens.GITHUB_MERGE_BOT_LAND)
	if err != nil {
		return mergebot.StackMerge{}, err
	}
	state, err := w.client.MergeRequestStatus(ctx, token, owner, name, top, request)
	if err != nil {
		return mergebot.StackMerge{}, err
	}
	switch state.Status {
	case mergebot.StackMergeMerged, mergebot.StackMergeFailed:
		return mergebot.StackMerge{Status: state.Status, Message: state.Message, Commit: state.SHA}, nil
	}
	// Any other answer, enqueued among them, is no result yet: the bot sends no merge_action, so
	// GitHub's queue holds no request of its.
	return mergebot.StackMerge{Status: mergebot.StackMergePending, Message: state.Message}, nil
}

// landProfile is the merge's profile: the workflows one for a unit that changes a workflow file.
func landProfile(workflows bool) string {
	if workflows {
		return brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS
	}
	return brokertokens.GITHUB_MERGE_BOT_LAND
}

// placeholderLife bounds a placeholder's registration where its grant names no end: each write
// registers its placeholder again, so the registration need only outlast one call, and an hour is
// the life GitHub gives the installation token the proxy swaps in.
const placeholderLife = time.Hour

// write is a write's context to repo, carrying profile's grant (brokertokens.WithGrant), with
// repo's owner and name and the grant's placeholder, which the call carries as its token. The
// placeholder is registered as a token of App 5341240's installation, so its calls are held,
// recorded and counted under that installation, whose budget every profile spends.
func (w LandWrites) write(ctx context.Context, repo, profile string) (context.Context, string, string, string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return ctx, "", "", "", err
	}
	grant, err := w.grants.Grant(ctx, profile)
	if err != nil {
		return ctx, "", "", "", err
	}
	expires := grant.ExpiresAt
	if expires.IsZero() {
		expires = time.Now().Add(placeholderLife)
	}
	w.client.RegisterInstallationToken(grant.Placeholder, brokertokens.WriterInstallationID, expires)
	return brokertokens.WithGrant(ctx, grant), owner, name, grant.Placeholder, nil
}

// mergeRefusal is err as the landing reads it: GitHub's answer of a 4xx status is a refusal that
// merged nothing (mergebot.MergeRefusal), and a rate limit, a 5xx, a timeout or an answer that names
// no merge leaves the merge's outcome unknown.
func mergeRefusal(err error) error {
	var limited *githubapp.RateLimitError
	var status *githubapp.StatusError
	if err == nil || errors.As(err, &limited) || !errors.As(err, &status) {
		return err
	}
	if status.Status >= http.StatusBadRequest && status.Status < http.StatusInternalServerError && status.Status != http.StatusTooManyRequests {
		return &mergebot.MergeRefusal{Reason: githubapp.StatusText(status.Status, []byte(status.Body))}
	}
	return err
}
