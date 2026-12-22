package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/nettimeout"
)

// githubPageAttempts bounds how many times one list/search page is asked for before the step
// gives up. A reconcile pass of a busy repository makes thousands of page requests and GitHub
// times a slow query out often enough that one of them usually does: three attempts turn a
// single slow page from a failed pass into a page that costs a few more seconds.
const githubPageAttempts = 3

// githubPageRetryWait is how long the first retry of a page waits before asking again, and twice
// it is how long the second waits (githubPageBackoff): 1 s, then 2 s, the two waits
// githubPageAttempts leaves room for. A page GitHub keeps timing out on costs its caller those
// 3 s beside the tries themselves.
//
// The REST transport (githubapp.Client.buildREST) applies the attempt's deadline
// from callTimeout, and the GitHub deadline ctx carries, where it carries one (WithGitHubDeadline),
// bounds each attempt and each wait between them; this file adds no deadline of its own.
const githubPageRetryWait = time.Second

// githubPageBackoff is the wait before each retry of a page, read by the attempt just made
// (Ceiling(attempt)): githubPageRetryWait doubled once per attempt, capped at twice it, so no wait
// holds a caller more than 2 s. With githubPageAttempts at 3 the cap is the second and last wait.
var githubPageBackoff = retry.Backoff{Base: githubPageRetryWait, Cap: 2 * githubPageRetryWait}

// pageClock is the part of a clock a page read waits on between its tries (askGitHubPage), a
// narrowing of clock.Clock: clock.Real in production, and a test's clocktest.Fake, on which a page
// is asked again only once the test moves the fake past the wait before it. The reconcile passes
// its own (Reconcile.clock) and the intakes theirs (heldDurable.clock) down through every reader
// below them; a read the results routes make through the Attributor's own readers
// (Attributor.ReadCommitPulls and its kin) waits on the Attributor's (Attributor.WithPageWaits,
// clock.Real in production), and one through PullRequestOpenOrMerged on clock.Real.
type pageClock interface {
	Sleep(ctx context.Context, d time.Duration) error
}

// readGitHubPage performs one GET of a list page, retrying a timeout or one of GitHub's own
// timeout answers up to githubPageAttempts times. Returns the last attempt's answer exactly as
// githubapp.Client.Read would, so a caller's own status handling (a 404 that means "gone", a
// rate limit) is unchanged.
//
// token is the caller's. Every read of more than two requests asks githubapp for a token before
// each page, never once for the whole read (ListWorkflowRuns, ListWorkflowRunJobs, the merged-PR
// search, and a pull request's history read, fetchCommitMessagesWithToken, whose commit list's
// pages, read of the pull request and comparison's pages ask for one each: ceil(total / the
// commits its page 1 holds) pages of the comparison, 40 at GitHub's 250 a page for
// maxHistoryCommits): githubapp.Client.Token hands back a cached token until five minutes
// (tokenExpirySlack) before it expires, and one page can take githubPageAttempts attempts of
// githubapp.RequestTimeout (20 s) and the waits between them, about 63 s, so five slow pages can
// outlast what a cached token has left; a walk whose visit reconciles between its pages, or a
// history of many pages, can outlast a fresh token's hour too. An ask the cache answers costs no
// GitHub call. A read of one or two requests (FetchWorkflowRun, FetchPullRequest) takes one token,
// which lasts it: two requests take at most about two minutes.
//
// Each try runs in a held scope of the pass's attempt (askGitHubPage), and the wait before each
// try asked again is on waits, the caller's clock (pageClock).
func readGitHubPage(ctx context.Context, waits pageClock, client *githubapp.Client, token, path string) ([]byte, int, http.Header, error) {
	return askGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, error) {
		return client.Read(asked, token, path)
	})
}

// queryGitHubPage is readGitHubPage for one GraphQL search page: the same bounded retry on the same
// clock, each try held the same way. A GraphQL query is a read however GitHub spells it, so
// retrying one repeats nothing.
func queryGitHubPage(ctx context.Context, waits pageClock, client *githubapp.Client, token, query string, variables map[string]any) ([]byte, int, http.Header, error) {
	return askGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, error) {
		return client.GraphQL(asked, token, query, variables)
	})
}

func pageRetry(waits pageClock) githubapp.PageRetry {
	return func(ctx context.Context, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
		return askGitHubPage(ctx, waits, ask)
	}
}

// appendPage takes the first nonempty page as items itself, so a listing of one page is never
// copied.
func appendPage[Item any](items, page []Item) []Item {
	if items == nil && len(page) != 0 {
		return page
	}
	return append(items, page...)
}

// callSlotsKey is the key of the call slots a context carries (WithCallSlots).
type callSlotsKey struct{}

// callSlots is what WithCallSlots puts on a context: pool, the calls the whole process shares, and
// limit, the one computation's cap, a count of its own beside it.
type callSlots struct {
	pool, limit chan struct{}
}

// WithCallSlots is ctx carrying call slots, a delivery value the api's results computation
// installs: pool, the process's shared calls, and a cap of limit calls of the computation's own.
// Each GitHub call a delivery read on ctx makes for the computation through askGitHubPage or
// askGitHub takes one of each for the length of that call alone (takeCallSlot): each try of a
// page, and each one-call read: a branch compare (askGitHubCommitOnBranch), a holds compare
// (Branches.CommitHolds) and a read of a repository's default branch (repositoryDefaultBranch).
// The installation-token mints, installation lookups and grant reads its reads wait on take none,
// nor does RepositoryHoldsCommit's read. So the delivery reads of one computation, side by side or
// not, keep at most limit page tries and one-call reads in flight to GitHub; those of every
// computation on pool, with what else takes of pool (api's check-run read of each head), no more
// than pool holds; and the connections the client takes for its rate-limit ledger before each of
// those calls with them. No call is held across a wait between tries or another goroutine's work,
// and a wait for one ends when its context does. The process's whole bound is the call-allowance
// bullet of packages/envoy/ARCHITECTURE.md.
func WithCallSlots(ctx context.Context, pool chan struct{}, limit int) context.Context {
	return context.WithValue(ctx, callSlotsKey{}, callSlots{pool: pool, limit: make(chan struct{}, limit)})
}

// hasCallSlots reports whether ctx carries call slots (WithCallSlots).
func hasCallSlots(ctx context.Context) bool {
	_, carries := ctx.Value(callSlotsKey{}).(callSlots)
	return carries
}

type historyWidthKey struct{}

// withHistoryWidth is ctx carrying width, at least 1: how many of a comparison's pages after page 1
// a history read on ctx asks at once where ctx carries no call slots (comparePagesWide).
func withHistoryWidth(ctx context.Context, width int) context.Context {
	return context.WithValue(ctx, historyWidthKey{}, max(width, 1))
}

// takeCallSlot takes a call of the call slots ctx carries, its cap's first and then the pool's, so
// a call that waits for its computation's cap holds none of the pool, waiting while every one is
// taken, and answers the release of both; a context that carries none takes nothing. A wait whose
// ctx ends takes neither and answers ctx's cause: what it took of the cap is given back.
func takeCallSlot(ctx context.Context) (func(), error) {
	slots, carries := ctx.Value(callSlotsKey{}).(callSlots)
	if !carries {
		return func() {}, nil
	}
	if err := takeCall(ctx, slots.limit); err != nil {
		return nil, err
	}
	if err := takeCall(ctx, slots.pool); err != nil {
		<-slots.limit
		return nil, err
	}
	return func() {
		<-slots.pool
		<-slots.limit
	}, nil
}

// takeCall takes one of calls, waiting while every one is taken. A wait whose ctx ends takes none
// and answers ctx's cause, and a call taken as ctx ends is given back before it answers.
func takeCall(ctx context.Context, calls chan struct{}) error {
	select {
	case calls <- struct{}{}:
		if ctx.Err() != nil {
			<-calls
			return context.Cause(ctx)
		}
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// askGitHub makes one GitHub call through ask, on a call of the call slots ctx carries, taken for
// the call's length (takeCallSlot), under the GitHub deadline ctx carries (GitHubCall).
func askGitHub[Answer any](ctx context.Context, ask func(context.Context) (Answer, error)) (Answer, error) {
	call, done := GitHubCall(ctx)
	release, err := takeCallSlot(call)
	if err != nil {
		var none Answer
		return none, done(err)
	}
	defer release()
	answer, err := ask(call)
	return answer, done(err)
}

// gitHubDeadlineKey is the key of the GitHub deadline a context carries (WithGitHubDeadline).
type gitHubDeadlineKey struct{}

// WithGitHubDeadline is ctx carrying stop as the deadline of its GitHub calls, a delivery value as
// the call slots are (WithCallSlots), which the api's results computation and a recorded result's
// read-through install. Once stop ends, a page's try in flight is cut, the wait before its retry
// ends and no try starts after it (askGitHubPage); a one-call read (askGitHub) and a wait for a
// call slot end too; and so does a read's wait for an installation token, the mint's own POST
// among it (mintToken, readCommitPulls), while the installation lookup and the grant read a mint
// waits on, which the client shares, go on for its other callers. Each ends with an error naming
// stop's cause (GitHubCall), but for a page whose last try GitHub answered with a status before
// the retry wait stop ended, which answers that status (askGitHubPage). The whole deadline is the
// results-deadline bullet of packages/envoy/ARCHITECTURE.md. ctx itself goes on, so the read's
// database reads and writes run after stop, and the read takes each call stop ended for a GitHub
// read that failed now: none of them is refused for good, and a later read asks again.
func WithGitHubDeadline(ctx, stop context.Context) context.Context {
	return context.WithValue(ctx, gitHubDeadlineKey{}, stop)
}

// GitHubCall is ctx bounded for GitHub calls by the GitHub deadline ctx carries
// (WithGitHubDeadline): it ends once the deadline passes, with the deadline's cause, and at once
// where it has passed already. done ends that bound and answers err, the calls' error, naming the
// deadline's cause where the deadline has passed and ctx has not ended (gitHubStoppedError). On a
// context that carries no deadline it is ctx itself, and done answers err as it is. The caller
// calls done once, on every path.
func GitHubCall(ctx context.Context) (call context.Context, done func(err error) error) {
	stop, _ := ctx.Value(gitHubDeadlineKey{}).(context.Context)
	if stop == nil {
		return ctx, unbounded
	}
	bounded, cancel := context.WithCancelCause(ctx)
	if stop.Err() != nil {
		cancel(context.Cause(stop))
	}
	unhook := context.AfterFunc(stop, func() { cancel(context.Cause(stop)) })
	return bounded, func(err error) error {
		unhook()
		cancel(context.Canceled)
		return stoppedAt(ctx, stop, err)
	}
}

// unbounded is GitHubCall's done on a context that carries no GitHub deadline.
func unbounded(err error) error { return err }

// stoppedAt is err, the error of a GitHub call on ctx under stop, a GitHub deadline (GitHubCall):
// a gitHubStoppedError where stop has ended, ctx has not and err does not name stop's cause
// already, and err itself otherwise.
func stoppedAt(ctx, stop context.Context, err error) error {
	if err == nil || stop.Err() == nil || ctx.Err() != nil {
		return err
	}
	cause := context.Cause(stop)
	if errors.Is(err, cause) {
		return err
	}
	return &gitHubStoppedError{err: err, cause: cause}
}

// gitHubStoppedError is a GitHub call a GitHub deadline ended (WithGitHubDeadline): the call's own
// error and the deadline's cause, both of which it unwraps to.
type gitHubStoppedError struct {
	err, cause error
}

func (e *gitHubStoppedError) Error() string { return e.err.Error() + ": " + e.cause.Error() }

func (e *gitHubStoppedError) Unwrap() []error { return []error{e.cause, e.err} }

// askGitHubPage asks for one page through ask, again while retryGitHubPage says the outcome is
// worth asking again for, and returns the last try's answer. Before each retry it waits
// githubPageBackoff on waits, the caller's clock (pageClock); a caller's context that ends during
// that wait ends the page with the last try's answer. Each try takes one of the call slots ctx
// carries for its own length (WithCallSlots), and a history read's meter counts its time
// (historyMeter). The tries, the waits between them and the waits for a call slot are under the
// GitHub deadline ctx carries (GitHubCall): a deadline that passes ends the page as a caller's
// context that ends does. A try it cut, or a wait for a call slot it ended, answers an error that
// names the deadline (GitHubCall's done); a page whose last try GitHub answered with a status, a
// 502 or 504 before a retry wait that the deadline ended, answers that status with no error.
//
// Each try runs in a held scope of the pass's attempt (githubreads.Hold): the failures the client
// notes on a try asked again are dropped, since the page's outcome is the try it returns, and that
// try's notes are kept. A page GitHub answers 502 once and then reads is no failure of the pass,
// and one it answers 502 every try is the last try's 502.
func askGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
	meter := historyMeterOf(ctx)
	call, done := GitHubCall(ctx)
	for attempt := 1; ; attempt++ {
		release, err := takeCallSlot(call)
		if err != nil {
			return nil, 0, nil, done(err)
		}
		asked, held := githubreads.Hold(call)
		started := time.Now()
		body, status, header, err := ask(asked)
		meter.add(time.Since(started))
		release()
		if retryGitHubPage(call, attempt, status, err) && waits.Sleep(call, githubPageBackoff.Ceiling(attempt)) == nil {
			held.Drop()
			continue
		}
		held.Keep()
		return body, status, header, done(err)
	}
}

// retryGitHubPage reports whether an attempt's outcome is worth asking again for: this attempt's
// own deadline passing while the caller's context is still alive, any other network timeout, or
// one of GitHub's own gateway-timeout answers (it reports a query it gave up on as a 502 or a
// 504). Everything else -- a 404, a rate limit, a decode failure, a response past the size cap,
// the caller's own context ending -- is the answer, not a reason to ask again.
//
// The other outage statuses (a 408, a 500, a 503: httpoutage.Is) go back to the caller,
// whose retry is the next reconcile pass: a step that fails a page fails its window, and the next
// pass, at most ReconcileInterval later, asks for it again from the last window it recorded; an
// intake handler logs the failed fetch and acknowledges it, leaving the event to that pass. Asking
// again within seconds helps a query GitHub gave up on under load. A 500 or a 503 says GitHub is
// failing, which seconds rarely mend and the next pass meets minutes later, and each try would
// hold an intake handler 1 s and then 2 s more (githubPageBackoff). A 429 is a limit whose wait
// the caller keeps (githubapp.RateLimit).
func retryGitHubPage(ctx context.Context, attempt, status int, err error) bool {
	if attempt >= githubPageAttempts {
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		return nettimeout.InChain(err)
	}
	return status == http.StatusBadGateway || status == http.StatusGatewayTimeout
}

// pageAttemptsNote names the retry budget in an error, so a failure that exhausted it reads as
// "GitHub was asked three times" rather than looking like a single unlucky call.
func pageAttemptsNote() string {
	return fmt.Sprintf("after %d attempts", githubPageAttempts)
}
