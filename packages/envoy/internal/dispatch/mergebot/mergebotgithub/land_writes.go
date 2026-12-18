package mergebotgithub

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type LandWrites struct {
	client *githubapp.Client
	pool   *store.Pool
}

var _ mergebot.LandWrites = LandWrites{}

func NewLandWrites(client *githubapp.Client, pool *store.Pool) LandWrites {
	return LandWrites{client: client, pool: pool}
}
func (w LandWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	ctx, owner, name, token, err := w.checksWrite(ctx, repo)
	if err != nil {
		return 0, err
	}
	return w.client.CreateCheckRun(ctx, token, owner, name, post)
}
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

// SquashMerge merges through the merge API under a Contents: write token of the bot's App, which
// GitHub's permission table names for it.
func (w LandWrites) SquashMerge(ctx context.Context, repo string, number int, head string) (string, error) {
	ctx, owner, name, token, err := w.contentsWrite(ctx, repo)
	if err != nil {
		return "", err
	}
	commit, err := w.client.SquashMergePullRequest(ctx, token, owner, name, number, head)
	return commit, mergeRefusal(err)
}

func (w LandWrites) MergeStack(ctx context.Context, repo string, top int, head string) (string, error) {
	ctx, owner, name, token, err := w.contentsWrite(ctx, repo)
	if err != nil {
		return "", err
	}
	request, err := w.client.MergePullRequestAsync(ctx, token, owner, name, top, head)
	return request, mergeRefusal(err)
}

func (w LandWrites) StackMerge(ctx context.Context, repo string, top int, request string) (mergebot.StackMerge, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.StackMerge{}, err
	}
	token, err := w.client.RepositoryToken(ctx, owner, name)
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

// App is the GitHub App the writes post merge-bot and merge as: the App of the client's own
// configuration.
func (w LandWrites) App() int64 { return w.client.AppID() }

// preparedMergeKey is the context key of a merge call's Contents: write token minted ahead of the
// call (PrepareMerge).
type preparedMergeKey struct{}

// preparedMerge is a Contents: write token minted for repo's merge call.
type preparedMerge struct{ repo, token string }

// PrepareMerge mints the Contents: write token of repo's next merge call and answers ctx carrying
// it, for SquashMerge or MergeStack on that context to take in place of a mint of their own.
func (w LandWrites) PrepareMerge(ctx context.Context, repo string) (context.Context, error) {
	_, _, _, token, err := w.contentsWrite(ctx, repo)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, preparedMergeKey{}, preparedMerge{repo: repo, token: token}), nil
}

// contentsWrite is a merge call's Contents: write token for repo: the one ctx carries for repo
// (PrepareMerge), else one minted now.
func (w LandWrites) contentsWrite(ctx context.Context, repo string) (context.Context, string, string, string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return ctx, "", "", "", err
	}
	if prepared, ok := ctx.Value(preparedMergeKey{}).(preparedMerge); ok && prepared.repo == repo {
		return ctx, owner, name, prepared.token, nil
	}
	token, _, err := w.client.RepositoryContentsWriteToken(ctx, owner, name)
	return ctx, owner, name, token, err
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
