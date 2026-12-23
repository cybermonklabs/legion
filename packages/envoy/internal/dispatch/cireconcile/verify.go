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
	"sync"
	"sync/atomic"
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
	// VerifyInterval is how often the verify loop lists the CI store's verify requests: a head a
	// listener holds with ENVOY_CI_VERIFY on waits about this long, and the head's GitHub read,
	// before its settlement is published.
	VerifyInterval = 5 * time.Second

	// verifyPassTimeout stops the pass from starting more requests, even with a growing queue.
	verifyPassTimeout = 30 * time.Second

	// A request admitted before the pass deadline gets its own budget, long
	// enough for the GitHub client's 20-second call timeout and a final write.
	verifyRequestTimeout = 25 * time.Second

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
	// no verify request takes the lease only to list the read requests, once a minute (Verify).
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

	// verifyCurrentnessInterval bounds this process's named-pull reads of one request's own pull
	// request while a suite holds its answer (judgeSuites). A replacement can read once at its first
	// pass. Whole verify reads keep the suite hold's own retry (judgeSuites' readAgain).
	verifyCurrentnessInterval = 30 * time.Minute

	// verifyForget is how long the verify loop remembers a head it failed on after its last
	// failure: an hour, past the ten minutes a listener of an earlier release asked for one
	// episode, writing its request again every two minutes, so a request of an episode the loop
	// gave up (permanentVerifyFailure) that such a listener writes again is deleted unread rather
	// than read anew. A listener of this release writes no request again, and gives the episode up
	// once the request is gone.
	verifyForget = time.Hour

	// VerifyCaller is the caller kind of every call to GitHub the verify loop makes to answer its
	// requests (githubrate.WithCaller), the verify requests' and the read requests' alike, which
	// answer tags: the rate reading and the GitHub series on /metrics count them apart from the
	// reconcile pass's own (githubreads.CIReconcile).
	VerifyCaller = "ci_verify"
	// actionsSuiteQuiet is how long the verify loop still holds its answer after the newest change
	// of a GitHub Actions check suite that has not completed and whose runs on the head all have
	// (judgeSuites). It covers the moment between one job's end and GitHub's creation of the jobs
	// that depend on it: such creations were measured at most 11 seconds after the latest earlier
	// job's end, and 2 minutes is more than ten times that. GitHub can leave such a suite
	// in_progress after its last run completed, so a suite whose runs stay quiet this long is
	// answered past.
	actionsSuiteQuiet = 2 * time.Minute

	// githubActionsSlug is the GitHub Actions App's slug, as a check suite's app names it.
	githubActionsSlug = "github-actions"

	// verifyAnswerConcurrency is how many verify requests one verify pass answers at once
	// (answerVerify): the number delivery's reconcile reads pull requests with
	// (reconcilePartialConcurrency) and the results read reads heads' check runs with (api's
	// ciHeadReadConcurrency), each head's own read still one request after another. It bounds the
	// requests in flight, not how many start, which VerifyRequestPace bounds for the REST requests
	// for heads across every answer running at once (paceVerify): at that pace the loop answers up
	// to 100 heads a minute at three requests a head.
	verifyAnswerConcurrency = 8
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
//
// suiteRuns is the run ids of each GitHub Actions check suite that had not completed at the last
// whole read of the head, by suite id (suiteJudgement.runs), which the next read compares its own
// with (judgeSuites): a run that read finds and suiteRuns lacks holds the answer. It outlives the
// episode (verify), and a read request keeps none.
type verifyFailure struct {
	episode   uint64
	revision  uint64
	failures  int
	retryAt   time.Time
	gaveUp    bool
	unmarked  bool
	at        time.Time
	suiteRuns map[string][]string
}

// verifyCurrentnessKey binds a currentness decision to one request, never just its SHA or episode.
// A bucket created again may repeat its revisions, so its stream is part of the key.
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

// errWriteNotLanded is the failure of a verify read whose write of what GitHub answered did not
// land: record logs the write's own error.
var errWriteNotLanded = errors.New("the CI store did not take a write of what GitHub answered")

var errVerifyRequestTimeout = errors.New("the request reached its own deadline")

// Verify is one pass of the verify loop (duty.WokenLoop.Pass), and answers when the next is due.
// It lists the verify requests the CI store holds, each at the revision it holds it, with no
// lease: a pass that lists none, and whose listing of the read requests is not due, takes no lease
// connection, logs nothing and is done, which is what nearly every pass is. Any other pass answers
// under VerifyLease (VerifyLeases; a Reconciler with none, a test's, answers with no lease): up to
// verifyAnswerConcurrency answers at once, one place of them kept for the read requests while the
// pass holds any, which it answers there one at a time beside the verify requests (answer), each
// REST request for a head of all those answers started VerifyPace after the one before it
// (VerifyRequestPace, paceVerify). The read requests are listed at most once each
// ReadRequestInterval, under the lease, as the pass that holds it begins (listReads), and answered
// oldest first: two processes take the lease in turns once a bound ends their passes, and a
// listing made on a tick that lost the lease would be dropped and still count for the minute. A
// pass whose bound leaves some of them untaken counts no listing, so its next pass lists them
// again, and a read request waits for its place, not for the next minute's listing; a limit on
// the App's budget that leaves them untaken counts the listing. A process with no verify request
// takes the lease once a minute to list them.
//
// The verify requests are taken up in two groups, each oldest first (answerVerify): first every
// request of a head that is the current head of an open pull request by Dispatch's own row of it,
// then every request of a head that row says merged, closed or moved on to another head commit
// (closedHeads). A listener that restarts asks about every head of every record it holds.
// Taking current open heads up first keeps those settlements ahead of heads no one waits on.
// A head Dispatch holds no row of, or whose row it cannot read, counts as open.
// Every request of either group is still answered with a whole GitHub read, as below:
// a listener holds a settlement on each. A request written while the pass answers the second
// group is listed before the pass takes up the next request of that group, and taken up first
// where its head is open.
// The pass starts no new request after verifyPassTimeout. An admitted request may
// finish within verifyRequestTimeout, then the holder releases the lease. Only a
// request that exhausts its own budget backs off. After the pass deadline, the
// holder waits one VerifyInterval after release so another process can take the lease.
//
// A verify request: just before the head's GitHub read, the pass looks the head's request up
// again, as the watch it was listed from holds it then (cistore.Writer.VerifyRequest), and answers
// that request, V0. A request the listener wrote again since the listing is V0 at its newer
// revision and episode; a request gone since the listing, answered by the other process or
// withdrawn, costs no read and no answer; and while the watch does not follow its bucket, V0 is the
// request as listed. The answer reads the head from GitHub whole -- every page of its check runs
// and its check suites, and of its commit statuses where the token holds Commit statuses
// (readWhole) -- writes what it read by the record's own rules (record),
// and then writes V0's revision as the record's VerifiedRev (cistore.Writer.MarkVerified). V0 is
// read before the GitHub read and is never read again after it, whatever the request's key holds
// by then, so an answer reaches only requests written before the read began. A read that fails, a
// listing that does not end within maxPages, and a write that does not land leave VerifiedRev as
// it was: only a complete answer counts, an empty one included. A status listing GitHub refuses
// costs the answer the head's statuses alone. A head with another App's check suite that has not
// completed and has runs in it is written but not answered; a GitHub Actions suite that has not
// completed holds the answer only while one of its runs on the head has not, for actionsSuiteQuiet
// after its newest change (the latest of its updated_at and its runs' completed_at) or while one
// of those times is missing, and while a read finds a run in it that the read before did not
// (judgeSuites). A held answer writes the request's revision as the record's hold
// (cistore.Writer.MarkHeld), which the waiting listener reads to log no ERROR of a head GitHub
// still runs. Only where a suite holds the answer, a fresh read of its own pull request may
// prove the episode obsolete and stop it without answering (retireObsolete). An answered request,
// or one whose retirement stopped or found the episode ended, is deleted only where the key still
// holds it at V0's revision (cistore.Writer.DoneVerifying), so a newer request written meanwhile
// stays for the next pass. A successful answer marks no issue: the listener's settlement of the
// head does.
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
// collaborators alone, so it runs beside a pass. Only its records of failed requests and
// currentness reads are kept between its passes, and one Verify runs at a time; its answers to
// verify requests run beside each other, each of a head of its own, and share those records under
// verifyMu.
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
	readsDue := r.readsListedAt.IsZero() || r.clock().Sub(r.readsListedAt) >= ReadRequestInterval
	r.forgetVerifyFailures()
	r.forgetVerifyCurrentness(requests)
	if len(requests) == 0 && !readsDue {
		return next
	}
	clock := r.deadlineClock()
	var began time.Time
	var timedOut bool
	answer := func(ctx context.Context) {
		// The listing has a bound of its own (RecordWait), and takes none of the pass's from the
		// answers. A listing that fails counts too, so a bucket that does not answer costs one walk
		// a minute.
		var reads []contracts.CIReadRequest
		if readsDue {
			r.readsListedAt = r.clock()
			reads = r.listReads(ctx, writer)
		}
		if len(requests) == 0 && len(reads) == 0 {
			return
		}
		began = clock.Now()
		pass, cancel := clock.WithTimeout(ctx, verifyPassTimeout)
		defer cancel()
		readsLeft := r.answer(ctx, pass, writer, requests, reads)
		timedOut = errors.Is(pass.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		// A limit on the App's budget leaves the reads untaken too, but the next pass would meet
		// it again: those wait for the next minute's listing.
		if timedOut && readsLeft {
			r.readsListedAt = time.Time{}
		}
	}
	if r.VerifyLeases == nil {
		answer(ctx)
	} else {
		duty.Exclusive(ctx, nil, r.VerifyLeases, VerifyLease, time.Time{}, 0, answer)
	}
	if timedOut {
		r.Logger.Warn("ci verify reached its pass deadline; unfinished requests stay queued",
			"timeout", verifyPassTimeout, "request_timeout", verifyRequestTimeout, "elapsed", clock.Now().Sub(began))
		return time.Now().Add(VerifyInterval)
	}
	return next
}

// listReads lists the read requests, oldest first. A listing holds only the requests the bucket
// still holds, none another process answered since an earlier one. A listing that fails answers
// none, and the pass answers its verify requests all the same: a listener holds a settlement on
// each.
func (r *Reconciler) listReads(ctx context.Context, writer Writer) []contracts.CIReadRequest {
	reads, err := writer.ReadRequests(ctx)
	if err != nil {
		r.Logger.Warn("ci verify did not list the read requests", "error", err)
		return nil
	}
	slices.SortFunc(reads, func(a, b contracts.CIReadRequest) int { return cmp.Compare(a.Revision, b.Revision) })
	return reads
}

// forgetVerifyFailures drops every failed head whose last failure is verifyForget old.
func (r *Reconciler) forgetVerifyFailures() {
	cutoff := r.clock().Add(-verifyForget)
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	for _, failures := range []map[string]verifyFailure{r.verifyFailed, r.readFailed} {
		for key, failed := range failures {
			if failed.at.Before(cutoff) {
				delete(failures, key)
			}
		}
	}
}

// forgetVerifyCurrentness bounds the remembered decisions by the requests the watch still holds.
// A successor's revision, episode or stream gets its own read, even at the same head.
func (r *Reconciler) forgetVerifyCurrentness(requests []contracts.CIVerifyRequest) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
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

// answer answers the verify requests and the read requests, up to verifyAnswerConcurrency at once,
// until the pass's end or a limit on the App's budget, and reports whether it left read requests
// untaken. While the pass holds read requests, one of those places is theirs, where they are
// answered one at a time beside the verify answers (answerReads), and the verify requests take the
// rest (answerVerify): a backlog of verify requests can hold every pass to its bound, and a pass
// that came to its read requests only after its verify requests would answer none of them. An
// answer of either kind that reports the pass stops stops both.
func (r *Reconciler) answer(ctx, pass context.Context, writer Writer, requests []contracts.CIVerifyRequest, reads []contracts.CIReadRequest) (readsLeft bool) {
	ctx = githubrate.WithCaller(ctx, VerifyCaller)
	var stopped atomic.Bool
	goOn := func() bool {
		return !stopped.Load() && pass.Err() == nil && r.limited(pass, githubapp.AppScope) == nil && pass.Err() == nil
	}
	heads := &headAnswers{running: make(map[string]chan struct{})}
	places := verifyAnswerConcurrency
	readsDone := make(chan struct{})
	if len(reads) > 0 {
		places--
		go func() {
			defer close(readsDone)
			readsLeft = r.answerReads(ctx, writer, reads, heads, goOn, &stopped)
		}()
	} else {
		close(readsDone)
	}
	r.answerVerify(ctx, pass, writer, requests, places, heads, goOn, &stopped)
	<-readsDone
	return readsLeft
}

// verifyTaken is a verify request as a pass remembers it took it up: its head and the revision it
// was listed at.
type verifyTaken struct {
	head     contracts.CIHead
	revision uint64
}

// answerVerify answers requests, the verify requests the pass listed, up to concurrency at once,
// until goOn says the pass stops; an answer that reports the pass stops sets stopped.
//
// It reads once which heads count as open (verifyGroups) and takes up the requests of open heads
// first, then the rest, each group oldest first. It takes the next request up only once an answer
// has a free place, so a request waits for an answer under way to end, not for the backlog behind
// it. A pass with a backlog of the rest runs until its bound, so before it takes up each
// request of the rest, where an answer has read GitHub since the pass last listed, it lists the
// requests again, an in-memory read of the process's watch of them, and takes up first the
// requests of open heads it has not taken up (openWritten): a head asked for during the pass
// waits for a place among the answers under way, not for the backlog. Listing only after a GitHub
// read keeps the listings to one for each request read, and none for a run of requests that wait
// out their backoff. taken holds every request the pass has taken up, those it skipped for their
// backoff among them, so no listing hands one of them back; a request of a head that is not open
// written during the pass is left for the next pass. A listing that fails ends the listings of
// the pass, which answers the rest of what it holds, so a watch that is down costs the pass one
// listing's wait and no more.
//
// Each request it takes up it looks up again first (newestRequest), and answers the head's newest
// request, or nothing where the head's request is gone. A listing can hand back a request of a
// head whose answer is still running, and a read request of the head can be answered beside it;
// the pass takes the request up only once that answer has ended (headAnswers), so one head's
// answers never overlap and its verify answers run in the order the pass took them up, and the
// lookup skips a request that earlier answer deleted. That wait can outlast the pass's bound, so
// the pass asks whether it goes on after it, and before the lookup, which has no wait; it takes no
// request up once its context has ended, a limit on the App's budget is in force, or an answer has
// reported that the pass stops, and the answers already running finish before it returns. A
// request's own budget starts as the pass takes it up.
func (r *Reconciler) answerVerify(ctx, pass context.Context, writer Writer, requests []contracts.CIVerifyRequest, concurrency int, heads *headAnswers, goOn func() bool, stopped *atomic.Bool) {
	taken := make(map[verifyTaken]struct{}, len(requests))
	for _, request := range requests {
		taken[verifyTaken{head: request.Head, revision: request.Revision}] = struct{}{}
	}
	open, rest := r.verifyGroups(pass, requests)
	listAgain := true
	var readSinceListed atomic.Bool
	next := func() (contracts.CIVerifyRequest, bool) {
		for len(open) == 0 {
			if len(rest) == 0 {
				return contracts.CIVerifyRequest{}, false
			}
			if listAgain && pass.Err() == nil && readSinceListed.Swap(false) {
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
			var request contracts.CIVerifyRequest
			request, rest = rest[0], rest[1:]
			return request, true
		}
		var request contracts.CIVerifyRequest
		request, open = open[0], open[1:]
		return request, true
	}
	var answers sync.WaitGroup
	places := make(chan struct{}, concurrency)
	for {
		places <- struct{}{}
		request, ok := next()
		if !ok {
			<-places
			break
		}
		end := heads.begin(verifyHeadKey(request.Head))
		if !goOn() {
			stopped.Store(true)
			end()
			<-places
			break
		}
		request, held := r.newestRequest(writer, request)
		if !held {
			end()
			<-places
			continue
		}
		taken[verifyTaken{head: request.Head, revision: request.Revision}] = struct{}{}
		requestCtx, cancel := r.deadlineClock().WithTimeoutCause(ctx, verifyRequestTimeout, errVerifyRequestTimeout)
		answers.Add(1)
		go func() {
			defer answers.Done()
			goesOn, read := r.verify(requestCtx, writer, request)
			cancel()
			if read {
				readSinceListed.Store(true)
			}
			if !goesOn {
				stopped.Store(true)
			}
			end()
			<-places
		}()
	}
	answers.Wait()
}

// answerReads answers reads, the read requests of the pass, one at a time (read), each within its
// own verifyRequestTimeout, until goOn says the pass stops, and reports whether it left any of them
// untaken. As a verify answer does, it takes a read up only once an answer of its head that is
// running has ended (headAnswers), and asks whether the pass goes on after that wait. A read that
// reports the pass stops sets stopped before it lets its head go, so the verify answers take
// nothing up after it, and is counted untaken.
func (r *Reconciler) answerReads(ctx context.Context, writer Writer, reads []contracts.CIReadRequest, heads *headAnswers, goOn func() bool, stopped *atomic.Bool) (left bool) {
	for _, request := range reads {
		end := heads.begin(verifyHeadKey(request.Head))
		if !goOn() {
			end()
			return true
		}
		requestCtx, cancel := r.deadlineClock().WithTimeoutCause(ctx, verifyRequestTimeout, errVerifyRequestTimeout)
		more := r.read(requestCtx, writer, request)
		cancel()
		if !more {
			stopped.Store(true)
			end()
			return true
		}
		end()
	}
	return false
}

// headAnswers is the answers of a verify pass that are running, by head (verifyHeadKey).
type headAnswers struct {
	mu      sync.Mutex
	running map[string]chan struct{}
}

// begin waits until no answer of the head key names is running, and records the one about to
// start, which end ends.
func (h *headAnswers) begin(key string) (end func()) {
	for {
		h.mu.Lock()
		earlier := h.running[key]
		if earlier == nil {
			done := make(chan struct{})
			h.running[key] = done
			h.mu.Unlock()
			return func() {
				h.mu.Lock()
				delete(h.running, key)
				h.mu.Unlock()
				close(done)
			}
		}
		h.mu.Unlock()
		<-earlier
	}
}

// newestRequest looks the head of request up again just before its answer
// (cistore.Writer.VerifyRequest, as the process's watch of the requests holds it now, with no
// wait): the head's newest request, which the answer answers in place of the one listed, and false
// where the watch holds no request of the head -- answered by the other process, or withdrawn by
// the listener -- which needs no read and no answer. While the watch does not follow its bucket it
// says nothing newer than the listing, and request is answered as listed.
func (r *Reconciler) newestRequest(writer Writer, request contracts.CIVerifyRequest) (contracts.CIVerifyRequest, bool) {
	newest, held, err := writer.VerifyRequest(request.Head)
	switch {
	case err != nil:
		return request, true
	case !held:
		head := request.Head
		r.Logger.Debug("ci verify read nothing for a verify request answered or withdrawn since its listing",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision)
		return request, false
	}
	return newest, true
}

// openWritten lists the verify requests again and answers, oldest first, those of open heads
// (verifyGroups) among the requests the pass has not taken up, and adds every request it found to
// taken: an open one for the pass to answer now, and any other for the next pass.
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

// verifyGroups splits requests into those of heads that count as open and the rest, each in the
// order requests holds them. A head counts as open unless Dispatch's own row of its pull request
// says the pull request merged or closed, or holds another head commit (closedHeads): a head
// Dispatch holds no row of counts as open, and so does every head where the rows cannot be read,
// which the WARN names.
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

// closedHeads reads, in one query, which of requests name a head Dispatch's own row says is no
// longer the head of an open pull request: the row says the pull request merged or closed, or it
// holds another head commit, whenever it learned it. It answers true at the index of each such
// request, and nil where none can be. The row is taken as it stands, unlike a read request's
// (openHead), which counts a head the row learned it moved past only after the request as open:
// every verify request is answered with a whole read, so a row behind GitHub costs its head a
// later place in the pass, never its answer. A pull request Dispatch holds no row of, and a
// request whose number is no number, are not closed. The repository is compared without case, as
// every row is keyed, and a head with rows under two casings of its repository is closed only
// where every one of them says so. A Reconciler with no Pool, a test's, finds no head closed.
func (r *Reconciler) closedHeads(ctx context.Context, requests []contracts.CIVerifyRequest) ([]bool, error) {
	if r.Pool == nil {
		return nil, nil
	}
	// at is the index in requests of each head the query is asked about, in the query's order.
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

// verifyHeadKey is the key the loop remembers head's failures under (pullHead.key).
func verifyHeadKey(head contracts.CIHead) string {
	return pullHead{owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA}.key()
}

// requestedRead is what readRequested answers for the head a request names: what GitHub answered,
// or, for a read that did not complete, what failed and its error, for the caller to back off or
// give up on (verifyFailure). stopped says a rate limit or the pass's own end stopped the read,
// which is no failure of the head's, and goOn then whether the pass goes on to the next request: a
// limit on one installation's budget costs that installation's heads alone, and a limit on the
// App's ends the pass. changed says the gate refused the writes (Verify), and standing is what the
// rows said under the lock. pull is the head as a complete read reached it, with the token and
// scope of its installation, for a named-pull read of its pull request (retireObsolete).
type requestedRead struct {
	what     string
	err      error
	stopped  bool
	goOn     bool
	changed  bool
	standing headStanding
	pull     pullHead
}

// readRequested reads the head a request names from GitHub whole (readWhole) and records what it
// read (record); then, for a verify request, answered writes the answer, both behind the gate
// Verify describes. before is the head's classification the caller read before the GitHub read,
// nil where that read failed. created is when the request was stored, zero for a verify request,
// which carries no time. A Reconciler with no Pool, a test's, writes with no lock.
func (r *Reconciler) readRequested(ctx context.Context, writer Writer, head contracts.CIHead, created time.Time, before *headStanding, c *counts, answered func(headAnswer)) requestedRead {
	token, statuses, err := r.GitHub.RepositoryTokenWithStatuses(ctx, head.Owner, head.Repo)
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
	pull := pullHead{token: token, scope: scope, owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA, statuses: statuses}
	// The count is the caller's own: the pass's pace and its line are no part of it, and an
	// unpaced count leaves no pass's gap between requests (pace); each of its requests waits for
	// the verify loop's next start instead, which every answer running at once shares
	// (paceVerify).
	answer, err := r.readWhole(ctx, pull, c)
	if err != nil {
		if at := r.stopAt(err, scope); at != nil {
			return requestedRead{stopped: true, goOn: at.scope != githubapp.AppScope}
		}
		if ctx.Err() != nil {
			return requestedRead{stopped: true}
		}
		return requestedRead{what: "GitHub's answer for the head was not read whole", err: err}
	}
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

// heldFailure is what the verify loop remembers of the head key's verify requests
// (Reconciler.verifyFailed), read under verifyMu: the answers running at once share the map.
func (r *Reconciler) heldFailure(key string) (verifyFailure, bool) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	failed, held := r.verifyFailed[key]
	return failed, held
}

// rememberFailure keeps failed as what the verify loop remembers of the head key, under verifyMu.
func (r *Reconciler) rememberFailure(key string, failed verifyFailure) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	remember(&r.verifyFailed, key, failed)
}

// forgetFailure drops what the verify loop remembers of the head key, under verifyMu.
func (r *Reconciler) forgetFailure(key string) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	delete(r.verifyFailed, key)
}

// failVerify records one failed answer of a verify request of the head key (failure), under
// verifyMu.
func (r *Reconciler) failVerify(key string, failed verifyFailure, episode, revision uint64, now time.Time, err error) (verifyFailure, time.Duration) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	return failure(&r.verifyFailed, key, failed, episode, revision, now, err)
}

// heldCurrentness is what the verify loop remembers of the request key's currentness
// (Reconciler.verifyCurrentness), read under verifyMu.
func (r *Reconciler) heldCurrentness(key verifyCurrentnessKey) verifyCurrentness {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	return r.verifyCurrentness[key]
}

// rememberCurrentness keeps held as what the verify loop remembers of the request key's
// currentness, under verifyMu.
func (r *Reconciler) rememberCurrentness(key verifyCurrentnessKey, held verifyCurrentness) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	remember(&r.verifyCurrentness, key, held)
}

// verify answers one verify request (Verify), and reports whether the pass goes on to the next:
// false when a limit on the App's budget stopped it, or the pass ended; and whether it read the
// head from GitHub for it (readRequested), which a request of an episode given up, of a head that
// waits out its backoff, or of a former head of an open pull request (openHead), is answered
// without.
func (r *Reconciler) verify(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) (goOn, read bool) {
	if r.heldCurrentness(currentnessKey(request)).retired {
		// The stop committed before an earlier delete failed. Re-check the stream and episode
		// guards through RetireVerify before deleting only this exact revision.
		r.finishRetirement(ctx, writer, request, retirementFields(request), nil)
		return true, false
	}
	head, key := request.Head, verifyHeadKey(request.Head)
	now := r.clock()
	failed, held := r.heldFailure(key)
	if held && failed.episode != request.Episode {
		// A new settlement episode of the head is asked afresh, whatever the last one met. The run
		// ids of its suites the last read found stay (suiteRuns): they are a fact of the head, not
		// of the episode, and the read's own write of a run new to the record moves the listener
		// to a new episode, so forgetting them would lose the comparison just where GitHub is
		// adding runs.
		held, failed = false, verifyFailure{suiteRuns: failed.suiteRuns}
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	if held && failed.gaveUp {
		// An episode given up whose mark did not land is marked before its request goes.
		if failed.unmarked {
			if !r.markGivenUp(ctx, request, fields) {
				return true, false
			}
			failed.unmarked = false
			r.rememberFailure(key, failed)
		}
		r.doneVerifying(ctx, writer, request)
		return true, false
	}
	if held && now.Before(failed.retryAt) && (failed.failures > 0 || failed.revision == request.Revision) {
		// A failed head waits out its backoff, whichever request of the episode asks; a head whose
		// answer was held (judgeSuites) waits until its readAgain, and is read at once when its
		// request is written again.
		return true, false
	}
	// Cleanup after a recorded outcome must not turn it into a failed answer.
	var decided bool
	// A former head's request that no retirement may end waits verifyCurrentnessInterval before its
	// next mark and attempt, as retireObsolete bounds its own reads.
	formerHead := func() {
		if !r.verifyFormer(ctx, writer, request, fields) {
			return
		}
		failed.episode, failed.revision, failed.at = request.Episode, request.Revision, now
		failed.failures = 0
		failed.retryAt = now.Add(verifyCurrentnessInterval)
		r.rememberFailure(key, failed)
		decided = true
	}
	fail := func(what string, err error) {
		decided = true
		failed, retry := r.failVerify(key, failed, request.Episode, request.Revision, now, err)
		if failed.gaveUp {
			r.Logger.Error("ci verify gave up an episode: no later read of the head mends its failure",
				append(fields, "reason", what, "failures", failed.failures, "error", err)...)
			if !r.markGivenUp(ctx, request, fields) {
				failed.unmarked = true
				r.rememberFailure(key, failed)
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
			if !decided && !r.heldCurrentness(currentnessKey(request)).retired {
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
	// The answer is written under the same lock as what GitHub answered (readRequested), once no
	// check suite of the head holds it (judgeSuites). now was read before the GitHub read, so a read
	// judged past a suite's quiet time began after it ended. The run ids are kept before the answer
	// is written, so a write that fails keeps them for the next read too.
	var judged suiteJudgement
	var unanswered error
	requested := r.readRequested(ctx, writer, head, time.Time{}, standing, &c, func(answer headAnswer) {
		judged = judgeSuites(answer.suites, answer.runs, failed.suiteRuns, now)
		failed.suiteRuns = judged.runs
		if judged.held != "" {
			return
		}
		_, unanswered = writer.MarkVerified(ctx, head, request.Revision, request.Stream)
		if unanswered == nil {
			decided = true
			r.forgetFailure(key)
		}
	})
	if ctx.Err() != nil {
		// Keep the suites we judged even if writing the answer was interrupted.
		if !decided && judged.runs != nil && context.Cause(ctx) != errVerifyRequestTimeout {
			previous, _ := r.heldFailure(key)
			previous.suiteRuns, previous.at = judged.runs, r.clock()
			r.rememberFailure(key, previous)
		}
		return false, true
	}
	if requested.stopped {
		return requested.goOn, true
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
		// GitHub may still be filling the head (judgeSuites). The runs read are written, and no
		// answer is, so the head is not announced on runs GitHub is about to add to. This is no
		// failure of the read; the head is read again at judged.readAgain, or at once when its
		// request is written again. The hold is written on the record (cistore.Writer.MarkHeld), so
		// the listener waiting on the request logs no ERROR of a head GitHub still runs; where the
		// hold fails or changes no record, the listener counts that look as one with no answer,
		// and a WARN says so.
		failed.episode, failed.revision, failed.at = request.Episode, request.Revision, now
		failed.failures = 0
		failed.retryAt = judged.readAgain
		r.rememberFailure(key, failed)
		decided = true
		r.Logger.Info("ci verify held its answer: GitHub still runs a check suite of the head",
			append(fields, "suite", judged.held, "reason", judged.reason, "retry_in", judged.readAgain.Sub(now).String())...)
		switch marked, err := writer.MarkHeld(ctx, head, request.Revision, request.Stream); {
		case err != nil:
			r.Logger.Warn("ci verify did not write its held answer", append(fields, "error", err)...)
		case !marked:
			r.Logger.Warn("ci verify wrote no hold of its held answer: the bucket holds no record of the head, or a hold of a later request", fields...)
		}
		retired, goesOn := r.retireObsolete(ctx, writer, request, requested.pull, &c)
		if retired {
			r.forgetFailure(key)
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

// verifyFormer ends, with no answer, the episode of a verify request of a former head of an open
// pull request, which no read of GitHub reaches (R8). It stops the episode on the record
// (cistore.Writer.RetireVerify), as the listener's protocol has Dispatch end an episode it will not
// answer, and deletes the request once the stop commits or the episode is found ended. The issues
// that hold the pull request are marked once, so the check states settler publishes what the
// record holds at that head: for a stop it commits, by Dispatch's CI record watch, which marks a
// stopped episode's record as it marks the listener's own give-up (delivery's recordOwesMark); for
// every other outcome, here (markPullRequest). A retirement or a mark that fails is logged, and the
// request stays for the next pass. held is true for an episode no retirement may end -- a request
// that names no claim, or a record settled or answered already -- whose request stays with its
// listener.
func (r *Reconciler) verifyFormer(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, fields []any) (held bool) {
	outcome, revision, err := writer.RetireVerify(ctx, request)
	if err != nil {
		r.Logger.Warn("ci verify did not end the episode of a former head; it tries again at its next pass", append(fields, "error", err)...)
		return false
	}
	if !retirementStopped(outcome) {
		head := request.Head
		if number, err := strconv.Atoi(head.Number); err == nil {
			if err := r.markPullRequest(ctx, r.Pool, head.Owner+"/"+head.Repo, number, ""); err != nil {
				r.Logger.Warn("ci verify did not mark the issues that hold a pull request of a former head; it marks them at its next pass", append(fields, "error", err)...)
				return false
			}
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
	ended := r.heldCurrentness(key)
	ended.retired = true
	r.rememberCurrentness(key, ended)
	r.Logger.Info("ci verify ended the episode of a former head", append(fields, "stop_revision", revision)...)
	r.doneVerifying(ctx, writer, request)
	return false
}

// markGivenUp marks the issues that hold the pull request of a verify request given up
// (markPullRequest), where the row that wins across the case spellings of its repository still
// holds the request's head as its open pull request's, so the check states settler publishes the
// state the record holds, which the listener will not settle: a rerun's terminal failure that
// replaced a success is published even where GitHub refuses the read. It reports whether the
// mark, or the finding that none is owed, is made; a mark that fails is logged.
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

// namedPullRead is evidence from one unconditional read of a pull request by its own number.
// A successful read has a matching number, an open or closed state and a nonempty head SHA.
// readAt is set even for a failed attempt, but not when a limit or cancellation prevents it.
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

// readNamedPull reuses the whole read's installation token, scope, counter and pacing.
// No ETag or SHA-wide pull-request listing can supply currentness evidence. Only a 200 with
// every required field is usable; every refusal, missing field or mismatched number is an error.
func (r *Reconciler) readNamedPull(ctx context.Context, pull pullHead, c *counts) (evidence namedPullRead, at *stop, err error) {
	if err := ctx.Err(); err != nil {
		return evidence, nil, err
	}
	r.pace(ctx, c)
	r.paceVerify(ctx, c)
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
	body, status, header, err := r.GitHub.Read(ctx, pull.token, path)
	evidence.readAt, evidence.status = r.clock(), status
	if at := r.stopAt(err, pull.scope); at != nil {
		return evidence, at, nil
	}
	if err != nil {
		return evidence, nil, err
	}
	if err := githubapp.CheckRepositoryResponse(status, header, body, pull.repository(), path); err != nil {
		if at := r.stopAt(err, pull.scope); at != nil {
			return evidence, at, nil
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

// hasPullRow checks only that Dispatch can read a row for head's own pull request.
// The row's state and SHA are never evidence for stopping an episode.
func (r *Reconciler) hasPullRow(ctx context.Context, head contracts.CIHead) (bool, error) {
	if r.Pool == nil {
		return false, nil
	}
	number, err := strconv.ParseInt(head.Number, 10, 64)
	if err != nil || number <= 0 {
		return false, nil
	}
	var found bool
	err = r.Pool.QueryRow(ctx, `
		select exists (select 1 from pull_request_heads where lower(repo) = lower($1) and number = $2)
	`, head.Owner+"/"+head.Repo, number).Scan(&found)
	return found, err
}

// retireObsolete is reached only where a suite holds the answer (judgeSuites). It reads this
// request's own pull request at most once each thirty minutes, including failed attempts, and
// keeps the full verify reads unchanged. A missing or unreadable stored row, or a request with no
// claim ID, keeps the hold.
// Only a 200 proving the pull closed or open at another SHA permits RetireVerify. That guarded
// stop authorizes no publication; only Stopped or Ended permits deleting this request's revision.
func (r *Reconciler) retireObsolete(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, pull pullHead, c *counts) (retired, goOn bool) {
	if ctx.Err() != nil {
		return false, false
	}
	if request.ClaimID == "" {
		return false, true
	}
	key := currentnessKey(request)
	held := r.heldCurrentness(key)
	if !held.readAt.IsZero() && r.clock().Before(held.readAt.Add(verifyCurrentnessInterval)) {
		return false, true
	}
	head := request.Head
	fields := retirementFields(request)
	found, err := r.hasPullRow(ctx, head)
	if err != nil {
		if ctx.Err() == nil {
			r.Logger.Warn("ci verify kept a running-suite hold: its pull request row could not be read", append(fields, "error", err)...)
		}
		return false, ctx.Err() == nil
	}
	if !found {
		return false, true
	}
	evidence, at, err := r.readNamedPull(ctx, pull, c)
	if !evidence.readAt.IsZero() {
		held.readAt = evidence.readAt
		r.rememberCurrentness(key, held)
	}
	if at != nil {
		return false, at.scope != githubapp.AppScope
	}
	if ctx.Err() != nil {
		return false, false
	}
	if err != nil {
		r.Logger.Warn("ci verify kept a running-suite hold: its named pull request read was inconclusive",
			append(append(fields, evidence.fields()...), "error", err)...)
		return false, true
	}
	if evidence.state == "open" && evidence.sha == head.SHA {
		return false, true
	}
	return r.finishRetirement(ctx, writer, request, fields, func(revision uint64) {
		held.retired = true
		r.rememberCurrentness(key, held)
		r.Logger.Info("ci verify retired an obsolete episode",
			append(append(fields, evidence.fields()...), "stop_revision", revision)...)
	})
}

func retirementFields(request contracts.CIVerifyRequest) []any {
	head := request.Head
	return []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA,
		"request", request.Revision, "episode", request.Episode, "stream", request.Stream}
}

// finishRetirement runs RetireVerify's stream and episode guards and deletes request only when the
// stop commits or the episode already ended. Before deleting, recordStop records and logs a newly
// proved retirement when supplied.
func (r *Reconciler) finishRetirement(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, fields []any, recordStop func(revision uint64)) (retired, goOn bool) {
	outcome, revision, err := writer.RetireVerify(ctx, request)
	if err != nil {
		r.Logger.Warn("ci verify did not retire an obsolete episode", append(fields, "error", err)...)
		return false, ctx.Err() == nil
	}
	if !retirementEndsEpisode(outcome) {
		return false, true
	}
	if recordStop != nil {
		recordStop(revision)
	}
	r.doneVerifying(ctx, writer, request)
	return true, true
}

// read answers one read request (Verify), and reports whether the pass goes on to the next: false
// when a limit on the App's budget stopped it, or the pass ended. Its calls to GitHub count under
// the verify loop's caller kind (verifyCaller), which answer tags, as a verify request's do.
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
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	var decided bool
	fail := func(what string, err error) {
		decided = true
		failed, retry := failure(&r.readFailed, key, failed, 0, request.Revision, now, err)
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
		// The pull request closed or merged, moved on to a head the row learned after the
		// listener asked, or replaced this head with a push: no settlement of this head is waited
		// on, and a read would buy nothing.
		decided = true
		r.doneReading(ctx, writer, request)
		return true
	}
	var c counts
	read := r.readRequested(ctx, writer, head, request.Created, &standing, &c, nil)
	r.readRequestCalls.Add(int64(c.restRequests))
	if !read.stopped && read.err == nil {
		decided = true
		delete(r.readFailed, key)
	}
	if ctx.Err() != nil {
		return false
	}
	if read.stopped {
		return read.goOn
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
// transaction that holds the lock of the pull request's head: the row that wins across the case
// spellings of the request's repository (authoritativeHead) decides, read before anything of it is
// tested, so neither the case of the request's name nor a second row under another case answers
// for the pull request. The head is not current where that row says the pull request closed or
// merged, where the head is a former head of it that it does not hold now, and where the row holds
// another head that it learned after the listener wrote the request (event_at after created, the
// request's own time; a verify request carries none): the pull request moved on. It is current
// where the row holds this head, where it holds another head it learned before the request and
// does not name this one a former head -- the row may be the older, as when the `synchronize`
// delivery of this head was lost, so the head is read -- and where Dispatch holds no row of it, a
// pull request no event of has reached Dispatch. A Reconciler with no Pool, a test's, reads every
// head.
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

// suiteJudgement is what judgeSuites makes of the check suites of one whole read of a head.
type suiteJudgement struct {
	// held names the first suite that holds the answer, "" where none does, and reason says why.
	held, reason string
	// readAgain is when the verify loop reads a held head again.
	readAgain time.Time
	// passed is each GitHub Actions suite that has not completed which the answer goes past.
	passed []passedSuite
	// runs is the run ids of each GitHub Actions suite that has not completed, by suite id.
	runs map[string][]string
}

// passedSuite is a GitHub Actions suite that has not completed which an answer goes past, and its
// newest change (suiteNewest).
type passedSuite struct {
	id     string
	newest time.Time
}

// judgeSuites judges whether the check suites of one whole read of a head, which began at now,
// hold the verify answer, suite by suite. A suite that has completed, or has no run in it
// (latest_check_runs_count not above zero), holds nothing: a suite another App leaves queued with
// no run of its own holds nothing in the record either. Another App's suite that has not completed
// and has runs holds, since no read shows that such an App has finished creating its checks.
//
// A GitHub Actions suite (githubActionsSlug) that has not completed holds while one of its runs on
// the head has not completed, and for actionsSuiteQuiet after its newest change (suiteNewest). Past
// that it holds only where seen, the run ids the head's last whole read found in the suite, lacks
// one of this read's: GitHub added a run since. Otherwise the answer goes past it (passed). Every
// suite is judged, so runs holds the run ids of every such suite, whichever suite holds. A GitHub
// Actions suite with no updated_at, or one of whose runs has no completed_at, holds too. The read
// refuses a suite with no id or status (githubapp.Client.CommitCheckSuites), so none reaches here.
//
// A held head is read again at the latest end of its holds, a quiet hold's end or verifyRetry
// after now for any other, and never later than verifyRetry after now. Suite and run ids are
// decimal strings; a run that names no suite belongs to none.
func judgeSuites(suites []github.CheckSuite, runs []github.CheckRun, seen map[string][]string, now time.Time) suiteJudgement {
	var judged suiteJudgement
	retry := now.Add(verifyRetry)
	// latest is the latest end of the holds met: a quiet hold's end, and retry for any other.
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

// runsBySuite is runs grouped by the id of the check suite each names (check_suite.id). A run that
// names none is left out.
func runsBySuite(runs []github.CheckRun) map[int64][]*github.CheckRun {
	bySuite := make(map[int64][]*github.CheckRun)
	for i := range runs {
		if id := runs[i].GetCheckSuite().GetID(); id != 0 {
			bySuite[id] = append(bySuite[id], &runs[i])
		}
	}
	return bySuite
}

// suiteNewest is the newest change of a check suite whose runs have all completed: the latest of
// its updated_at and its runs' completed_at. It answers false where one of them is missing.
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
