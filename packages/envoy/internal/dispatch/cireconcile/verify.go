//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
package cireconcile

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const (
	// VerifyInterval is the default interval at which the verify loop lists the CI store's
	// verify requests: a head a listener holds with ENVOY_CI_VERIFY on waits about this long,
	// and the head's GitHub read, before its settlement is published. A zero VerifyEvery uses
	// this default; a nonzero value replaces it (Reconciler.VerifyEvery).
	VerifyInterval = 5 * time.Second

	verifyPassTimeout = 30 * time.Second

	verifyRequestTimeout = 25 * time.Second

	// ReadRequestInterval is how often at most the verify loop lists the listener's read requests
	// (cistore.Writer.ReadRequests). A listing makes a watch of the read keys of its own, and the
	// server serves a new watch by walking the CI stream from its oldest read message, which an
	// answered request leaves as a delete marker for the bucket's seven days; the verify requests
	// are listed from one watch kept for the process's life (cistore.VerifyWatch) for that reason.
	// With a zero VerifyEvery a listing a minute costs one walk a minute in each process, and a
	// head waits at most a minute more for its read: a run whose end may be lost has then been
	// quiet for ten minutes already, and a head whose failed jobs alone ran again settles about a
	// minute later than one whose jobs all ran again.
	ReadRequestInterval = time.Minute

	// VerifyLease names the lease a verify pass answers its requests under, apart from Lease, so a
	// reconcile pass that takes minutes never holds a verify back. Two processes answering one
	// request would both be safe -- every write is a compare-and-swap of what GitHub holds, and an
	// answer only raises VerifiedRev -- but each would read the head from GitHub. A pass that lists
	// no request takes no lease at all (Verify).
	VerifyLease = "ci-verify"

	verifyRetry = time.Minute

	verifyRetryMax = 8 * time.Minute

	verifyCurrentnessInterval = 30 * time.Minute

	verifyForget = time.Hour

	// VerifyCaller is the caller kind of every call to GitHub the verify loop makes to answer its
	// requests (githubrate.WithCaller), the verify requests' and the read requests' alike, which
	// answer tags: the rate reading and the GitHub series on /metrics count them apart from the
	// reconcile pass's own (githubreads.CIReconcile).
	VerifyCaller      = "ci_verify"
	actionsSuiteQuiet = 2 * time.Minute

	githubActionsSlug = "github-actions"
)

var verifyBackoff = retry.Backoff{Base: verifyRetry, Cap: verifyRetryMax}

type verifyFailure struct {
	episode          uint64
	revision         uint64
	failures         int
	retryAt          time.Time
	gaveUp           bool
	unmarked         bool
	at               time.Time
	suiteRuns        map[string][]string
	limitUntil       time.Time
	deferredUntil    time.Time
	deferredRevision uint64
	deferredStream   int64
}

type verifyCurrentnessKey struct {
	head     contracts.CIHead
	revision uint64
	episode  uint64
	stream   int64
}

type verifyCurrentness struct {
	readAt  time.Time
	retired bool
}

func currentnessKey(request contracts.CIVerifyRequest) verifyCurrentnessKey {
	return verifyCurrentnessKey{head: request.Head, revision: request.Revision, episode: request.Episode, stream: request.Stream}
}

var errWriteNotLanded = errors.New("the CI store did not take a write of what GitHub answered")

var errVerifyRequestTimeout = errors.New("the request reached its own deadline")

func (r *Reconciler) every(def time.Duration) time.Duration { return cmp.Or(r.VerifyEvery, def) }

// Verify is one pass of the verify loop (duty.WokenLoop.Pass), and answers when the next is due.
// It lists the verify requests the CI store holds, each at the revision it holds it (V0), and the
// read requests, with no lease: a pass that lists none takes no lease connection, logs nothing and
// is done, which is what nearly every pass is. A pass that lists some takes VerifyLease
// (VerifyLeases; a Reconciler with none, a test's, answers what it listed with no lease), lists
// the verify requests again under it, and the read requests again where it listed some, and
// answers that listing, the verify requests first, since a listener holds a settlement on each:
// another process's pass may have answered and deleted a request between the first listing and
// the lease, and an answer of it again would read its head from GitHub a second time or find its
// episode already ended. The watch follows the bucket a moment behind its writes, so a request
// deleted just before the lease may still be listed. A second handling of it writes no second
// stop or answer and deletes no newer request, since those writes are guarded, but it may read
// the head from GitHub again or, for a former head, mark the pull request's issues again; a
// retirement whose stop finds its episode ended logs that apart (verifyFormer, retireObsolete).
//
// The verify requests are answered in two groups, each oldest first (answerVerify): first every
// request of a head that is the current head of an open pull request by Dispatch's own row of it,
// then every request of a head that row says merged, closed or moved on to another head commit
// (closedHeads). A listener that restarts asks about every head of every record it holds.
// Answering current open heads first keeps those settlements ahead of heads no one waits on.
// A head Dispatch holds no row of, or whose row it cannot read, counts as open.
// Every request of either group is still answered with a whole GitHub read, as below:
// a listener holds a settlement on each. A request written while the pass answers the second
// group is listed before the next read of that group, and answered first where its head is open.
// The listings under the lease each wait at most cistore.RecordWait, before the pass deadline
// starts. The pass starts no new request after verifyPassTimeout. An admitted request may
// finish within verifyRequestTimeout, then the holder releases the lease. Only a
// request that exhausts its own budget backs off. After the pass deadline, the
// holder waits one VerifyInterval after release so another process can take the lease.
//
// A verify request: the answer reads the head from GitHub whole -- every page of its check runs
// and its check suites, and of its commit statuses where the token holds Commit statuses
// (readWhole) -- writes what it read by the record's own rules (record), and then
// writes V0 as the record's VerifiedRev (cistore.Writer.MarkVerified). V0 is read before the GitHub
// read and is never read again after it, whatever the request's key holds by then, so an answer
// reaches only requests written before the read began. A read that fails, a listing that does not
// end within maxPages, and a write that does not land leave VerifiedRev as it was: only a complete
// answer counts, an empty one included. A status listing GitHub refuses costs the answer the
// head's statuses alone. A head with another App's check suite that has not completed and has
// runs in it is written but not answered; a GitHub Actions suite that has not completed holds the
// answer only while one of its runs on the head has not, for actionsSuiteQuiet after its newest
// change (the latest of its updated_at and its runs' completed_at) or while one of those times
// is missing, and while a read finds a run in it that the read before did not
// (judgeSuites). A held answer writes the request's revision as the record's hold
// (cistore.Writer.MarkHeld), which the waiting listener reads to log no ERROR of a head GitHub
// still runs. Only where a suite holds the answer, a fresh read of its own pull request may
// prove the episode obsolete and stop it without answering (retireObsolete). An answered request,
// or one whose retirement stopped or found the episode ended, is deleted only where the key still
// holds it at V0 (cistore.Writer.DoneVerifying), so a newer request written meanwhile stays for
// the next pass. A successful answer marks no issue: the listener's settlement of the head does.
//
// A read request (cistore's read requests): the listener holds the head on a run or a suite that
// has not finished, quiet long enough that the webhook of its end may be lost, or on a suite whose
// re-run ended short of the runs GitHub counts in it. Where Dispatch's own
// row of the pull request says it closed, merged or moved on to another head commit, nothing waits
// on the head, and the request is deleted with no GitHub read (openHead). Otherwise the answer
// reads the head whole and writes what it read, as a verify answer does, and deletes the request
// where the key still holds it at the revision listed (cistore.Writer.DoneReading). A run GitHub
// has finished then reaches the record and the head settles; one GitHub still runs leaves the
// record as it was, and the listener asks again later.
//
// For a suite short in a later attempt (cistore.HeadRecord.ShortReruns) the answer also lists the
// jobs of its workflow run's latest attempt, once, and writes onto each check run it read the
// attempt GitHub gives the job of the same id. A re-run that keeps jobs of the attempt before is
// short so: GitHub gives each job it keeps a new id in the new attempt and sends no webhook of it,
// and the check run says nothing of its attempt. An attempt that starts between the two lists has
// other ids, so it places none of the runs read, and the head stays held. A job list GitHub
// refuses for good (a 403 that is no rate limit, a 404) is logged and leaves the runs unplaced:
// what was read is written, and the listener asks again on its own waits. Given up as a failed
// read, it would delete every read request of the head unread for verifyForget. Any other failure
// of the list has the head read again after the backoff, and is passed over in the same way once
// the request has failed rerunJobsTries times in a row, so a list that keeps failing is read only
// as long as the listener asks. A verify request passes it over at once: the settlement it holds
// back waits on no job's attempt. A rate limit is never passed over.
//
// Neither request of a former head of an open pull request, a head a `synchronize` push replaced
// (pull_request_former_heads), is read from GitHub: a read request is deleted unread, and a verify
// request's episode is ended with no answer, and the issues that hold the pull request are marked
// once, so the check states settler publishes what the record holds at that head (verifyFormer).
// The episode ends as the listener's protocol has Dispatch end one it will not answer: a guarded
// stop on the record (cistore.Writer.RetireVerify), and the request is deleted only once that stop
// commits or the episode is found ended, so the waiting listener drops its claim with no give-up
// ERROR. Every other verify request is read and answered, a head whose row says its pull request
// closed, merged or moved on included: the row can lag GitHub, the listener holds the head's claim
// until Dispatch answers, and only a fresh read of the request's own pull request may stop such an
// episode (retireObsolete). Dispatch's rows are read under every case spelling of the request's
// repository, and the row that wins across them decides (authoritativeHead).
//
// The rows decide only whether what GitHub answered, and the answer, are written. Both writes are
// made under the lock of the pull request's head (writeUnderHeadLock), and only where the head's
// classification by the rows read again under that lock is the one read before the GitHub read.
// The classification is headStanding's two booleans, current and former, not the row, so a close
// and a reopen at the same head between the two reads change nothing. A head that became a former
// head meanwhile is handled as one; any other change writes nothing and leaves the request for the
// next pass. Where the rows were read before the GitHub read, a read under the lock that fails
// writes nothing, and the request is read again after the failure's backoff, as the pass's own
// check fails closed (stillCurrent). Where they could not be read before it, the writes are refused
// only where the rows under the lock call the head former, and made under the lock where those
// cannot be read either, as a process with no rows makes them.
//
// The GitHub calls of a read request count under the verify loop's caller kind, ci_verify, as its
// answers to verify requests do, apart from the pass's own ci_reconcile, in the rate reading
// (githubrate) and the GitHub series on /metrics. Each answer logs them on its own INFO line, with
// requests: "ci verify read a held head from GitHub", or, where the pull request moved on while
// GitHub answered, "ci verify wrote nothing of a held head it read".
//
// A limit in force on the App's budget ends the pass with the requests it has not reached left in
// place; a limit on one installation's budget costs that installation's heads alone. With a
// zero VerifyEvery, a head the loop cannot answer is read again after verifyRetryAfter, a wait
// that doubles at each failed answer up to verifyRetryMax. A nonzero VerifyEvery, which only a
// test sets (the server's DISPATCH_TEST_LEASE_INTERVAL), replaces each wait with that fixed
// duration; it also replaces VerifyInterval, ReadRequestInterval and the verifyRetry wait after
// a held answer. A new settlement episode of the head is read at once. The loop gives a request
// up only for a failure no later read mends (permanentVerifyFailure), at once: it logs one ERROR
// naming the head and why, deletes the request at the revision it read, and deletes every later
// request of that episode, or every later read request of the head within verifyForget, unread.
// A verify request given up first marks the issues that hold the head's pull request where it is
// still its open pull request's head, so the settler publishes the state the record holds rather
// than one the listener has not settled; a mark that fails leaves the request for the next pass.
//
// Verify touches nothing a reconcile pass takes up: it reads GitHub with the Reconciler's
// collaborators alone, so it runs beside a pass. Only its records of failed requests and
// currentness reads are kept between its passes, and one Verify runs at a time.
func (r *Reconciler) Verify(ctx context.Context) time.Time {
	interval, readInterval := r.every(VerifyInterval), r.every(ReadRequestInterval)
	next := time.Now().Add(interval)
	writer, err := r.Open()
	if err != nil {
		return next
	}
	requests, listed := r.listVerifyRequests(ctx, writer)
	if !listed {
		return next
	}
	var reads []contracts.CIReadRequest
	if now := r.clock(); r.readsListedAt.IsZero() || now.Sub(r.readsListedAt) >= readInterval {
		r.readsListedAt = now
		reads = r.listReadRequests(ctx, writer)
	}
	r.forgetVerifyFailures()
	r.forgetVerifyCurrentness(requests)
	if len(requests) == 0 && len(reads) == 0 {
		return next
	}
	clock := r.deadlineClock()
	var began time.Time
	var timedOut bool
	answer := func(ctx context.Context, requests []contracts.CIVerifyRequest, reads []contracts.CIReadRequest) {
		began = clock.Now()
		pass, cancel := clock.WithTimeout(ctx, verifyPassTimeout)
		defer cancel()
		r.answer(ctx, pass, writer, requests, reads)
		timedOut = errors.Is(pass.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	}
	if r.VerifyLeases == nil {
		answer(ctx, requests, reads)
	} else {
		duty.Exclusive(ctx, nil, r.VerifyLeases, VerifyLease, time.Time{}, 0, func(ctx context.Context) {
			leased, _ := r.listVerifyRequests(ctx, writer)
			var leasedReads []contracts.CIReadRequest
			if len(reads) > 0 {
				leasedReads = r.listReadRequests(ctx, writer)
			}
			if len(leased) > 0 || len(leasedReads) > 0 {
				answer(ctx, leased, leasedReads)
			}
		})
	}
	if timedOut {
		r.Logger.Warn("ci verify reached its pass deadline; unfinished requests stay queued",
			"timeout", verifyPassTimeout, "request_timeout", verifyRequestTimeout, "elapsed", clock.Now().Sub(began))
		return time.Now().Add(interval)
	}
	return next
}

func (r *Reconciler) listVerifyRequests(ctx context.Context, writer Writer) ([]contracts.CIVerifyRequest, bool) {
	requests, err := writer.VerifyRequests(ctx)
	if err != nil {
		r.Logger.Warn("ci verify did not list the verify requests", "error", err)
		return nil, false
	}
	return requests, true
}

func (r *Reconciler) listReadRequests(ctx context.Context, writer Writer) []contracts.CIReadRequest {
	reads, err := writer.ReadRequests(ctx)
	if err != nil {
		r.Logger.Warn("ci verify did not list the read requests", "error", err)
		return nil
	}
	return reads
}

func (r *Reconciler) forgetVerifyFailures() {
	now := r.clock()
	cutoff := now.Add(-verifyForget)
	for _, failures := range []map[string]verifyFailure{r.verifyFailed, r.readFailed} {
		for key, failed := range failures {
			if failed.at.Before(cutoff) && !now.Before(failed.limitUntil) {
				delete(failures, key)
			}
		}
	}
}

func (r *Reconciler) forgetVerifyCurrentness(requests []contracts.CIVerifyRequest) {
	if len(r.verifyCurrentness) == 0 {
		return
	}
	held := make(map[verifyCurrentnessKey]struct{}, len(requests))
	for _, request := range requests {
		held[currentnessKey(request)] = struct{}{}
	}
	for key := range r.verifyCurrentness {
		if _, ok := held[key]; !ok {
			delete(r.verifyCurrentness, key)
		}
	}
}

func (r *Reconciler) answer(ctx, pass context.Context, writer Writer, requests []contracts.CIVerifyRequest, reads []contracts.CIReadRequest) {
	ctx = githubrate.WithCaller(ctx, VerifyCaller)
	goOn := func() bool {
		return pass.Err() == nil && r.limited(pass, githubapp.AppScope) == nil && pass.Err() == nil
	}
	if !r.answerVerify(ctx, pass, writer, requests, goOn) {
		return
	}
	for _, request := range reads {
		if !goOn() {
			return
		}
		requestCtx, cancel := r.deadlineClock().WithTimeoutCause(ctx, verifyRequestTimeout, errVerifyRequestTimeout)
		more := r.read(requestCtx, writer, request)
		cancel()
		if !more {
			return
		}
	}
}

type verifyTaken struct {
	head     contracts.CIHead
	revision uint64
}

func (r *Reconciler) answerVerify(ctx, pass context.Context, writer Writer, requests []contracts.CIVerifyRequest, goOn func() bool) bool {
	taken := make(map[verifyTaken]struct{}, len(requests))
	for _, request := range requests {
		taken[verifyTaken{head: request.Head, revision: request.Revision}] = struct{}{}
	}
	open, rest := r.verifyGroups(pass, requests)
	listAgain, readSinceListed := true, false
	for len(open) > 0 || len(rest) > 0 {
		var request contracts.CIVerifyRequest
		if len(open) > 0 {
			request, open = open[0], open[1:]
		} else {
			if listAgain && readSinceListed && pass.Err() == nil {
				readSinceListed = false
				written, err := r.openWritten(pass, writer, taken)
				if err != nil {
					listAgain = false
					r.Logger.Warn("ci verify did not list the verify requests again; it answers the rest of those it holds with no new listing", "error", err)
				}
				if len(written) > 0 {
					open = written
					continue
				}
			}
			request, rest = rest[0], rest[1:]
		}
		if !goOn() {
			return false
		}
		requestCtx, cancel := r.deadlineClock().WithTimeoutCause(ctx, verifyRequestTimeout, errVerifyRequestTimeout)
		goesOn, read := r.verify(requestCtx, writer, request)
		cancel()
		if !goesOn {
			return false
		}
		readSinceListed = readSinceListed || read
	}
	return true
}

func (r *Reconciler) openWritten(ctx context.Context, writer Writer, taken map[verifyTaken]struct{}) ([]contracts.CIVerifyRequest, error) {
	listed, err := writer.VerifyRequests(ctx)
	if err != nil {
		return nil, err
	}
	written := listed[:0]
	for _, request := range listed {
		key := verifyTaken{head: request.Head, revision: request.Revision}
		if _, ok := taken[key]; ok {
			continue
		}
		taken[key] = struct{}{}
		written = append(written, request)
	}
	if len(written) == 0 {
		return nil, nil
	}
	open, _ := r.verifyGroups(ctx, written)
	return open, nil
}

func (r *Reconciler) verifyGroups(ctx context.Context, requests []contracts.CIVerifyRequest) (open, rest []contracts.CIVerifyRequest) {
	closed, err := r.closedHeads(ctx, requests)
	if err != nil {
		r.Logger.Warn("ci verify did not read which requested heads are still open; it answers these requests as of open heads",
			"requests", len(requests), "error", err)
		return requests, nil
	}
	if closed == nil {
		return requests, nil
	}
	for i, request := range requests {
		if closed[i] {
			rest = append(rest, request)
		} else {
			open = append(open, request)
		}
	}
	return open, rest
}

func (r *Reconciler) closedHeads(ctx context.Context, requests []contracts.CIVerifyRequest) ([]bool, error) {
	if r.Pool == nil {
		return nil, nil
	}
	at := make([]int, 0, len(requests))
	repos := make([]string, 0, len(requests))
	numbers := make([]int64, 0, len(requests))
	shas := make([]string, 0, len(requests))
	for i, request := range requests {
		head := request.Head
		number, err := strconv.ParseInt(head.Number, 10, 64)
		if err != nil {
			continue
		}
		at = append(at, i)
		repos = append(repos, head.Owner+"/"+head.Repo)
		numbers = append(numbers, number)
		shas = append(shas, head.SHA)
	}
	if len(at) == 0 {
		return nil, nil
	}
	rows, err := r.Pool.Query(ctx, `
		select asked.position from unnest($1::text[], $2::bigint[], $3::text[]) with ordinality as asked (repo, number, sha, position)
		join pull_request_heads h on lower(h.repo) = lower(asked.repo) and h.number = asked.number
		group by asked.position
		having bool_and(h.state <> 'open' or h.head_sha <> asked.sha)
	`, repos, numbers, shas)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	closed := make([]bool, len(requests))
	for rows.Next() {
		var position int64
		if err := rows.Scan(&position); err != nil {
			return nil, err
		}
		closed[at[position-1]] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return closed, nil
}

func verifyHeadKey(head contracts.CIHead) string {
	return pullHead{owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA}.key()
}

type requestedRead struct {
	what     string
	err      error
	stopped  bool
	stop     *stop
	changed  bool
	standing headStanding
	pull     pullHead
}

func (r requestedRead) goOn() bool {
	return r.stop != nil && r.stop.scope != githubapp.AppScope
}

func stoppedAt(at *stop) requestedRead {
	return requestedRead{stopped: true, stop: at}
}

func holdUntil(at *stop) time.Time {
	if at == nil || at.scope == githubapp.AppScope {
		return time.Time{}
	}
	return at.until
}

func (r *Reconciler) readRequested(ctx context.Context, writer Writer, head contracts.CIHead, created time.Time, before *headStanding, lastTry bool, c *counts, answered func(headAnswer)) requestedRead {
	if installation, known := r.GitHub.KnownRepositoryInstallation(head.Owner, head.Repo); known {
		if at := r.limited(ctx, scopes(githubapp.InstallationScope(installation))...); at != nil {
			return stoppedAt(at)
		}
	}
	token, statuses, err := r.GitHub.RepositoryTokenWithStatuses(ctx, head.Owner, head.Repo)
	if at := r.stopAt(err, githubapp.AppScope); at != nil {
		return stoppedAt(at)
	}
	if err != nil {
		return requestedRead{what: "no token for the repository", err: err}
	}
	scope := r.GitHub.TokenScope(token)
	if at := r.limited(ctx, scopes(scope)...); at != nil {
		return stoppedAt(at)
	}
	pull := pullHead{token: token, scope: scope, owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA, statuses: statuses}
	answer, err := r.readWhole(ctx, pull, c)
	if err == nil {
		held, _ := writer.ReadHead(head.Owner, head.Repo, head.Number, head.SHA)
		err = r.readWorkflowRuns(ctx, pull, held, &answer, c)
		if err == nil {
			err = r.readRerunJobs(ctx, pull, held, lastTry, &answer, c)
		}
	}
	if err != nil {
		if at := r.stopAt(err, scope); at != nil {
			return stoppedAt(at)
		}
		if ctx.Err() != nil {
			return requestedRead{stopped: true}
		}
		return requestedRead{what: "GitHub's answer for the head was not read whole", err: err}
	}
	landed := false
	write := func(ctx context.Context) {
		if _, landed = r.record(ctx, writer, pull, answer); landed && answered != nil {
			answered(answer)
		}
	}
	number, err := strconv.Atoi(head.Number)
	if r.Pool == nil || err != nil {
		write(ctx)
	} else {
		var standing headStanding
		wrote, err := r.writeUnderHeadLock(ctx, head.Owner+"/"+head.Repo, number, head.SHA, func(tx pgx.Tx) (bool, error) {
			read, err := r.openHead(ctx, tx, head, created)
			if err != nil {
				if before != nil || ctx.Err() != nil {
					return false, err
				}
				return true, nil
			}
			standing = read
			if before == nil {
				return !standing.former, nil
			}
			return standing == *before, nil
		}, write)
		if err != nil {
			if ctx.Err() != nil {
				return requestedRead{stopped: true}
			}
			return requestedRead{what: "the pull request's head was not read under its lock", err: err}
		}
		if !wrote {
			return requestedRead{changed: true, standing: standing}
		}
	}
	if !landed {
		return requestedRead{what: "a write of what GitHub answered did not land", err: errWriteNotLanded}
	}
	return requestedRead{pull: pull}
}

func failure(failures *map[string]verifyFailure, key string, failed verifyFailure, episode, revision uint64, now time.Time, err error, retryOverride time.Duration) (verifyFailure, time.Duration) {
	failed.episode, failed.revision, failed.at = episode, revision, now
	failed.failures++
	var retry time.Duration
	if permanentVerifyFailure(err) {
		failed.gaveUp = true
	} else {
		retry = retryOverride
		if retryOverride == 0 {
			retry = verifyRetryAfter(failed.failures)
		}
		failed.retryAt = now.Add(retry)
	}
	remember(failures, key, failed)
	return failed, retry
}

func (r *Reconciler) verify(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) (goOn, read bool) {
	if r.verifyCurrentness[currentnessKey(request)].retired {
		r.finishRetirement(ctx, writer, request, retirementFields(request), nil, nil)
		return true, false
	}
	head, key := request.Head, verifyHeadKey(request.Head)
	now := r.clock()
	failed, held := r.verifyFailed[key]
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	if at := r.heldStop(ctx, heldKeyOf(head.Owner+"/"+head.Repo, head.Number, head.SHA)); at != nil {
		r.deferVerify(ctx, writer, request, key, failed, at.until, fields)
		return true, false
	}
	if held && failed.episode != request.Episode {
		held, failed = false, verifyFailure{suiteRuns: failed.suiteRuns}
	}
	if held && failed.gaveUp {
		if failed.unmarked {
			if !r.markGivenUp(ctx, request, fields) {
				return true, false
			}
			failed.unmarked = false
			remember(&r.verifyFailed, key, failed)
		}
		r.doneVerifying(ctx, writer, request)
		return true, false
	}
	if held && now.Before(failed.retryAt) && (failed.failures > 0 || failed.revision == request.Revision) {
		return true, false
	}
	var decided bool
	waitUntil := func(at time.Time) {
		decided = true
		failed.episode, failed.revision, failed.at = request.Episode, request.Revision, now
		failed.failures, failed.retryAt = 0, at
		remember(&r.verifyFailed, key, failed)
	}
	formerHead := func() {
		if r.verifyFormer(ctx, writer, request, fields) {
			waitUntil(now.Add(verifyCurrentnessInterval))
		}
	}
	fail := func(what string, err error) {
		decided = true
		failed, retry := failure(&r.verifyFailed, key, failed, request.Episode, request.Revision, now, err, r.VerifyEvery)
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
	defer func() {
		if context.Cause(ctx) == errVerifyRequestTimeout {
			if !decided && !r.verifyCurrentness[currentnessKey(request)].retired {
				fail("the verify request ran out of time", errVerifyRequestTimeout)
			}
			goOn = true
		}
	}()
	var standing *headStanding
	if read, err := r.openHead(ctx, r.Pool, head, time.Time{}); err == nil {
		if read.former {
			formerHead()
			return true, false
		}
		standing = &read
	} else {
		r.Logger.Warn("ci verify did not read what a held head stands at; it answers the request with no check of the rows before its read", append(fields, "error", err)...)
	}
	var c counts
	var judged suiteJudgement
	var unanswered error
	requested := r.readRequested(ctx, writer, head, time.Time{}, standing, true, &c, func(answer headAnswer) {
		judged = judgeSuites(answer.suites, answer.runs, failed.suiteRuns, now, r.every(verifyRetry))
		failed.suiteRuns = judged.runs
		if judged.held != "" {
			return
		}
		_, unanswered = writer.MarkVerified(ctx, head, request.Revision, request.Stream)
		if unanswered == nil {
			decided = true
			delete(r.verifyFailed, key)
		}
	})
	if ctx.Err() != nil {
		if !decided && judged.runs != nil && context.Cause(ctx) != errVerifyRequestTimeout {
			previous := r.verifyFailed[key]
			previous.suiteRuns, previous.at = judged.runs, r.clock()
			remember(&r.verifyFailed, key, previous)
		}
		return false, true
	}
	if requested.stopped {
		if until := holdUntil(requested.stop); !until.IsZero() {
			failed.limitUntil = until
			waitUntil(until)
			r.noteHeld(heldKeyOf(head.Owner+"/"+head.Repo, head.Number, head.SHA), requested.stop)
			r.deferVerify(ctx, writer, request, key, failed, until, fields)
		}
		return requested.goOn(), true
	}
	if requested.err != nil {
		fail(requested.what, requested.err)
		return true, true
	}
	if requested.changed {
		if requested.standing.former {
			formerHead()
			return true, true
		}
		decided = true
		r.Logger.Info("ci verify wrote nothing of a head it read: its pull request moved on while GitHub answered", fields...)
		return true, true
	}
	if judged.held != "" {
		waitUntil(judged.readAgain)
		r.Logger.Info("ci verify held its answer: GitHub still runs a check suite of the head",
			append(fields, "suite", judged.held, "reason", judged.reason, "retry_in", judged.readAgain.Sub(now).String())...)
		switch marked, err := writer.MarkHeld(ctx, head, request.Revision, request.Stream); {
		case err != nil:
			r.Logger.Warn("ci verify did not write its held answer", append(fields, "error", err)...)
		case !marked:
			r.Logger.Warn("ci verify wrote no hold of its held answer: the bucket holds no record of the head, or a hold of a later request", fields...)
		default:
			failed.deferredUntil = time.Time{}
			remember(&r.verifyFailed, key, failed)
		}
		retired, goesOn, at := r.retireObsolete(ctx, writer, request, requested.pull, &c)
		if retired {
			delete(r.verifyFailed, key)
		} else if until := holdUntil(at); !until.IsZero() {
			failed.limitUntil = until
			if until.After(judged.readAgain) {
				waitUntil(until)
			} else {
				remember(&r.verifyFailed, key, failed)
			}
			r.noteHeld(heldKeyOf(head.Owner+"/"+head.Repo, head.Number, head.SHA), at)
			r.deferVerify(ctx, writer, request, key, failed, until, fields)
		}
		return goesOn, true
	}
	if unanswered != nil {
		fail("the answer was not written", unanswered)
		return true, true
	}
	r.doneVerifying(ctx, writer, request)
	for _, suite := range judged.passed {
		r.Logger.Info("ci verify answered past an open GitHub Actions suite whose runs all completed",
			append(fields, "suite", suite.id, "newest_change", suite.newest.UTC().Format(time.RFC3339))...)
	}
	return true, true
}

func (r *Reconciler) deferVerify(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, key string, failed verifyFailure, until time.Time, fields []any) {
	if failed.deferredRevision == request.Revision && failed.deferredStream == request.Stream && !until.After(failed.deferredUntil) {
		return
	}
	marked, err := writer.MarkDeferred(ctx, request.Head, request.Revision, request.Stream, until)
	if err != nil {
		r.Logger.Warn("ci verify did not write that it defers its answer to a rate limit's end",
			append(fields, "until", until.UTC().Format(time.RFC3339), "error", err)...)
		return
	}
	if !marked {
		r.Logger.Warn("ci verify wrote no deferral of its answer: the bucket holds no record of the head, or a hold of a later request",
			append(fields, "until", until.UTC().Format(time.RFC3339))...)
	}
	failed.deferredUntil, failed.deferredRevision, failed.deferredStream = until, request.Revision, request.Stream
	if until.After(failed.limitUntil) {
		failed.limitUntil = until
	}
	if failed.at.IsZero() {
		failed.at = r.clock()
	}
	remember(&r.verifyFailed, key, failed)
}

func (r *Reconciler) verifyFormer(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, fields []any) (held bool) {
	head := request.Head
	number, err := strconv.Atoi(head.Number)
	if err != nil {
		return false
	}
	outcome, revision, ran, err := r.retireUnderHeadLock(ctx, writer, request, number, func(tx pgx.Tx) (bool, error) {
		standing, err := r.openHead(ctx, tx, head, time.Time{})
		return standing.former, err
	})
	if err != nil {
		r.Logger.Warn("ci verify did not end the episode of a former head; it tries again at its next pass", append(fields, "error", err)...)
		return false
	}
	if !ran {
		return false
	}
	if !retirementStopped(outcome) {
		if err := r.markPullRequest(ctx, r.Pool, head.Owner+"/"+head.Repo, number, ""); err != nil {
			r.Logger.Warn("ci verify did not mark the issues that hold a pull request of a former head; it marks them at its next pass", append(fields, "error", err)...)
			return false
		}
	}
	if !retirementEndsEpisode(outcome) {
		reason := "the request names no claim, or the record's claim is another's or settled"
		if retirementAnswered(outcome) {
			reason = "the record holds an answer of the request already"
		}
		r.Logger.Info("ci verify left the request of a former head with its listener", append(fields, "reason", reason)...)
		return true
	}
	key := currentnessKey(request)
	ended := r.verifyCurrentness[key]
	ended.retired = true
	remember(&r.verifyCurrentness, key, ended)
	if retirementStopped(outcome) {
		r.Logger.Info("ci verify ended the episode of a former head", append(fields, "stop_revision", revision)...)
	} else {
		r.Logger.Info("ci verify found the episode of a former head already ended", fields...)
	}
	r.doneVerifying(ctx, writer, request)
	return false
}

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

type namedPullRead struct {
	readAt time.Time
	number int64
	status int
	state  string
	sha    string
}

func (p namedPullRead) fields() []any {
	return []any{"pull_read_at", p.readAt.UTC(), "pull_status", p.status, "pull_number", p.number,
		"pull_state", p.state, "pull_head_sha", p.sha}
}

func (r *Reconciler) readNamedPull(ctx context.Context, pull pullHead, c *counts) (evidence namedPullRead, at *stop, err error) {
	if err := ctx.Err(); err != nil {
		return evidence, nil, err
	}
	r.pace(ctx, c)
	if err := ctx.Err(); err != nil {
		return evidence, nil, err
	}
	if at := r.limited(ctx, scopes(pull.scope)...); at != nil {
		return evidence, at, nil
	}
	if err := ctx.Err(); err != nil {
		return evidence, nil, err
	}
	path := githubapp.RepoPath(pull.owner, pull.repo) + "/pulls/" + pull.number
	c.restRequests++
	body, status, header, err := r.GitHub.ReadLimited(githubapp.Unconditional(ctx), pull.token, path)
	evidence.readAt, evidence.status = r.clock(), status
	if at := r.stopAt(err, pull.scope); at != nil {
		return evidence, at, nil
	}
	if err != nil {
		return evidence, nil, err
	}
	if err := githubapp.CheckRepositoryResponse(status, header, body, pull.repository(), path); err != nil {
		if _, limited := githubapp.AsRateLimit(err); limited {
			return evidence, nil, fmt.Errorf("the named pull request read was refused with HTTP %d off the API origin, where the request carried no credential", status)
		}
		return evidence, nil, err
	}
	if status != http.StatusOK {
		return evidence, nil, fmt.Errorf("the named pull request read answered HTTP %d, not 200", status)
	}
	var payload struct {
		Number int64  `json:"number"`
		State  string `json:"state"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return evidence, nil, fmt.Errorf("decode the named pull request: %w", githubapp.ShownErr(err))
	}
	evidence.number, evidence.state, evidence.sha = payload.Number, payload.State, payload.Head.SHA
	number, err := strconv.ParseInt(pull.number, 10, 64)
	if err != nil || number <= 0 || payload.Number != number ||
		(payload.State != "open" && payload.State != "closed") || payload.Head.SHA == "" {
		return evidence, nil, errors.New("the named pull request read lacks matching number, state or head.sha")
	}
	return evidence, nil, nil
}

func (r *Reconciler) retireObsolete(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, pull pullHead, c *counts) (retired, goOn bool, at *stop) {
	if ctx.Err() != nil {
		return false, false, nil
	}
	if request.ClaimID == "" {
		return false, true, nil
	}
	key := currentnessKey(request)
	held := r.verifyCurrentness[key]
	if !held.readAt.IsZero() && r.clock().Before(held.readAt.Add(verifyCurrentnessInterval)) {
		return false, true, nil
	}
	head := request.Head
	fields := retirementFields(request)
	number, err := strconv.Atoi(head.Number)
	if err != nil || number <= 0 || r.Pool == nil {
		return false, true, nil
	}
	repo := head.Owner + "/" + head.Repo
	before, found, err := authoritativeHead(ctx, r.Pool, repo, number, head.SHA)
	if err != nil {
		if ctx.Err() == nil {
			r.Logger.Warn("ci verify kept a running-suite hold: its pull request row could not be read", append(fields, "error", err)...)
		}
		return false, ctx.Err() == nil, nil
	}
	if !found {
		return false, true, nil
	}
	evidence, at, err := r.readNamedPull(ctx, pull, c)
	if !evidence.readAt.IsZero() {
		held.readAt = evidence.readAt
		remember(&r.verifyCurrentness, key, held)
	}
	if at != nil {
		return false, at.scope != githubapp.AppScope, at
	}
	if ctx.Err() != nil {
		return false, false, nil
	}
	if err != nil {
		r.Logger.Warn("ci verify kept a running-suite hold: its named pull request read was inconclusive",
			append(append(fields, evidence.fields()...), "error", err)...)
		return false, true, nil
	}
	if evidence.state == "open" && evidence.sha == head.SHA {
		return false, true, nil
	}
	retired, goOn = r.finishRetirement(ctx, writer, request, fields, func(tx pgx.Tx) (bool, error) {
		after, found, err := authoritativeHead(ctx, tx, repo, number, head.SHA)
		return found && after.sameHeadVersion(before), err
	}, func(outcome retirementOutcome, revision uint64) {
		held.retired = true
		remember(&r.verifyCurrentness, key, held)
		if !retirementStopped(outcome) {
			r.Logger.Info("ci verify found an obsolete episode already ended", append(fields, evidence.fields()...)...)
			return
		}
		r.Logger.Info("ci verify retired an obsolete episode",
			append(append(fields, evidence.fields()...), "stop_revision", revision)...)
	})
	return retired, goOn, nil
}

func retirementFields(request contracts.CIVerifyRequest) []any {
	head := request.Head
	return []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA,
		"request", request.Revision, "episode", request.Episode, "stream", request.Stream}
}

func (r *Reconciler) retireUnderHeadLock(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, number int, check func(pgx.Tx) (bool, error)) (outcome retirementOutcome, revision uint64, ran bool, err error) {
	head := request.Head
	var writeErr error
	ran, err = r.writeUnderHeadLock(ctx, head.Owner+"/"+head.Repo, number, head.SHA, check, func(ctx context.Context) {
		outcome, revision, writeErr = writer.RetireVerify(ctx, request)
	})
	if err == nil {
		err = writeErr
	}
	return
}

func (r *Reconciler) finishRetirement(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, fields []any, check func(pgx.Tx) (bool, error), recordStop func(outcome retirementOutcome, revision uint64)) (retired, goOn bool) {
	var outcome retirementOutcome
	var revision uint64
	var err error
	if check == nil {
		outcome, revision, err = writer.RetireVerify(ctx, request)
	} else {
		number, parseErr := strconv.Atoi(request.Head.Number)
		if parseErr != nil {
			return false, true
		}
		outcome, revision, _, err = r.retireUnderHeadLock(ctx, writer, request, number, check)
	}
	if err != nil {
		r.Logger.Warn("ci verify did not retire an obsolete episode", append(fields, "error", err)...)
		return false, ctx.Err() == nil
	}
	if !retirementEndsEpisode(outcome) {
		return false, true
	}
	if recordStop != nil {
		recordStop(outcome, revision)
	}
	r.doneVerifying(ctx, writer, request)
	return true, true
}

func (r *Reconciler) read(ctx context.Context, writer Writer, request contracts.CIReadRequest) (goOn bool) {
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
	if r.heldStop(ctx, heldKeyOf(head.Owner+"/"+head.Repo, head.Number, head.SHA)) != nil {
		return true
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	var decided bool
	fail := func(what string, err error) {
		decided = true
		failed, retry := failure(&r.readFailed, key, failed, 0, request.Revision, now, err, r.VerifyEvery)
		if failed.gaveUp {
			r.Logger.Error("ci verify gave up a read request: no later read of the head mends its failure",
				append(fields, "reason", what, "failures", failed.failures, "error", err)...)
			r.doneReading(ctx, writer, request)
			return
		}
		r.Logger.Warn("ci verify did not answer a read request: "+what,
			append(fields, "failures", failed.failures, "retry_in", retry.String(), "error", err)...)
	}
	defer func() {
		if context.Cause(ctx) == errVerifyRequestTimeout {
			if !decided {
				fail("the read request ran out of time", errVerifyRequestTimeout)
			}
			goOn = true
		}
	}()
	standing, err := r.openHead(ctx, r.Pool, head, request.Created)
	if err != nil {
		r.Logger.Warn("ci verify did not read whether a held head is still open; it reads the head at its next pass", append(fields, "error", err)...)
		return true
	}
	if !standing.current {
		decided = true
		r.doneReading(ctx, writer, request)
		return true
	}
	var c counts
	read := r.readRequested(ctx, writer, head, request.Created, &standing, failed.failures+1 >= rerunJobsTries, &c, nil)
	r.readRequestCalls.Add(int64(c.restRequests))
	if !read.stopped && read.err == nil {
		decided = true
		delete(r.readFailed, key)
	}
	if ctx.Err() != nil {
		return false
	}
	if read.stopped {
		if until := holdUntil(read.stop); !until.IsZero() {
			if failed.revision != request.Revision {
				failed = verifyFailure{revision: request.Revision}
			}
			// The retry state starts aging when the installation can be read again.
			failed.at, failed.retryAt, failed.limitUntil = until, until, until
			remember(&r.readFailed, key, failed)
			r.noteHeld(heldKeyOf(head.Owner+"/"+head.Repo, head.Number, head.SHA), read.stop)
		}
		return read.goOn()
	}
	if read.err != nil {
		fail(read.what, read.err)
		return true
	}
	r.readRequestsRead.Add(1)
	r.doneReading(ctx, writer, request)
	if read.changed {
		r.Logger.Info("ci verify wrote nothing of a held head it read: its pull request moved on while GitHub answered",
			append(fields, "requests", c.restRequests)...)
		return true
	}
	r.Logger.Info("ci verify read a held head from GitHub", append(fields, "requests", c.restRequests)...)
	return true
}

type headStanding struct {
	current bool
	former  bool
}

func (r *Reconciler) openHead(ctx context.Context, q rowQuerier, head contracts.CIHead, created time.Time) (headStanding, error) {
	if r.Pool == nil {
		return headStanding{current: true}, nil
	}
	number, err := strconv.Atoi(head.Number)
	if err != nil {
		return headStanding{current: true}, nil
	}
	row, found, err := authoritativeHead(ctx, q, head.Owner+"/"+head.Repo, number, head.SHA)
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

func (r *Reconciler) doneVerifying(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) {
	head := request.Head
	if err := writer.DoneVerifying(ctx, head, request.Revision); err != nil {
		r.Logger.Warn("ci verify did not delete a verify request",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision, "error", err)
	}
}

func (r *Reconciler) doneReading(ctx context.Context, writer Writer, request contracts.CIReadRequest) {
	head := request.Head
	if err := writer.DoneReading(ctx, head, request.Revision); err != nil {
		r.Logger.Warn("ci verify did not delete a read request",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision, "error", err)
	}
}

func verifyRetryAfter(failures int) time.Duration {
	return verifyBackoff.Ceiling(failures)
}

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

type suiteJudgement struct {
	held, reason string
	readAgain    time.Time
	passed       []passedSuite
	runs         map[string][]string
}

type passedSuite struct {
	id     string
	newest time.Time
}

func judgeSuites(suites []github.CheckSuite, runs []github.CheckRun, seen map[string][]string, now time.Time, wait time.Duration) suiteJudgement {
	var judged suiteJudgement
	retry := now.Add(wait)
	var latest time.Time
	hold := func(suite, reason string, until time.Time) {
		if judged.held == "" {
			judged.held, judged.reason = suite, reason
		}
		if until.After(latest) {
			latest = until
		}
	}
	var bySuite map[int64][]*github.CheckRun
	for i := range suites {
		suite := &suites[i]
		if suite.GetStatus() == "completed" || suite.GetLatestCheckRunsCount() <= 0 {
			continue
		}
		id := strconv.FormatInt(suite.GetID(), 10)
		if suite.GetApp().GetSlug() != githubActionsSlug {
			hold(id, "another App's suite has not completed", retry)
			continue
		}
		if bySuite == nil {
			bySuite = runsBySuite(runs)
		}
		suiteRuns := bySuite[suite.GetID()]
		ids := make([]string, 0, len(suiteRuns))
		unfinished := false
		for _, run := range suiteRuns {
			ids = append(ids, strconv.FormatInt(run.GetID(), 10))
			if run.GetStatus() != "completed" {
				unfinished = true
			}
		}
		remember(&judged.runs, id, ids)
		if unfinished {
			hold(id, "a run of the suite has not completed", retry)
			continue
		}
		newest, ok := suiteNewest(suite, suiteRuns)
		if !ok {
			hold(id, "a time of the suite is missing", retry)
			continue
		}
		if end := newest.Add(actionsSuiteQuiet); now.Before(end) {
			hold(id, "the suite changed within the quiet time", end)
			continue
		}
		if prior, ok := seen[id]; ok && slices.ContainsFunc(ids, func(run string) bool { return !slices.Contains(prior, run) }) {
			hold(id, "GitHub added a run to the suite since the last read", retry)
			continue
		}
		judged.passed = append(judged.passed, passedSuite{id: id, newest: newest})
	}
	judged.readAgain = latest
	if retry.Before(latest) {
		judged.readAgain = retry
	}
	return judged
}

func runsBySuite(runs []github.CheckRun) map[int64][]*github.CheckRun {
	bySuite := make(map[int64][]*github.CheckRun)
	for i := range runs {
		if id := runs[i].GetCheckSuite().GetID(); id != 0 {
			bySuite[id] = append(bySuite[id], &runs[i])
		}
	}
	return bySuite
}

func suiteNewest(suite *github.CheckSuite, runs []*github.CheckRun) (time.Time, bool) {
	if suite.UpdatedAt == nil {
		return time.Time{}, false
	}
	newest := suite.UpdatedAt.Time
	for _, run := range runs {
		if run.CompletedAt == nil {
			return time.Time{}, false
		}
		if run.CompletedAt.After(newest) {
			newest = run.CompletedAt.Time
		}
	}
	return newest, true
}
