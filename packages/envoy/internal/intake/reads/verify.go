package reads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
)

const (
	// verifyRetry is how long the reads leave a head after the first failed answer of an episode
	// before they read it again, as Dispatch's verify loop does.
	verifyRetry = time.Minute
	// verifyRetryMax is the longest the reads leave a head they fail to read: the wait after each
	// failed answer of one episode doubles from verifyRetry up to it.
	verifyRetryMax = 8 * time.Minute
	// CurrentnessInterval bounds this process's reads of one held request's own pull request while
	// GitHub still runs a check suite of its head (R10 rule 2): a new process reads once at its
	// first pass.
	CurrentnessInterval = 30 * time.Minute
	// verifyForget is how long the reads remember a head they failed on after its last failure.
	verifyForget = time.Hour
)

// The lines of repair C, each at INFO with its evidence.
const (
	// RetiredLine is the line of each retirement of an obsolete verify episode.
	RetiredLine = "intake reads retired an obsolete verify episode"
	// RestoredLine is the line of each stop the reads cleared for a head current again.
	RestoredLine = "intake reads restored a stopped head"
	// HeldLine is the line of a verify answer held while GitHub still runs a check suite of the
	// head.
	HeldLine = "intake reads held a verify answer: GitHub still runs a check suite of the head"
)

// verifyFailure is what the reads remember of a head they could not answer: the bucket stream,
// settlement episode and request revision they failed at, how many answers of that episode failed
// in a row, when they read the head again, whether they gave the episode up, and when they last failed.
type verifyFailure struct {
	stream   int64
	episode  uint64
	revision uint64
	failures int
	retryAt  time.Time
	gaveUp   bool
	at       time.Time
}

// currentnessKey binds a currentness read to one request, never just its head or episode: a bucket
// made again may repeat its revisions, so its stream is part of the key.
type currentnessKey struct {
	head     contracts.CIHead
	revision uint64
	episode  uint64
	stream   int64
}

// currentness is what the memo keeps of one request: when its pull request was last read, failed
// reads included, and whether its retirement committed before its delete failed.
type currentness struct {
	readAt  time.Time
	retired bool
}

func keyOf(request contracts.CIVerifyRequest) currentnessKey {
	return currentnessKey{head: request.Head, revision: request.Revision, episode: request.Episode, stream: request.Stream}
}

// headKey is the key the reads remember a head's failures under.
func headKey(head contracts.CIHead) string {
	return head.Owner + "/" + head.Repo + "#" + head.Number + "@" + head.SHA
}

// errWriteNotLanded is the failure of a read whose write of what GitHub answered did not land.
var errWriteNotLanded = errors.New("the CI store did not take a write of what GitHub answered")

// forgetFailures drops every failed head whose last failure is verifyForget old.
func (r *Reads) forgetFailures(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cutoff := now.Add(-verifyForget)
	for _, failures := range []map[string]verifyFailure{r.verifyFailed, r.readFailed} {
		for key, failed := range failures {
			if failed.at.Before(cutoff) {
				delete(failures, key)
			}
		}
	}
}

// forgetCurrentness bounds the memo, and the answered requests, by the requests the watch still
// holds: a successor's revision, episode or stream gets its own read, even at the same head.
func (r *Reads) forgetCurrentness(requests []contracts.CIVerifyRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := make(map[currentnessKey]bool, len(requests))
	for _, request := range requests {
		held[keyOf(request)] = true
	}
	for key := range r.currentness {
		if !held[key] {
			delete(r.currentness, key)
		}
	}
	for key := range r.answered {
		if !held[key] {
			delete(r.answered, key)
		}
	}
}

// answeredBefore reports whether this process deleted request at its revision, episode and stream
// (Reads.answered), so a listing that still holds it reads no copy the bucket no longer has.
func (r *Reads) answeredBefore(request contracts.CIVerifyRequest) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.answered[keyOf(request)]
	return ok
}

// failure records one failed answer of a request at now in failures, keyed by key, and returns
// the memo with its give-up decision and next read time. The caller holds r.mu.
func failure(failures map[string]verifyFailure, key string, failed verifyFailure, stream int64, episode, revision uint64, now time.Time, err error) verifyFailure {
	failed.stream, failed.episode, failed.revision, failed.at = stream, episode, revision, now
	failed.failures++
	if permanent(err) {
		failed.gaveUp = true
	} else {
		failed.retryAt = now.Add(retryAfter(failed.failures))
	}
	failures[key] = failed
	return failed
}

// retryAfter is how long the reads leave a head after the failures-th failed answer in a row of one
// episode: verifyRetry, doubled at each failure after the first, up to verifyRetryMax.
func retryAfter(failures int) time.Duration {
	retry := verifyRetry
	for i := 1; i < failures && retry < verifyRetryMax; i++ {
		retry *= 2
	}
	return min(retry, verifyRetryMax)
}

// fields are the fields of a line about head's request at revision.
func fields(head contracts.CIHead, revision uint64) []any {
	return []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", revision}
}

// readRequested reads head from GitHub whole and writes what it read, and answers the answer with
// the head's client, for a possible read of its pull request. A read that did not complete answers
// what failed and its error. stopped says a limit (HeldError), a grant that is no longer live, or
// the reads' own end stopped the read, which is no failure of the head's.
func (r *Reads) readRequested(ctx context.Context, writer Writer, head contracts.CIHead) (answer Answer, client *github.Client, what string, err error, stopped bool) {
	client, _, err = r.config.GitHub.Client(head.Owner, head.Repo)
	if err != nil {
		return Answer{}, nil, "", nil, true
	}
	answer, err = r.heads.ReadWhole(ctx, client, head, writer, r.config.Clock.Now)
	if err != nil {
		if _, held := Held(err); held || ctx.Err() != nil {
			return Answer{}, client, "", nil, true
		}
		return Answer{}, client, "GitHub's answer for the head was not read whole", err, false
	}
	if _, ok := r.heads.Record(ctx, writer, head, answer); !ok {
		return Answer{}, client, "a write of what GitHub answered did not land", errWriteNotLanded, false
	}
	return answer, client, "", nil, false
}

// verify answers one verify request: it reads the head whole and writes what it read, then writes
// the request's revision as the record's verified revision and deletes the request where the key
// still holds it at that revision. A head GitHub still runs a check suite of with runs in it is
// written but not answered, but for the verify-only exception: where each such suite is GitHub
// Actions' and the quiet comparison (compareActions) finds the same check runs and jobs, each
// concluded, in a second whole read, with GitHub's newest change at least ActionsQuiet old, the
// request is answered and deleted. Only for a head still held may a fresh read of its own pull
// request prove the episode obsolete and stop it without answering (retireObsolete). A failed
// answer is read again after retryAfter; a failure no later read mends gives the request up at
// once, with one ERROR.
func (r *Reads) verify(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) {
	r.mu.Lock()
	retired := r.currentness[keyOf(request)].retired
	r.mu.Unlock()
	if retired {
		// The stop committed before an earlier delete failed. The stream and episode guards are
		// checked again through RetireVerify before only this exact revision is deleted.
		r.finishRetirement(ctx, writer, request, retirementFields(request), nil)
		return
	}
	head, key := request.Head, headKey(request.Head)
	now := r.config.Clock.Now()
	r.mu.Lock()
	failed, held := r.verifyFailed[key]
	r.mu.Unlock()
	if held && (failed.stream != request.Stream || failed.episode != request.Episode) {
		// A new stream or settlement episode of the head is asked afresh, whatever the last one met.
		held, failed = false, verifyFailure{}
	}
	if held && failed.gaveUp {
		r.doneVerifying(ctx, writer, request)
		return
	}
	if held && now.Before(failed.retryAt) && (failed.failures > 0 || failed.revision == request.Revision) {
		// A failed head waits out its backoff, whichever request of the episode asks; a head whose
		// answer was held (runningSuite) is read at once when its request is written again.
		return
	}
	lineFields := fields(head, request.Revision)
	answer, client, what, err, stopped := r.readRequested(ctx, writer, head)
	if stopped {
		return
	}
	if err != nil {
		r.verifyFailedAnswer(ctx, writer, request, failed, what, err, now, lineFields)
		return
	}
	if suite := runningSuite(answer.Suites); suite != "" {
		compared, comparisonErr := r.compareActions(ctx, writer, client, head, &answer)
		answer = Answer{}
		if comparisonErr == nil {
			// Keep the pre-read tuple at the mutation and delete boundaries. A refused comparison
			// is not an already-recorded answer and must authorize neither deletion nor logging.
			var outcome cistore.VerifyComparison
			var err error
			if len(compared) == 0 {
				// Every candidate completed normally in the fresh whole read.
				_, err = writer.MarkVerified(ctx, head, request.Revision, request.Stream)
				if err == nil {
					outcome = cistore.VerifyComparisonAnswered
				}
			} else {
				outcome, err = writer.MarkVerifyComparison(ctx, request)
			}
			if err == nil && (outcome == cistore.VerifyComparisonRecorded || outcome == cistore.VerifyComparisonAnswered) {
				r.mu.Lock()
				delete(r.verifyFailed, key)
				r.mu.Unlock()
				for _, snapshot := range compared {
					r.config.Logger.Info(ActionsAnsweredLine, snapshot.fields(request)...)
				}
				r.doneVerifying(ctx, writer, request)
				return
			}
			comparisonErr = err
		}
		if comparisonErr != nil && !errors.Is(comparisonErr, errActionsHeld) {
			r.config.Logger.Warn("intake reads kept an Actions running-suite hold",
				append(lineFields, "suite", suite, "error", comparisonErr.Error())...)
		}
		// GitHub is still filling the head: the runs read are written, and no answer is, so the
		// head is not announced on runs GitHub is about to add to. The head is read again after
		// verifyRetry, or at once when its request is written again.
		r.mu.Lock()
		r.verifyFailed[key] = verifyFailure{stream: request.Stream, episode: request.Episode, revision: request.Revision, at: now, retryAt: now.Add(verifyRetry)}
		r.mu.Unlock()
		r.config.Logger.Info(HeldLine, append(lineFields, "suite", suite)...)
		if r.retireObsolete(ctx, writer, request, client) {
			r.mu.Lock()
			delete(r.verifyFailed, key)
			r.mu.Unlock()
		}
		return
	}
	if _, err := writer.MarkVerified(ctx, head, request.Revision, request.Stream); err != nil {
		r.verifyFailedAnswer(ctx, writer, request, failed, "the answer was not written", err, now, lineFields)
		return
	}
	r.mu.Lock()
	delete(r.verifyFailed, key)
	r.mu.Unlock()
	r.doneVerifying(ctx, writer, request)
}

// verifyFailedAnswer records a failed answer of request, and gives the episode up where no later
// read mends its failure.
func (r *Reads) verifyFailedAnswer(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, failed verifyFailure, what string, err error, now time.Time, lineFields []any) {
	r.mu.Lock()
	failed = failure(r.verifyFailed, headKey(request.Head), failed, request.Stream, request.Episode, request.Revision, now, err)
	r.mu.Unlock()
	if failed.gaveUp {
		r.config.Logger.Error("intake reads gave up a verify episode: no later read of the head mends its failure",
			append(lineFields, "reason", what, "failures", failed.failures, "error", err.Error())...)
		r.doneVerifying(ctx, writer, request)
		return
	}
	r.config.Logger.Warn("intake reads did not answer a verify request: "+what,
		append(lineFields, "failures", failed.failures, "retry_in", failed.retryAt.Sub(now).String(), "error", err.Error())...)
}

// pullRead is the evidence of one read of a pull request by its own number. A usable read has a
// matching number, an open or closed state and a head SHA. readAt is set for every read GitHub was
// sent, a failed one included, and not for one a limit or the reads' end kept from being sent.
type pullRead struct {
	readAt time.Time
	number int64
	status int
	state  string
	sha    string
}

func (p pullRead) fields() []any {
	return []any{"pull_read_at", p.readAt.UTC(), "pull_status", p.status, "pull_number", p.number,
		"pull_state", p.state, "pull_head_sha", p.sha}
}

// readPull reads head's pull request by its own number through client, unconditionally: no ETag and
// no listing of the commit's pull requests can be evidence of currentness. Only a 200 with every
// field is usable; every refusal, missing field and mismatched number is an error. A limit answers
// its HeldError as held, and the reads' end its error.
func (r *Reads) readPull(ctx context.Context, client *github.Client, head contracts.CIHead) (evidence pullRead, held *HeldError, err error) {
	if err := ctx.Err(); err != nil {
		return evidence, nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%s", url.PathEscape(head.Owner), url.PathEscape(head.Repo), url.PathEscape(head.Number))
	answer, err := client.Get(ctx, pullRoute, head.Owner, path)
	if limited, ok := Held(err); ok {
		if limited.Sent {
			evidence.readAt = r.config.Clock.Now()
		}
		return evidence, limited, nil
	}
	if ctx.Err() != nil {
		return evidence, nil, ctx.Err()
	}
	evidence.readAt, evidence.status = r.config.Clock.Now(), answer.Status
	if err != nil {
		return evidence, nil, err
	}
	if answer.Status != http.StatusOK {
		return evidence, nil, fmt.Errorf("the named pull request read answered HTTP %d, not 200", answer.Status)
	}
	var payload struct {
		Number int64  `json:"number"`
		State  string `json:"state"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(answer.Body, &payload); err != nil {
		return evidence, nil, fmt.Errorf("decode the named pull request: %w", err)
	}
	evidence.number, evidence.state, evidence.sha = payload.Number, payload.State, payload.Head.SHA
	number, err := strconv.ParseInt(head.Number, 10, 64)
	if err != nil || number <= 0 || payload.Number != number ||
		(payload.State != "open" && payload.State != "closed") || payload.Head.SHA == "" {
		return evidence, nil, errors.New("the named pull request read lacks a matching number, a state or a head sha")
	}
	return evidence, nil, nil
}

// retireObsolete is reached only by a running suite's hold. It reads this request's own pull
// request at most once each CurrentnessInterval in this process, failed reads included, and leaves
// the whole verify reads as they are. A request with no claim ID, or whose pull request the
// processor's record holds no readable row of, keeps its hold. Only a 200 that proves the pull
// request closed, or open at another commit, permits RetireVerify, and only a stopped or ended
// episode permits deleting the request. It answers whether the request is retired.
func (r *Reads) retireObsolete(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, client *github.Client) bool {
	if ctx.Err() != nil || request.ClaimID == "" {
		return false
	}
	key := keyOf(request)
	r.mu.Lock()
	memo := r.currentness[key]
	r.mu.Unlock()
	if !memo.readAt.IsZero() && r.config.Clock.Now().Before(memo.readAt.Add(CurrentnessInterval)) {
		return false
	}
	head := request.Head
	lineFields := retirementFields(request)
	_, found, err := r.config.Pulls.Pull(head.Owner, head.Repo, head.Number)
	if err != nil {
		r.config.Logger.Warn("intake reads kept a running-suite hold: its pull request's row could not be read", append(lineFields, "error", err.Error())...)
		return false
	}
	if !found {
		return false
	}
	evidence, held, err := r.readPull(ctx, client, head)
	if !evidence.readAt.IsZero() {
		memo.readAt = evidence.readAt
		r.mu.Lock()
		r.currentness[key] = memo
		r.mu.Unlock()
	}
	if held != nil || ctx.Err() != nil {
		return false
	}
	if err != nil {
		r.config.Logger.Warn("intake reads kept a running-suite hold: its pull request's read was inconclusive",
			append(append(lineFields, evidence.fields()...), "error", err.Error())...)
		return false
	}
	if evidence.state == "open" && evidence.sha == head.SHA {
		return false
	}
	return r.finishRetirement(ctx, writer, request, lineFields, func(revision uint64) {
		memo.retired = true
		r.mu.Lock()
		r.currentness[key] = memo
		r.mu.Unlock()
		r.config.Logger.Info(RetiredLine, append(append(lineFields, evidence.fields()...), "stop_revision", revision)...)
	})
}

// retirementFields are the fields of a line about request's retirement.
func retirementFields(request contracts.CIVerifyRequest) []any {
	return append(fields(request.Head, request.Revision), "episode", request.Episode, "stream", request.Stream)
}

// finishRetirement runs RetireVerify's guards (the claim ID, the generation, the stream and the
// answered revision) and deletes request only when the stop commits or the episode had ended.
// Before deleting, recordStop records and logs a newly proved retirement where given.
func (r *Reads) finishRetirement(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, lineFields []any, recordStop func(revision uint64)) bool {
	outcome, revision, err := writer.RetireVerify(ctx, request)
	if err != nil {
		r.config.Logger.Warn("intake reads did not retire an obsolete verify episode", append(lineFields, "error", err.Error())...)
		return false
	}
	if outcome != cistore.RetirementStopped && outcome != cistore.RetirementEnded {
		return false
	}
	if recordStop != nil {
		recordStop(revision)
	}
	r.doneVerifying(ctx, writer, request)
	return true
}

// read answers one read request: it reads the head whole, open, closed or merged, writes what it
// read, and deletes the request where the key still holds it at its revision. A failed answer is
// read again after retryAfter; a failure no later read mends gives the request up at once.
func (r *Reads) read(ctx context.Context, writer Writer, request contracts.CIReadRequest) {
	head, key := request.Head, headKey(request.Head)
	now := r.config.Clock.Now()
	r.mu.Lock()
	failed, held := r.readFailed[key]
	r.mu.Unlock()
	if held && failed.gaveUp {
		r.doneReading(ctx, writer, request)
		return
	}
	if held && now.Before(failed.retryAt) {
		return
	}
	lineFields := fields(head, request.Revision)
	_, _, what, err, stopped := r.readRequested(ctx, writer, head)
	if stopped {
		return
	}
	if err != nil {
		r.mu.Lock()
		failed = failure(r.readFailed, key, failed, 0, 0, request.Revision, now, err)
		r.mu.Unlock()
		if failed.gaveUp {
			r.config.Logger.Error("intake reads gave up a read request: no later read of the head mends its failure",
				append(lineFields, "reason", what, "failures", failed.failures, "error", err.Error())...)
			r.doneReading(ctx, writer, request)
			return
		}
		r.config.Logger.Warn("intake reads did not answer a read request: "+what,
			append(lineFields, "failures", failed.failures, "retry_in", failed.retryAt.Sub(now).String(), "error", err.Error())...)
		return
	}
	r.mu.Lock()
	delete(r.readFailed, key)
	r.mu.Unlock()
	r.doneReading(ctx, writer, request)
	r.config.Logger.Info("intake reads read a held head from GitHub", lineFields...)
}

// doneVerifying deletes request where the key still holds it at its revision, and remembers a
// delete that landed (Reads.answered).
func (r *Reads) doneVerifying(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) {
	if err := writer.DoneVerifying(ctx, request.Head, request.Revision); err != nil {
		r.config.Logger.Warn("intake reads did not delete a verify request", append(fields(request.Head, request.Revision), "error", err.Error())...)
		return
	}
	r.mu.Lock()
	r.answered[keyOf(request)] = struct{}{}
	r.mu.Unlock()
}

// doneReading deletes request where the key still holds it at its revision.
func (r *Reads) doneReading(ctx context.Context, writer Writer, request contracts.CIReadRequest) {
	if err := writer.DoneReading(ctx, request.Head, request.Revision); err != nil {
		r.config.Logger.Warn("intake reads did not delete a read request", append(fields(request.Head, request.Revision), "error", err.Error())...)
	}
}
