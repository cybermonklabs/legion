//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
package cireconcile

import (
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
	VerifyInterval = 5 * time.Second

	verifyPassTimeout = 30 * time.Second

	verifyRequestTimeout = 25 * time.Second

	ReadRequestInterval = time.Minute

	VerifyLease = "ci-verify"

	verifyRetry = time.Minute

	verifyRetryMax = 8 * time.Minute

	verifyCurrentnessInterval = 30 * time.Minute

	verifyForget = time.Hour

	VerifyCaller      = "ci_verify"
	actionsSuiteQuiet = 2 * time.Minute

	githubActionsSlug = "github-actions"
)

var verifyBackoff = retry.Backoff{Base: verifyRetry, Cap: verifyRetryMax}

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

func (r *Reconciler) Verify(ctx context.Context) time.Time {
	next := time.Now().Add(VerifyInterval)
	writer, err := r.Open()
	if err != nil {
		return next
	}
	requests, err := writer.VerifyRequests(ctx)
	if err != nil {
		r.Logger.Warn("ci verify did not list the verify requests", "error", err)
		return next
	}
	var reads []contracts.CIReadRequest
	if now := r.clock(); r.readsListedAt.IsZero() || now.Sub(r.readsListedAt) >= ReadRequestInterval {
		r.readsListedAt = now
		reads, err = writer.ReadRequests(ctx)
		if err != nil {
			r.Logger.Warn("ci verify did not list the read requests", "error", err)
			reads = nil
		}
	}
	r.forgetVerifyFailures()
	r.forgetVerifyCurrentness(requests)
	if len(requests) == 0 && len(reads) == 0 {
		return next
	}
	clock := r.deadlineClock()
	var began time.Time
	var timedOut bool
	answer := func(ctx context.Context) {
		began = clock.Now()
		pass, cancel := clock.WithTimeout(ctx, verifyPassTimeout)
		defer cancel()
		r.answer(ctx, pass, writer, requests, reads)
		timedOut = errors.Is(pass.Err(), context.DeadlineExceeded) && ctx.Err() == nil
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
	goOn     bool
	changed  bool
	standing headStanding
	pull     pullHead
}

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

func (r *Reconciler) verify(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) (goOn, read bool) {
	if r.verifyCurrentness[currentnessKey(request)].retired {
		r.finishRetirement(ctx, writer, request, retirementFields(request), nil, nil)
		return true, false
	}
	head, key := request.Head, verifyHeadKey(request.Head)
	now := r.clock()
	failed, held := r.verifyFailed[key]
	if held && failed.episode != request.Episode {
		held, failed = false, verifyFailure{suiteRuns: failed.suiteRuns}
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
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
	formerHead := func() {
		if !r.verifyFormer(ctx, writer, request, fields) {
			return
		}
		failed.episode, failed.revision, failed.at = request.Episode, request.Revision, now
		failed.failures = 0
		failed.retryAt = now.Add(verifyCurrentnessInterval)
		remember(&r.verifyFailed, key, failed)
		decided = true
	}
	fail := func(what string, err error) {
		decided = true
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
	requested := r.readRequested(ctx, writer, head, time.Time{}, standing, &c, func(answer headAnswer) {
		judged = judgeSuites(answer.suites, answer.runs, failed.suiteRuns, now)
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
		failed.episode, failed.revision, failed.at = request.Episode, request.Revision, now
		failed.failures = 0
		failed.retryAt = judged.readAgain
		remember(&r.verifyFailed, key, failed)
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
			delete(r.verifyFailed, key)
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
	r.Logger.Info("ci verify ended the episode of a former head", append(fields, "stop_revision", revision)...)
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

func (r *Reconciler) retireObsolete(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, pull pullHead, c *counts) (retired, goOn bool) {
	if ctx.Err() != nil {
		return false, false
	}
	if request.ClaimID == "" {
		return false, true
	}
	key := currentnessKey(request)
	held := r.verifyCurrentness[key]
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
		remember(&r.verifyCurrentness, key, held)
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
	}, func(revision uint64) {
		held.retired = true
		remember(&r.verifyCurrentness, key, held)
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
	ran, err = r.writeUnderHeadLock(ctx, head.Owner+"/"+head.Repo, number, head.SHA, check, func() {
		outcome, revision, writeErr = writer.RetireVerify(ctx, request)
	})
	if err == nil {
		err = writeErr
	}
	return
}

func (r *Reconciler) finishRetirement(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, fields []any, check func(pgx.Tx) (bool, error), recordStop func(revision uint64)) (retired, goOn bool) {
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
		recordStop(revision)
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

func judgeSuites(suites []github.CheckSuite, runs []github.CheckRun, seen map[string][]string, now time.Time) suiteJudgement {
	var judged suiteJudgement
	retry := now.Add(verifyRetry)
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
