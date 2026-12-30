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

	verifyPassTimeout = 30 * time.Second

	verifyRequestTimeout = 25 * time.Second

	VerifyLease = "ci-verify"

	verifyRetry = time.Minute

	verifyRetryMax = 8 * time.Minute

	verifyCurrentnessInterval = 30 * time.Minute

	// verifyForget is how long the verify loop remembers a head it failed on after its last
	// failure once no listing holds the request it failed on: an hour, past the ten minutes a
	// listener of an earlier release asked for one episode, writing its request again every two
	// minutes, so a request of an episode the loop gave up (permanentVerifyFailure) that such a
	// listener writes again is deleted unread rather than read anew. A listener of this release
	// writes no request again, and gives the episode up once the request is gone.
	verifyForget = time.Hour

	// VerifyCaller is the caller kind of every call to GitHub the verify loop makes to answer its
	// requests (githubrate.WithCaller), the verify requests' and the read requests' alike, which
	// answer tags: the rate reading and the GitHub series on /metrics count them apart from the
	// reconcile pass's own (githubreads.CIReconcile).
	VerifyCaller      = "ci_verify"
	actionsSuiteQuiet = 2 * time.Minute

	githubActionsSlug = "github-actions"

	verifyAnswerConcurrency = 8

	verifyLimitedAfter = 5 * time.Second

	verifyLimitedPlaces = 2
)

var verifyBackoff = retry.Backoff{Base: verifyRetry, Cap: verifyRetryMax}

type verifyFailure struct {
	episode          uint64
	revision         uint64
	stream           int64
	claimID          string
	failures         int
	retryAt          time.Time
	gaveUp           bool
	unmarked         bool
	at               time.Time
	placeHeld        time.Duration
	storageFailed    bool
	suiteRuns        map[string][]string
	limitUntil       time.Time
	deferredUntil    time.Time
	deferredRevision uint64
	deferredStream   int64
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
// re-run ended short of the runs GitHub counts in it.
//
// For a suite short in a later attempt (cistore.HeadRecord.ShortReruns) the answer also lists the
// jobs of its workflow run's latest attempt, once, and writes onto each check run it read the
// attempt GitHub gives the job of the same id. A re-run that keeps jobs of the attempt before is
// short so: GitHub gives each job it keeps a new id in the new attempt and sends no webhook of it,
// and the check run says nothing of its attempt. An attempt that starts between the two lists has
// other ids, so it places none of the runs read, and the head stays held. A job list GitHub
// refuses for good (a 403 that is no rate limit, a 404) is logged and leaves the runs unplaced:
// what was read is written, and the listener asks again on its own waits. Any other failure of the
// list has the head read again after the backoff, and is passed over in the same way once the
// request has failed rerunJobsTries times in a row, so a list that keeps failing is read only as
// long as the listener asks. A verify request passes it over at once: the settlement it holds back
// waits on no job's attempt. A rate limit is never passed over.
func (r *Reconciler) Verify(ctx context.Context) time.Time {
	clock, interval := r.deadlineClock(), r.every(VerifyInterval)
	next := clock.Now().Add(interval)
	writer, err := r.Open()
	if err != nil {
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
	now := r.clock()
	cutoff := now.Add(-verifyForget)
	pending := make(map[string]contracts.CIVerifyRequest, len(requests))
	for _, request := range requests {
		pending[verifyHeadKey(request.Head)] = request
	}
	for key, failed := range r.verifyFailed {
		if request, waiting := pending[key]; (!waiting || !failed.matches(request)) && failed.at.Before(cutoff) && !now.Before(failed.limitUntil) {
			delete(r.verifyFailed, key)
		}
	}
}

func (r *Reconciler) forgetReadFailures(reads []contracts.CIReadRequest) {
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	if len(r.readFailed) == 0 {
		return
	}
	now := r.clock()
	cutoff := now.Add(-verifyForget)
	pending := make(map[contracts.CIHead]readFailureKey, len(reads))
	for _, request := range reads {
		pending[request.Head] = readFailureIdentity(request)
	}
	for key, failed := range r.readFailed {
		if current, waiting := pending[key.head]; waiting && current != key || !waiting && failed.at.Before(cutoff) && !now.Before(failed.limitUntil) {
			delete(r.readFailed, key)
		}
	}
}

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
		waiting := r.waitingVerify(place.Request, place.At())
		waiting.alreadyAnswered = place.Answered
		queue.waiting = append(queue.waiting, waiting)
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
		if failed.revision != request.Revision && r.clock().Before(failed.limitUntil) {
			waiting.due = time.Time{}
		}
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
			answer = func(ctx context.Context) bool {
				if taken.alreadyAnswered {
					r.doneVerifying(ctx, writer, request)
					return true
				}
				return r.verify(ctx, writer, request)
			}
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
	at              time.Time
	due             time.Time
	tried           time.Time
	head            contracts.CIHead
	revision        uint64
	read            bool
	limited         bool
	taken           bool
	alreadyAnswered bool
	verify          contracts.CIVerifyRequest
	readRequest     contracts.CIReadRequest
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

func verifyHeadKey(head contracts.CIHead) string {
	return pullHead{owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA}.key()
}

// requestedRead is what readRequested answers for the head a request names: what GitHub answered,
// or, for a read that did not complete, what failed and its error, for the caller to back off or
// give up on (verifyFailure). stopped says a rate limit or the pass's own end stopped the read,
// which is no failure of the head's, and goOn then whether the pass goes on to the next request: a
// limit on one installation's budget costs that installation's heads alone, and a limit on the
// App's ends the pass. changed says the locked head rows refused the writes, and standing is what the
// rows said under the lock. pull is the head as a complete read reached it, with the token and
// scope of its installation, for a named-pull read of its pull request (retireObsolete).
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

func failure[K comparable](failures *map[K]verifyFailure, key K, failed verifyFailure, episode, revision uint64, now time.Time, held time.Duration, err error, retryOverride time.Duration) (verifyFailure, time.Duration) {
	failed.episode, failed.revision, failed.at, failed.placeHeld = episode, revision, now, held
	failed.storageFailed = false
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
	return failure(&r.verifyFailed, verifyHeadKey(request.Head), failed, request.Episode, request.Revision, now, held, err, r.VerifyEvery)
}

func (r *Reconciler) failReadAnswer(ctx context.Context, request contracts.CIReadRequest, failed verifyFailure, now time.Time, err error) (verifyFailure, time.Duration) {
	held := r.placeHeld(ctx)
	r.verifyMu.Lock()
	defer r.verifyMu.Unlock()
	key := readFailureIdentity(request)
	return failure(&r.readFailed, key, failed, 0, request.Revision, now, held, err, r.VerifyEvery)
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
	heldHead := heldKeyOf(head.Owner+"/"+head.Repo, head.Number, head.SHA)
	if at := r.heldStop(ctx, heldHead); at != nil {
		r.deferVerify(ctx, writer, request, failed, at.until, fields)
		return true
	}
	if held && failed.gaveUp {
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
	var decided bool
	// A former head's request that no retirement may end waits verifyCurrentnessInterval before its
	// next mark and attempt, as retireObsolete bounds its own reads.
	waitUntil := func(at time.Time) {
		failed.at = now
		failed.failures, failed.storageFailed = 0, false
		failed.retryAt = at
		r.rememberFailure(request, failed)
		decided = true
	}
	formerHead := func() {
		if r.verifyFormer(ctx, writer, request, fields) {
			waitUntil(now.Add(verifyCurrentnessInterval))
		}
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
		if !decided && judged.runs != nil && context.Cause(ctx) != errVerifyRequestTimeout {
			previous, _ := r.heldVerifyFailure(request)
			previous.suiteRuns, previous.at = judged.runs, r.clock()
			r.rememberFailure(request, previous)
		}
		return false
	}
	if requested.stopped {
		resultOf(ctx).stopped = true
		if until := holdUntil(requested.stop); !until.IsZero() {
			decided = true
			failed.at = now
			failed.failures, failed.storageFailed = 0, false
			r.noteHeld(heldHead, requested.stop)
			r.deferVerify(ctx, writer, request, failed, until, fields)
		}
		return requested.goOn()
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
		waitUntil(judged.readAgain)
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
			failed.deferredUntil = time.Time{}
			r.rememberFailure(request, failed)
		}
		retired, goesOn, at := r.retireObsolete(ctx, writer, request, requested.pull, &c)
		if retired {
			r.forgetFailure(&r.verifyFailed, key)
		} else if until := holdUntil(at); !until.IsZero() {
			r.noteHeld(heldHead, at)
			r.deferVerify(ctx, writer, request, failed, until, fields)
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

func (r *Reconciler) deferVerify(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, failed verifyFailure, until time.Time, fields []any) {
	if failed.deferredRevision == request.Revision && failed.deferredStream == request.Stream && !until.After(failed.deferredUntil) {
		return
	}
	if until.After(failed.limitUntil) {
		failed.limitUntil = until
	}
	if failed.at.IsZero() {
		failed.at = r.clock()
	}
	marked, err := writer.MarkDeferred(ctx, request.Head, request.Revision, request.Stream, until)
	if err != nil {
		failedStorageOperation(ctx)
		failed.retryAt = time.Time{}
		r.Logger.Warn("ci verify did not write that it defers its answer to a rate limit's end",
			append(fields, "until", until.UTC().Format(time.RFC3339), "error", err)...)
	} else {
		if !marked {
			r.Logger.Warn("ci verify wrote no deferral of its answer: the bucket holds no record of the head, or a hold of a later request",
				append(fields, "until", until.UTC().Format(time.RFC3339))...)
		}
		failed.deferredUntil, failed.deferredRevision, failed.deferredStream = until, request.Revision, request.Stream
		if until.After(failed.retryAt) {
			failed.retryAt = until
		}
	}
	r.rememberFailure(request, failed)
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
	ctx = githubapp.WithRequestObserver(ctx, func(githubapp.RequestAnswer) {
		evidence.readAt = r.clock()
	})
	body, status, header, err := r.GitHub.ReadLimited(githubapp.Unconditional(ctx), pull.token, path)
	evidence.status = status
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
	held := r.heldCurrentness(key)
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
		failedStorageOperation(ctx)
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
		r.rememberCurrentness(key, held)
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
		r.rememberCurrentness(key, held)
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

func (r *Reconciler) read(ctx context.Context, writer Writer, request contracts.CIReadRequest) (goOn bool) {
	head := request.Head
	now := r.clock()
	failed, held := r.heldReadFailure(request)
	if held && failed.gaveUp {
		r.doneReading(ctx, writer, request)
		return true
	}
	if held && now.Before(failed.due(request.Revision)) {
		return true
	}
	if r.heldStop(ctx, heldKeyOf(head.Owner+"/"+head.Repo, head.Number, head.SHA)) != nil {
		return true
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	var decided bool
	fail := func(what string, err error) {
		decided = true
		failed, retry := r.failReadAnswer(ctx, request, failed, now, err)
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
				fail("the read request ran out of time", errVerifyRequestTimeout)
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
		decided = true
		r.doneReading(ctx, writer, request)
		return true
	}
	var c counts
	read := r.readRequested(ctx, writer, head, request.Created, &standing, failed.failures+1 >= rerunJobsTries, &c, nil)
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
		result.stopped = true
		if until := holdUntil(read.stop); !until.IsZero() {
			failed.revision = request.Revision
			failed.at, failed.retryAt, failed.limitUntil = now, until, until
			r.verifyMu.Lock()
			remember(&r.readFailed, readFailureIdentity(request), failed)
			r.verifyMu.Unlock()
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
	result.answered = !result.storageFailed && !read.changed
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
