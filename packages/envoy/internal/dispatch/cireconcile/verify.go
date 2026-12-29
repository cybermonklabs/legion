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
	// VerifyInterval is the default interval at which the verify loop lists the CI store's
	// verify requests: a head a listener holds with ENVOY_CI_VERIFY on waits about this long,
	// and the head's GitHub read, before its settlement is published. A zero VerifyEvery uses
	// this default; a nonzero value replaces it (Reconciler.VerifyEvery).
	VerifyInterval = 5 * time.Second

	// verifyPassTimeout stops the pass from starting more requests, even with a growing queue.
	verifyPassTimeout = 30 * time.Second

	// A request admitted before the pass deadline gets its own budget, long
	// enough for the GitHub client's 20-second call timeout and a final write.
	verifyRequestTimeout = 25 * time.Second

	VerifyLease = "ci-verify"

	// verifyRetry is the default wait after the first failed answer of an episode before the
	// verify loop reads the head again: a repository whose token or read fails fails again at
	// once, and every five seconds would spend the App's budget on it. A minute rides out a
	// GitHub error or a NATS reconnect at the cost of one more read. A zero VerifyEvery uses
	// this wait; a nonzero value replaces it, including the wait after a held answer.
	verifyRetry = time.Minute

	// verifyRetryMax is the default longest wait before the verify loop retries a failed read.
	// With a zero VerifyEvery each failed answer of one episode doubles the wait from
	// verifyRetry up to it (verifyBackoff); a nonzero value replaces every wait with that
	// fixed duration. A request of the episode written again does not cut the wait short. With
	// the defaults, a GitHub or NATS outage costs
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
	// failure once no listing holds the request it failed on: an hour, past the ten minutes a
	// listener of an earlier release asked for one episode, writing its request again every two
	// minutes, so a request of an episode the loop gave up (permanentVerifyFailure) that such a
	// listener writes again is deleted unread rather than read anew. A listener of this release
	// writes no request again, and gives the episode up once the request is gone.
	verifyForget = time.Hour

	// readShortTries is how many reads more a read request costs where the read leaves its head
	// short of a completed suite's runs in the suite's first attempt (readShortAgain): GitHub can
	// list a job's check run some time after the suite completed, and the reads at 1, 2 and 4
	// minutes after the first (verifyRetryAfter) find it then. A head still short after them is
	// left to the listener's asks.
	readShortTries = 3
	// readShortForget is how long the verify loop remembers the reads more it spent on a head that
	// stays short (readShort), after the last of them: past the 6 hours the listener asks for such a
	// head after its last event, so each of those asks costs one read.
	readShortForget = 24 * time.Hour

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

	verifyAnswerConcurrency = 8

	verifyLimitedAfter = 5 * time.Second

	verifyLimitedPlaces = 2
)

// verifyBackoff is the schedule of the verify loop's reads again of a head it fails to read, read
// by the failed answers in a row of one episode (Ceiling): verifyRetry doubling up to
// verifyRetryMax.
var verifyBackoff = retry.Backoff{Base: verifyRetry, Cap: verifyRetryMax}

type verifyFailure struct {
	episode       uint64
	revision      uint64
	stream        int64
	claimID       string
	failures      int
	jobsFailures  int
	retryAt       time.Time
	gaveUp        bool
	unmarked      bool
	at            time.Time
	placeHeld     time.Duration
	storageFailed bool
	suiteRuns     map[string][]string
}

type readFailureKey struct {
	head     contracts.CIHead
	revision uint64
	created  int64
}

func readFailureIdentity(request contracts.CIReadRequest) readFailureKey {
	return readFailureKey{head: request.Head, revision: request.Revision, created: request.Created.UnixNano()}
}

func (f verifyFailure) matches(request contracts.CIVerifyRequest) bool {
	return f.episode == request.Episode && f.stream == request.Stream && f.claimID == request.ClaimID
}

func (f verifyFailure) due(revision uint64) time.Time {
	if f.gaveUp || f.failures == 0 && f.revision != revision {
		return time.Time{}
	}
	return f.retryAt
}

func (f verifyFailure) limited() bool {
	return (f.storageFailed || f.failures > 0 && !f.gaveUp) && f.placeHeld > verifyLimitedAfter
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

var errVerifyStartLate = errors.New("a limited request's budget would end after its pass")

func (r *Reconciler) every(def time.Duration) time.Duration { return cmp.Or(r.VerifyEvery, def) }

// Verify runs one leased pass over verify and read requests and returns when the next is due. A
// pass in which attempts failed, and at least as many as GitHub answered, leaves the lease free
// for VerifyInterval after its end, so another process can take it. A nonzero VerifyEvery, which
// only a test sets (the server's DISPATCH_TEST_LEASE_INTERVAL), replaces VerifyInterval, each wait
// after a failed answer, and verifyRetry as the longest wait after a held one.
//
// A read request (cistore's read requests): the listener holds the head on a run or a suite that
// has not finished, quiet long enough that the webhook of its end may be lost, or on a suite whose
// re-run ended short of the runs GitHub counts in it. Where Dispatch's own
// row of the pull request says it closed, merged or moved on to another head commit, nothing waits
// on the head, and the request is deleted with no GitHub read (openHead). Otherwise the answer
// reads the head whole and writes what it read, as a verify answer does, and deletes the request
// where the key still holds it at the revision listed (cistore.Writer.DoneReading). A run GitHub
// has finished then reaches the record and the head settles; one GitHub still runs leaves the
// record as it was, and the listener asks again later. A read whose write leaves the head short of
// a completed suite's runs in the suite's first attempt, as when GitHub lists a job's check run
// some time after the suite completed, keeps the request and reads the head again on the backoff,
// up to readShortTries reads more, and then leaves the head to the listener's asks
// (readShortAgain).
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
// the list has failed rerunJobsTries times for the request with no complete read between, so a list
// that keeps failing is read only as long as the listener asks; a failure before the list, as a
// token GitHub refused, spends none of those tries. A verify request passes it over at once: the
// settlement it holds back waits on no job's attempt. A rate limit is never passed over.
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
// GitHub answered, "ci verify wrote nothing of a held head it read". Every request to GitHub of a
// pass but its first waits Pace after the one before (answer), so a backlog of requests costs one
// installation, and all of them together, at most 60s/Pace + 1 requests in any minute and one more
// for each pass that starts.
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
// request of that episode unread. A read request is given up at its own revision alone, so a
// later read request of the head is read; and a read request whose token GitHub refused before
// the head read started is not given up, but read again after the backoff (read).
// A verify request given up first marks the issues that hold the head's pull request where it is
// still its open pull request's head, so the settler publishes the state the record holds rather
// than one the listener has not settled; a mark that fails leaves the request for the next pass.
//
// Verify touches nothing a reconcile pass takes up: it reads GitHub with the Reconciler's
// collaborators alone, so it runs beside a pass. Only its records of failed requests, of heads left
// short (readShort) and of currentness reads are kept between its passes, and one Verify runs at a
// time.
func (r *Reconciler) Verify(ctx context.Context) time.Time {
	clock, interval := r.deadlineClock(), r.every(VerifyInterval)
	next := clock.Now().Add(interval)
	writer, err := r.Open()
	if err != nil {
		// NATS is not connected, or the listener has not made the bucket: no request can be
		// read, and the next pass binds the writer again.
		return next
	}
	requests, listed := r.listVerifyRequests(ctx, writer)
	if !listed {
		return next
	}
	r.forgetVerifyFailures(requests)
	r.forgetVerifyCurrentness(requests)
	var began time.Time
	var timedOut, mostlyFailed bool
	answer := func(ctx context.Context, requests []contracts.CIVerifyRequest) {
		var places []verifyPlace
		var placeErr error
		var placing sync.WaitGroup
		if len(requests) > 0 {
			placing.Add(1)
			go func() {
				defer placing.Done()
				places, placeErr = writer.VerifyPlaces(ctx, requests)
			}()
		}
		reads, listed := r.listReads(ctx, writer)
		placing.Wait()
		if placeErr != nil {
			r.Logger.Warn("ci verify did not read where each of its requests stands; it places those it did not read by what it knew of them",
				"requests", len(requests), "error", placeErr)
		}
		if listed {
			r.forgetReadFailures(reads)
		}
		if len(requests) == 0 && len(reads) == 0 {
			return
		}
		queue := r.queueRequests(places, reads)
		began = clock.Now()
		pass, cancel := clock.WithTimeout(ctx, verifyPassTimeout)
		defer cancel()
		mostlyFailed = r.answer(ctx, pass, began.Add(verifyPassTimeout), writer, &queue)
		timedOut = errors.Is(pass.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	}
	if r.VerifyLeases == nil {
		answer(ctx, requests)
	} else {
		duty.Exclusive(ctx, nil, r.VerifyLeases, VerifyLease, time.Time{}, 0, func(ctx context.Context) {
			leased, _ := r.listVerifyRequests(ctx, writer)
			answer(ctx, leased)
		})
	}
	if timedOut {
		r.Logger.Warn("ci verify reached its pass deadline; unfinished requests stay queued",
			"timeout", verifyPassTimeout, "request_timeout", verifyRequestTimeout, "elapsed", clock.Now().Sub(began))
	}
	if mostlyFailed {
		return clock.Now().Add(interval)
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

func (r *Reconciler) listReads(ctx context.Context, writer Writer) ([]contracts.CIReadRequest, bool) {
	reads, err := writer.ReadRequests(ctx)
	if err != nil {
		r.Logger.Warn("ci verify did not list the read requests", "error", err)
		return nil, false
	}
	slices.SortFunc(reads, func(a, b contracts.CIReadRequest) int { return cmp.Compare(a.Revision, b.Revision) })
	return reads, true
}

func (r *Reconciler) forgetVerifyFailures(requests []contracts.CIVerifyRequest) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	if len(r.verifyFailed) == 0 {
		return
	}
	cutoff := r.clock().Add(-verifyForget)
	pending := make(map[string]contracts.CIVerifyRequest, len(requests))
	for _, request := range requests {
		pending[verifyHeadKey(request.Head)] = request
	}
	for key, failed := range r.verifyFailed {
		if request, waiting := pending[key]; (!waiting || !failed.matches(request)) && failed.at.Before(cutoff) {
			delete(r.verifyFailed, key)
		}
	}
}

func (r *Reconciler) forgetReadFailures(reads []contracts.CIReadRequest) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	shortCutoff := r.clock().Add(-readShortForget)
	for key, short := range r.readShort {
		if short.at.Before(shortCutoff) {
			delete(r.readShort, key)
		}
	}
	if len(r.readFailed) == 0 {
		return
	}
	cutoff := r.clock().Add(-verifyForget)
	pending := make(map[contracts.CIHead]readFailureKey, len(reads))
	for _, request := range reads {
		pending[request.Head] = readFailureIdentity(request)
	}
	for key, failed := range r.readFailed {
		if current, waiting := pending[key.head]; waiting && current != key || !waiting && failed.at.Before(cutoff) {
			delete(r.readFailed, key)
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

func (r *Reconciler) queueRequests(places []verifyPlace, reads []contracts.CIReadRequest) answerQueue {
	queue := answerQueue{waiting: make([]waitingRequest, 0, len(places)+len(reads))}
	for _, place := range places {
		queue.waiting = append(queue.waiting, r.waitingVerify(place.Request, place.At()))
	}
	for _, request := range reads {
		waiting := waitingRequest{at: request.Created, head: request.Head, revision: request.Revision, read: true, readRequest: request}
		if failed, held := r.heldReadFailure(request); held {
			waiting.due, waiting.limited, waiting.tried = failed.due(request.Revision), failed.limited(), failed.at
		}
		queue.waiting = append(queue.waiting, waiting)
	}
	slices.SortFunc(queue.waiting, compareWaiting)
	return queue
}

func (r *Reconciler) waitingVerify(request contracts.CIVerifyRequest, at time.Time) waitingRequest {
	waiting := waitingRequest{at: at, head: request.Head, revision: request.Revision, verify: request}
	if failed, held := r.heldVerifyFailure(request); held {
		waiting.due, waiting.limited, waiting.tried = failed.due(request.Revision), failed.limited(), failed.at
	}
	return waiting
}

func compareWaiting(a, b waitingRequest) int {
	return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.revision, b.revision))
}

func (r *Reconciler) answer(ctx, pass context.Context, passEnd time.Time, writer Writer, queue *answerQueue) (mostlyFailed bool) {
	ctx = githubrate.WithCaller(ctx, VerifyCaller)
	var stopped atomic.Bool
	goOn := func() bool {
		return !stopped.Load() && pass.Err() == nil && r.limited(pass, githubapp.AppScope) == nil && pass.Err() == nil
	}
	clock := r.deadlineClock()
	startBy := passEnd.Add(-verifyRequestTimeout)
	heads := &headAnswers{running: map[contracts.CIHead]bool{}}
	ended := make(chan bool, verifyAnswerConcurrency)
	var answers sync.WaitGroup
	var failed, answered atomic.Int64
	for {
		queue.collect(ended)
		limitedMay := !clock.Now().After(startBy)
		at := heads.next(queue, r.clock(), limitedMay)
		if at < 0 {
			if queue.busy == 0 {
				break
			}
			if hooks := r.hooks; hooks != nil && hooks.answersWait != nil {
				hooks.answersWait(queue.busy)
			}
			queue.end(<-ended)
			continue
		}
		if !goOn() {
			stopped.Store(true)
			break
		}
		taken := queue.take(at)
		answer := func(ctx context.Context) bool { return r.read(ctx, writer, taken.readRequest) }
		if !taken.read {
			request, written, held := r.newestRequest(writer, taken.verify)
			if !held {
				continue
			}
			if currentnessKey(request) != currentnessKey(taken.verify) {
				queue.requeue(r.waitingVerify(request, written))
				continue
			}
			answer = func(ctx context.Context) bool { return r.verify(ctx, writer, request) }
		}
		end := heads.begin(taken.head)
		queue.start(taken.limited)
		if hooks := r.hooks; hooks != nil && hooks.takenUp != nil {
			hooks.takenUp(taken.head, taken.read)
		}
		var limitedBy time.Time
		if taken.limited {
			limitedBy = startBy
		}
		requestCtx, done := r.requestBudget(ctx, limitedBy)
		var result attemptResult
		requestCtx = context.WithValue(requestCtx, attemptResultKey{}, &result)
		attemptAt := r.clock()
		answers.Add(1)
		go func() {
			defer answers.Done()
			goesOn := answer(requestCtx)
			r.finishAttempt(requestCtx, taken, attemptAt, result.storageFailed)
			switch {
			case result.answered:
				answered.Add(1)
			case result.stopped:
			case result.failed || result.storageFailed:
				failed.Add(1)
			}
			done()
			if !goesOn {
				stopped.Store(true)
			}
			end()
			ended <- taken.limited
		}()
	}
	answers.Wait()
	return failed.Load() > 0 && failed.Load() >= answered.Load()
}

type attemptResult struct {
	storageFailed bool
	failed        bool
	answered      bool
	stopped       bool
}

type attemptResultKey struct{}

func resultOf(ctx context.Context) *attemptResult {
	if result, ok := ctx.Value(attemptResultKey{}).(*attemptResult); ok {
		return result
	}
	return &attemptResult{}
}

func failedStorageOperation(ctx context.Context) {
	resultOf(ctx).storageFailed = true
}

func clearStorageFailure(ctx context.Context) {
	resultOf(ctx).storageFailed = false
}

func (r *Reconciler) finishAttempt(ctx context.Context, request waitingRequest, at time.Time, storageFailed bool) {
	if !storageFailed {
		return
	}
	held := r.placeHeld(ctx)
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	var failed verifyFailure
	var known bool
	if request.read {
		failed, known = r.readFailed[readFailureIdentity(request.readRequest)]
	} else {
		failed, known = r.verifyFailed[verifyHeadKey(request.head)]
		known = known && failed.matches(request.verify)
	}
	if !known {
		failed = verifyFailure{suiteRuns: failed.suiteRuns}
	} else if failed.failures == 0 && failed.revision != request.revision {
		failed.retryAt = time.Time{}
	}
	failed.at, failed.placeHeld, failed.storageFailed = at, held, true
	if request.read {
		failed.revision = request.readRequest.Revision
		remember(&r.readFailed, readFailureIdentity(request.readRequest), failed)
	} else {
		failed.episode, failed.revision = request.verify.Episode, request.verify.Revision
		failed.stream, failed.claimID = request.verify.Stream, request.verify.ClaimID
		remember(&r.verifyFailed, verifyHeadKey(request.head), failed)
	}
}

type waitingRequest struct {
	at          time.Time
	due         time.Time
	tried       time.Time
	head        contracts.CIHead
	revision    uint64
	read        bool
	limited     bool
	taken       bool
	verify      contracts.CIVerifyRequest
	readRequest contracts.CIReadRequest
}

type answerQueue struct {
	waiting     []waitingRequest
	first       int
	busy        int
	limitedBusy int
}

func (q *answerQueue) take(at int) waitingRequest {
	q.waiting[at].taken = true
	for q.first < len(q.waiting) && q.waiting[q.first].taken {
		q.first++
	}
	return q.waiting[at]
}

func (q *answerQueue) requeue(request waitingRequest) {
	at, _ := slices.BinarySearchFunc(q.waiting[q.first:], request, compareWaiting)
	q.waiting = slices.Insert(q.waiting, q.first+at, request)
}

func (q *answerQueue) start(limited bool) {
	q.busy++
	if limited {
		q.limitedBusy++
	}
}

func (q *answerQueue) end(limited bool) {
	q.busy--
	if limited {
		q.limitedBusy--
	}
}

func (q *answerQueue) collect(ended <-chan bool) {
	for q.busy == verifyAnswerConcurrency {
		q.end(<-ended)
	}
	for {
		select {
		case limited := <-ended:
			q.end(limited)
		default:
			return
		}
	}
}

type headAnswers struct {
	mu      sync.Mutex
	running map[contracts.CIHead]bool
}

func (h *headAnswers) next(queue *answerQueue, now time.Time, limitedMay bool) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	limitedFirst := limitedMay && queue.limitedBusy < verifyLimitedPlaces
	healthy, limited := -1, -1
	for at := queue.first; at < len(queue.waiting); at++ {
		request := &queue.waiting[at]
		switch {
		case request.taken || now.Before(request.due) || h.running[request.head]:
		case !request.limited:
			if !limitedFirst {
				return at
			}
			if healthy < 0 {
				healthy = at
			}
		case limitedMay && (limited < 0 || request.tried.Before(queue.waiting[limited].tried)):
			limited = at
		}
	}
	if limited >= 0 && (healthy < 0 || limitedFirst) {
		return limited
	}
	return healthy
}

func (h *headAnswers) begin(head contracts.CIHead) (end func()) {
	h.mu.Lock()
	h.running[head] = true
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.running, head)
		h.mu.Unlock()
	}
}

func (r *Reconciler) newestRequest(writer Writer, request contracts.CIVerifyRequest) (newest contracts.CIVerifyRequest, written time.Time, held bool) {
	newest, written, held, err := writer.VerifyRequest(request.Head)
	switch {
	case err != nil:
		return request, time.Time{}, true
	case !held:
		head := request.Head
		r.Logger.Debug("ci verify read nothing for a verify request answered or withdrawn since its listing",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision)
		return request, time.Time{}, false
	}
	return newest, written, true
}

// verifyHeadKey is the key the loop remembers head's failures under (pullHead.key).
func verifyHeadKey(head contracts.CIHead) string {
	return pullHead{owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA}.key()
}

// requestedRead is what readRequested answers for the head a request names: what GitHub answered,
// or, for a read that did not complete, what failed and its error, for the caller to back off or
// give up on (verifyFailure). unread says the failure came before the head read started (no token
// for the repository), so no read of the head ran; jobs says it was the list of a re-run's jobs
// (readRerunJobs), the one failure a read request counts toward that list's tries. stopped says a
// rate limit or the pass's own end stopped the read, which is no failure of the head's, and goOn
// then whether the pass goes on to the next request: a limit on one installation's budget costs
// that installation's heads alone, and a limit on the App's ends the pass. changed says the gate
// refused the writes (Verify), and standing is what the rows said under the lock. pull is the head
// as a complete read reached it, with the token and scope of its installation, for a named-pull
// read of its pull request (retireObsolete).
type requestedRead struct {
	what     string
	err      error
	unread   bool
	jobs     bool
	stopped  bool
	goOn     bool
	changed  bool
	standing headStanding
	pull     pullHead
}

func (r *Reconciler) readRequested(ctx context.Context, writer Writer, head contracts.CIHead, created time.Time, before *headStanding, lastTry bool, c *counts, answered func(headAnswer)) requestedRead {
	token, statuses, err := r.GitHub.RepositoryTokenWithStatuses(ctx, head.Owner, head.Repo)
	if at := r.stopAt(err, githubapp.AppScope); at != nil {
		return requestedRead{stopped: true, goOn: at.scope != githubapp.AppScope}
	}
	if err != nil {
		return requestedRead{what: "no token for the repository", err: err, unread: true}
	}
	scope := r.GitHub.TokenScope(token)
	if at := r.limited(ctx, scopes(scope)...); at != nil {
		return requestedRead{stopped: true, goOn: at.scope != githubapp.AppScope}
	}
	pull := pullHead{token: token, scope: scope, owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA, statuses: statuses}
	answer, err := r.readWhole(ctx, pull, c)
	jobs := false
	if err == nil {
		held, _ := writer.ReadHead(head.Owner, head.Repo, head.Number, head.SHA)
		err = r.readWorkflowRuns(ctx, pull, held, &answer, c)
		if err == nil {
			err = r.readRerunJobs(ctx, pull, held, lastTry, &answer, c)
			jobs = err != nil
		}
	}
	if err != nil {
		if at := r.stopAt(err, scope); at != nil {
			return requestedRead{stopped: true, goOn: at.scope != githubapp.AppScope}
		}
		if ctx.Err() != nil {
			return requestedRead{stopped: true}
		}
		return requestedRead{what: "GitHub's answer for the head was not read whole", err: err, jobs: jobs}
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

func failure[K comparable](failures *map[K]verifyFailure, key K, failed verifyFailure, episode, revision uint64, now time.Time, held time.Duration, permanent bool, retryOverride time.Duration) (verifyFailure, time.Duration) {
	failed.episode, failed.revision, failed.at, failed.placeHeld = episode, revision, now, held
	failed.storageFailed = false
	failed.failures++
	var retry time.Duration
	if permanent {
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

func (r *Reconciler) heldFailure(failures *map[string]verifyFailure, key string) (verifyFailure, bool) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	failed, held := (*failures)[key]
	return failed, held
}

func (r *Reconciler) heldVerifyFailure(request contracts.CIVerifyRequest) (verifyFailure, bool) {
	failed, held := r.heldFailure(&r.verifyFailed, verifyHeadKey(request.Head))
	if !held || !failed.matches(request) {
		return verifyFailure{suiteRuns: failed.suiteRuns}, false
	}
	return failed, true
}

func (r *Reconciler) heldReadFailure(request contracts.CIReadRequest) (verifyFailure, bool) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	failed, held := r.readFailed[readFailureIdentity(request)]
	return failed, held
}

func (r *Reconciler) rememberFailure(request contracts.CIVerifyRequest, failed verifyFailure) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	failed.episode, failed.revision = request.Episode, request.Revision
	failed.stream, failed.claimID = request.Stream, request.ClaimID
	remember(&r.verifyFailed, verifyHeadKey(request.Head), failed)
}

func (r *Reconciler) forgetFailure(failures *map[string]verifyFailure, key string) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	delete(*failures, key)
}

func (r *Reconciler) failAnswer(ctx context.Context, request contracts.CIVerifyRequest, failed verifyFailure, now time.Time, err error) (verifyFailure, time.Duration) {
	held := r.placeHeld(ctx)
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	failed.stream, failed.claimID = request.Stream, request.ClaimID
	return failure(&r.verifyFailed, verifyHeadKey(request.Head), failed, request.Episode, request.Revision, now, held, permanentVerifyFailure(err), r.VerifyEvery)
}

func (r *Reconciler) failReadAnswer(ctx context.Context, request contracts.CIReadRequest, failed verifyFailure, now time.Time, err error, unread bool) (verifyFailure, time.Duration) {
	held := r.placeHeld(ctx)
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	key := readFailureIdentity(request)
	return failure(&r.readFailed, key, failed, 0, request.Revision, now, held, permanentVerifyFailure(err) && !unread, r.VerifyEvery)
}

func (r *Reconciler) heldCurrentness(key verifyCurrentnessKey) verifyCurrentness {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	return r.verifyCurrentness[key]
}

func (r *Reconciler) rememberCurrentness(key verifyCurrentnessKey, held verifyCurrentness) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	remember(&r.verifyCurrentness, key, held)
}

// verify answers one verify request (Verify), and reports whether the pass goes on to the next:
// false when a limit on the App's budget stopped it, or the pass ended.
func (r *Reconciler) verify(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) (goOn bool) {
	if r.heldCurrentness(currentnessKey(request)).retired {
		r.finishRetirement(ctx, writer, request, retirementFields(request), nil, nil)
		return true
	}
	head, key := request.Head, verifyHeadKey(request.Head)
	now := r.clock()
	failed, held := r.heldVerifyFailure(request)
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	if held && failed.gaveUp {
		// An episode given up whose mark did not land is marked before its request goes.
		if failed.unmarked {
			if !r.markGivenUp(ctx, request, fields) {
				return true
			}
			failed.unmarked = false
			r.rememberFailure(request, failed)
		}
		r.doneVerifying(ctx, writer, request)
		return true
	}
	if held && now.Before(failed.due(request.Revision)) {
		// A failed head waits out its backoff, whichever request of the episode asks; a head whose
		// answer was held (judgeSuites) waits until its readAgain, and is read at once when its
		// request is written again.
		return true
	}
	// Cleanup after a recorded outcome must not turn it into a failed answer.
	var decided bool
	// A former head's request that no retirement may end waits verifyCurrentnessInterval before its
	// next mark and attempt, as retireObsolete bounds its own reads.
	formerHead := func() {
		if !r.verifyFormer(ctx, writer, request, fields) {
			return
		}
		failed.at = now
		failed.failures, failed.storageFailed = 0, false
		failed.retryAt = now.Add(verifyCurrentnessInterval)
		r.rememberFailure(request, failed)
		decided = true
	}
	fail := func(what string, err error) {
		decided = true
		failed, retry := r.failAnswer(ctx, request, failed, now, err)
		if failed.gaveUp {
			r.Logger.Error("ci verify gave up an episode: no later read of the head mends its failure",
				append(fields, "reason", what, "failures", failed.failures, "error", err)...)
			if !r.markGivenUp(ctx, request, fields) {
				failed.unmarked = true
				r.rememberFailure(request, failed)
				return
			}
			r.doneVerifying(ctx, writer, request)
			return
		}
		resultOf(ctx).failed = true
		r.Logger.Warn("ci verify did not answer a verify request: "+what,
			append(fields, "failures", failed.failures, "retry_in", retry.String(), "error", err)...)
	}
	defer func() {
		switch context.Cause(ctx) {
		case errVerifyRequestTimeout:
			if !decided && !r.heldCurrentness(currentnessKey(request)).retired {
				fail("the verify request ran out of time", errVerifyRequestTimeout)
			}
			goOn = true
		case errVerifyStartLate:
			goOn = true
		}
	}()
	var standing *headStanding
	if read, err := r.openHead(ctx, r.Pool, head, time.Time{}); err == nil {
		if read.former {
			formerHead()
			return true
		}
		standing = &read
	} else {
		failedStorageOperation(ctx)
		r.Logger.Warn("ci verify did not read what a held head stands at; it answers the request with no check of the rows before its read", append(fields, "error", err)...)
	}
	var c counts
	// The answer is written under the same lock as what GitHub answered (readRequested), once no
	// check suite of the head holds it (judgeSuites). now was read before the GitHub read, so a read
	// judged past a suite's quiet time began after it ended. The run ids are kept before the answer
	// is written, so a write that fails keeps them for the next read too.
	var judged suiteJudgement
	var unanswered error
	requested := r.readRequested(ctx, writer, head, time.Time{}, standing, true, &c, func(answer headAnswer) {
		judged = judgeSuites(answer.suites, answer.runs, failed.suiteRuns, now, r.every(verifyRetry))
		failed.suiteRuns = judged.runs
		if judged.held != "" {
			return
		}
		var stamped bool
		stamped, unanswered = writer.MarkVerified(ctx, head, request.Revision, request.Stream)
		if unanswered == nil {
			decided = true
			resultOf(ctx).answered = stamped
			r.forgetFailure(&r.verifyFailed, key)
		}
	})
	if ctx.Err() != nil {
		// Keep the suites we judged even if writing the answer was interrupted.
		if !decided && judged.runs != nil && context.Cause(ctx) != errVerifyRequestTimeout {
			previous, _ := r.heldVerifyFailure(request)
			previous.suiteRuns, previous.at = judged.runs, r.clock()
			r.rememberFailure(request, previous)
		}
		return false
	}
	if requested.stopped {
		resultOf(ctx).stopped = true
		return requested.goOn
	}
	if requested.err != nil {
		fail(requested.what, requested.err)
		return true
	}
	if requested.changed {
		if requested.standing.former {
			formerHead()
			return true
		}
		decided = true
		r.Logger.Info("ci verify wrote nothing of a head it read: its pull request moved on while GitHub answered", fields...)
		return true
	}
	if judged.held != "" {
		// GitHub may still be filling the head (judgeSuites). The runs read are written, and no
		// answer is, so the head is not announced on runs GitHub is about to add to. This is no
		// failure of the read; the head is read again at judged.readAgain, or at once when its
		// request is written again. The hold is written on the record (cistore.Writer.MarkHeld), so
		// the listener waiting on the request logs no ERROR of a head GitHub still runs; where the
		// hold fails or changes no record, the listener counts that look as one with no answer,
		// and a WARN says so.
		failed.at = now
		failed.failures, failed.storageFailed = 0, false
		failed.retryAt = judged.readAgain
		r.rememberFailure(request, failed)
		decided = true
		r.Logger.Info("ci verify held its answer: GitHub still runs a check suite of the head",
			append(fields, "suite", judged.held, "reason", judged.reason, "retry_in", judged.readAgain.Sub(now).String())...)
		switch marked, err := writer.MarkHeld(ctx, head, request.Revision, request.Stream); {
		case err != nil:
			failedStorageOperation(ctx)
			r.Logger.Warn("ci verify did not write its held answer", append(fields, "error", err)...)
		case !marked:
			r.Logger.Warn("ci verify wrote no hold of its held answer: the bucket holds no record of the head, or a hold of a later request", fields...)
		default:
			resultOf(ctx).answered = true
		}
		retired, goesOn := r.retireObsolete(ctx, writer, request, requested.pull, &c)
		if retired {
			r.forgetFailure(&r.verifyFailed, key)
		}
		return goesOn
	}
	if unanswered != nil {
		fail("the answer was not written", unanswered)
		return true
	}
	r.doneVerifying(ctx, writer, request)
	for _, suite := range judged.passed {
		r.Logger.Info("ci verify answered past an open GitHub Actions suite whose runs all completed",
			append(fields, "suite", suite.id, "newest_change", suite.newest.UTC().Format(time.RFC3339))...)
	}
	return true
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
		failedStorageOperation(ctx)
		r.Logger.Warn("ci verify did not end the episode of a former head; it tries again at its next pass", append(fields, "error", err)...)
		return false
	}
	if !ran {
		return false
	}
	if !retirementStopped(outcome) {
		if err := r.markPullRequest(ctx, r.Pool, head.Owner+"/"+head.Repo, number, ""); err != nil {
			failedStorageOperation(ctx)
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
	ended := r.heldCurrentness(key)
	ended.retired = true
	r.rememberCurrentness(key, ended)
	if retirementStopped(outcome) {
		r.Logger.Info("ci verify ended the episode of a former head", append(fields, "stop_revision", revision)...)
	} else {
		r.Logger.Info("ci verify found the episode of a former head already ended", fields...)
	}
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
		failedStorageOperation(ctx)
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
	ctx = githubapp.WithRequestObserver(ctx, func(githubapp.RequestAnswer) {
		evidence.readAt = r.clock()
	})
	body, status, header, err := r.GitHub.Read(githubapp.Unconditional(ctx), pull.token, path)
	evidence.status = status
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
	number, err := strconv.Atoi(head.Number)
	if err != nil || number <= 0 || r.Pool == nil {
		return false, true
	}
	repo := head.Owner + "/" + head.Repo
	before, found, err := authoritativeHead(ctx, r.Pool, repo, number, head.SHA)
	if err != nil {
		failedStorageOperation(ctx)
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
	return r.finishRetirement(ctx, writer, request, fields, func(tx pgx.Tx) (bool, error) {
		after, found, err := authoritativeHead(ctx, tx, repo, number, head.SHA)
		return found && after.sameHeadVersion(before), err
	}, func(outcome retirementOutcome, revision uint64) {
		held.retired = true
		r.rememberCurrentness(key, held)
		if !retirementStopped(outcome) {
			r.Logger.Info("ci verify found an obsolete episode already ended", append(fields, evidence.fields()...)...)
			return
		}
		r.Logger.Info("ci verify retired an obsolete episode",
			append(append(fields, evidence.fields()...), "stop_revision", revision)...)
	})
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

// finishRetirement runs RetireVerify's stream and episode guards and deletes request only when the
// stop commits or the episode already ended. Before deleting, recordStop records and logs a newly
// proved retirement when supplied.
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
		failedStorageOperation(ctx)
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

// read answers one read request (Verify), and reports whether the pass goes on to the next: false
// when a limit on the App's budget stopped it, or the pass ended. Its calls to GitHub count under
// the verify loop's caller kind (verifyCaller), which answer tags, as a verify request's do. A
// failure no later read mends gives the request up at its own revision; a failure before the head
// read started (requestedRead.unread), as GitHub refusing the token of a repository the App is no
// longer installed on, gives up nothing: no read served the due the request stands for, so it waits
// out the backoff and is read once access is back. Only a failed list of a re-run's jobs spends
// that list's tries (verifyFailure.jobsFailures), so a request GitHub refused a token first still
// reads the list rerunJobsTries times before passing it over. A read that leaves its head short of
// a completed suite's runs in the suite's first attempt keeps the request for a read again on the
// backoff (readShortAgain).
func (r *Reconciler) read(ctx context.Context, writer Writer, request contracts.CIReadRequest) (goOn bool) {
	head := request.Head
	now := r.clock()
	key := verifyHeadKey(head)
	failed, held := r.heldReadFailure(request)
	if held && failed.gaveUp {
		r.doneReading(ctx, writer, request)
		return true
	}
	if held && now.Before(failed.due(request.Revision)) {
		return true
	}
	r.verifyMu.Lock()
	short, shortHeld := r.readShort[key]
	r.verifyMu.Unlock()
	if shortHeld && now.Before(short.retryAt) {
		return true
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	var decided bool
	fail := func(what string, err error, unread bool) {
		decided = true
		failed, retry := r.failReadAnswer(ctx, request, failed, now, err, unread)
		if failed.gaveUp {
			r.Logger.Error("ci verify gave up a read request: no later read of the head mends its failure",
				append(fields, "reason", what, "failures", failed.failures, "error", err)...)
			r.doneReading(ctx, writer, request)
			return
		}
		resultOf(ctx).failed = true
		r.Logger.Warn("ci verify did not answer a read request: "+what,
			append(fields, "failures", failed.failures, "retry_in", retry.String(), "error", err)...)
	}
	defer func() {
		switch context.Cause(ctx) {
		case errVerifyRequestTimeout:
			if !decided {
				fail("the read request ran out of time", errVerifyRequestTimeout, false)
			}
			goOn = true
		case errVerifyStartLate:
			goOn = true
		}
	}()
	standing, err := r.openHead(ctx, r.Pool, head, request.Created)
	if err != nil {
		failedStorageOperation(ctx)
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
	read := r.readRequested(ctx, writer, head, request.Created, &standing, failed.jobsFailures+1 >= rerunJobsTries, &c, nil)
	r.readRequestCalls.Add(int64(c.restRequests))
	if !read.stopped && read.err == nil {
		decided = true
		r.verifyMu.Lock()
		delete(r.readFailed, readFailureIdentity(request))
		r.verifyMu.Unlock()
	}
	result := resultOf(ctx)
	if ctx.Err() != nil {
		result.failed = decided
		return false
	}
	if read.stopped {
		return read.goOn
	}
	if read.err != nil {
		if read.jobs {
			failed.jobsFailures++
		}
		fail(read.what, read.err, read.unread)
		return true
	}
	r.readRequestsRead.Add(1)
	result.answered = !result.storageFailed && !read.changed
	if read.changed {
		r.doneReading(ctx, writer, request)
		r.Logger.Info("ci verify wrote nothing of a held head it read: its pull request moved on while GitHub answered",
			append(fields, "requests", c.restRequests)...)
		return true
	}
	// Its requests are on this line too: a process that answers read requests and runs no pass
	// writes no pass line to count them on.
	r.Logger.Info("ci verify read a held head from GitHub", append(fields, "requests", c.restRequests)...)
	if !r.readShortAgain(writer, head, key, now, fields) {
		r.doneReading(ctx, writer, request)
	}
	return true
}

// readShortAgain answers whether a read request whose read wrote its head stays in the bucket for a
// read again: where the record after the write holds the head short of a completed suite's runs in
// the suite's first attempt (cistore.HeadRecord.ShortFirstAttempts), as when GitHub lists a job's
// check run some time after the suite completed. Such a head is read again on the backoff
// (verifyRetryAfter, or VerifyEvery), with no webhook between, up to readShortTries reads more. A
// head still short after them is logged with what each suite lacks, and left to the listener's
// asks, which go on on the doubling wait for 6 hours after its last event (cistore's
// readAsk.next): its request is deleted. The reads more are counted by head, whatever request they
// answer, and forgotten readShortForget after the last read (forgetVerifyFailures), so each later
// ask costs one read. A head no longer short forgets them at once. A record that cannot be read
// back keeps nothing: the request is deleted, and the listener asks again.
func (r *Reconciler) readShortAgain(writer Writer, head contracts.CIHead, key string, now time.Time, fields []any) bool {
	record, err := writer.ReadHeadFromLeader(head.Owner, head.Repo, head.Number, head.SHA)
	if err != nil {
		r.Logger.Warn("ci verify did not read back the record of a held head it read; it leaves the head to the listener's asks", append(fields, "error", err)...)
		return false
	}
	short := record.ShortFirstAttempts(r.VerdictAppID)
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	if len(short) == 0 {
		delete(r.readShort, key)
		return false
	}
	suites := make([]string, 0, len(short))
	for _, suite := range short {
		suites = append(suites, fmt.Sprintf("suite %s holds %d of %d runs", suite.ID, suite.Held, suite.Counted))
	}
	tries := r.readShort[key]
	tries.at = now
	if tries.failures >= readShortTries {
		remember(&r.readShort, key, tries)
		r.Logger.Warn("ci verify read a head GitHub still lists short of a suite's runs; it leaves the head to the listener's asks",
			append(fields, "reads_again", tries.failures, "suites", suites)...)
		return false
	}
	tries.failures++
	retry := r.every(verifyRetryAfter(tries.failures))
	tries.retryAt = now.Add(retry)
	remember(&r.readShort, key, tries)
	r.Logger.Info("ci verify read a head GitHub lists short of a suite's runs; it reads the head again",
		append(fields, "reads_again", tries.failures, "retry_in", retry.String(), "suites", suites)...)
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

func (r *Reconciler) doneVerifying(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) {
	head := request.Head
	if err := writer.DoneVerifying(ctx, request); err != nil {
		failedStorageOperation(ctx)
		r.Logger.Warn("ci verify did not delete a verify request",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision, "error", err)
		return
	}
	clearStorageFailure(ctx)
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	key := verifyHeadKey(head)
	if failed, held := r.verifyFailed[key]; held && failed.matches(request) && failed.revision == request.Revision {
		if failed.gaveUp {
			failed.storageFailed = false
			r.verifyFailed[key] = failed
		} else {
			delete(r.verifyFailed, key)
		}
	}
}

func (r *Reconciler) doneReading(ctx context.Context, writer Writer, request contracts.CIReadRequest) {
	head := request.Head
	if err := writer.DoneReading(ctx, request); err != nil {
		failedStorageOperation(ctx)
		r.Logger.Warn("ci verify did not delete a read request",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision, "error", err)
		return
	}
	clearStorageFailure(ctx)
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	key := readFailureIdentity(request)
	if failed, held := r.readFailed[key]; held {
		if failed.gaveUp {
			failed.storageFailed = false
			r.readFailed[key] = failed
		} else {
			delete(r.readFailed, key)
		}
	}
}

// verifyRetryAfter is the default wait after the failures-th failed answer in a row of one
// episode: verifyRetry, doubled at each failure after the first, up to verifyRetryMax
// (verifyBackoff). The verify loop uses it when VerifyEvery is zero; a nonzero value replaces each
// wait with that duration.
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
// A held head is read again at the latest end of its holds, a quiet hold's end or wait after now
// for any other, and never later than wait after now: the verify loop passes verifyRetry, or a
// nonzero VerifyEvery in its place. Suite and run ids are decimal strings; a run that names no
// suite belongs to none.
func judgeSuites(suites []github.CheckSuite, runs []github.CheckRun, seen map[string][]string, now time.Time, wait time.Duration) suiteJudgement {
	var judged suiteJudgement
	retry := now.Add(wait)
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
