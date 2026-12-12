package cireconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const (
	// VerifyInterval is how often the verify loop lists the CI store's verify requests: a head a
	// listener holds with ENVOY_CI_VERIFY on waits about this long, and the head's GitHub read,
	// before its settlement is published.
	VerifyInterval = 5 * time.Second

	// ReadRequestInterval is how often at most the verify loop lists the listener's read requests
	// (cistore.Writer.ReadRequests). A listing makes a watch of the read keys of its own, and the
	// server serves a new watch by walking the CI stream from its oldest read message, which an
	// answered request leaves as a delete marker for the bucket's seven days; the verify requests
	// are listed from one watch kept for the process's life (cistore.VerifyWatch) for that reason.
	// A read request is written only after ten minutes with no event and holds no settlement, so a
	// listing a minute costs one walk a minute in each process, and a head waits at most a minute
	// more for its read.
	ReadRequestInterval = time.Minute

	// VerifyLease names the lease a verify pass answers its requests under, apart from Lease, so a
	// reconcile pass that takes minutes never holds a verify back. Two processes answering one
	// request would both be safe -- every write is a compare-and-swap of what GitHub holds, and an
	// answer only raises VerifiedRev -- but each would read the head from GitHub. A pass that lists
	// no request takes no lease at all (Verify).
	VerifyLease = "ci-verify"

	// verifyRetry is how long the verify loop leaves a head after the first failed answer of an
	// episode before it reads the head again: a repository whose token or read fails fails again
	// at once, and every five seconds would spend the App's budget on it. A minute rides out a
	// GitHub error or a NATS reconnect at the cost of one more read.
	verifyRetry = time.Minute

	// verifyRetryMax is the longest the verify loop leaves a head it fails to read: the wait after
	// each failed answer of one episode doubles from verifyRetry up to it (verifyBackoff), and a
	// request of the episode written again does not cut it short, so a GitHub or NATS outage costs
	// a waiting head reads at 1, 3, 7 and 15 minutes after the first and every 8 minutes from then,
	// and the head is read at most 8 minutes after the outage ends, or at once in the listener's
	// next episode. The loop never gives an episode up for such a failure: the listener holds its
	// claim and its one request until an answer, a change of the head's record, or the head's last
	// observation turning the bucket's TTL old ends the episode.
	verifyRetryMax = 8 * time.Minute

	// verifyForget is how long the verify loop remembers a head it failed on after its last
	// failure: an hour, past the ten minutes a listener of an earlier release asked for one
	// episode, writing its request again every two minutes, so a request of an episode the loop
	// gave up (permanentVerifyFailure) that such a listener writes again is deleted unread rather
	// than read anew. A listener of this release writes no request again, and gives the episode up
	// once the request is gone.
	verifyForget = time.Hour
)

// verifyBackoff is the schedule of the verify loop's reads again of a head it fails to read, read
// by the failed answers in a row of one episode (Ceiling): verifyRetry doubling up to
// verifyRetryMax.
var verifyBackoff = retry.Backoff{Base: verifyRetry, Cap: verifyRetryMax}

// verifyFailure is what the verify loop remembers of a head it could not answer: the settlement
// episode and the request revision it failed at, how many answers of that episode failed in a row,
// when it reads the head again, whether it gave the episode up, whether the mark of the issues
// that hold the head's pull request, which a give-up makes before the request is deleted, is still
// to make (unmarked), and when it last failed. A read request has no episode, and is remembered as
// episode zero in a map of its own (readFailed).
type verifyFailure struct {
	episode  uint64
	revision uint64
	failures int
	retryAt  time.Time
	gaveUp   bool
	unmarked bool
	at       time.Time
}

// errWriteNotLanded is the failure of a verify read whose write of what GitHub answered did not
// land: record logs the write's own error.
var errWriteNotLanded = errors.New("the CI store did not take a write of what GitHub answered")

// Verify is one pass of the verify loop (duty.WokenLoop.Pass), and answers when the next is due.
// It lists the verify requests the CI store holds, each at the revision it holds it (V0), and the
// read requests, with no lease: a pass that lists none takes no lease connection, logs nothing and
// is done, which is what nearly every pass is. A pass that lists some answers them under
// VerifyLease (VerifyLeases; a Reconciler with none, a test's, answers them with no lease), the
// verify requests first, since a listener holds a settlement on each.
//
// A verify request: the answer reads the head from GitHub whole -- every page of its check runs
// and its check suites, and of its commit statuses where the token holds Commit statuses,
// unconditionally (readWhole) -- writes what it read by the record's own rules (record), and then
// writes V0 as the record's VerifiedRev (cistore.Writer.MarkVerified). V0 is read before the GitHub
// read and is never read again after it, whatever the request's key holds by then, so an answer
// reaches only requests written before the read began. A read that fails, a listing that does not
// end within maxPages, and a write that does not land leave VerifiedRev as it was: only a complete
// answer counts, an empty one included. A status listing GitHub refuses costs the answer the
// head's statuses alone. A head GitHub still runs a check suite of with runs in it is written but
// not answered (runningSuite). An answered request is deleted only where the key still holds it
// at V0 (cistore.Writer.DoneVerifying), so a newer request written meanwhile stays for the next
// pass. A successful answer marks no issue: the listener's settlement of the head does.
//
// A read request (cistore's read requests): the listener holds the head on a run or a suite that
// has not finished, quiet long enough that the webhook of its end may be lost. Where Dispatch's own
// row of the pull request says it closed, merged or moved on to another head commit, nothing waits
// on the head, and the request is deleted with no GitHub read (openHead). Otherwise the answer
// reads the head whole and writes what it read, as a verify answer does, and deletes the request
// where the key still holds it at the revision listed (cistore.Writer.DoneReading). A run GitHub
// has finished then reaches the record and the head settles; one GitHub still runs leaves the
// record as it was, and the listener asks again later.
//
// Neither request of a former head of an open pull request, a head a `synchronize` push replaced
// (pull_request_former_heads), is read from GitHub: a read request is deleted unread, and a verify
// request is deleted unanswered once the issues that hold the pull request are marked, so the
// check states settler publishes what the record holds at that head. A verify request of a head
// whose pull request Dispatch's row says closed or merged is deleted unanswered too, with no read
// and no mark, since the final check below would write nothing of it. Dispatch's rows are read
// under every name of the request's repository, and the row that wins across them decides
// (authoritativeHead), so a request written before a rename, or in another case, is judged by the
// pull request's row. A head that becomes a former head, or whose pull request closes, while
// GitHub answers is written nothing: the final check is made under the lock of the pull request's
// head, which is held across the write of what GitHub answered and of the answer
// (writeUnderHeadLock). GitHub is read under the canonical name of the repository, since GitHub
// answers 404 for the installation of a repository renamed away, and the request's own name keys
// the writes of the record that asked and the request's delete.
//
// The GitHub calls of a read request count under the CI reconcile's caller kind, ci_reconcile,
// as the pass's own do, in the rate reading (githubrate). Each answer logs them on its own INFO
// line, with requests: "ci verify read a held head from GitHub", or, where the pull request moved
// on while GitHub answered, "ci verify wrote nothing of a held head it read". The verify loop's
// answers to verify requests count as other.
//
// A limit in force on the App's budget ends the pass with the requests it has not reached left in
// place; a limit on one installation's budget costs that installation's heads alone. A head the
// loop cannot answer is read again after verifyRetryAfter, a wait that doubles at each failed
// answer up to verifyRetryMax; a new settlement episode of the head is read at once. The loop gives
// a request up only for a failure no later read mends (permanentVerifyFailure), at once: it logs one
// ERROR naming the head and why, deletes the request at the revision it read, and deletes every
// later request of that episode, or every later read request of the head within verifyForget, unread.
// A verify request given up first marks the issues that hold the head's pull request where it is
// still its open pull request's head, so the settler publishes the state the record holds rather
// than one the listener has not settled; a mark that fails leaves the request for the next pass.
//
// Verify touches nothing a reconcile pass takes up: it reads GitHub with the Reconciler's
// collaborators alone, so it runs beside a pass. Only its own record of failed requests is kept
// between its passes, and one Verify runs at a time.
func (r *Reconciler) Verify(ctx context.Context) time.Time {
	next := time.Now().Add(VerifyInterval)
	writer, err := r.Open()
	if err != nil {
		// NATS is not connected, or the listener has not made the bucket: no request can be
		// read, and the next pass binds the writer again.
		return next
	}
	requests, err := writer.VerifyRequests(ctx)
	if err != nil {
		r.Logger.Warn("ci verify did not list the verify requests", "error", err)
		return next
	}
	// The read requests, at most once each ReadRequestInterval (readsListedAt).
	var reads []contracts.CIReadRequest
	if now := r.clock(); r.readsListedAt.IsZero() || now.Sub(r.readsListedAt) >= ReadRequestInterval {
		r.readsListedAt = now
		reads, err = writer.ReadRequests(ctx)
		if err != nil {
			// The verify requests are answered all the same: a listener holds a settlement on each.
			r.Logger.Warn("ci verify did not list the read requests", "error", err)
			reads = nil
		}
	}
	r.forgetVerifyFailures()
	if len(requests) == 0 && len(reads) == 0 {
		return next
	}
	answer := func(ctx context.Context) { r.answer(ctx, writer, requests, reads) }
	if r.VerifyLeases == nil {
		answer(ctx)
		return next
	}
	duty.Exclusive(ctx, nil, r.VerifyLeases, VerifyLease, time.Time{}, 0, answer)
	return next
}

// forgetVerifyFailures drops every failed head whose last failure is verifyForget old.
func (r *Reconciler) forgetVerifyFailures() {
	cutoff := r.clock().Add(-verifyForget)
	for _, failures := range []map[string]verifyFailure{r.verifyFailed, r.readFailed} {
		for key, failed := range failures {
			if failed.at.Before(cutoff) {
				delete(failures, key)
			}
		}
	}
}

// answer answers the verify requests and then the read requests in turn (verify, read), until the
// pass's end or a limit on the App's budget.
func (r *Reconciler) answer(ctx context.Context, writer Writer, requests []contracts.CIVerifyRequest, reads []contracts.CIReadRequest) {
	goOn := func() bool {
		return ctx.Err() == nil && r.limited(ctx, githubapp.AppScope) == nil
	}
	for _, request := range requests {
		if !goOn() || !r.verify(ctx, writer, request) {
			return
		}
	}
	for _, request := range reads {
		if !goOn() || !r.read(ctx, writer, request) {
			return
		}
	}
}

// verifyHeadKey is the key the loop remembers head's failures under (pullHead.key).
func verifyHeadKey(head contracts.CIHead) string {
	return pullHead{owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA}.key()
}

// requestedRead is what readRequested answers for the head a request names: what GitHub answered,
// or, for a read that did not complete, what failed and its error, for the caller to back off or
// give up on (verifyFailure). stopped says a rate limit or the pass's own end stopped the read,
// which is no failure of the head's, and goOn then whether the pass goes on to the next request: a
// limit on one installation's budget costs that installation's heads alone, and a limit on the
// App's ends the pass. moved says the head stopped being one to write while GitHub answered -- its
// pull request closed or moved on, or the head became a former head of it (openHead) -- so nothing
// was written, and former says it became a former head of the open pull request.
type requestedRead struct {
	what    string
	err     error
	stopped bool
	goOn    bool
	moved   bool
	former  bool
}

// readRequested reads the head a request names from GitHub whole (readWhole), under the
// canonical name of its repository (Renames), and records what it read (record) under the name the
// request carries, which keys the record that asked; then, for a verify request, answered writes
// the answer. The writes are made only while the head is still one to write by the row that wins
// across the names of its repository, under the lock of the pull request's head held across them
// and that final check (writeUnderHeadLock), where created is when the request was stored (zero
// for a verify request, which carries no time): a head that became a former head, or whose pull
// request closed or moved on, while GitHub answered is written nothing (moved). A Reconciler with
// no Pool, a test's, writes what it read with no check.
func (r *Reconciler) readRequested(ctx context.Context, writer Writer, head contracts.CIHead, created time.Time, c *counts, answered func(headAnswer)) requestedRead {
	canonical := r.Renames.Canonical(head.Owner + "/" + head.Repo)
	owner, name, err := refs.SplitGitHubRepo(canonical)
	if err != nil {
		owner, name = head.Owner, head.Repo
	}
	token, statuses, err := r.GitHub.RepositoryTokenWithStatuses(ctx, owner, name)
	if at := r.stopAt(err, githubapp.AppScope); at != nil {
		return requestedRead{stopped: true, goOn: at.scope != githubapp.AppScope}
	}
	if err != nil {
		return requestedRead{what: "no token for the repository", err: err}
	}
	scope := r.GitHub.TokenScope(token)
	if at := r.limited(ctx, scopes(scope)...); at != nil {
		return requestedRead{stopped: true, goOn: at.scope != githubapp.AppScope}
	}
	read := pullHead{token: token, scope: scope, owner: owner, repo: name, number: head.Number, sha: head.SHA, statuses: statuses}
	// The count is the caller's own: the pass's pace and its line are no part of it, and an
	// unpaced count leaves no gap between requests (pace).
	answer, err := r.readWhole(ctx, read, c)
	if err != nil {
		if at := r.stopAt(err, scope); at != nil {
			return requestedRead{stopped: true, goOn: at.scope != githubapp.AppScope}
		}
		if ctx.Err() != nil {
			return requestedRead{stopped: true}
		}
		return requestedRead{what: "GitHub's answer for the head was not read whole", err: err}
	}
	pull := read
	pull.owner, pull.repo = head.Owner, head.Repo
	// The answer of a verify request is two writes in this order, never one: what GitHub answered
	// (record, the runs in one compare-and-swap), and then V0 as the record's verified_rev
	// (MarkVerified), written only once the first landed whole. Two ordered writes are as safe as
	// one: the listener judges readiness on the merged record, the observations of a complete read
	// are durable before the stamp, any write between or after only adds observations (which
	// re-arm the record and take the claim's snapshot away when they change it), and a new
	// settlement episode writes a new request, which V0 is below. One compare-and-swap conditioned
	// on the record's revision before the GitHub read would lose to every write of a waiting head,
	// its own claim's refresh included, and a busy head could wait for ever.
	landed := false
	write := func() {
		if _, landed = r.record(ctx, writer, pull, answer); landed && answered != nil {
			answered(answer)
		}
	}
	number, err := strconv.Atoi(head.Number)
	if r.Pool == nil || err != nil {
		write()
	} else {
		var standing headStanding
		wrote, err := r.writeUnderHeadLock(ctx, canonical, number, head.SHA, func(tx pgx.Tx) (bool, error) {
			var err error
			standing, err = r.openHead(ctx, tx, head, created)
			return standing.current, err
		}, write)
		if err != nil {
			if ctx.Err() != nil {
				return requestedRead{stopped: true}
			}
			return requestedRead{what: "the pull request's head was not locked for the write", err: err}
		}
		if !wrote {
			return requestedRead{moved: true, former: standing.former}
		}
	}
	if !landed {
		return requestedRead{what: "a write of what GitHub answered did not land", err: errWriteNotLanded}
	}
	return requestedRead{}
}

// failure records one failed answer of a request at now in failures, keyed by key, and answers it
// with whether the request is given up (permanentVerifyFailure) and how long the next read waits.
func failure(failures *map[string]verifyFailure, key string, failed verifyFailure, episode, revision uint64, now time.Time, err error) (verifyFailure, time.Duration) {
	failed.episode, failed.revision, failed.at = episode, revision, now
	failed.failures++
	var retry time.Duration
	if permanentVerifyFailure(err) {
		failed.gaveUp = true
	} else {
		retry = verifyRetryAfter(failed.failures)
		failed.retryAt = now.Add(retry)
	}
	remember(failures, key, failed)
	return failed, retry
}

// verify answers one verify request (Verify), and reports whether the pass goes on to the next:
// false when a limit on the App's budget stopped it, or the pass ended.
func (r *Reconciler) verify(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) bool {
	head, key := request.Head, verifyHeadKey(request.Head)
	now := r.clock()
	failed, held := r.verifyFailed[key]
	if held && failed.episode != request.Episode {
		// A new settlement episode of the head is asked afresh, whatever the last one met.
		held, failed = false, verifyFailure{}
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	if held && failed.gaveUp {
		// An episode given up whose mark did not land is marked before its request goes.
		if failed.unmarked {
			if !r.markGivenUp(ctx, request, fields) {
				return true
			}
			failed.unmarked = false
			remember(&r.verifyFailed, key, failed)
		}
		r.doneVerifying(ctx, writer, request)
		return true
	}
	if held && now.Before(failed.retryAt) && (failed.failures > 0 || failed.revision == request.Revision) {
		// A failed head waits out its backoff, whichever request of the episode asks; a head whose
		// answer was held (runningSuite) is read at once when its request is written again.
		return true
	}
	standing, err := r.openHead(ctx, r.Pool, head, time.Time{})
	if err != nil {
		r.Logger.Warn("ci verify did not read whether a held head is still its pull request's; it answers the request at its next pass", append(fields, "error", err)...)
		return true
	}
	if standing.former {
		r.verifyFormer(ctx, writer, request, fields)
		return true
	}
	if !standing.current {
		// The pull request closed or merged: nothing of its head would be written (readRequested),
		// so the request is deleted with no read.
		r.doneVerifying(ctx, writer, request)
		return true
	}
	fail := func(what string, err error) {
		failed, retry := failure(&r.verifyFailed, key, failed, request.Episode, request.Revision, now, err)
		if failed.gaveUp {
			r.Logger.Error("ci verify gave up an episode: no later read of the head mends its failure",
				append(fields, "reason", what, "failures", failed.failures, "error", err)...)
			if !r.markGivenUp(ctx, request, fields) {
				failed.unmarked = true
				remember(&r.verifyFailed, key, failed)
				return
			}
			r.doneVerifying(ctx, writer, request)
			return
		}
		r.Logger.Warn("ci verify did not answer a verify request: "+what,
			append(fields, "failures", failed.failures, "retry_in", retry.String(), "error", err)...)
	}
	var c counts
	// The answer is written under the same lock as what GitHub answered (readRequested), once
	// GitHub runs no suite of the head with runs in it.
	var suite string
	var unanswered error
	read := r.readRequested(ctx, writer, head, time.Time{}, &c, func(answer headAnswer) {
		if suite = runningSuite(answer.suites); suite != "" {
			return
		}
		_, unanswered = writer.MarkVerified(ctx, head, request.Revision, request.Stream)
	})
	if read.stopped {
		return read.goOn
	}
	if read.err != nil {
		fail(read.what, read.err)
		return true
	}
	if read.moved {
		// The head became a former head of its pull request, or the pull request closed, while
		// GitHub answered: nothing was written, so no false answer is.
		if read.former {
			r.verifyFormer(ctx, writer, request, fields)
			return true
		}
		r.doneVerifying(ctx, writer, request)
		return true
	}
	if suite != "" {
		// GitHub is still filling the head: a suite with runs in it has not completed, as an
		// Actions workflow between one job's end and its dependants' runs, which GitHub creates a
		// moment later. The runs read are written, and no answer is, so the head is not announced
		// on runs GitHub is about to add to. This is no failure of the read; the head is read
		// again after verifyRetry, or at once when its request is written again.
		failed.episode, failed.revision, failed.at = request.Episode, request.Revision, now
		failed.failures = 0
		failed.retryAt = now.Add(verifyRetry)
		remember(&r.verifyFailed, key, failed)
		r.Logger.Info("ci verify held its answer: GitHub still runs a check suite of the head", append(fields, "suite", suite)...)
		return true
	}
	if unanswered != nil {
		fail("the answer was not written", unanswered)
		return true
	}
	delete(r.verifyFailed, key)
	r.doneVerifying(ctx, writer, request)
	return true
}

// verifyFormer answers a verify request of a former head of an open pull request, which no read
// of GitHub reaches (R8): it marks the issues that hold the pull request (markPullRequest), so the
// check states settler publishes what the record holds at that head, and only once the mark is
// made deletes the request. A mark that fails is logged, and the request stays for the next pass.
func (r *Reconciler) verifyFormer(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, fields []any) {
	head := request.Head
	number, err := strconv.Atoi(head.Number)
	if err == nil {
		if err := r.markPullRequest(ctx, r.Pool, head.Owner+"/"+head.Repo, number, ""); err != nil {
			r.Logger.Warn("ci verify did not mark the issues that hold a pull request of a former head; it marks them at its next pass", append(fields, "error", err)...)
			return
		}
	}
	r.doneVerifying(ctx, writer, request)
}

// markGivenUp marks the issues that hold the pull request of a verify request given up
// (markPullRequest), where the row that wins across the names of its repository still holds the
// request's head as its open pull request's, so the check states settler publishes the state the
// record holds, which the listener will not settle: a rerun's terminal failure that replaced a
// success is published even where GitHub refuses the read. It reports whether the mark, or the
// finding that none is owed, is made; a mark that fails is logged.
func (r *Reconciler) markGivenUp(ctx context.Context, request contracts.CIVerifyRequest, fields []any) bool {
	head := request.Head
	number, err := strconv.Atoi(head.Number)
	if err != nil {
		return true
	}
	if err := r.markPullRequest(ctx, r.Pool, head.Owner+"/"+head.Repo, number, head.SHA); err != nil {
		r.Logger.Warn("ci verify did not mark the issues that hold a pull request whose verification it gave up; it marks them at its next pass", append(fields, "error", err)...)
		return false
	}
	return true
}

// read answers one read request (Verify), and reports whether the pass goes on to the next: false
// when a limit on the App's budget stopped it, or the pass ended.
//
// Its calls to GitHub count under the CI reconcile's caller kind (githubreads.CIReconcile), the
// kind the pass's own calls count under: a read request stands in for the read of a held head the
// open pull request listing made, so the rate reading's ci_reconcile count is what both cost. The
// verify loop's answers to verify requests are left untagged and count as githubrate.Other, as
// they did before read requests.
func (r *Reconciler) read(ctx context.Context, writer Writer, request contracts.CIReadRequest) bool {
	ctx = githubrate.WithCaller(ctx, string(githubreads.CIReconcile))
	head, key := request.Head, verifyHeadKey(request.Head)
	now := r.clock()
	failed, held := r.readFailed[key]
	if held && failed.gaveUp {
		r.doneReading(ctx, writer, request)
		return true
	}
	if held && now.Before(failed.retryAt) {
		return true
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	standing, err := r.openHead(ctx, r.Pool, head, request.Created)
	if err != nil {
		r.Logger.Warn("ci verify did not read whether a held head is still open; it reads the head at its next pass", append(fields, "error", err)...)
		return true
	}
	if !standing.current {
		// The pull request closed or merged, moved on to a head the row learned after the
		// listener asked, or replaced this head with a push: no settlement of this head is waited
		// on, and a read would buy nothing.
		r.doneReading(ctx, writer, request)
		return true
	}
	var c counts
	read := r.readRequested(ctx, writer, head, request.Created, &c, nil)
	r.readRequestCalls.Add(int64(c.restRequests))
	if read.stopped {
		return read.goOn
	}
	if read.err != nil {
		failed, retry := failure(&r.readFailed, key, failed, 0, request.Revision, now, read.err)
		if failed.gaveUp {
			r.Logger.Error("ci verify gave up a read request: no later read of the head mends its failure",
				append(fields, "reason", read.what, "failures", failed.failures, "error", read.err)...)
			r.doneReading(ctx, writer, request)
			return true
		}
		r.Logger.Warn("ci verify did not answer a read request: "+read.what,
			append(fields, "failures", failed.failures, "retry_in", retry.String(), "error", read.err)...)
		return true
	}
	delete(r.readFailed, key)
	r.readRequestsRead.Add(1)
	r.doneReading(ctx, writer, request)
	if read.moved {
		r.Logger.Info("ci verify wrote nothing of a held head it read: its pull request moved on while GitHub answered",
			append(fields, "requests", c.restRequests)...)
		return true
	}
	// Its requests are on this line too: a process that answers read requests and runs no pass
	// writes no pass line to count them on.
	r.Logger.Info("ci verify read a held head from GitHub", append(fields, "requests", c.restRequests)...)
	return true
}

// headStanding is what Dispatch's rows say of a head a read or verify request names (openHead):
// whether it may still be the head of an open pull request (current), and whether it is a former
// head of the open pull request instead (former), which no read of GitHub reaches.
type headStanding struct {
	current bool
	former  bool
}

// openHead reads what Dispatch's rows say of a request's head, through q, the pool or the
// transaction that holds the lock of the pull request's head: the row that wins across every name
// of the request's repository (authoritativeHead) decides, read before anything of it is tested,
// so neither the case of the request's name, nor a row under an old name, nor a stale old-name row
// beside the canonical one answers for the pull request. The head is not current where that row
// says the pull request closed or merged, where the head is a former head of it that it does not
// hold now, and where the row holds another head that it learned after the listener wrote the
// request (event_at after created, the request's own time; a verify request carries none): the
// pull request moved on. It is current where the row holds this head, where it holds another head
// it learned before the request and does not name this one a former head -- the row may be the
// older, as when the `synchronize` delivery of this head was lost, so the head is read -- and
// where Dispatch holds no row of it, a pull request no event of has reached Dispatch. A Reconciler
// with no Pool, a test's, reads every head.
func (r *Reconciler) openHead(ctx context.Context, q rowQuerier, head contracts.CIHead, created time.Time) (headStanding, error) {
	if r.Pool == nil {
		return headStanding{current: true}, nil
	}
	number, err := strconv.Atoi(head.Number)
	if err != nil {
		return headStanding{current: true}, nil
	}
	row, found, err := authoritativeHead(ctx, q, repoSpellingsLower(r.Renames, head.Owner+"/"+head.Repo), number, head.SHA)
	if err != nil {
		return headStanding{}, err
	}
	switch {
	case !found:
		return headStanding{current: true}, nil
	case row.state != "open":
		return headStanding{}, nil
	case row.sha == head.SHA:
		return headStanding{current: true}, nil
	case row.former:
		return headStanding{former: true}, nil
	}
	newer := row.eventAt != nil && !created.IsZero() && row.eventAt.After(created)
	return headStanding{current: !newer}, nil
}

// doneVerifying deletes request where the key still holds it at its revision.
func (r *Reconciler) doneVerifying(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) {
	head := request.Head
	if err := writer.DoneVerifying(ctx, head, request.Revision); err != nil {
		r.Logger.Warn("ci verify did not delete a verify request",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision, "error", err)
	}
}

// doneReading deletes request where the key still holds it at its revision.
func (r *Reconciler) doneReading(ctx context.Context, writer Writer, request contracts.CIReadRequest) {
	head := request.Head
	if err := writer.DoneReading(ctx, head, request.Revision); err != nil {
		r.Logger.Warn("ci verify did not delete a read request",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision, "error", err)
	}
}

// verifyRetryAfter is how long the verify loop leaves a head after the failures-th failed answer in
// a row of one episode: verifyRetry, doubled at each failure after the first, up to verifyRetryMax
// (verifyBackoff).
func verifyRetryAfter(failures int) time.Duration {
	return verifyBackoff.Ceiling(failures)
}

// permanentVerifyFailure reports whether err is a failure every later read of the head would
// meet again: the App is not installed on the repository (deleted, or left by the App, after its
// webhooks), GitHub answers a read of the repository or the commit 404, or 403 with no rate limit
// behind it (githubapp.ErrRepositoryUnreadable, which githubapp.CheckRepositoryResponse makes of
// both, so no *githubapp.StatusError carries them), or 410, a page past githubapp's response
// limit, a listing that does not end within maxPages, or the bound's refusal of the answer's own
// write (bus.ErrTooLarge from MarkVerified, where the stamp alone would take the record past its
// bound, and the store writes it marked Overflowed). A write of what GitHub answered past the
// record's bound never reaches here: record takes it as written (refused), the store writes the
// record marked Overflowed, and what ends that episode is the listener letting its claim go on an
// Overflowed record (cistore's checkVerify).
func permanentVerifyFailure(err error) bool {
	var tooLarge *githubapp.ResponseTooLargeError
	var status *githubapp.StatusError
	switch {
	case errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrRepositoryUnreadable), errors.Is(err, errTooManyPages), errors.Is(err, bus.ErrTooLarge), errors.As(err, &tooLarge):
		return true
	case errors.As(err, &status):
		return status.Status == http.StatusNotFound || status.Status == http.StatusGone
	}
	return false
}

// runningSuite names a check suite that has not completed and has runs in it
// (latest_check_runs_count above zero), and answers "" when there is none. A suite another App
// leaves queued with no run of its own holds nothing, as it holds nothing in the record.
func runningSuite(suites []object) string {
	for _, raw := range suites {
		if status, _ := raw["status"].(string); status == "" || status == "completed" {
			continue
		}
		if count, ok := jsonCount(raw["latest_check_runs_count"]); ok && count > 0 {
			return fmt.Sprint(raw["id"])
		}
	}
	return ""
}

// jsonCount is a JSON number as a decoded object carries it.
func jsonCount(value any) (float64, bool) {
	switch n := value.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}
