package cireconcile

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestObsoleteRunningSuiteSuccessorsKeepTheFullStopCadence(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t, cistore.WithTTL(24*time.Hour))
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	for index, backoff := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
		before, _, _ := h.record()
		readAt := h.ciClock.Now()
		h.verifyPass()
		stopped := h.requireProofStop(request)
		if stopped.VerifyStops != index+1 || stopped.VerifyStopped != before.Claim.Hash || stopped.Hash() != before.Hash() ||
			stopped.VerifyRetryAt != readAt.Add(backoff).UnixMilli() {
			t.Fatalf("stop %d did not preserve the snapshot and %s backoff: before %+v, after %+v", index+1, backoff, before, stopped)
		}
		h.requireProofRequestGone(request)
		h.noSettlement(settlements, "after each stopped episode in the full cadence")
		h.advanceSummaryTo(time.UnixMilli(stopped.VerifyRetryAt).Add(-time.Millisecond))
		if state, _, _ := h.record(); state.Claim != nil || state.VerifyStops != index+1 || len(h.requests()) != 0 {
			t.Fatalf("stop %d started its successor before VerifyRetryAt: %+v", index+1, state)
		}
		if index < 4 {
			h.advanceSummaryTo(time.UnixMilli(stopped.VerifyRetryAt))
			next := h.waitForRequest(request.Revision)
			if next.Episode <= request.Episode || next.ClaimID == request.ClaimID {
				t.Fatalf("the successor reused its retired incarnation: old %+v, new %+v", request, next)
			}
			request = next
		}
	}
	h.noSettlement(settlements, "past ninety minutes of retired running-suite episodes")
	h.requireNoProofErrors()
	if got := h.verifyRequestWrites(writes); got != 5 {
		t.Fatalf("verify request puts = %d, want one for each of five episodes", got)
	}
	h.assertRunningSuiteReads(5, 5)
}

func TestRunningSuiteRetirementIsPerPullRequestNotPerSHA(t *testing.T) {
	t.Parallel()
	h, obsoleteSettlements, obsoleteWrites := runningSuiteHarness(t)
	heldSettlements := h.subscribeTo(8)
	heldWrites := h.proofRequestObserver("8")
	h.seedHead(gitHubRepository, 8, headSHA, "open", longAgo)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	h.github.setPull(gitHubRepository, 8, "open", headSHA)
	// A SHA-wide list names only the obsolete pull. It must not decide either pull's fate.
	h.github.mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"number":7,"state":"closed","head":{"sha":"` + headSHA + `"}}]`))
	})
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.post("check_run", webhookFor("check_run", run, 8), "same-sha-current-pull")
	obsolete := h.proofRequest("7", 0)
	held := h.proofRequest("8", 0)
	started := h.ciClock.Now()
	for minute := 0; minute <= 11; minute++ {
		h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
		h.verifyPass()
		h.requireProofHold(held)
	}
	h.noSettlement(obsoleteSettlements, "while the obsolete pull's episodes retire")
	h.noSettlementAt(heldSettlements, "while the other pull at the same SHA remains current", gitHubOwner, gitHubName, "8")
	if got := h.proofEpisodeErrors(held.Revision); got != 0 || h.proofEpisodeHolds(held.Revision) == 0 {
		t.Fatalf("the current pull, which Dispatch holds, logged %d ten-minute ERRORs and %d held lines, want none and some:\n%s",
			got, h.proofEpisodeHolds(held.Revision), h.loopLogs.String())
	}
	if got := h.proofEpisodeErrors(obsolete.Revision); got != 0 {
		t.Fatalf("the retired pull logged %d ERRORs:\n%s", got, h.loopLogs.String())
	}
	if got := h.verifyRequestWrites(obsoleteWrites); got != 2 {
		t.Fatalf("obsolete pull request puts = %d, want its first episode and five-minute successor", got)
	}
	if got := h.verifyRequestWrites(heldWrites); got != 1 {
		t.Fatalf("current pull request puts = %d, want its one held request", got)
	}
	h.requireProofReads(14, 2)
	if got := h.github.countPath("/repos/" + gitHubRepository + "/pulls/8"); got != 1 {
		t.Fatalf("current pull named reads = %d, want one", got)
	}
	if got := h.github.countPath("/repos/" + gitHubRepository + "/commits/" + headSHA + "/pulls"); got != 0 {
		t.Fatalf("retirement spent %d SHA-wide list reads, want none", got)
	}
}

// A failure of currentness evidence never becomes a permanent failure of the whole verify
// request. Failed attempts share the same per-process thirty-minute bound as usable answers.
func TestInconclusiveRunningSuiteEvidenceKeepsTheRequestAndBoundsAttempts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		body   string
		setup  func(*harness)
		pulls  int
	}{
		{name: "404", status: http.StatusNotFound, pulls: 2},
		{name: "403", status: http.StatusForbidden, pulls: 2},
		{name: "429", status: http.StatusTooManyRequests, pulls: 2},
		{name: "5xx", status: http.StatusBadGateway, pulls: 2},
		{name: "timeout", setup: (*harness).timeoutProofPull, pulls: 2},
		{name: "malformed JSON", body: `{`, pulls: 2},
		{name: "missing number", body: `{"state":"closed","head":{"sha":"old"}}`, pulls: 2},
		{name: "missing state", body: `{"number":7,"head":{"sha":"old"}}`, pulls: 2},
		{name: "missing head sha", body: `{"number":7,"state":"closed","head":{}}`, pulls: 2},
		{name: "wrong number", body: `{"number":8,"state":"closed","head":{"sha":"old"}}`, pulls: 2},
		{name: "moved away and back", pulls: 2, setup: func(h *harness) {
			h.seedHead(gitHubRepository, 7, head(8).sha, "closed", longAgo)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
		}},
		{name: "missing row", setup: (*harness).removeProofRows},
		{name: "unreadable row", setup: (*harness).hideProofRows},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes := runningSuiteHarness(t)
			h.github.setPull(gitHubRepository, 7, "closed", headSHA)
			request := h.waitForRequest(0)
			if row.status != 0 {
				h.github.answerStatus(namedPullPath, row.status)
			}
			if row.body != "" {
				h.github.setPullBody(gitHubRepository, 7, row.body)
			}
			if row.setup != nil {
				row.setup(h)
			}
			started := h.ciClock.Now()
			for minute := 0; minute <= 31; minute++ {
				h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
				h.verifyPass()
				// A 429's actual budget refusal must not hide an unbounded attempt map.
				// Pass the recorded limit before the next pass; do not shorten a product wait.
				if row.status == http.StatusTooManyRequests {
					if _, err := h.pool.Exec(h.ctx, `update github_rate_limits set until = now() - interval '1 second'`); err != nil {
						t.Fatalf("pass the answered rate limit: %v", err)
					}
				}
				h.requireProofHold(request)
				want := row.pulls / 2
				if minute >= 30 {
					want = row.pulls
				}
				if got := h.github.countPath(namedPullPath); got != want {
					t.Fatalf("minute %d: named-pull attempts = %d, want %d", minute, got, want)
				}
			}
			h.noSettlement(settlements, "after inconclusive evidence past the ten-minute ERROR point")
			if got := h.proofEpisodeErrors(request.Revision); got != 0 || h.proofEpisodeHolds(request.Revision) == 0 {
				t.Fatalf("the unproved request, which Dispatch holds, logged %d ERRORs and %d held lines, want none and some:\n%s",
					got, h.proofEpisodeHolds(request.Revision), h.loopLogs.String())
			}
			if len(h.lines(verifyRetired)) != 0 || strings.Contains(h.loopLogs.String(), listenerVerifyGaveUp) {
				t.Fatalf("inconclusive evidence ended the episode:\n%s\n%s", h.logs.String(), h.loopLogs.String())
			}
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want one held request", got)
			}
			h.requireProofReads(32, row.pulls)
		})
	}
}

func TestRunningSuiteCurrentnessSendsNothingUnderALimitOrCancellation(t *testing.T) {
	t.Parallel()
	for _, afterWhole := range []bool{false, true} {
		for _, gate := range []string{"app", "installation", "cancellation"} {
			name := gate + " before the whole read"
			if afterWhole {
				name = gate + " after the whole read"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h, settlements, writes := runningSuiteHarness(t)
				h.github.setPull(gitHubRepository, 7, "closed", headSHA)
				request := h.waitForRequest(0)
				// Mint before the limit, so this tests the installation gate as well as the App's.
				if _, _, err := h.reconciler.GitHub.RepositoryTokenWithStatuses(h.ctx, gitHubOwner, gitHubName); err != nil {
					t.Fatalf("prime the real installation client: %v", err)
				}
				ctx, cancel := context.WithCancel(h.ctx)
				defer cancel()
				closeGate := func() { h.closeProofGate(gate, cancel) }
				if afterWhole {
					h.interposeProofWriter().afterRuns = closeGate
				} else {
					closeGate()
				}
				h.reconciler.Verify(ctx)
				h.requireProofHold(request)
				until := h.ciClock.Now().Add(13 * time.Minute)
				// The store can hold Dispatch's mark before the listener's watch delivers it.
				// Wait for a summary pass on that revision before driving the verify timeouts.
				h.noSettlement(settlements, "before the first verify timeout")
				h.advanceSummaryTo(until)
				h.noSettlement(settlements, "while a limit or cancellation prevents currentness evidence")
				whole := 0
				if afterWhole {
					whole = 1
				}
				h.requireProofReads(whole, 0)
				if got := h.verifyRequestWrites(writes); got != 1 {
					t.Fatalf("request puts = %d, want one held request", got)
				}
				// A whole read that ends under a limit has found the suite running and holds the
				// answer: its hold starts the listener's count again at the look that finds it, so the
				// ERROR comes ten minutes after that look rather than after the request. A read the
				// limit stopped first, or a cancelled pass, writes no hold.
				holds := 0
				if afterWhole && gate != "cancellation" {
					holds = 1
				}
				if got := h.proofEpisodeErrors(request.Revision); got != 1 || h.proofEpisodeHolds(request.Revision) != holds {
					t.Fatalf("the unanswered request logged %d ERRORs and %d held lines, want one and %d:\n%s",
						got, h.proofEpisodeHolds(request.Revision), holds, h.loopLogs.String())
				}
			})
		}
	}
}

func TestAWholeReadThatChangesTheRecordRetiresOnlyItsOwnSuccessor(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	old := h.waitForRequest(0)
	first := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	second := checkRun(2, "lint", "completed", "success", otherApp, "2026-11-22T00:06:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, first, second)
	h.verifyPass()
	changed, _, _ := h.record()
	if changed.Generation <= old.Episode || changed.VerifyStopped != "" || changed.VerifiedRev != 0 {
		t.Fatalf("the whole read stopped or answered the episode whose snapshot it changed: %+v", changed)
	}
	next := h.waitForRequest(old.Revision)
	h.requireProofHold(next)
	if next.ClaimID == old.ClaimID || next.Episode <= old.Episode {
		t.Fatalf("the changed snapshot reused its earlier request: old %+v, new %+v", old, next)
	}
	h.verifyPass()
	h.requireProofStop(next)
	h.requireProofRequestGone(next)
	h.noSettlement(settlements, "after the successor's own obsolete evidence")
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "past the old episode's give-up point")
	if h.proofEpisodeErrors(old.Revision) != 0 || h.proofEpisodeErrors(next.Revision) != 0 {
		t.Fatalf("an ended or retired episode logged an ERROR:\n%s", h.loopLogs.String())
	}
	if got := h.verifyRequestWrites(writes); got != 3 {
		t.Fatalf("request puts = %d, want the changed episode, its retired successor and the next unproved episode", got)
	}
	h.requireProofReads(2, 2)
}

// The deletion callback drives the listener to its actual timeout before returning. A mutant
// that deletes before stopping must therefore reach giveUp's ERROR, not merely win a timing race.
func TestARetirementCommitsBeforeDeletingItsRequest(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	started := h.ciClock.Now()
	writer := h.interposeProofWriter()
	writer.deleteRequest = func(ctx context.Context, head contracts.CIHead, revision uint64) error {
		if err := writer.Writer.DoneVerifying(ctx, head, revision); err != nil {
			return err
		}
		h.advanceSummaryTo(started.Add(2 * time.Minute))
		h.noSettlement(settlements, "at the listener's timeout inside the request deletion")
		if got := h.proofEpisodeErrors(request.Revision); got != 0 {
			t.Fatalf("deleting before a committed stop reached %d listener ERRORs:\n%s", got, h.loopLogs.String())
		}
		return nil
	}
	h.verifyPass()
	h.requireProofStop(request)
	h.advanceSummaryTo(started.Add(11 * time.Minute))
	h.noSettlement(settlements, "past the retired episode's old ten-minute ERROR")
	if h.proofEpisodeErrors(request.Revision) != 0 {
		t.Fatalf("the retired episode logged an ERROR:\n%s", h.loopLogs.String())
	}
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want the retired episode and its unproved successor", got)
	}
	h.requireProofReads(1, 1)
}

func TestRetireVerifyRefusedOrAnsweredKeepsTheRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		outcome cistore.Retirement
	}{
		{name: "answered", outcome: cistore.RetirementAnswered},
		{name: "refused", outcome: cistore.RetirementRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := runningSuiteHarness(t)
			h.github.setPull(gitHubRepository, 7, "closed", headSHA)
			request := h.waitForRequest(0)
			writer := h.interposeProofWriter()
			deletes := 0
			writer.deleteRequest = func(ctx context.Context, head contracts.CIHead, revision uint64) error {
				deletes++
				return writer.Writer.DoneVerifying(ctx, head, revision)
			}
			h.duringProofRead(namedPullPath, h.verifyPass, func() {
				if row.outcome == cistore.RetirementAnswered {
					if changed, err := writer.MarkVerified(h.ctx, request.Head, request.Revision, request.Stream); err != nil || !changed {
						t.Fatalf("answer the real request without deleting it: changed %v, %v", changed, err)
					}
				} else {
					state, _, ok := h.record()
					if !ok || state.Claim == nil {
						t.Fatal("the refusal needs the real listener's claimed record")
					}
					state.SettledEmitted = true
					h.putProofRecord(state)
				}
				if outcome, revision, err := writer.RetireVerify(h.ctx, request); err != nil || outcome != row.outcome || revision != 0 {
					t.Fatalf("the interleaved record's retirement = %v at revision %d (%v), want %v with no write",
						outcome, revision, err, row.outcome)
				}
				entry, err := h.ci.Get(verifyRequestKey(request.Head))
				if err != nil || entry.Revision() != request.Revision {
					t.Fatalf("the interleaving did not retain the real request at revision %d: %v, %v", request.Revision, entry, err)
				}
			})
			if deletes != 0 {
				t.Errorf("delete attempts after retirement %v = %d, want 0", row.outcome, deletes)
			}
			entry, err := h.ci.Get(verifyRequestKey(request.Head))
			if err != nil {
				t.Fatalf("retirement %v lost the real request at revision %d: %v", row.outcome, request.Revision, err)
			}
			if entry.Revision() != request.Revision {
				t.Fatalf("retirement %v left request revision %d, want %d", row.outcome, entry.Revision(), request.Revision)
			}
			if lines := h.lines(verifyRetired); len(lines) != 0 {
				t.Fatalf("retirement %v logged %d retirements, want none:\n%s", row.outcome, len(lines), h.logs.String())
			}
			h.requireProofReads(1, 1)
		})
	}
}

func TestDispatchRestartsAndRetriesBetweenTheStopAndTheDelete(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	h.makeProofTTLOld()
	writer := h.interposeProofWriter()
	failures := 3
	writer.deleteRequest = func(ctx context.Context, head contracts.CIHead, revision uint64) error {
		if failures > 0 {
			failures--
			ended, cancel := context.WithCancel(ctx)
			cancel()
			err := writer.Writer.DoneVerifying(ended, head, revision)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the canceled delete answered %v, want context.Canceled", err)
			}
			return err
		}
		return writer.Writer.DoneVerifying(ctx, head, revision)
	}
	h.verifyPass()
	stopped := h.requireProofStop(request)
	_, stopRevision, _ := h.record()
	if !h.listing().holds(request.Head, request.Revision) {
		t.Fatal("the injected failed delete did not leave the stopped request for a retry")
	}
	h.verifyPass()
	h.requireProofReads(1, 1)
	// A fresh process has no in-memory retirement. It reads once, finds the episode ended,
	// then retries only its failed delete, without another read or another stop.
	restarted := h.replica()
	restarted.Open = h.reconciler.Open
	restarted.Logger = h.reconciler.Logger
	restarted.Verify(h.ctx)
	restarted.Verify(h.ctx)
	h.requireProofRequestGone(request)
	if after, revision, _ := h.record(); revision != stopRevision || !reflect.DeepEqual(after, stopped) {
		t.Fatalf("delete retries rewrote the stop: before %+v at %d, after %+v at %d", stopped, stopRevision, after, revision)
	}
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "after the restarted Dispatch deletes the stopped request")
	h.requireNoProofErrors()
	h.requireProofReads(2, 2)
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("request puts = %d, want the original request alone", got)
	}
}

func TestRunningSuiteRetirementPreservesAMarkedListenerRecord(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	before, _, _ := h.record()
	before.Checks["merge-window"] = cistore.Check{Name: "merge-window", CheckRunID: 3, AppID: verdictAppID, MergeWindow: true, Status: "completed", Conclusion: "success"}
	h.putProofRecord(before)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	if before.Claim == nil || before.Claim.ID == "" || before.Claim.ClaimedAt == 0 {
		t.Fatalf("the real listener's claim lacks its incarnation or holder timestamp: %+v", before.Claim)
	}
	readAt := h.ciClock.Now()
	h.verifyPass()
	after := h.requireProofStop(request)
	want := before
	want.Claim = nil
	want.Generation++
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = before.Claim.Hash, 1, readAt.Add(5*time.Minute).UnixMilli()
	// The whole read held its answer on the running suite before the retirement, and wrote that
	// hold (cistore.Writer.MarkHeld), which the stop leaves as it is.
	want.VerifyHeldRev, want.VerifyHeldStream, want.VerifyHeldAt = request.Revision, request.Stream, readAt.UnixMilli()
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("retirement changed more than the guarded listener transition:\nwant %+v\n got %+v", want, after)
	}
	h.noSettlement(settlements, "after retiring the marked listener record")
	h.advanceSummaryTo(readAt.Add(11 * time.Minute))
	h.noSettlement(settlements, "past the marked retired episode's ten-minute ERROR")
	if h.proofEpisodeErrors(request.Revision) != 0 || !after.Checks["merge-window"].MergeWindow {
		t.Fatalf("the marked record's retired episode logged an ERROR or lost the mark:\n%s", h.loopLogs.String())
	}
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want the retired episode and its unproved successor", got)
	}
	h.requireProofReads(1, 1)
}

func TestARecreatedRecordKeepsItsNewClaimAndRequestDuringRetirement(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"after the request read", "during the named pull read"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes := runningSuiteHarness(t)
			h.github.setPull(gitHubRepository, 7, "closed", headSHA)
			old := h.waitForRequest(0)
			before, _, _ := h.record()
			var fresh contracts.CIVerifyRequest
			recreate := func() {
				if err := h.ci.Delete(cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA)); err != nil {
					t.Fatalf("delete the earlier incarnation: %v", err)
				}
				before.Claim = nil
				h.putProofRecord(before)
				fresh = h.waitForRequest(old.Revision)
				if fresh.Episode != old.Episode || fresh.ClaimID == old.ClaimID || fresh.ClaimID == "" {
					t.Fatalf("the recreated episode does not exercise the ID fence: old %+v, new %+v", old, fresh)
				}
			}
			if boundary == "after the request read" {
				// The answer reads the request it answers last in its own lookup, the second after
				// the pass's take-up, just before the answer's GitHub read, so the record is made
				// again after that read. That lookup runs on the answer's goroutine, and recreate
				// fails the test through t.Fatalf, which only the test's goroutine may call, so the
				// answer waits there while the test makes the record again.
				writer := h.interposeProofWriter()
				looked, recreated, passed := make(chan struct{}), make(chan struct{}), make(chan struct{})
				var letGo sync.Once
				release := func() { letGo.Do(func() { close(recreated) }) }
				lookups := 0
				writer.afterLookup = func() {
					if lookups++; lookups < 2 {
						return
					}
					writer.afterLookup = nil
					close(looked)
					<-recreated
				}
				go func() {
					defer close(passed)
					h.reconciler.Verify(h.ctx)
				}()
				t.Cleanup(func() { testwait.Receive(t, "the end of the verify pass", passed) })
				t.Cleanup(release)
				testwait.Receive(t, "the answer's own lookup of the request it answers", looked)
				recreate()
				release()
				testwait.Receive(t, "the end of the verify pass", passed)
			} else {
				h.duringProofRead(namedPullPath, h.verifyPass, recreate)
			}
			h.requireProofHold(fresh)
			h.noSettlement(settlements, "after refusing an old request against the recreated record")
			h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
			h.noSettlement(settlements, "past the recreated request's ten-minute unanswered ERROR")
			h.requireProofHold(fresh)
			if h.proofEpisodeErrors(fresh.Revision) != 1 || h.proofEpisodeErrors(old.Revision) != 0 {
				t.Fatalf("the old and recreated requests did not keep distinct ERROR behavior:\n%s", h.loopLogs.String())
			}
			if got := h.verifyRequestWrites(writes); got != 2 {
				t.Fatalf("request puts = %d, want one for each incarnation", got)
			}
			h.requireProofReads(1, 1)
		})
	}
}

func TestARefreshOrTakeoverDuringCurrentnessReadStillRetiresTheEpisode(t *testing.T) {
	t.Parallel()
	for _, takeover := range []bool{false, true} {
		name := "refresh"
		if takeover {
			name = "takeover"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes := runningSuiteHarness(t)
			h.github.setPull(gitHubRepository, 7, "closed", headSHA)
			request := h.waitForRequest(0)
			before, _, _ := h.record()
			h.duringProofRead(namedPullPath, h.verifyPass, func() {
				if takeover {
					fake := clocktest.New(h.ciClock.Now().Add(5 * time.Minute))
					other, err := cistore.Open(h.ctx, h.bus.Conn, logging.New("takeover"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour), cistore.WithVerify(true), cistore.WithClock(fake))
					if err != nil {
						t.Fatalf("open the taking-over listener: %v", err)
					}
					state, taken, err := other.TakeOverClaim(cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA), request.Episode,
						before.Claim.Hash, fake.Now().Add(-4*time.Minute).UnixMilli(), fake.Now().UnixMilli(), listenerDebounce)
					if err != nil || !taken || state.Claim.ID != request.ClaimID || state.Claim.ClaimedAt == before.Claim.ClaimedAt {
						t.Fatalf("the real takeover did not retain the ID and change the holder: %+v, %v, %v", state, taken, err)
					}
				} else {
					h.advanceSummaryTo(h.ciClock.Now().Add(2 * time.Minute))
					state, _, _ := h.record()
					if state.Claim == nil || state.Claim.ID != request.ClaimID || state.Claim.ClaimedAt == before.Claim.ClaimedAt {
						t.Fatalf("the listener did not refresh the surviving claim during the read: %+v", state.Claim)
					}
				}
			})
			h.requireProofStop(request)
			h.requireProofRequestGone(request)
			h.noSettlement(settlements, "after retiring the refreshed or taken-over claim")
			h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
			h.noSettlement(settlements, "past the refreshed or taken-over retired episode's ERROR point")
			if h.proofEpisodeErrors(request.Revision) != 0 {
				t.Fatalf("the retired claim logged an ERROR:\n%s", h.loopLogs.String())
			}
			if got := h.verifyRequestWrites(writes); got != 2 {
				t.Fatalf("request puts = %d, want the surviving episode and its unproved successor", got)
			}
			h.requireProofReads(1, 1)
		})
	}
}

func TestARecreatedBucketRefusesTheEarlierStreamsRetirement(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	old := h.waitForRequest(0)
	before, _, _ := h.record()
	var fresh contracts.CIVerifyRequest
	h.duringProofRead(namedPullPath, h.verifyPass, func() {
		h.recreateProofBucket()
		if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
			t.Fatalf("move the listener to the recreated bucket: %v", err)
		}
		before.Claim = nil
		h.putProofRecord(before)
		reader, err := h.openWriter(h.ciClock.Now)()
		if err != nil {
			t.Fatalf("bind the new stream's request reader: %v", err)
		}
		fresh = drivenUntil(h, "the new stream's real listener request", func() (contracts.CIVerifyRequest, bool) {
			requests, err := reader.VerifyRequests(h.ctx)
			if err != nil {
				t.Fatalf("list the recreated stream's requests: %v", err)
			}
			for _, request := range requests {
				if request.Head == old.Head && request.Stream != old.Stream {
					return request, true
				}
			}
			return contracts.CIVerifyRequest{}, false
		})
		if fresh.Stream == old.Stream || fresh.ClaimID == old.ClaimID {
			t.Fatalf("the recreated bucket kept the old request identity: old %+v, new %+v", old, fresh)
		}
	})
	h.reconciler.Open = h.openWriter(h.ciClock.Now)
	h.requireProofHold(fresh)
	h.noSettlement(settlements, "after refusing retirement evidence from the deleted stream")
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "while the recreated stream's request remains unproved")
	h.requireProofHold(fresh)
	if got := h.proofEpisodeErrors(fresh.Revision); got != 1 {
		t.Fatalf("the new stream's request logged %d ten-minute ERRORs, want one", got)
	}
	if len(h.lines(verifyRetired)) != 0 {
		t.Fatalf("the old stream retired a new stream's episode: %s", h.logs.String())
	}
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want one episode in each stream", got)
	}
	h.requireProofReads(1, 1)
}

func TestACachedRetirementRetryKeepsARecreatedBucketsRequest(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	h.reconciler.Open = h.openWriter(h.ciClock.Now, kvwatch.WithStreamProbeInterval(0))
	old := h.waitForRequest(0)
	before, _, _ := h.record()
	writer := h.interposeProofWriter()
	deletes := 0
	writer.deleteRequest = func(ctx context.Context, head contracts.CIHead, revision uint64) error {
		deletes++
		if deletes == 1 {
			ended, cancel := context.WithCancel(ctx)
			cancel()
			err := writer.Writer.DoneVerifying(ended, head, revision)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the canceled delete answered %v, want context.Canceled", err)
			}
			return err
		}
		return writer.Writer.DoneVerifying(ctx, head, revision)
	}
	h.verifyPass()
	h.requireProofStop(old)
	if !h.listing().holds(old.Head, old.Revision) {
		t.Fatal("the injected failed delete did not leave the stopped request for a retry")
	}
	if deletes != 1 {
		t.Fatalf("delete attempts after the first pass = %d, want 1", deletes)
	}

	var fresh contracts.CIVerifyRequest
	var freshRecord cistore.State
	var freshRecordRev uint64
	var newReader Writer
	writer.afterRequests = func() {
		writer.afterRequests = nil
		h.recreateProofBucket()
		if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
			t.Fatalf("move the listener to the recreated bucket: %v", err)
		}
		// Pad the recreated stream before the record, claim and verify request puts so the
		// new bucket's live verify request lands at the exact revision the cached retry holds.
		for seq := uint64(3); seq < old.Revision; seq++ {
			if _, err := h.ci.Put("pad."+strconv.FormatUint(seq, 10), []byte("{}")); err != nil {
				t.Fatalf("pad the recreated bucket before revision %d: %v", old.Revision, err)
			}
		}
		before.Claim = nil
		h.putProofRecord(before)
		var err error
		newReader, err = h.openWriter(h.ciClock.Now)()
		if err != nil {
			t.Fatalf("bind the new stream's request reader: %v", err)
		}
		fresh = drivenUntil(h, "the new stream's real listener request", func() (contracts.CIVerifyRequest, bool) {
			requests, err := newReader.VerifyRequests(h.ctx)
			if err != nil {
				t.Fatalf("list the recreated stream's requests: %v", err)
			}
			for _, request := range requests {
				if request.Head == old.Head && request.Stream != old.Stream {
					return request, true
				}
			}
			return contracts.CIVerifyRequest{}, false
		})
		if fresh.Revision != old.Revision || fresh.Stream == old.Stream || fresh.ClaimID == old.ClaimID || fresh.ClaimID == "" {
			t.Fatalf("the recreated request did not land at revision %d on a new stream: old %+v, new %+v", old.Revision, old, fresh)
		}
		var ok bool
		freshRecord, freshRecordRev, ok = h.record()
		if !ok || freshRecord.Claim == nil || freshRecord.Claim.ID != fresh.ClaimID {
			t.Fatalf("the recreated record lost its live claim before the retry: %+v", freshRecord)
		}
	}

	assertNewBucketIntact := func(when string, wantRefusals int) {
		t.Helper()
		entry, err := h.ci.Get(verifyRequestKey(old.Head))
		if err != nil {
			t.Fatalf("%s: the new bucket lost the live verify request at revision %d: %v", when, old.Revision, err)
		}
		if entry.Revision() != old.Revision {
			t.Fatalf("%s: the new bucket's verify request revision = %d, want %d", when, entry.Revision(), old.Revision)
		}
		if deletes != 1 {
			t.Fatalf("%s: delete attempts = %d, want 1 (none for the cached retry)", when, deletes)
		}
		requests, err := newReader.VerifyRequests(h.ctx)
		if err != nil {
			t.Fatalf("%s: list the recreated stream's requests: %v", when, err)
		}
		found := false
		for _, request := range requests {
			if request == fresh {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s: the new stream's listing %+v no longer holds %+v", when, requests, fresh)
		}
		after, rev, ok := h.record()
		if !ok || rev != freshRecordRev || !reflect.DeepEqual(after, freshRecord) {
			t.Fatalf("%s: the recreated record changed: before %+v at %d, after %+v at %d", when, freshRecord, freshRecordRev, after, rev)
		}
		h.requireProofReads(1, 1)
		if got := len(h.lines(verifyRetired)); got != 1 {
			t.Fatalf("%s: retirements logged = %d, want only the first pass's retirement:\n%s", when, got, h.logs.String())
		}
		if got := len(h.lines("ci verify did not retire an obsolete episode")); got != wantRefusals {
			t.Fatalf("%s: refused retirement WARNs = %d, want %d:\n%s", when, got, wantRefusals, h.logs.String())
		}
	}

	h.verifyPass()
	assertNewBucketIntact("after the cached retry pass", 1)

	// A further pass still listing the old stream's request changes nothing.
	h.verifyPass()
	assertNewBucketIntact("after a further pass", 2)

	h.reconciler.Open = func() (Writer, error) { return newReader, nil }
	h.requireProofHold(fresh)
	h.noSettlement(settlements, "after refusing the cached retry against the recreated bucket")
	h.requireNoProofErrors()
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want one episode in each stream", got)
	}
}

// A TTL-old episode stays stopped, with no successor, past the earlier give-up and ERROR points.
func TestATTLOldRunningSuiteRetirementStaysStopped(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	h.makeProofTTLOld()
	h.verifyPass()
	stopped := h.requireProofStop(request)
	if stopped.VerifyRetryAt != 0 {
		t.Fatalf("TTL-old stop retries at %d, want zero", stopped.VerifyRetryAt)
	}
	h.noSettlement(settlements, "after the TTL-old retirement")
	h.advanceSummaryTo(h.ciClock.Now().Add(31 * time.Minute))
	h.noSettlement(settlements, "with no take-up of a TTL-old stopped record")
	if state, _, _ := h.record(); !reflect.DeepEqual(state, stopped) {
		t.Fatalf("the TTL-old record changed without take-up: before %+v, after %+v", stopped, state)
	}
	h.requireNoProofErrors()
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("request puts = %d, want the stopped episode alone", got)
	}
	h.requireProofReads(1, 1)
}
