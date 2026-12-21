package mergebotgithub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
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
func (w LandWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	call, err := w.write(ctx, repo, brokertokens.GITHUB_DISPATCH_CHECKS)
	if err != nil {
		return 0, err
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
			// This reservation did not send an HTTP request, even if its deadline passed.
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
	return id, call.failure(err)
}

// checksScope is the scope the check-write budget holds the merge-bot check's writes under: no
// installation of Dispatch's own App shares it, since another App's token posts them.
const checksScope = "broker:" + brokertokens.GITHUB_DISPATCH_CHECKS

// SquashMerge merges through the merge API with the land profile, which holds the Contents: write
// GitHub's permission table names for it, taking the grant PrepareMerge took where ctx carries it.
func (w LandWrites) SquashMerge(ctx context.Context, repo string, number int, head string, workflows bool) (string, error) {
	call, err := w.mergeCall(ctx, repo, workflows)
	if err != nil {
		return "", err
	}
	commit, err := w.client.SquashMergePullRequest(call.ctx, call.grant.Placeholder, call.owner, call.name, number, head)
	return commit, call.mergeFailure(err)
}

// MergeStack asks GitHub to merge the stack with the land profile. A call that never reached
// GitHub answers a *mergebot.MergeNotSent: its grant was not taken, or notSent reads its error so.
func (w LandWrites) MergeStack(ctx context.Context, repo string, top int, head string, workflows bool) (string, error) {
	call, err := w.mergeCall(ctx, repo, workflows)
	if err != nil {
		return "", &mergebot.MergeNotSent{Reason: err.Error()}
	}
	request, err := w.client.MergePullRequestAsync(call.ctx, call.grant.Placeholder, call.owner, call.name, top, head)
	if notSent(err) {
		return "", &mergebot.MergeNotSent{Reason: call.redact(err.Error())}
	}
	return request, call.mergeFailure(err)
}

// notSent is whether err, a call's error, says the call never reached GitHub: the airlock proxy's
// 407 or other refusal, at the CONNECT (the broker transport's *brokertokens.TunnelRefused) or
// inside an open tunnel when the grant has ended, or a connection to GitHub or to the proxy refused
// before the request was sent (a dial, or a proxy connect, that failed).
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
	call, err := w.write(ctx, repo, brokertokens.GITHUB_MERGE_BOT_LAND)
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
	// Any other answer, enqueued among them, is no result yet: the bot sends no merge_action, so
	// GitHub's queue holds no request of its.
	return mergebot.StackMerge{Status: mergebot.StackMergePending, Message: state.Message}, nil
}

// preparedMergeKey is the context key of a merge call's grant taken ahead of the call
// (PrepareMerge).
type preparedMergeKey struct{}

// preparedMerge is the call of repo's next merge, with profile's grant.
type preparedMerge struct {
	repo, profile string
	call          grantCall
}

// PrepareMerge takes the grant of repo's next merge call, of the land profile workflows chooses,
// and answers ctx carrying it, for SquashMerge or MergeStack on that context to take in place of
// a grant of their own.
func (w LandWrites) PrepareMerge(ctx context.Context, repo string, workflows bool) (context.Context, error) {
	profile := landProfile(workflows)
	call, err := w.write(ctx, repo, profile)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, preparedMergeKey{}, preparedMerge{repo: repo, profile: profile, call: call}), nil
}

// mergeCall is a merge call to repo with the land profile workflows chooses: the one ctx carries
// for repo and that profile (PrepareMerge), else one whose grant is taken now.
func (w LandWrites) mergeCall(ctx context.Context, repo string, workflows bool) (grantCall, error) {
	profile := landProfile(workflows)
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

// grantCall is one land write's call: its context, which carries the grant
// (brokertokens.WithGrant), the repository's owner and name, and the grant, whose placeholder the
// call carries as its token, and whose credentials no error of the call may print.
type grantCall struct {
	ctx         context.Context
	owner, name string
	grant       brokertokens.Grant
}

// write is a write's call to repo with profile's grant. The placeholder is registered as a token
// of App 5341240's installation, so its calls are held, recorded and counted under that
// installation, whose budget every profile spends.
func (w LandWrites) write(ctx context.Context, repo, profile string) (grantCall, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return grantCall{}, err
	}
	grant, err := w.grants.Grant(ctx, profile)
	if err != nil {
		return grantCall{}, err
	}
	expires := grant.ExpiresAt
	if expires.IsZero() {
		expires = time.Now().Add(placeholderLife)
	}
	w.client.RegisterInstallationToken(grant.Placeholder, brokertokens.WriterInstallationID, expires)
	return grantCall{ctx: brokertokens.WithGrant(ctx, grant), owner: owner, name: name, grant: grant}, nil
}

// redacted stands in an error's text for a credential taken out of it.
const redacted = "[redacted]"

// redact is text with each credential of the call taken out, and with the start of one that a
// cut of GitHub's text left right before the cut's `…` (githubapp.ShownBody) taken out too.
func (c grantCall) redact(text string) string {
	credentials := c.grant.Credentials()
	for _, credential := range credentials {
		text = strings.ReplaceAll(text, credential, redacted)
	}
	pieces := strings.Split(text, "…")
	for i := range len(pieces) - 1 {
		pieces[i] = redactCredentialStart(pieces[i], credentials)
	}
	return strings.Join(pieces, "…")
}

// redactCredentialStart is head with the longest start of each credential that head ends with
// taken out.
func redactCredentialStart(head string, credentials []string) string {
	for _, credential := range credentials {
		for n := min(len(credential)-1, len(head)); n > 0; n-- {
			if strings.HasSuffix(head, credential[:n]) {
				head = head[:len(head)-n] + redacted
				break
			}
		}
	}
	return head
}

// failure is err, an error of the call, as a grantCallError, nil for nil.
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
	return grantCallError{message: c.redact(err.Error()), end: end}
}

// mergeFailure is err, an error of a merge call, as the landing reads it: GitHub's answer of a 4xx
// status is a refusal that merged nothing (mergebot.MergeRefusal), its reason GitHub's body with
// the credentials taken out before the body is cut. A rate limit, a 5xx, a timeout, an answer that
// names no merge, and a 407, which the airlock proxy answers inside an open tunnel when the grant it
// was opened with has ended and which never reached GitHub, leave the merge's outcome unknown
// (failure): a later step merges again, once the broker has released a new grant. MergeStack reads
// a 407 as a call never sent (notSent) before it comes here.
func (c grantCall) mergeFailure(err error) error {
	var status *githubapp.StatusError
	if _, limited := githubapp.AsRateLimit(err); err != nil && !limited && errors.As(err, &status) &&
		status.Status >= http.StatusBadRequest && status.Status < http.StatusInternalServerError &&
		status.Status != http.StatusTooManyRequests && status.Status != http.StatusProxyAuthRequired {
		return &mergebot.MergeRefusal{Reason: githubapp.StatusText(status.Status, c.redact(status.Body))}
	}
	return c.failure(err)
}

// grantCallError is a land write's error with its grant's credentials taken out of its text. It
// keeps no error it stands for, whose text could still hold one, and only a context end of it,
// which errors.Is finds: a caller reads nothing else of a land write's error.
type grantCallError struct {
	message string
	end     error
}

func (e grantCallError) Error() string { return e.message }

func (e grantCallError) Is(target error) bool { return e.end != nil && target == e.end }
