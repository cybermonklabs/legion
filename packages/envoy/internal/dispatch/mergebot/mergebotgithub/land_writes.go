package mergebotgithub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LandWrites posts the merge-bot check with GITHUB_DISPATCH_CHECKS and merges with the repository's
// land profile, GITHUB_MERGE_BOT_LAND, or GITHUB_MERGE_BOT_LAND_WORKFLOWS for a unit that changes
// a workflow file, under the names profiles gives the repository (brokertokens.MergeBotProfiles),
// each with its profile's grant from grants, the secrets broker's session. client's calls must go
// through the proxy with each call's grant (brokertokens.Client.HTTPClient), which every write puts
// on its context (brokertokens.Call).
type LandWrites struct {
	client   *githubapp.Client
	pool     *store.Pool
	grants   brokertokens.Granter
	profiles brokertokens.MergeBotProfiles
}

var _ mergebot.LandWrites = LandWrites{}

func NewLandWrites(client *githubapp.Client, pool *store.Pool, grants brokertokens.Granter) LandWrites {
	return LandWrites{client: client, pool: pool, grants: grants}
}

// WithProfiles is w merging in each repository with the land profiles profiles names for it.
func (w LandWrites) WithProfiles(profiles brokertokens.MergeBotProfiles) LandWrites {
	w.profiles = profiles
	return w
}

func (w LandWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	call, err := w.write(ctx, repo, brokertokens.GITHUB_DISPATCH_CHECKS)
	if err != nil {
		return 0, &mergebot.CheckPostNotSent{Cause: err}
	}
	attempt, _, err := mergewindow.ReserveCheckWrite(call.ctx, w.pool, checksScope)
	if err != nil {
		return 0, err
	}
	if attempt == 0 {
		return 0, mergebot.ErrCheckWriteBudget
	}
	if beforeSend != nil {
		if err := beforeSend(call.ctx); err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, release := w.pool.Exec(cleanup, `delete from merge_window_post_attempts where id=$1`, attempt)
			if release != nil {
				return 0, fmt.Errorf("release an unsent check reservation: %w", release)
			}
			return 0, err
		}
	}
	id, err := w.client.CreateCheckRun(call.ctx, call.grant.Placeholder, call.owner, call.name, post)
	if notSent(err) {
		return 0, &mergebot.CheckPostNotSent{Cause: call.failure(err)}
	}
	return id, call.failure(err)
}

const checksScope = "broker:" + brokertokens.GITHUB_DISPATCH_CHECKS

// SquashMerge merges through the merge API with the land profile, which holds the Contents: write
// GitHub's permission table names for it, taking the grant PrepareMerge took where ctx carries it.
func (w LandWrites) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	call, err := w.mergeCall(ctx, repo, workflows)
	if err != nil {
		return "", err
	}
	commit, err := w.client.SquashMergePullRequest(call.ctx, call.grant.Placeholder, call.owner, call.name, number, head, message)
	if proxyRefusedBeforeForwarding(err) {
		return "", &mergebot.MergeNotSent{Reason: call.grant.Redact(err.Error())}
	}
	return commit, call.mergeFailure(err)
}

// MergeStack asks GitHub to merge the stack with the land profile. A call that never reached
// GitHub answers a *mergebot.MergeNotSent: its grant was not taken, or notSent reads its error so.
func (w LandWrites) MergeStack(ctx context.Context, repo string, top int, head, message string, workflows bool) (string, error) {
	call, err := w.mergeCall(ctx, repo, workflows)
	if err != nil {
		return "", &mergebot.MergeNotSent{Reason: err.Error()}
	}
	request, err := w.client.MergePullRequestAsync(call.ctx, call.grant.Placeholder, call.owner, call.name, top, head, message)
	if notSent(err) {
		return "", &mergebot.MergeNotSent{Reason: call.grant.Redact(err.Error())}
	}
	return request, call.mergeFailure(err)
}

func proxyRefusedBeforeForwarding(err error) bool {
	var status *githubapp.StatusError
	var tunnel *brokertokens.TunnelRefused
	return errors.As(err, &tunnel) ||
		errors.As(err, &status) && status.Status == http.StatusProxyAuthRequired && status.ProxyNotForwarded
}

func notSent(err error) bool {
	var status *githubapp.StatusError
	if errors.As(err, &status) && status.Status == http.StatusProxyAuthRequired {
		return true
	}
	var tunnel *brokertokens.TunnelRefused
	if errors.As(err, &tunnel) {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect")
}

// StackMerge reads the request with the plain land profile: a read needs no workflows write.
func (w LandWrites) StackMerge(ctx context.Context, repo string, top int, request string) (mergebot.StackMerge, error) {
	call, err := w.write(ctx, repo, w.landProfile(repo, false))
	if err != nil {
		return mergebot.StackMerge{}, err
	}
	state, err := w.client.MergeRequestStatus(call.ctx, call.grant.Placeholder, call.owner, call.name, top, request)
	if err != nil {
		return mergebot.StackMerge{}, call.failure(err)
	}
	switch state.Status {
	case mergebot.StackMergeMerged, mergebot.StackMergeFailed:
		return mergebot.StackMerge{Status: state.Status, Message: state.Message, Commit: state.SHA}, nil
	}
	return mergebot.StackMerge{Status: mergebot.StackMergePending, Message: state.Message}, nil
}

// StackOf reads the GitHub stack that holds number with the plain land profile: a read needs no
// workflows write. A stack GitHub answers closed is none.
func (w LandWrites) StackOf(ctx context.Context, repo string, number int) (mergebot.GitHubStack, error) {
	call, err := w.write(ctx, repo, brokertokens.GITHUB_MERGE_BOT_LAND)
	if err != nil {
		return mergebot.GitHubStack{}, err
	}
	stack, ok, err := w.client.PullRequestStackOf(call.ctx, call.grant.Placeholder, call.owner, call.name, number)
	if err != nil {
		return mergebot.GitHubStack{}, call.failure(err)
	}
	if !ok || !stack.Open {
		return mergebot.GitHubStack{}, nil
	}
	out := mergebot.GitHubStack{Number: stack.Number, Trunk: stack.Base}
	for _, layer := range stack.Layers {
		switch {
		case layer.Merged:
			out.Merged = append(out.Merged, layer.Number)
		case layer.Open:
			out.Open = append(out.Open, layer.Number)
		}
	}
	return out, nil
}

// CreateStack makes a GitHub stack of numbers with the land profile of the merge call it comes
// before, taking the grant PrepareMerge took where ctx carries it. Unless GitHub refused the call
// or it never reached GitHub, it owes the merge window a read of each of numbers
// (OweWindowReads, delivery.WindowRepairStackMade), also where ctx has ended.
func (w LandWrites) CreateStack(ctx context.Context, repo string, numbers []int, workflows bool) (int, error) {
	call, err := w.mergeCall(ctx, repo, workflows)
	if err != nil {
		return 0, &mergebot.MergeNotSent{Reason: err.Error()}
	}
	stack, err := w.client.CreatePullRequestStack(call.ctx, call.grant.Placeholder, call.owner, call.name, numbers)
	if notSent(err) {
		return 0, &mergebot.MergeNotSent{Reason: call.grant.Redact(err.Error())}
	}
	return stack, w.owedStackReads(ctx, repo, numbers, call.stackFailure(err))
}

// AddToStack puts numbers on top of GitHub stack stack with the land profile of the merge call it
// comes before, taking the grant PrepareMerge took where ctx carries it. Unless GitHub refused the
// call or it never reached GitHub, it owes the merge window a read of each of numbers
// (OweWindowReads, delivery.WindowRepairStackMade), also where ctx has ended.
func (w LandWrites) AddToStack(ctx context.Context, repo string, stack int, numbers []int, workflows bool) error {
	call, err := w.mergeCall(ctx, repo, workflows)
	if err != nil {
		return &mergebot.MergeNotSent{Reason: err.Error()}
	}
	err = w.client.AddToPullRequestStack(call.ctx, call.grant.Placeholder, call.owner, call.name, stack, numbers)
	if notSent(err) {
		return &mergebot.MergeNotSent{Reason: call.grant.Redact(err.Error())}
	}
	return w.owedStackReads(ctx, repo, numbers, call.stackFailure(err))
}

func (w LandWrites) owedStackReads(ctx context.Context, repo string, numbers []int, err error) error {
	var refusal *mergebot.MergeRefusal
	if errors.As(err, &refusal) {
		return err
	}
	owe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if owed := w.OweWindowReads(owe, repo, numbers, delivery.WindowRepairStackMade); owed != nil {
		return errors.Join(err, fmt.Errorf("owe the merge window reads of %s %v after the stack call: %w", repo, numbers, owed))
	}
	return err
}

// OweWindowReads records, in the database the merge window reads, that the window owes a read of
// each of numbers in repo, with reason, such as delivery.WindowRepairStackMade or
// delivery.WindowRepairStackSeen: the window's next repair pass reads each pull request from
// GitHub (delivery.OweWindowReads).
func (w LandWrites) OweWindowReads(ctx context.Context, repo string, numbers []int, reason string) error {
	if w.pool == nil {
		return errors.New("mergebotgithub: the land writes hold no pool to owe the merge window reads on")
	}
	return delivery.OweWindowReads(ctx, w.pool, repo, numbers, reason)
}

type preparedMergeKey struct{}

type preparedMerge struct {
	repo, profile string
	call          grantCall
}

// PrepareMerge takes the grant of repo's next merge call, of the land profile workflows chooses,
// and answers ctx carrying it, for SquashMerge or MergeStack on that context to take in place of
// a grant of their own.
func (w LandWrites) PrepareMerge(ctx context.Context, repo string, workflows bool) (context.Context, error) {
	profile := w.landProfile(repo, workflows)
	call, err := w.write(ctx, repo, profile)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, preparedMergeKey{}, preparedMerge{repo: repo, profile: profile, call: call}), nil
}

func (w LandWrites) mergeCall(ctx context.Context, repo string, workflows bool) (grantCall, error) {
	profile := w.landProfile(repo, workflows)
	if prepared, ok := ctx.Value(preparedMergeKey{}).(preparedMerge); ok && prepared.repo == repo && prepared.profile == profile {
		ctx, _, _, err := botRepo(ctx, repo)
		if err != nil {
			return grantCall{}, err
		}
		prepared.call.ctx = brokertokens.WithGrant(ctx, prepared.call.grant)
		return prepared.call, nil
	}
	return w.write(ctx, repo, profile)
}

func (w LandWrites) landProfile(repo string, workflows bool) string {
	if workflows {
		return w.profiles.Of(repo, brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS)
	}
	return w.profiles.Of(repo, brokertokens.GITHUB_MERGE_BOT_LAND)
}

type grantCall struct {
	ctx         context.Context
	owner, name string
	grant       brokertokens.Grant
}

func (w LandWrites) write(ctx context.Context, repo, profile string) (grantCall, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return grantCall{}, err
	}
	ctx, grant, err := brokertokens.Call(ctx, w.grants, w.client, owner, profile)
	if err != nil {
		return grantCall{}, err
	}
	return grantCall{ctx: ctx, owner: owner, name: name, grant: grant}, nil
}

func (c grantCall) failure(err error) error {
	if err == nil {
		return nil
	}
	var end error
	switch {
	case errors.Is(err, context.Canceled):
		end = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		end = context.DeadlineExceeded
	}
	return grantCallError{message: c.grant.Redact(err.Error()), end: end}
}

func (c grantCall) mergeFailure(err error) error {
	var status *githubapp.StatusError
	if _, limited := githubapp.AsRateLimit(err); err != nil && !limited && errors.As(err, &status) &&
		status.Status >= http.StatusBadRequest && status.Status < http.StatusInternalServerError &&
		status.Status != http.StatusTooManyRequests && status.Status != http.StatusProxyAuthRequired {
		return &mergebot.MergeRefusal{Reason: githubapp.StatusText(status.Status, c.grant.Redact(status.Body))}
	}
	return c.failure(err)
}

func (c grantCall) stackFailure(err error) error {
	var status *githubapp.StatusError
	if errors.As(err, &status) && status.Status == http.StatusConflict {
		return c.failure(err)
	}
	return c.mergeFailure(err)
}

type grantCallError struct {
	message string
	end     error
}

func (e grantCallError) Error() string { return e.message }

func (e grantCallError) Is(target error) bool { return e.end != nil && target == e.end }
