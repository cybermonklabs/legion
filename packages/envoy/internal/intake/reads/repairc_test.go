//go:build unix

package reads_test

//ci:reads packages/envoy/internal/intake/github/testdata/actions/repairc-* TestTheProcessorKeepsRepairC proctest.GitHubCapture serves the captured Actions probe answers of the held suite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/intake/reconcile"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The processor's verify answer keeps repair C of cybermonklabs/legion#8240 (R10): one row for
// each of the 32 tests of internal/dispatch/cireconcile at #8240's head 5edf299a that ip-v-reads
// names, 14 of verify_retirement_test.go, 12 of verify_reactivation_test.go and 6 of
// verify_test.go, each with its test's inputs and the same writes, deletes, reads and INFO lines,
// run against the processor's reads and reconcile on a real NATS server, the listener's real CI
// store and summary loop, and a fake GitHub.
//
// What stands for Dispatch's in the processor: a verify pass is the reads' Pass, a reconcile pass
// the reconcile's Pass. Dispatch's stored row of a pull request is the processor's record of pull
// requests (reads.Pulls) and the listing the reconcile reads from GitHub (seedHead); a missing row
// is a record and a listing that name no row, and an unreadable one a record and a listing that
// cannot be read. Dispatch's limit on the App's budget, which no installation-token call of the
// processor meets (Cipher mints its tokens), is the budget's 80% stop ("stop"); the installation's
// limit is the installation's shared backoff. A whole read of the processor reads the head's
// statuses too, which assertRunningSuiteReads counts, and Dispatch's token reads are Cipher's.
func TestTheProcessorKeepsRepairC(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		// verify_retirement_test.go
		{"TestObsoleteRunningSuiteSuccessorsKeepTheFullStopCadence", obsoleteSuccessorsKeepTheFullStopCadence},
		{"TestRunningSuiteRetirementIsPerPullRequestNotPerSHA", retirementIsPerPullRequestNotPerSHA},
		{"TestInconclusiveRunningSuiteEvidenceKeepsTheRequestAndBoundsAttempts", inconclusiveEvidenceKeepsTheRequestAndBoundsAttempts},
		{"TestRunningSuiteCurrentnessSendsNothingUnderALimitOrCancellation", currentnessSendsNothingUnderALimitOrCancellation},
		{"TestAWholeReadThatChangesTheRecordRetiresOnlyItsOwnSuccessor", wholeReadThatChangesTheRecordRetiresOnlyItsOwnSuccessor},
		{"TestARetirementCommitsBeforeDeletingItsRequest", retirementCommitsBeforeDeletingItsRequest},
		{"TestRetireVerifyRefusedOrAnsweredKeepsTheRequest", retireVerifyRefusedOrAnsweredKeepsTheRequest},
		{"TestDispatchRestartsAndRetriesBetweenTheStopAndTheDelete", restartsAndRetriesBetweenTheStopAndTheDelete},
		{"TestRunningSuiteRetirementPreservesAMarkedListenerRecord", retirementPreservesAMarkedListenerRecord},
		{"TestARecreatedRecordKeepsItsNewClaimAndRequestDuringRetirement", recreatedRecordKeepsItsNewClaimAndRequest},
		{"TestARefreshOrTakeoverDuringCurrentnessReadStillRetiresTheEpisode", refreshOrTakeoverStillRetiresTheEpisode},
		{"TestARecreatedBucketRefusesTheEarlierStreamsRetirement", recreatedBucketRefusesTheEarlierStreamsRetirement},
		{"TestACachedRetirementRetryKeepsARecreatedBucketsRequest", cachedRetirementRetryKeepsARecreatedBucketsRequest},
		{"TestATTLOldRunningSuiteRetirementStaysStopped", ttlOldRetirementStaysStopped},
		// verify_reactivation_test.go
		{"TestOneTakeUpRestoresTheSameSHAWithoutAWebhookAndPublishesOnlyTheNewEpisode", oneTakeUpRestoresTheSameSHA},
		{"TestAStoppedHeadWithoutTakeUpWaitsForItsRetry", stoppedHeadWithoutTakeUpWaitsForItsRetry},
		{"TestStoppedHeadReactivationRequiresConclusiveFreshEvidence", reactivationRequiresConclusiveFreshEvidence},
		{"TestANewerStopWinsOverTheTakeUpsEarlierEvidence", newerStopWinsOverTheTakeUpsEarlierEvidence},
		{"TestARecreatedStreamWinsOverAStopReadBeforeTheTakeUp", recreatedStreamWinsOverAStopReadBeforeTheTakeUp},
		{"TestASnapshotChangeAndReturnUnderATTLOldStopNeedsANewAnswer", snapshotChangeAndReturnNeedsANewAnswer},
		{"TestAListenersGiveUpStopClearsOnlyAfterWholeAndCurrentReads", giveUpStopClearsOnlyAfterWholeAndCurrentReads},
		{"TestATakeUpLimitedOrCanceledAfterItsWholeReadKeepsTheStop", takeUpLimitedOrCanceledKeepsTheStop},
		{"TestARefusedClearIsReadAgainAtTheNextPass", refusedClearIsReadAgainAtTheNextPass},
		{"TestAnObsoleteStoppedHeadKeepsTheUnrecordedWait", obsoleteStoppedHeadKeepsTheUnrecordedWait},
		{"TestAClearRefusedByAChangedStreamIsReadAgainAtTheNextPass", clearRefusedByAChangedStreamIsReadAgain},
		{"TestAClearThatFailsWithAWriteErrorKeepsTheUnrecordedWait", clearThatFailsWithAWriteErrorKeepsTheWait},
		// verify_test.go
		{"TestAClosedPullRequestRetiresItsRunningSuiteVerifyEpisode", func(t *testing.T) { checkObsoleteRunningSuite(t, "closed", headSHA) }},
		{"TestAMovedPullRequestRetiresItsRunningSuiteVerifyEpisode", func(t *testing.T) { checkObsoleteRunningSuite(t, "open", headOf(8)) }},
		{"TestACurrentPullRequestKeepsItsRunningSuiteVerifyRequest", func(t *testing.T) { checkHeldRunningSuite(t, false) }},
		{"TestAClaimlessVerifyRequestKeepsItsRunningSuiteHold", func(t *testing.T) { checkHeldRunningSuite(t, true) }},
		{"TestARestartedDispatchBoundsItsRunningSuiteCurrentnessReads", restartedProcessBoundsItsCurrentnessReads},
		{"TestAStaggeredHandoverStartsItsOwnCurrentnessReadBound", staggeredHandoverStartsItsOwnReadBound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// --- verify_retirement_test.go ---

func obsoleteSuccessorsKeepTheFullStopCadence(t *testing.T) {
	h, settlements, writes := runningSuiteHarness(t, cistore.WithTTL(24*time.Hour))
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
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
	h.assertRunningSuiteReads(5, 5, 5)
}

func retirementIsPerPullRequestNotPerSHA(t *testing.T) {
	h, obsoleteSettlements, obsoleteWrites := runningSuiteHarness(t)
	heldSettlements := h.subscribeTo(8)
	heldWrites := h.proofRequestObserver("8")
	h.seedHead(8, headSHA, "open", longAgo)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
	h.github.SetPull(gitHubOwner, gitHubName, 8, "open", headSHA)
	h.post(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"), 8)
	obsolete := h.proofRequest("7", 0)
	held := h.proofRequest("8", 0)
	started := h.ciClock.Now()
	for minute := 0; minute <= 11; minute++ {
		h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
		h.verifyPass()
		h.requireProofHold(held)
	}
	h.noSettlement(obsoleteSettlements, "while the obsolete pull's episodes retire")
	h.noSettlement(heldSettlements, "while the other pull at the same SHA remains current")
	if got := h.proofEpisodeErrors(held.Revision); got != 1 {
		t.Fatalf("the current pull logged %d ten-minute ERRORs, want one:\n%s", got, h.loopLogs.String())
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
	h.requireProofReads(14, 14, 2, 1) // Pull request 8's one independent currentness read.
	if got := h.github.Count("/repos/" + gitHubRepository + "/pulls/8"); got != 1 {
		t.Fatalf("current pull named reads = %d, want one", got)
	}
	if got := h.github.Count("/repos/" + gitHubRepository + "/commits/" + headSHA + "/pulls"); got != 0 {
		t.Fatalf("retirement spent %d SHA-wide list reads, want none", got)
	}
}

// A failure of currentness evidence never becomes a permanent failure of the whole verify
// request. Failed attempts share the same per-process thirty-minute bound as usable answers.
func inconclusiveEvidenceKeepsTheRequestAndBoundsAttempts(t *testing.T) {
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
			h.seedHead(7, headOf(8), "closed", longAgo)
			h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
		}},
		{name: "missing row", setup: (*harness).removeProofRows},
		{name: "unreadable row", setup: (*harness).hideProofRows},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes := runningSuiteHarness(t)
			h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
			request := h.waitForRequest(0)
			if row.status != 0 {
				h.github.AnswerStatus(namedPullPath, row.status)
			}
			if row.body != "" {
				h.github.SetPullBody(gitHubOwner, gitHubName, 7, row.body)
			}
			if row.setup != nil {
				row.setup(h)
			}
			started := h.ciClock.Now()
			for minute := 0; minute <= 31; minute++ {
				// A 429 holds the installation for the minute GitHub asks for, which the next
				// minute's pass has passed: no wait of the product's is shortened.
				h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
				h.verifyPass()
				h.requireProofHold(request)
				want := row.pulls / 2
				if minute >= 30 {
					want = row.pulls
				}
				if got := h.github.Count(namedPullPath); got != want {
					t.Fatalf("minute %d: named-pull attempts = %d, want %d", minute, got, want)
				}
			}
			h.noSettlement(settlements, "after inconclusive evidence past the ten-minute ERROR point")
			if got := h.proofEpisodeErrors(request.Revision); got != 3 {
				t.Fatalf("the unproved request logged %d ERRORs, want its three unanswered ERRORs:\n%s", got, h.loopLogs.String())
			}
			if len(h.lines(reads.RetiredLine)) != 0 || strings.Contains(h.loopLogs.String(), listenerVerifyGaveUp) {
				t.Fatalf("inconclusive evidence ended the episode:\n%s\n%s", h.logs.String(), h.loopLogs.String())
			}
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want one held request", got)
			}
			h.requireProofReads(32, 32, row.pulls, 0)
		})
	}
}

func currentnessSendsNothingUnderALimitOrCancellation(t *testing.T) {
	for _, afterWhole := range []bool{false, true} {
		for _, gate := range []string{"stop", "installation", "cancellation"} {
			name := gate + " before the whole read"
			if afterWhole {
				name = gate + " after the whole read"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h, settlements, writes := runningSuiteHarness(t)
				h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
				request := h.waitForRequest(0)
				ctx, cancel := context.WithCancel(h.ctx)
				defer cancel()
				closeGate := func() { h.closeProofGate(gate, cancel) }
				if afterWhole {
					h.interposeProofWriter().afterRuns = closeGate
				} else {
					closeGate()
				}
				h.reads.Pass(ctx)
				h.requireProofHold(request)
				h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
				h.noSettlement(settlements, "while a limit or cancellation prevents currentness evidence")
				whole := 0
				if afterWhole {
					whole = 1
				}
				h.requireProofReads(whole, 0, 0, 0)
				if got := h.verifyRequestWrites(writes); got != 1 {
					t.Fatalf("request puts = %d, want one held request", got)
				}
				if got := h.proofEpisodeErrors(request.Revision); got != 1 {
					t.Fatalf("the unanswered request logged %d ERRORs, want one", got)
				}
			})
		}
	}
}

func wholeReadThatChangesTheRecordRetiresOnlyItsOwnSuccessor(t *testing.T) {
	h, settlements, writes := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
	old := h.waitForRequest(0)
	first := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	second := checkRun(2, "lint", "completed", "success", otherApp, "2026-11-22T00:06:00Z")
	h.github.SetCheckRuns(gitHubOwner, gitHubName, headSHA, first, second)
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
	h.requireProofReads(2, 2, 2, 0)
}

// The deletion callback drives the listener to its actual timeout before returning. A processor
// that deletes before stopping must therefore reach the listener's give-up ERROR.
func retirementCommitsBeforeDeletingItsRequest(t *testing.T) {
	h, settlements, writes := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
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
			t.Errorf("deleting before a committed stop reached %d listener ERRORs:\n%s", got, h.loopLogs.String())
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
	h.requireProofReads(1, 1, 1, 0)
}

func retireVerifyRefusedOrAnsweredKeepsTheRequest(t *testing.T) {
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
			h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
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
					t.Fatalf("the interleaved record's retirement = %v at revision %d (%v), want %v with no write", outcome, revision, err, row.outcome)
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
			if lines := h.lines(reads.RetiredLine); len(lines) != 0 {
				t.Fatalf("retirement %v logged %d retirements, want none:\n%s", row.outcome, len(lines), h.logs.String())
			}
			h.requireProofReads(1, 1, 1, 0)
		})
	}
}

func restartsAndRetriesBetweenTheStopAndTheDelete(t *testing.T) {
	h, settlements, writes := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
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
				t.Errorf("the canceled delete answered %v, want context.Canceled", err)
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
	h.requireProofReads(1, 1, 1, 0)
	// A fresh process has no memory of the retirement. It reads once, finds the episode ended,
	// then retries only its failed delete, without another read or another stop.
	restarted := h.replica()
	restarted.Pass(h.ctx)
	restarted.Pass(h.ctx)
	h.requireProofRequestGone(request)
	if after, revision, _ := h.record(); revision != stopRevision || !reflect.DeepEqual(after, stopped) {
		t.Fatalf("delete retries rewrote the stop: before %+v at %d, after %+v at %d", stopped, stopRevision, after, revision)
	}
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "after the restarted processor deletes the stopped request")
	h.requireNoProofErrors()
	h.requireProofReads(2, 2, 2, 0)
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("request puts = %d, want the original request alone", got)
	}
}

func retirementPreservesAMarkedListenerRecord(t *testing.T) {
	h, settlements, writes := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	before, _, _ := h.record()
	before.Checks["merge-window"] = cistore.Check{Name: "merge-window", CheckRunID: 3, AppID: verdictAppID, MergeWindow: true, Status: "completed", Conclusion: "success"}
	h.putProofRecord(before)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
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
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("retirement changed more than the guarded listener transition:\nwant %+v\n got %+v", want, after)
	}
	h.noSettlement(settlements, "after retiring the marked listener record")
	h.advanceSummaryTo(readAt.Add(11 * time.Minute))
	h.noSettlement(settlements, "past the marked retired episode's ten-minute ERROR")
	later, _, ok := h.record()
	if !ok || h.proofEpisodeErrors(request.Revision) != 0 || !later.Checks["merge-window"].MergeWindow {
		t.Fatalf("the marked record's retired episode logged an ERROR or lost the mark (present=%t, mark=%v):\n%s", ok, later.Checks["merge-window"].MergeWindow, h.loopLogs.String())
	}
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want the retired episode and its unproved successor", got)
	}
	h.requireProofReads(1, 1, 1, 0)
}

func recreatedRecordKeepsItsNewClaimAndRequest(t *testing.T) {
	for _, boundary := range []string{"after the request read", "during the named pull read"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes := runningSuiteHarness(t)
			h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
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
				writer := h.interposeProofWriter()
				writer.afterRequests = func() {
					writer.afterRequests = nil
					recreate()
				}
				h.verifyPass()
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
			h.requireProofReads(1, 1, 1, 0)
		})
	}
}

func refreshOrTakeoverStillRetiresTheEpisode(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		name := "refresh"
		if takeover {
			name = "takeover"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes := runningSuiteHarness(t)
			h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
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
			h.requireProofReads(1, 1, 1, 0)
		})
	}
}

func recreatedBucketRefusesTheEarlierStreamsRetirement(t *testing.T) {
	h, settlements, writes := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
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
		reader, err := h.openWriter()()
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
	h.setOpen(h.openWriter())
	h.requireProofHold(fresh)
	h.noSettlement(settlements, "after refusing retirement evidence from the deleted stream")
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "while the recreated stream's request remains unproved")
	h.requireProofHold(fresh)
	if got := h.proofEpisodeErrors(fresh.Revision); got != 1 {
		t.Fatalf("the new stream's request logged %d ten-minute ERRORs, want one", got)
	}
	if len(h.lines(reads.RetiredLine)) != 0 {
		t.Fatalf("the old stream retired a new stream's episode: %s", h.logs.String())
	}
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want one episode in each stream", got)
	}
	h.requireProofReads(1, 1, 1, 0)
}

func cachedRetirementRetryKeepsARecreatedBucketsRequest(t *testing.T) {
	h, settlements, writes := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
	h.setOpen(h.openWriter(kvwatch.WithStreamProbeInterval(0)))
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
				t.Errorf("the canceled delete answered %v, want context.Canceled", err)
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
	var newReader reads.Writer
	writer.afterRequests = func() {
		writer.afterRequests = nil
		h.recreateProofBucket()
		if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
			t.Fatalf("move the listener to the recreated bucket: %v", err)
		}
		// Pad the recreated stream before the record, claim and verify request puts so the new
		// bucket's live verify request lands at the exact revision the cached retry holds.
		for seq := uint64(3); seq < old.Revision; seq++ {
			if _, err := h.ci.Put("pad."+strconv.FormatUint(seq, 10), []byte("{}")); err != nil {
				t.Fatalf("pad the recreated bucket before revision %d: %v", old.Revision, err)
			}
		}
		before.Claim = nil
		h.putProofRecord(before)
		var err error
		newReader, err = h.openWriter()()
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
		h.requireProofReads(1, 1, 1, 0)
		if got := len(h.lines(reads.RetiredLine)); got != 1 {
			t.Fatalf("%s: retirements logged = %d, want only the first pass's retirement:\n%s", when, got, h.logs.String())
		}
		if got := len(h.lines(notRetired)); got != wantRefusals {
			t.Fatalf("%s: refused retirement WARNs = %d, want %d:\n%s", when, got, wantRefusals, h.logs.String())
		}
	}

	h.verifyPass()
	assertNewBucketIntact("after the cached retry pass", 1)

	// A further pass still listing the old stream's request changes nothing.
	h.verifyPass()
	assertNewBucketIntact("after a further pass", 2)

	h.setOpen(func() (reads.Writer, error) { return newReader, nil })
	h.requireProofHold(fresh)
	h.noSettlement(settlements, "after refusing the cached retry against the recreated bucket")
	h.requireNoProofErrors()
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want one episode in each stream", got)
	}
}

// A TTL-old episode stays stopped, with no successor, past the earlier give-up and ERROR points.
func ttlOldRetirementStaysStopped(t *testing.T) {
	h, settlements, writes := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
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
	h.requireProofReads(1, 1, 1, 0)
}

// --- verify_reactivation_test.go ---

// stoppedProofHarness is runningSuiteHarness with its head's episode retired for a closed pull
// request, TTL-old where ttlOld says so.
func stoppedProofHarness(t *testing.T, ttlOld bool) (*harness, *nats.Subscription, *nats.Subscription, contracts.CIVerifyRequest, cistore.State) {
	t.Helper()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	if ttlOld {
		h.makeProofTTLOld()
	}
	h.verifyPass()
	stopped := h.requireProofStop(request)
	h.requireProofRequestGone(request)
	h.noSettlement(settlements, "after the closed head's real retirement")
	return h, settlements, writes, request, stopped
}

// The pass restores the same bytes without a webhook. Its clear changes only the three stop
// fields, never the snapshot or generation, and does not answer the next episode's request.
func oneTakeUpRestoresTheSameSHA(t *testing.T) {
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, false)
	originalRuns, err := json.Marshal(stopped.Checks)
	if err != nil {
		t.Fatal(err)
	}
	// Retire another pull at the identical SHA. Its closed row is not candidacy for this take-up:
	// it closed past the reconcile's reach, so the reconcile lists it not at all.
	otherSettlements := h.subscribeTo(8)
	h.seedHead(8, headSHA, "closed", outOfReach)
	h.github.SetPull(gitHubOwner, gitHubName, 8, "closed", headSHA)
	h.post(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"), 8)
	otherRequest := h.proofRequest("8", 0)
	h.verifyPass()
	otherBefore, otherRevision := h.recordAt(8, headSHA)
	if otherBefore == nil || otherBefore.VerifyStopped == "" || otherBefore.Claim != nil {
		t.Fatalf("the sibling pull did not stop on its own evidence: %+v", otherBefore)
	}
	h.noSettlement(otherSettlements, "after retiring the sibling pull")

	h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
	// The in-progress suite was never a stored observation. Removing it changes no record byte.
	h.github.SetCheckSuites(gitHubOwner, gitHubName, headSHA)
	writer := h.interposeProofWriter()
	clears := 0
	writer.afterClear = func(cleared bool) {
		if !cleared {
			t.Error("one take-up did not clear the exact stop it read")
		}
		clears++
		after, _, _ := h.record()
		want := stopped
		want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
		if !reflect.DeepEqual(after, want) || after.Hash() != stopped.Hash() || after.Hash() != stopped.VerifyStopped {
			t.Errorf("the clear changed more than its three fields:\nwant %+v\n got %+v", want, after)
		}
		encoded, err := json.Marshal(after.Checks)
		if err != nil || string(encoded) != string(originalRuns) {
			t.Errorf("the no-webhook take-up changed the run bytes: before %s, after %s (%v)", originalRuns, encoded, err)
		}
		if other, revision := h.recordAt(8, headSHA); revision != otherRevision || !reflect.DeepEqual(other, otherBefore) {
			t.Errorf("clearing pull request 7 changed pull request 8 at the same SHA: before %+v at %d, after %+v at %d", otherBefore, otherRevision, other, revision)
		}
	}
	h.pass()
	if clears != 1 || len(h.lines(reads.RestoredLine)) != 1 {
		t.Fatalf("one take-up made %d clears and logged %d reactivations", clears, len(h.lines(reads.RestoredLine)))
	}
	line := h.lines(reads.RestoredLine)[0]
	if line["level"] != "INFO" || line["repository"] != gitHubRepository || line["pr"] != pullNumber ||
		line["sha"] != headSHA || line["pull_state"] != "open" || line["pull_head_sha"] != headSHA ||
		number(t, line, "generation") != int(stopped.Generation) || line["pull_read_at"] == nil {
		t.Fatalf("the clear logged incomplete evidence: %v", line)
	}
	next := h.proofRequest("7", retired.Revision)
	if next.ClaimID == retired.ClaimID || next.Episode != stopped.Generation {
		t.Fatalf("the clear did not require a new claim and request: retired %+v, next %+v", retired, next)
	}
	h.requireProofHold(next)
	h.noSettlement(settlements, "after the clear and before an answer of the new episode")
	h.verifyPass()
	settlement := h.settlement(settlements, "after the new episode's own verify answer")
	if settlement.Generation != next.Episode || settlement.Snapshot != stopped.Hash() || settlement.Passed.Count != 1 {
		t.Fatalf("the settlement is not the new episode's unchanged snapshot: %+v", settlement)
	}
	settled := h.settledRecord()
	if settled.EmittedCount != 1 || settled.Hash() != stopped.Hash() || settled.SettledHash != stopped.Hash() {
		t.Fatalf("the restored record was not settled exactly once on its own answer: %+v", settled)
	}
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "after the restored head's one settlement")
	h.noSettlement(otherSettlements, "while the sibling's new episode is unproved")
	if h.proofEpisodeErrors(retired.Revision) != 0 || h.proofEpisodeErrors(otherRequest.Revision) != 0 {
		t.Fatalf("a retired episode logged an ERROR:\n%s", h.loopLogs.String())
	}
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("pull request 7 puts = %d, want the retired request and the new episode's request", got)
	}
	h.requireProofReads(4, 2, 2, 3) // Two reconcile lists and pull request 8's named read.
	if got := h.github.Count("/repos/" + gitHubRepository + "/pulls/8"); got != 1 {
		t.Fatalf("sibling named-pull reads = %d, want its retirement alone", got)
	}
	// Repair C's currentness reads are the reads' own calls (call=read), counted in the reads'
	// budget, the reconcile's whole read its own (call=reconcile).
	pullCallLines := h.callLines(namedPullPath)
	if len(pullCallLines) != 3 {
		t.Fatalf("named-pull call lines = %d, want 3 (pull 7 retirement, pull 8 retirement, pull 7 take-up): %v", len(pullCallLines), pullCallLines)
	}
	for _, line := range pullCallLines {
		if line["call"] != github.CallRead {
			t.Fatalf("a currentness read was logged as call %v, want %s: %v", line["call"], github.CallRead, line)
		}
	}
}

func stoppedHeadWithoutTakeUpWaitsForItsRetry(t *testing.T) {
	for _, ttlOld := range []bool{false, true} {
		name := "finite backoff"
		if ttlOld {
			name = "TTL-old stop"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, retired, stopped := stoppedProofHarness(t, ttlOld)
			h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
			h.github.SetCheckSuites(gitHubOwner, gitHubName, headSHA)
			if ttlOld {
				h.advanceSummaryTo(h.ciClock.Now().Add(31 * time.Minute))
				h.noSettlement(settlements, "without take-up of a current but TTL-old stopped head")
				if after, _, _ := h.record(); !reflect.DeepEqual(after, stopped) || stopped.VerifyRetryAt != 0 {
					t.Fatalf("a TTL-old stop restarted without a take-up: before %+v, after %+v", stopped, after)
				}
				h.requireProofReads(1, 1, 1, 0)
				if got := h.verifyRequestWrites(writes); got != 1 {
					t.Fatalf("request puts = %d, want the retired episode alone", got)
				}
			} else {
				retry := time.UnixMilli(stopped.VerifyRetryAt)
				h.advanceSummaryTo(retry.Add(-time.Millisecond))
				if state, _, _ := h.record(); state.Claim != nil || len(h.requests()) != 0 {
					t.Fatalf("the stopped head restarted before VerifyRetryAt: %+v", state)
				}
				h.advanceSummaryTo(retry)
				next := h.waitForRequest(retired.Revision)
				claimed, _, _ := h.record()
				if claimed.Claim == nil || claimed.Claim.ClaimedAt != retry.UnixMilli() ||
					next.Episode != stopped.Generation || next.ClaimID == retired.ClaimID {
					t.Fatalf("the head did not restart exactly at %s on its new episode: claim %+v, request %+v", retry, claimed.Claim, next)
				}
				h.noSettlement(settlements, "at VerifyRetryAt before the new request is answered")
				h.verifyPass()
				if summary := h.settlement(settlements, "after the retry episode's own answer"); summary.Generation != next.Episode {
					t.Fatalf("the retry published the wrong episode: %+v", summary)
				}
				h.settledRecord()
				h.advanceSummaryTo(retry.Add(11 * time.Minute))
				h.noSettlement(settlements, "after the retry episode settled once")
				h.requireProofReads(2, 1, 1, 0)
				if got := h.verifyRequestWrites(writes); got != 2 {
					t.Fatalf("request puts = %d, want the retired and retry episodes", got)
				}
			}
			if len(h.lines(reads.RestoredLine)) != 0 {
				t.Fatal("a stop was cleared without a take-up")
			}
			h.requireNoProofErrors()
		})
	}
}

func reactivationRequiresConclusiveFreshEvidence(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
		setup  func(*harness)
		whole  int
		pulls  int
	}{
		{name: "404", status: http.StatusNotFound, whole: 1, pulls: 1},
		{name: "403", status: http.StatusForbidden, whole: 1, pulls: 1},
		{name: "429", status: http.StatusTooManyRequests, whole: 1, pulls: 1},
		{name: "5xx", status: http.StatusBadGateway, whole: 1, pulls: 1},
		{name: "timeout", setup: (*harness).timeoutProofPull, whole: 1, pulls: 1},
		{name: "malformed JSON", body: `{`, whole: 1, pulls: 1},
		{name: "missing number", body: `{"state":"open","head":{"sha":"` + headSHA + `"}}`, whole: 1, pulls: 1},
		{name: "missing state", body: `{"number":7,"head":{"sha":"` + headSHA + `"}}`, whole: 1, pulls: 1},
		{name: "missing head sha", body: `{"number":7,"state":"open","head":{}}`, whole: 1, pulls: 1},
		{name: "wrong number", body: `{"number":8,"state":"open","head":{"sha":"` + headSHA + `"}}`, whole: 1, pulls: 1},
		{name: "closed", body: `{"number":7,"state":"closed","head":{"sha":"` + headSHA + `"}}`, whole: 1, pulls: 1},
		{name: "moved", body: `{"number":7,"state":"open","head":{"sha":"another-head"}}`, whole: 1, pulls: 1},
		{name: "whole read fails", setup: func(h *harness) { h.github.AnswerStatus(checkRunsPath, http.StatusBadGateway) }},
		{name: "missing row", setup: (*harness).removeProofRows},
		{name: "unreadable row", setup: (*harness).hideProofRows},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, _, stopped := stoppedProofHarness(t, true)
			_, beforeRevision, _ := h.record()
			h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
			if row.status != 0 {
				h.github.AnswerStatus(namedPullPath, row.status)
			}
			if row.body != "" {
				h.github.SetPullBody(gitHubOwner, gitHubName, 7, row.body)
			}
			if row.setup != nil {
				row.setup(h)
			}
			h.pass()
			if after, revision, _ := h.record(); revision != beforeRevision || !reflect.DeepEqual(after, stopped) {
				t.Fatalf("inconclusive evidence cleared or changed the stop: before %+v at %d, after %+v at %d", stopped, beforeRevision, after, revision)
			}
			h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
			h.noSettlement(settlements, "after a take-up with no conclusive currentness evidence")
			if len(h.lines(reads.RestoredLine)) != 0 || len(h.requests()) != 0 {
				t.Fatalf("inconclusive evidence reactivated the stopped head: %s", h.logs.String())
			}
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want the retired episode alone", got)
			}
			h.requireNoProofErrors()
			h.requireActionsProbes(1) // Only the initial held verify, never this restoration read.
			if got := h.github.Count(namedPullPath); got != 1+row.pulls {
				t.Fatalf("named-pull reads = %d, want %d including the retirement", got, 1+row.pulls)
			}
			if got := h.github.Count(checkSuitesPath); got != 1+row.whole {
				t.Fatalf("whole head reads = %d, want %d including the retirement", got, 1+row.whole)
			}
			wantRuns := 1 + row.whole
			if row.name == "whole read fails" {
				wantRuns++
			}
			if got := h.github.Count(checkRunsPath); got != wantRuns {
				t.Fatalf("check-run reads = %d, want %d", got, wantRuns)
			}
			if got := h.github.Count(statusesPath); got != 1+row.whole {
				t.Fatalf("status-list reads = %d, want %d", got, 1+row.whole)
			}
			// One initial held verify (seven GETs), then the row's intended restoration path.
			lists, partial := 2, 0
			if row.name == "unreadable row" {
				lists = 1
			} // Open-list failure stops before closed.
			if row.name == "whole read fails" {
				partial = 1
			} // Only check-runs was sent.
			if got, want := len(h.github.Received()), 7+3*row.whole+row.pulls+lists+partial; got != want {
				t.Fatalf("restoration path made %d requests, want %d", got, want)
			}
		})
	}
}

func newerStopWinsOverTheTakeUpsEarlierEvidence(t *testing.T) {
	for _, repeats := range []bool{false, true} {
		name := "a later backoff stop"
		if repeats {
			name = "clear claim stop repeats count one retry zero"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, oldRequest, earlier := stoppedProofHarness(t, repeats)
			h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
			writer := h.interposeProofWriter()
			var newer cistore.State
			var newerRevision uint64
			var newerRequest contracts.CIVerifyRequest
			writer.afterCarriage = func(carriage cistore.Carriage) {
				if !carriage.Stopped {
					return
				}
				writer.mu.Lock()
				writer.afterCarriage = nil
				writer.mu.Unlock()
				if repeats {
					if cleared, err := writer.Writer.ClearVerifyStop(h.ctx, oldRequest.Head, carriage.Stop, carriage.Stream); err != nil || !cleared {
						t.Fatalf("clear the earlier stop before a new claim: %v, %v", cleared, err)
					}
				} else {
					h.advanceSummaryTo(time.UnixMilli(earlier.VerifyRetryAt))
				}
				newerRequest = h.waitForRequest(oldRequest.Revision)
				outcome, _, err := writer.Writer.RetireVerify(h.ctx, newerRequest)
				if err != nil || outcome != cistore.RetirementStopped {
					t.Fatalf("write the newer real stop: %v, %v", outcome, err)
				}
				if err := writer.Writer.DoneVerifying(h.ctx, newerRequest.Head, newerRequest.Revision); err != nil {
					t.Fatalf("delete the newer stopped request: %v", err)
				}
				newer, newerRevision, _ = h.record()
				if newer.Generation <= earlier.Generation {
					t.Fatalf("the newer stop did not move generation: earlier %+v, newer %+v", earlier, newer)
				}
				if repeats && (newer.VerifyStopped != earlier.VerifyStopped || newer.VerifyStops != 1 || newer.VerifyRetryAt != 0) {
					t.Fatalf("the intervening clear/claim/stop did not repeat the three values: earlier %+v, newer %+v", earlier, newer)
				}
			}
			h.pass()
			if newerRequest.Revision == 0 {
				t.Fatal("the take-up never read the stopped record")
			}
			if after, revision, _ := h.record(); revision != newerRevision || !reflect.DeepEqual(after, newer) {
				t.Fatalf("the old take-up cleared a newer stop: before %+v at %d, after %+v at %d", newer, newerRevision, after, revision)
			}
			h.noSettlement(settlements, "after the newer stop defeats the stale clear")
			h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
			h.noSettlement(settlements, "past the newer stopped episode's ten-minute ERROR")
			if len(h.lines(reads.RestoredLine)) != 0 || h.proofEpisodeErrors(newerRequest.Revision) != 0 {
				t.Fatalf("the stale take-up reactivated or logged an ERROR for the newer stopped episode:\n%s\n%s", h.logs.String(), h.loopLogs.String())
			}
			h.requireProofReads(2, 1, 2, 2) // One reconcile pass's two repository lists.
			wantWrites := 3
			if repeats {
				wantWrites = 2
			}
			if got := h.verifyRequestWrites(writes); got != wantWrites {
				t.Fatalf("request puts = %d, want %d for the two stopped episodes and any due unproved successor", got, wantWrites)
			}
		})
	}
}

func recreatedStreamWinsOverAStopReadBeforeTheTakeUp(t *testing.T) {
	h, settlements, writes, _, stopped := stoppedProofHarness(t, true)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
	oldStream := h.ciStream()
	var madeRevision uint64
	h.duringProofRead(namedPullPath, h.pass, func() {
		h.recreateProofBucket()
		madeRevision = h.putProofRecord(stopped)
		if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
			t.Fatalf("rewatch the recreated stopped record: %v", err)
		}
		if h.ciStream() == oldStream {
			t.Fatal("the stream recreation did not change its identity")
		}
	})
	if after, revision, _ := h.record(); revision != madeRevision || !reflect.DeepEqual(after, stopped) {
		t.Fatalf("old-stream evidence cleared the new stream's identical stop: %+v at %d, want %+v at %d", after, revision, stopped, madeRevision)
	}
	h.noSettlement(settlements, "after refusing a clear from the previous stream")
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "with the new stream's TTL-old stop still in force")
	if len(h.lines(reads.RestoredLine)) != 0 {
		t.Fatal("the previous stream's take-up logged a successful clear")
	}
	h.requireNoProofErrors()
	h.requireProofReads(2, 1, 2, 2)
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("request puts = %d, want the original stopped episode alone", got)
	}
}

func snapshotChangeAndReturnNeedsANewAnswer(t *testing.T) {
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, true)
	failed := checkRun(1, "ci-ok", "completed", "failure", otherApp, "2026-11-22T00:06:00Z")
	returned := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:07:00Z")
	h.post(failed, 7)
	h.post(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:07:00Z"), 7)
	back, _, _ := h.record()
	if back.Hash() != stopped.Hash() || back.Generation <= stopped.Generation || back.Claim != nil || back.VerifyRetryAt != 0 {
		t.Fatalf("the change-and-return did not leave the old stopped snapshot under a later generation: before %+v, after %+v", stopped, back)
	}
	h.github.SetCheckRuns(gitHubOwner, gitHubName, headSHA, returned)
	h.github.SetCheckSuites(gitHubOwner, gitHubName, headSHA)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
	h.pass()
	next := h.waitForRequest(retired.Revision)
	h.requireProofHold(next)
	h.noSettlement(settlements, "after restoring a changed-and-returned snapshot, before its own answer")
	h.verifyPass()
	if summary := h.settlement(settlements, "after the returned snapshot's own answer"); summary.Generation != next.Episode || summary.Snapshot != stopped.Hash() {
		t.Fatalf("the returned snapshot published the wrong episode: %+v", summary)
	}
	h.settledRecord()
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "after the changed-and-returned snapshot settled once")
	h.requireNoProofErrors()
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want the retired and returned episodes", got)
	}
	h.requireProofReads(3, 1, 2, 2)
}

func giveUpStopClearsOnlyAfterWholeAndCurrentReads(t *testing.T) {
	for _, failure := range []string{"whole read fails", "currentness read is obsolete"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes := runningSuiteHarness(t)
			request := h.waitForRequest(0)
			writer, err := h.opener()
			if err != nil {
				t.Fatal(err)
			}
			if err := writer.DoneVerifying(h.ctx, request.Head, request.Revision); err != nil {
				t.Fatalf("delete the request as a permanent verify failure does: %v", err)
			}
			h.advanceSummaryTo(h.ciClock.Now().Add(2 * time.Minute))
			stopped := h.requireProofStop(request)
			h.noSettlement(settlements, "after the listener's own give-up")
			if h.proofEpisodeErrors(request.Revision) != 1 {
				t.Fatalf("the listener's own give-up did not log its expected ERROR:\n%s", h.loopLogs.String())
			}
			h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
			if failure == "whole read fails" {
				h.github.AnswerStatus(checkRunsPath, http.StatusBadGateway)
			} else {
				h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
			}
			h.pass()
			if after, _, _ := h.record(); !reflect.DeepEqual(after, stopped) || len(h.lines(reads.RestoredLine)) != 0 {
				t.Fatalf("a give-up stop cleared without both reads: before %+v, after %+v", stopped, after)
			}
			if failure == "whole read fails" && h.github.Count(namedPullPath) != 0 {
				t.Fatal("a failed whole read was followed by a currentness read")
			}
			h.github.AnswerStatus(checkRunsPath, 0)
			h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
			h.github.SetCheckSuites(gitHubOwner, gitHubName, headSHA)
			// A fresh process takes up the head without the failed pass's wait.
			h.replica()
			h.pass()
			if len(h.lines(reads.RestoredLine)) != 1 {
				t.Fatalf("whole and fresh-current reads did not clear the give-up stop: %s", h.logs.String())
			}
			next := h.waitForRequest(request.Revision)
			h.noSettlement(settlements, "after clearing a give-up stop without answering the next episode")
			h.verifyPass()
			if summary := h.settlement(settlements, "after the new episode's own answer"); summary.Generation != next.Episode {
				t.Fatalf("the give-up reactivation published the old episode: %+v", summary)
			}
			h.settledRecord()
			h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
			h.noSettlement(settlements, "after one settlement of the reactivated give-up stop")
			if h.proofEpisodeErrors(request.Revision) != 1 || h.proofEpisodeErrors(next.Revision) != 0 {
				t.Fatalf("reactivation changed the expected before/after-stop ERROR behavior:\n%s", h.loopLogs.String())
			}
			if got := h.verifyRequestWrites(writes); got != 2 {
				t.Fatalf("request puts = %d, want the given-up and newly answered episodes", got)
			}
			if failure == "whole read fails" {
				if h.github.Count(checkRunsPath) != 3 || h.github.Count(checkSuitesPath) != 2 || h.github.Count(namedPullPath) != 1 {
					t.Fatalf("failed whole read followed by recovery had the wrong reads: runs %d, suites %d, pulls %d",
						h.github.Count(checkRunsPath), h.github.Count(checkSuitesPath), h.github.Count(namedPullPath))
				}
				if got := h.github.Count(statusesPath); got != 2 {
					t.Fatalf("recovery status-list reads = %d, want two completed whole reads", got)
				}
				if got := len(h.github.Received()); got != 12 {
					t.Fatalf("failed whole/read recovery made %d requests, want 12 (four listings, seven base transfers, one named pull)", got)
				}
			} else {
				h.requireProofReads(3, 0, 2, 4) // Two reconcile passes, no Actions verify hold.
			}
			h.requireActionsProbes(0)
		})
	}
}

// The whole read may finish just before a limit or cancellation. Neither grants a named-pull read
// or a clear, even though this pass already has the stopped record and the grant.
func takeUpLimitedOrCanceledKeepsTheStop(t *testing.T) {
	for _, gate := range []string{"stop", "installation", "cancellation"} {
		t.Run(gate, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, _, stopped := stoppedProofHarness(t, true)
			h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			h.interposeProofWriter().afterRuns = func() { h.closeProofGate(gate, cancel) }
			h.reconcile.Pass(ctx)
			if after, _, _ := h.record(); !reflect.DeepEqual(after, stopped) {
				t.Fatalf("the limited or canceled whole read cleared the stop: before %+v, after %+v", stopped, after)
			}
			h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
			h.noSettlement(settlements, "after a limit or cancellation at the named-pull gate")
			h.requireNoProofErrors()
			h.requireProofReads(2, 1, 1, 2)
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want the original stopped episode alone", got)
			}
		})
	}
}

// A clear that another write refuses keeps the stop, and the next scheduled pass reads the head
// again and clears the stop, which no write moves since, with no webhook and no snapshot change.
func refusedClearIsReadAgainAtTheNextPass(t *testing.T) {
	// A TTL-old stop has no backoff: only the processor's clear restores the head.
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, true)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
	h.github.SetCheckSuites(gitHubOwner, gitHubName, headSHA)
	writer := h.interposeProofWriter()
	var raced uint64
	writer.afterCarriage = func(carriage cistore.Carriage) {
		if !carriage.Stopped {
			return
		}
		writer.mu.Lock()
		writer.afterCarriage = nil
		writer.mu.Unlock()
		// Another write of the record between the take-up's read and its clear, which changes none
		// of its fields.
		state, _, ok := h.record()
		if !ok {
			t.Fatal("the stopped record is gone before the race")
		}
		raced = h.putProofRecord(state)
	}
	var clears []bool
	writer.afterClear = func(cleared bool) { clears = append(clears, cleared) }

	h.pass()
	after, revision, _ := h.record()
	if raced == 0 || len(clears) != 1 || clears[0] || revision != raced || !reflect.DeepEqual(after, stopped) {
		t.Fatalf("the raced take-up: write at %d, clears %v, record at %d %+v; want one refused clear and the stop %+v kept",
			raced, clears, revision, after, stopped)
	}
	if got := len(h.lines(reads.RestoredLine)); got != 0 {
		t.Fatalf("the refused clear logged %d reactivations", got)
	}

	h.advanceSummaryTo(h.ciClock.Now().Add(reconcile.Interval))
	h.pass()
	if len(clears) != 2 || !clears[1] || len(h.lines(reads.RestoredLine)) != 1 {
		t.Fatalf("the next scheduled pass, %s after the refused clear, made the clears %v and logged %d reactivations; want it to read the head again and clear the stop",
			reconcile.Interval, clears, len(h.lines(reads.RestoredLine)))
	}
	restored, _, _ := h.record()
	want := stopped
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
	if !reflect.DeepEqual(restored, want) || restored.Hash() != stopped.Hash() {
		t.Fatalf("the clear at the next pass changed more than the three stop fields:\nwant %+v\n got %+v", want, restored)
	}
	next := h.proofRequest("7", retired.Revision)
	if next.ClaimID == retired.ClaimID || next.Episode != stopped.Generation {
		t.Fatalf("the clear did not require a new claim and request: retired %+v, next %+v", retired, next)
	}
	h.requireProofHold(next)
	h.noSettlement(settlements, "after the clear and before an answer of the new episode")
	h.verifyPass()
	settlement := h.settlement(settlements, "after the new episode's own verify answer")
	if settlement.Generation != next.Episode || settlement.Snapshot != stopped.Hash() {
		t.Fatalf("the settlement is not the new episode's unchanged snapshot: %+v", settlement)
	}
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "after the restored head's one settlement")
	if h.proofEpisodeErrors(retired.Revision) != 0 {
		t.Fatalf("the retired episode logged an ERROR:\n%s", h.loopLogs.String())
	}
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want the retired request and the new episode's request", got)
	}
	// The retirement, the refused take-up, the take-up at the next pass and the new episode's
	// answer each read the whole head once; the first three read the named pull request.
	h.requireProofReads(4, 1, 3, 4)
}

// An obsolete head under a TTL-old stop is taken up by the reconcile on the unrecorded heads'
// doubling wait, not at every pass: with a pass each Interval for an hour and no webhook, the
// reconcile reads the closed head's runs and its named pull request at its first take-up and then
// after each doubling wait, and the head stays stopped and settles nothing.
func obsoleteStoppedHeadKeepsTheUnrecordedWait(t *testing.T) {
	h, settlements, _, _, stopped := stoppedProofHarness(t, true)
	wholeBefore, namedBefore := h.github.Count(checkRunsPath), h.github.Count(namedPullPath)
	start := h.ciClock.Now()
	var takeUps []time.Duration
	for at := time.Duration(0); at < time.Hour; at += reconcile.Interval {
		h.advanceSummaryTo(start.Add(at))
		whole := h.github.Count(checkRunsPath)
		h.pass()
		if h.github.Count(checkRunsPath) != whole {
			takeUps = append(takeUps, at)
		}
	}
	var want []time.Duration
	for at, reads := time.Duration(0), 1; at < time.Hour; at, reads = at+unrecordedRetryAfter(reads), reads+1 {
		want = append(want, at)
	}
	if !reflect.DeepEqual(takeUps, want) {
		t.Fatalf("passes each %s for an hour took the closed stopped head up at %v, want %v", reconcile.Interval, takeUps, want)
	}
	whole, named := h.github.Count(checkRunsPath)-wholeBefore, h.github.Count(namedPullPath)-namedBefore
	if whole != len(want) || named != len(want) {
		t.Fatalf("the passes made %d whole reads and %d named-pull reads of the closed stopped head, want %d of each", whole, named, len(want))
	}
	after, _, _ := h.record()
	if after.VerifyStopped != stopped.VerifyStopped || after.Claim != nil || len(h.lines(reads.RestoredLine)) != 0 {
		t.Fatalf("the closed head left its stop: %+v", after)
	}
	h.noSettlement(settlements, "over the passes over a closed stopped head")
	h.requireProofReads(1+len(want), 1, 1+len(want), 2*int(time.Hour/reconcile.Interval))
}

// A clear that the bucket's stream refuses, because the CI bucket was made again between the
// take-up's read and its clear, keeps the stop, and the next scheduled pass reads the head again
// in the new stream and clears the stop it holds.
func clearRefusedByAChangedStreamIsReadAgain(t *testing.T) {
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, true)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
	h.github.SetCheckSuites(gitHubOwner, gitHubName, headSHA)
	oldStream := h.ciStream()
	var madeRevision uint64
	h.duringProofRead(namedPullPath, h.pass, func() {
		h.recreateProofBucket()
		madeRevision = h.putProofRecord(stopped)
		if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
			t.Fatalf("rewatch the recreated stopped record: %v", err)
		}
		if h.ciStream() == oldStream {
			t.Fatal("the stream recreation did not change its identity")
		}
	})
	if after, revision, _ := h.record(); revision != madeRevision || !reflect.DeepEqual(after, stopped) || len(h.lines(reads.RestoredLine)) != 0 {
		t.Fatalf("the take-up across the stream change left the record %+v at %d and logged %d reactivations; want the new stream's stop %+v kept at %d",
			after, revision, len(h.lines(reads.RestoredLine)), stopped, madeRevision)
	}

	h.advanceSummaryTo(h.ciClock.Now().Add(reconcile.Interval))
	h.pass()
	if got := len(h.lines(reads.RestoredLine)); got != 1 {
		t.Fatalf("the next scheduled pass, %s after the clear the changed stream refused, logged %d reactivations; want it to read the head again and clear the new stream's stop",
			reconcile.Interval, got)
	}
	restored, _, _ := h.record()
	want := stopped
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
	if !reflect.DeepEqual(restored, want) || restored.Hash() != stopped.Hash() {
		t.Fatalf("the clear at the next pass changed more than the three stop fields:\nwant %+v\n got %+v", want, restored)
	}
	// Bind the watch of the verify requests on the made-again stream for the new episode's verify
	// pass, keeping the reads and the reconcile as both passes left them.
	h.setOpen(h.openWriter())
	next := h.proofRequest("7", 0)
	if next.Stream == oldStream || next.ClaimID == retired.ClaimID || next.Episode != stopped.Generation {
		t.Fatalf("the clear did not require a new claim and request: retired %+v, next %+v", retired, next)
	}
	h.requireProofHold(next)
	h.noSettlement(settlements, "after the clear and before an answer of the new episode")
	h.verifyPass()
	settlement := h.settlement(settlements, "after the new episode's own verify answer")
	if settlement.Generation != next.Episode || settlement.Snapshot != stopped.Hash() {
		t.Fatalf("the settlement is not the new episode's unchanged snapshot: %+v", settlement)
	}
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "after the restored head's one settlement")
	h.requireNoProofErrors()
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want the retired request and the new episode's request", got)
	}
	h.requireProofReads(4, 1, 3, 4)
}

// clearFailure answers the first fail clears with err, a write error and not a guard refusal, and
// sends every later clear to the real writer.
type clearFailure struct {
	reads.Writer
	err   error
	fail  int
	calls int
}

func (w *clearFailure) ClearVerifyStop(ctx context.Context, head contracts.CIHead, stop cistore.VerifyStop, stream int64) (bool, error) {
	w.calls++
	if w.calls <= w.fail {
		return false, w.err
	}
	return w.Writer.ClearVerifyStop(ctx, head, stop, stream)
}

// A clear that fails with a write error (here a NATS timeout), not a guard refusal, keeps the stop
// and the unrecorded heads' wait: the pass each Interval does not read the head again until that
// wait has run out, and the take-up then clears the stop.
func clearThatFailsWithAWriteErrorKeepsTheWait(t *testing.T) {
	h, settlements, _, _, stopped := stoppedProofHarness(t, true)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
	h.github.SetCheckSuites(gitHubOwner, gitHubName, headSHA)
	writer, err := h.opener()
	if err != nil {
		t.Fatalf("bind the real writer: %v", err)
	}
	failing := &clearFailure{Writer: writer, err: fmt.Errorf("write the cleared stop: %w", nats.ErrTimeout), fail: 1}
	h.setOpen(func() (reads.Writer, error) { return failing, nil })
	start := h.ciClock.Now()
	wait := unrecordedRetryAfter(1)
	var takeUps []time.Duration
	for at := time.Duration(0); at <= wait; at += reconcile.Interval {
		h.advanceSummaryTo(start.Add(at))
		whole := h.github.Count(checkRunsPath)
		h.pass()
		if h.github.Count(checkRunsPath) != whole {
			takeUps = append(takeUps, at)
		}
	}
	if want := []time.Duration{0, wait}; !reflect.DeepEqual(takeUps, want) || failing.calls != 2 {
		t.Fatalf("passes each %s took the head up at %v with %d clears; want take-ups at %v, one clear each", reconcile.Interval, takeUps, failing.calls, want)
	}
	if got := len(h.lines(reads.RestoredLine)); got != 1 {
		t.Fatalf("the take-up after the wait logged %d reactivations, want 1", got)
	}
	restored, _, _ := h.record()
	want := stopped
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
	if !reflect.DeepEqual(restored, want) {
		t.Fatalf("the clear after the wait changed more than the three stop fields:\nwant %+v\n got %+v", want, restored)
	}
	h.noSettlement(settlements, "after the clear and before an answer of the new episode")
	h.requireProofReads(3, 1, 3, 2*(int(wait/reconcile.Interval)+1))
}

// --- verify_test.go ---

// Each obsolete episode stops before its first timeout, then its successor asks at the listener's
// real backoff. Past 31 minutes, the old ten-minute give-up and ERROR point, only three episodes
// have asked or read GitHub, at the first take-up and after the five- and ten-minute stops.
func checkObsoleteRunningSuite(t *testing.T, pullState, pullSHA string) {
	t.Helper()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, pullState, pullSHA)
	request := h.waitForRequest(0)
	if request.ClaimID == "" {
		t.Fatal("the real listener wrote no claim ID")
	}
	started := h.ciClock.Now()
	var stopped cistore.State
	for episode, backoff := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		if episode > 0 {
			previous := request
			h.advanceSummaryTo(time.UnixMilli(stopped.VerifyRetryAt))
			request = h.waitForRequest(previous.Revision)
			if request.Episode == previous.Episode || request.ClaimID == previous.ClaimID {
				t.Fatalf("a successor reused its retired episode or claim: previous %+v, successor %+v", previous, request)
			}
		}
		before, _, _ := h.record()
		readAt := h.ciClock.Now()

		h.verifyPass()

		stopped, _, _ = h.record()
		if stopped.Claim != nil || stopped.Generation <= request.Episode || stopped.SettledEmitted ||
			stopped.VerifiedRev != 0 || stopped.VerifyStopped != before.Claim.Hash ||
			stopped.VerifyStops != episode+1 || stopped.Hash() != before.Hash() {
			t.Fatalf("the obsolete episode was not stopped without an answer or snapshot change: before %+v, after %+v", before, stopped)
		}
		if want := readAt.Add(backoff).UnixMilli(); stopped.VerifyRetryAt != want {
			t.Fatalf("stop %d retries at %d, want %d", episode+1, stopped.VerifyRetryAt, want)
		}
		testwait.Until(t, "the retired request removed from the listing", func() (listed, bool) {
			got := h.listing()
			return got, got.Err == nil && !got.holdsHead(request.Head)
		})
		h.noSettlement(settlements, "after retiring an obsolete running-suite episode")
		lines := h.lines(reads.RetiredLine)
		if len(lines) != episode+1 {
			t.Fatalf("retirements logged = %d, want %d", len(lines), episode+1)
		}
		line := lines[episode]
		if line["level"] != "INFO" || line["repository"] != gitHubRepository || line["pr"] != pullNumber ||
			line["sha"] != headSHA || number(t, line, "request") != int(request.Revision) ||
			number(t, line, "episode") != int(request.Episode) || number(t, line, "stop_revision") == 0 ||
			line["pull_state"] != pullState || line["pull_head_sha"] != pullSHA ||
			line["pull_read_at"] != readAt.UTC().Format(time.RFC3339Nano) {
			t.Fatalf("retirement logged incomplete or wrong evidence: %v", line)
		}
	}
	h.advanceSummaryTo(started.Add(31 * time.Minute))
	h.verifyPass()
	h.noSettlement(settlements, "past the old give-up point with obsolete running suites")
	if got := h.verifyRequestWrites(writes); got != 3 {
		t.Fatalf("the listener wrote %d verify requests, want three episodes with one request each", got)
	}
	if errors := strings.Count(h.loopLogs.String(), "ERROR"); errors != 0 {
		t.Fatalf("retired episodes logged %d listener errors:\n%s", errors, h.loopLogs.String())
	}
	if got := len(h.lines(reads.RetiredLine)); got != 3 {
		t.Fatalf("retirements logged = %d, want three", got)
	}
	h.assertRunningSuiteReads(3, 3, 3)
}

// Current heads keep the same request past the earlier ten-minute give-up, with the whole reads
// each minute and an ERROR each ten minutes. An old request with no claim ID keeps that same
// behavior even when GitHub says closed, and spends no named-pull read on a stop it cannot make.
func checkHeldRunningSuite(t *testing.T, claimless bool) {
	t.Helper()
	h, settlements, writes := runningSuiteHarness(t)
	request := h.waitForRequest(0)
	wantWrites, wantPulls := 1, 2
	if claimless {
		revision := h.mustPutVerifyRequest(request.Head, request.Episode)
		request = h.waitListed(request.Head, revision)
		if request.ClaimID != "" {
			t.Fatalf("the legacy request unexpectedly names claim %q", request.ClaimID)
		}
		h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
		wantWrites, wantPulls = 2, 0
	} else {
		// Even a row saying closed cannot retire a request whose own fresh read says current.
		h.seedHead(7, headSHA, "closed", longAgo)
		h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
	}
	before, _, _ := h.record()
	started := h.ciClock.Now()
	for minute := 0; minute <= 31; minute++ {
		h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
		h.verifyPass()
		h.noSettlement(settlements, "while a running-suite request keeps its hold")
		if got := h.listing(); !got.holds(request.Head, request.Revision) {
			t.Fatalf("minute %d: the held request changed or disappeared: %+v", minute, got)
		}
		state, _, _ := h.record()
		if state.Claim == nil || state.Claim.ID != before.Claim.ID || state.Generation != request.Episode ||
			state.VerifiedRev != 0 || state.VerifyStopped != "" || state.SettledEmitted {
			t.Fatalf("minute %d: a held request lost its claim or gained an answer or stop: %+v", minute, state)
		}
		want := 1 + minute/30
		if claimless {
			want = 0
		}
		if got := h.github.Count(namedPullPath); got != want {
			t.Fatalf("minute %d: named pull reads = %d, want %d", minute, got, want)
		}
	}
	if got := h.verifyRequestWrites(writes); got != wantWrites {
		t.Fatalf("the listener and legacy fixture wrote %d verify requests, want %d with no rewrites", got, wantWrites)
	}
	if got := strings.Count(h.loopLogs.String(), verifyStillWaiting); got != 3 {
		t.Fatalf("the held request logged %d ten-minute errors, want three:\n%s", got, h.loopLogs.String())
	}
	if strings.Contains(h.loopLogs.String(), listenerVerifyGaveUp) || len(h.lines(reads.RetiredLine)) != 0 {
		t.Fatalf("a held episode was given up or retired:\n%s\n%s", h.loopLogs.String(), h.logs.String())
	}
	h.assertRunningSuiteReads(32, 32, wantPulls)
}

// Each process remembers its own attempts. A replacement over the same store makes one read at its
// first pass, then keeps the thirty-minute bound while the same request remains held.
func restartedProcessBoundsItsCurrentnessReads(t *testing.T) {
	h, settlements, _ := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
	request := h.waitForRequest(0)
	started := h.ciClock.Now()
	h.verifyPass()
	restarted := h.replica()
	for minute := 0; minute <= 30; minute++ {
		h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
		restarted.Pass(h.ctx)
		want := 2
		if minute == 30 {
			want = 3
		}
		if got := h.github.Count(namedPullPath); got != want {
			t.Fatalf("minute %d after restart: %d named-pull reads, want %d", minute, got, want)
		}
		if got := h.listing(); !got.holds(request.Head, request.Revision) {
			t.Fatalf("minute %d after restart: the held request changed: %+v", minute, got)
		}
	}
	h.noSettlement(settlements, "while the replacement process keeps the running-suite hold")
	h.assertRunningSuiteReads(32, 32, 3)
}

// A hand-over starts the new process's bound at its own read, not its predecessor's. A reads at
// minute zero, B at twenty, and a close at twenty-one is read by B at fifty.
func staggeredHandoverStartsItsOwnReadBound(t *testing.T) {
	h, settlements, _ := runningSuiteHarness(t)
	h.github.SetPull(gitHubOwner, gitHubName, 7, "open", headSHA)
	request := h.waitForRequest(0)
	started := h.ciClock.Now()
	h.verifyPass()
	h.advanceSummaryTo(started.Add(20 * time.Minute))
	replacement := h.replica()
	replacement.Pass(h.ctx)
	if got := h.github.Count(namedPullPath); got != 2 {
		t.Fatalf("the two processes made %d initial reads, want one each", got)
	}
	for minute := 21; minute <= 50; minute++ {
		h.advanceSummaryTo(started.Add(time.Duration(minute) * time.Minute))
		if minute == 21 {
			h.github.SetPull(gitHubOwner, gitHubName, 7, "closed", headSHA)
		}
		replacement.Pass(h.ctx)
		want := 2
		if minute == 50 {
			want = 3
		}
		if got := h.github.Count(namedPullPath); got != want {
			t.Fatalf("minute %d after the first process's read: %d named-pull reads, want %d", minute, got, want)
		}
		state, _, _ := h.record()
		if minute < 50 {
			if state.Claim == nil || state.VerifyStopped != "" || !h.listing().holds(request.Head, request.Revision) {
				t.Fatalf("minute %d: the request retired before B's bound: %+v", minute, state)
			}
		} else if state.Claim != nil || state.VerifyStopped == "" || state.Generation <= request.Episode || state.VerifiedRev != 0 {
			t.Fatalf("minute fifty: the obsolete request did not stop without an answer: %+v", state)
		}
	}
	lines := h.lines(reads.RetiredLine)
	wantAt := started.Add(50 * time.Minute).UTC().Format(time.RFC3339Nano)
	if len(lines) != 1 || lines[0]["pull_read_at"] != wantAt || number(t, lines[0], "request") != int(request.Revision) {
		t.Fatalf("the replacement's retirement evidence = %v, want request %d read at %s", lines, request.Revision, wantAt)
	}
	h.noSettlement(settlements, "after a staggered replacement retires the obsolete episode")
	h.assertRunningSuiteReads(32, 32, 3)
}
