package cireconcile

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestObsoleteRunningSuiteStaysRetiredWithoutAnotherRead(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t, cirecordtest.WithTTL(24*time.Hour))
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	h.verifyPass()
	stopped := h.requireProofStop(request)
	h.requireProofRequestGone(request)
	h.advanceSummaryTo(h.ciClock.Now().Add(2 * time.Hour))
	h.verifyPass()
	h.noSettlement(settlements, "two hours after retiring an obsolete running-suite episode")
	if after, _, _ := h.record(); !reflect.DeepEqual(after, stopped) || len(h.requests()) != 0 {
		t.Fatalf("the retired episode did not stay stopped: before %+v, after %+v, requests %+v", stopped, after, h.requests())
	}
	h.requireNoProofErrors()
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("verify request puts = %d, want the retired episode alone", got)
	}
	h.assertRunningSuiteReads(1, 1)
}

func TestRunningSuiteRetirementIsPerPullRequestNotPerSHA(t *testing.T) {
	t.Parallel()
	h, obsoleteSettlements, obsoleteWrites := runningSuiteHarness(t)
	heldSettlements := h.subscribeTo(8)
	heldWrites := h.proofRequestObserver("8")
	h.seedHead(gitHubRepository, 8, headSHA, "open", longAgo)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	h.github.setPull(gitHubRepository, 8, "open", headSHA)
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
	h.noSettlement(obsoleteSettlements, "after the obsolete pull's episode retired")
	h.noSettlementAt(heldSettlements, "while the other pull at the same SHA remains current", gitHubOwner, gitHubName, "8")
	if got := h.proofEpisodeErrors(held.Revision); got != 0 || h.proofEpisodeHolds(held.Revision) == 0 {
		t.Fatalf("the current pull, which Dispatch holds, logged %d ten-minute ERRORs and %d held lines, want none and some:\n%s",
			got, h.proofEpisodeHolds(held.Revision), h.loopLogs.String())
	}
	if got := h.proofEpisodeErrors(obsolete.Revision); got != 0 {
		t.Fatalf("the retired pull logged %d ERRORs:\n%s", got, h.loopLogs.String())
	}
	if got := h.verifyRequestWrites(obsoleteWrites); got != 1 {
		t.Fatalf("obsolete pull request puts = %d, want the retired episode alone", got)
	}
	if got := h.verifyRequestWrites(heldWrites); got != 1 {
		t.Fatalf("current pull request puts = %d, want its one held request", got)
	}
	h.requireProofReads(13, 1)
	if got := h.github.countPath("/repos/" + gitHubRepository + "/pulls/8"); got != 1 {
		t.Fatalf("current pull named reads = %d, want one", got)
	}
	if got := h.github.countPath("/repos/" + gitHubRepository + "/commits/" + headSHA + "/pulls"); got != 0 {
		t.Fatalf("retirement spent %d SHA-wide list reads, want none", got)
	}
}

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

func TestRunningSuiteCurrentnessRetriesAnUnsentNamedReadOnTheNextPass(t *testing.T) {
	t.Parallel()
	for _, gate := range []string{"hold", "budget"} {
		t.Run(gate+" during the REST turn", func(t *testing.T) {
			t.Parallel()
			h, settlements, writes := runningSuiteHarness(t)
			h.github.setPull(gitHubRepository, 7, "closed", headSHA)
			request := h.waitForRequest(0)
			token, _, err := h.reconciler.GitHub.RepositoryTokenWithStatuses(h.ctx, gitHubOwner, gitHubName)
			if err != nil {
				t.Fatalf("prime the real installation client: %v", err)
			}
			turns := clocktest.New(h.ciClock.Now())
			h.reconciler.passClock = turns
			pace := VerifyRequestPace
			if gate == "budget" {
				pace = 20 * time.Second
			}
			h.reconciler.VerifyPace = pace
			started := turns.Now()
			resume := started.Add(2 * pace)
			if gate == "budget" {
				resume = started.Add(25 * time.Second)
			}
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			ended := make(chan struct{})
			t.Cleanup(func() {
				cancel()
				testwait.ReceiveInCleanup(t, "the verify pass after its blocked REST turn", ended)
			})
			go func() {
				defer close(ended)
				h.reconciler.Verify(ctx)
			}()
			turns.AwaitArmedAt(t, "the check-suite REST turn", started.Add(pace))
			turns.Advance(pace)
			turns.AwaitArmedAt(t, "the named-pull REST turn", started.Add(2*pace))
			if gate == "hold" {
				path := "/repos/" + gitHubRepository
				h.github.rateLimitNext(path)
				_, status, header, err := h.reconciler.GitHub.Read(h.ctx, token, path)
				if err != nil || status != http.StatusForbidden || header.Get("X-RateLimit-Remaining") != "0" {
					t.Fatalf("the same client's concurrent read answered HTTP %d, headers %v, error %v, want a newly learned installation hold", status, header, err)
				}
			}
			turns.Set(resume)
			testwait.Receive(t, "the verify pass whose named read sent nothing", ended)
			if err := ctx.Err(); err != nil {
				t.Fatalf("the outer pass context ended before the next pass: %v", err)
			}
			h.requireProofReads(1, 0)
			h.requireProofHold(request)
			h.noSettlement(settlements, "after currentness was stopped before its HTTP request")

			if gate == "hold" {
				if _, err := h.pool.Exec(h.ctx, `update github_rate_limits set until = now() - interval '1 second'`); err != nil {
					t.Fatalf("end the learned installation hold: %v", err)
				}
				h.github.clock.Advance(91 * time.Second)
			}
			h.advanceSummaryTo(h.ciClock.Now().Add(time.Minute))
			h.reconciler.VerifyPace = 0
			h.verifyPass()
			if got := h.github.countPath(namedPullPath); got != 1 {
				t.Fatalf("the next pass sent %d named-pull reads after the %s ended, want one without waiting thirty minutes", got, gate)
			}
			h.requireProofStop(request)
			h.requireProofRequestGone(request)
			h.noSettlement(settlements, "after the next pass retired the obsolete episode")
			h.requireNoProofErrors()
			h.requireProofReads(2, 1)
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want the same episode throughout the blocked turn and retry", got)
			}
		})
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
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("request puts = %d, want one for each observed snapshot", got)
	}
	h.requireProofReads(2, 2)
}

func TestARetirementCommitsBeforeDeletingItsRequest(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	started := h.ciClock.Now()
	writer := h.interposeProofWriter()
	writer.deleteRequest = func(ctx context.Context, request contracts.CIVerifyRequest) error {
		if err := writer.Writer.DoneVerifying(ctx, request); err != nil {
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
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("request puts = %d, want the retired episode alone", got)
	}
	h.requireProofReads(1, 1)
}

func TestRetireVerifyRefusedOrAnsweredKeepsTheRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		outcome cirecord.Retirement
	}{
		{name: "answered", outcome: cirecord.RetirementAnswered},
		{name: "refused", outcome: cirecord.RetirementRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := runningSuiteHarness(t)
			h.github.setPull(gitHubRepository, 7, "closed", headSHA)
			request := h.waitForRequest(0)
			writer := h.interposeProofWriter()
			deletes := 0
			writer.deleteRequest = func(ctx context.Context, request contracts.CIVerifyRequest) error {
				deletes++
				return writer.Writer.DoneVerifying(ctx, request)
			}
			h.duringProofRead(namedPullPath, h.verifyPass, func() {
				if row.outcome == cirecord.RetirementAnswered {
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

// Another Dispatch process stops the episode while this pass reads the request's own pull request.
// This pass's stop then finds the episode ended and writes nothing, so it logs no retirement, only
// a line of its own, and deletes the request (INFRA-7964).
func TestAnObsoleteEpisodeFoundEndedLogsNoRetirement(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	writer := h.interposeProofWriter()
	h.duringProofRead(namedPullPath, h.verifyPass, func() {
		if outcome, revision, err := writer.RetireVerify(h.ctx, request); err != nil || outcome != cirecord.RetirementStopped || revision == 0 {
			t.Fatalf("the other process's stop = %v at revision %d (%v), want a stop", outcome, revision, err)
		}
	})
	h.requireProofRequestGone(request)
	if lines := h.lines(verifyRetired); len(lines) != 0 {
		t.Fatalf("a pass whose stop found the episode ended logged %d retirements, want none:\n%s", len(lines), h.logs.String())
	}
	found := h.lines(verifyFoundEnded)
	if len(found) != 1 || number(t, found[0], "request") != int(request.Revision) || found[0]["pull_state"] != "closed" {
		t.Fatalf("the pass logged %v, want one line naming the request and the pull request read that found it obsolete", found)
	}
	if _, ok := found[0]["stop_revision"]; ok {
		t.Fatalf("the pass that wrote no stop named a stop revision: %v", found[0])
	}
	h.requireProofReads(1, 1)
}

func TestDispatchRestartsAndRetriesBetweenTheStopAndTheDelete(t *testing.T) {
	t.Parallel()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	h.makeProofTTLOld()
	writer := h.interposeProofWriter()
	failures := 3
	writer.deleteRequest = func(ctx context.Context, request contracts.CIVerifyRequest) error {
		if failures > 0 {
			failures--
			ended, cancel := context.WithCancel(ctx)
			cancel()
			err := writer.Writer.DoneVerifying(ended, request)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the canceled delete answered %v, want context.Canceled", err)
			}
			return err
		}
		return writer.Writer.DoneVerifying(ctx, request)
	}
	h.verifyPass()
	stopped := h.requireProofStop(request)
	_, stopRevision, _ := h.record()
	if !h.listing().holds(request.Head, request.Revision) {
		t.Fatal("the injected failed delete did not leave the stopped request for a retry")
	}
	h.verifyPass()
	h.requireProofReads(1, 1)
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
	before.Checks["merge-window"] = cirecord.Check{Name: "merge-window", CheckRunID: 3, AppID: verdictAppID, MergeWindow: true, Status: "completed", Conclusion: "success"}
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
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = before.Claim.Hash, 1, 0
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
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("request puts = %d, want the retired episode alone", got)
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
				if err := h.ci.Delete(cirecord.Key(gitHubOwner, gitHubName, pullNumber, headSHA)); err != nil {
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
				writer.afterLookup = func() {
					writer.afterLookup = nil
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
					other, err := cirecordtest.Open(h.ctx, h.bus.Conn, logging.New("takeover"), cirecordtest.WithReplicas(1), cirecordtest.WithTTL(time.Hour), cirecordtest.WithVerify(true), cirecordtest.WithClock(fake))
					if err != nil {
						t.Fatalf("open the taking-over listener: %v", err)
					}
					state, taken, err := other.TakeOverClaim(cirecord.Key(gitHubOwner, gitHubName, pullNumber, headSHA), request.Episode,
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
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want the retired episode alone", got)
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
	h.reconciler.Open = h.openWriter(h.ciClock.Now, cirecordtest.WithWatchStreamProbeInterval(0))
	old := h.waitForRequest(0)
	before, _, _ := h.record()
	writer := h.interposeProofWriter()
	deletes := 0
	writer.deleteRequest = func(ctx context.Context, request contracts.CIVerifyRequest) error {
		deletes++
		if deletes == 1 {
			ended, cancel := context.WithCancel(ctx)
			cancel()
			err := writer.Writer.DoneVerifying(ended, request)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the canceled delete answered %v, want context.Canceled", err)
			}
			return err
		}
		return writer.Writer.DoneVerifying(ctx, request)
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
	var freshRecord cirecord.State
	var freshRecordRev uint64
	var newReader Writer
	writer.afterRequests = func() {
		writer.afterRequests = nil
		h.recreateProofBucket()
		if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
			t.Fatalf("move the listener to the recreated bucket: %v", err)
		}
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

func TestACachedGiveUpKeepsARecreatedBucketsUnreadRequestWhileItsProbeIsInFlight(t *testing.T) {
	t.Parallel()
	const ttl = 7 * 24 * time.Hour
	h, settlements, _ := runningSuiteHarness(t, cirecordtest.WithTTL(ttl))
	var waits watchWaits
	requests := cirecord.NewVerifyWatch(logging.New("writer"), append(waits.options(), cirecordtest.WithWatchNow(h.ciClock.Now))...)
	t.Cleanup(func() { requests.End(h.natsGiveUp) })
	var probe *envoybustest.HeldStreamRead
	h.reconciler.Open = func() (Writer, error) {
		return cirecord.OpenWriter(h.bus.Connection(), h.bus.JS(), logging.New("writer"), requests,
			cirecord.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clocktest.WithNow(clock.Real(), h.ciClock.Now))),
			cirecord.WithWriterBucketWrap(func(kv envoybustest.KeyValue) envoybustest.KeyValue {
				if probe == nil {
					probe = envoybustest.NewHeldStreamRead(t, kv.Streams())
				}
				return envoybustest.NewKeyValue(kv.Legacy(), kv.WatchHandle(), probe)
			}))
	}
	old := h.waitForRequest(0)
	before, _, _ := h.record()
	issue := h.issueInRepository(gitHubRepository, 7)
	mark := h.lastMark()
	h.failMarkOnce(issue)
	h.github.answerStatus(checkRunsPath, http.StatusNotFound)

	h.verifyPass()

	h.requireMarks(mark, map[string]int{}, "the permanent failure whose issue mark failed")
	if !h.listing().holds(old.Head, old.Revision) {
		t.Fatal("the failed issue mark did not keep the given-up request queued")
	}
	if failed, held := h.reconciler.heldVerifyFailure(old); !held || !failed.gaveUp || !failed.unmarked {
		t.Fatalf("the failed issue mark left failure %+v (held %v), want a pending permanent give-up", failed, held)
	}
	if got := len(h.lines(verifyGaveUp)); got != 1 {
		t.Fatalf("permanent give-ups = %d, want 1", got)
	}
	reads := h.github.countPath(checkRunsPath)
	h.advanceSummaryTo(h.ciClock.Now().Add(61 * time.Minute))
	if got := h.ciStreamInfo().Config.MaxAge; got != ttl {
		t.Fatalf("the pending request's bucket TTL = %s, want %s", got, ttl)
	}
	if !h.listing().holds(old.Head, old.Revision) {
		t.Fatal("the pending permanent give-up disappeared during the sixty-one-minute lease absence")
	}

	probe.Hold()
	probeWait := waits.armed(t, "stream probe", 2*time.Second)
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		probeWait.fire()
	}()
	testwait.Receive(t, "the real verify watch's in-flight stream probe", probe.Reached())
	defer probe.Let()
	replacedAt := h.ciClock.Now()
	if err := h.bus.JS().DeleteKeyValue(cievidence.BucketName); err != nil {
		t.Fatalf("delete the old CI bucket: %v", err)
	}
	testnats.RecreateKeyValue(t, h.bus.JS(), &nats.KeyValueConfig{
		Bucket: cievidence.BucketName, Replicas: 1, Storage: nats.FileStorage, TTL: ttl,
	})
	ci, err := envoybustest.OpenKeyValue(h.ctx, h.bus.Conn, h.bus.JS(), cievidence.BucketName)
	if err != nil {
		t.Fatalf("bind the replacement CI bucket: %v", err)
	}
	h.ci = ci
	if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
		t.Fatalf("move the real listener to the replacement bucket: %v", err)
	}
	for next := h.ciStreamInfo().State.LastSeq + 1; next+2 < old.Revision; next++ {
		if _, err := h.ci.Put("pad."+strconv.FormatUint(next, 10), []byte("{}")); err != nil {
			t.Fatalf("pad the replacement bucket before revision %d: %v", old.Revision, err)
		}
	}
	before.Claim = nil
	before.LastEventAt = replacedAt.UnixMilli()
	h.putProofRecord(before)
	freshReader, err := h.openWriter(h.ciClock.Now)()
	if err != nil {
		t.Fatalf("bind a fresh request reader: %v", err)
	}
	fresh := drivenUntil(h, "the replacement bucket's real listener claim and request", func() (contracts.CIVerifyRequest, bool) {
		listed, err := freshReader.VerifyRequests(h.ctx)
		if err != nil {
			t.Fatalf("list the replacement bucket's requests: %v", err)
		}
		for _, request := range listed {
			if request.Head == old.Head && request.Stream != old.Stream {
				return request, true
			}
		}
		return contracts.CIVerifyRequest{}, false
	})
	if h.ciClock.Now().Sub(replacedAt) < listenerDebounce {
		t.Fatalf("the listener's replacement claim bypassed its %s debounce", listenerDebounce)
	}
	select {
	case <-probed:
		t.Fatal("the old watch's stream probe returned before the replacement listener's debounce")
	default:
	}
	if fresh.Revision != old.Revision || fresh.Stream == old.Stream || fresh.ClaimID == old.ClaimID || fresh.ClaimID == "" {
		t.Fatalf("the replacement request did not reuse only the numeric revision: old %+v, fresh %+v", old, fresh)
	}
	freshRecord, freshRevision, ok := h.record()
	if !ok || freshRecord.Claim == nil || freshRecord.Claim.ID != fresh.ClaimID {
		t.Fatalf("the real replacement listener did not keep its new claim: %+v", freshRecord)
	}
	stale, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("rebind the writer against the replacement bucket: %v", err)
	}
	if held, _, current, err := stale.VerifyRequest(old.Head); err != nil || !current || held != old {
		t.Fatalf("the delayed probe did not leave the old watch following its cached request: %+v, held %v, %v", held, current, err)
	}

	h.verifyPass()

	h.requireMarks(mark, map[string]int{issue: 1}, "the cached give-up's retried issue mark")
	entry, err := h.ci.Get(verifyRequestKey(fresh.Head))
	if err != nil {
		t.Fatalf("the cached give-up deleted the replacement stream's unread request at revision %d: %v", fresh.Revision, err)
	}
	if entry.Revision() != fresh.Revision {
		t.Fatalf("the cached give-up rewrote the replacement request to revision %d, want %d", entry.Revision(), fresh.Revision)
	}
	if after, revision, ok := h.record(); !ok || revision != freshRevision || !reflect.DeepEqual(after, freshRecord) {
		t.Fatalf("the cached give-up changed the replacement claim: before %+v at %d, after %+v at %d", freshRecord, freshRevision, after, revision)
	}
	if got := h.github.countPath(checkRunsPath); got != reads {
		t.Fatalf("the cached give-up sent %d extra reads before cleanup, want none", got-reads)
	}
	if listed, err := freshReader.VerifyRequests(h.ctx); err != nil || len(listed) != 1 || listed[0] != fresh {
		t.Fatalf("the fresh watch no longer queues the unread replacement request: %+v (%v)", listed, err)
	}
	h.noSettlement(settlements, "after rejecting cleanup of the replacement stream's unread request")

	probe.Let()
	testwait.Receive(t, "the delayed stream probe to return", probed)
	h.reconciler.Open = func() (Writer, error) { return freshReader, nil }
	h.github.answerStatus(checkRunsPath, 0)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.verifyPass()
	if got := h.github.countPath(checkRunsPath); got != reads+1 {
		t.Fatalf("the fresh claim's full reads = %d, want one after the original refusal", got-reads)
	}
	if state, _, _ := h.record(); state.VerifiedRev != fresh.Revision || state.VerifiedStream != fresh.Stream {
		t.Fatalf("the fresh claim received no answer after its full read: %+v", state)
	}
	if h.listing().holds(fresh.Head, fresh.Revision) {
		t.Fatal("the fresh request remains queued after its own full read answered it")
	}
	if settled := h.settlement(settlements, "after the replacement request's own full read"); settled.Passed.Count != 1 {
		t.Fatalf("the replacement claim's settlement = %+v, want ci-ok passed", settled)
	}
}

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

func TestRunningSuiteRevalidatesOnlyAnOpenSameHeadPullResponse(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	request := h.waitForRequest(0)
	advance := h.clockAt(h.ciClock.Now())
	h.verifyPass()
	etag := h.github.etagOf(namedPullPath)
	if etag == "" {
		t.Fatal("the first response did not supply a validator")
	}
	advance(30*time.Minute + time.Second)
	h.verifyPass()
	h.requireProofHold(request)

	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	advance(30*time.Minute + time.Second)
	h.verifyPass()
	h.requireProofStop(request)
	h.requireProofRequestGone(request)

	logVerifyReplay(t, h.github, "through retirement", 0)
	reads := h.github.sincePath(0, namedPullPath)
	if len(reads) != 3 {
		t.Fatalf("GitHub received %d named-pull GETs, want 3", len(reads))
	}
	for i, want := range []string{"", etag, etag} {
		if got := reads[i].ifNoneMatch; got != want {
			t.Errorf("GET %d sent If-None-Match %q, want %q", i+1, got, want)
		}
	}
	for i, want := range []int{http.StatusOK, http.StatusNotModified, http.StatusOK} {
		if got := reads[i].status; got != want {
			t.Errorf("GET %d received HTTP %d, want %d", i+1, got, want)
		}
	}
}

func TestRunningSuiteIgnoresAWildcardPullETag(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.mu.Lock()
	h.github.pullETag = "*"
	h.github.mu.Unlock()
	request := h.waitForRequest(0)
	advance := h.clockAt(h.ciClock.Now())
	h.verifyPass()
	h.requireProofHold(request)
	if got := h.github.etagOf(namedPullPath); got != "*" {
		t.Fatalf("the first response sent ETag %q, want wildcard", got)
	}

	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	for range 3 {
		advance(30*time.Minute + time.Second)
		h.verifyPass()
	}
	logVerifyReplay(t, h.github, "after closing a pull that answered with a wildcard", 0)
	reads := h.github.sincePath(0, namedPullPath)
	if len(reads) != 2 || reads[1].ifNoneMatch != "" || reads[1].status != http.StatusOK {
		t.Fatalf("pull reads after a wildcard ETag = %+v, want two unconditional 200s", reads)
	}
	h.requireProofStop(request)
	h.requireProofRequestGone(request)
}

func TestRunningSuiteReadsTheWholePullAfterTokenRefresh(t *testing.T) {
	t.Parallel()
	h, _, _ := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.mu.Lock()
	h.github.tokenLifetime = 4 * time.Minute
	h.github.mu.Unlock()
	request := h.waitForRequest(0)
	advance := h.clockAt(h.ciClock.Now())
	h.verifyPass()
	h.requireProofHold(request)
	etag := h.github.etagOf(namedPullPath)
	if etag == "" {
		t.Fatal("the first response did not supply a validator")
	}

	h.github.mu.Lock()
	h.github.tokenLifetime = time.Hour
	h.github.mu.Unlock()
	for range 2 {
		advance(30*time.Minute + time.Second)
		h.verifyPass()
		h.requireProofHold(request)
	}
	logVerifyReplay(t, h.github, "through a token refresh on one installation", 0)
	mints := h.github.sincePath(0, "/app/installations/1/access_tokens")
	reads := h.github.sincePath(0, namedPullPath)
	if len(mints) != 2 || len(reads) != 3 {
		t.Fatalf("got %d mints for the same installation and %d pull reads, want 2 and 3", len(mints), len(reads))
	}
	for i, want := range []struct {
		authorization, validator string
		status                   int
	}{
		{"Bearer ghs_fake_1_1", "", http.StatusOK},
		{"Bearer ghs_fake_1_2", "", http.StatusOK},
		{"Bearer ghs_fake_1_2", etag, http.StatusNotModified},
	} {
		got := reads[i]
		if got.authorization != want.authorization || got.ifNoneMatch != want.validator || got.status != want.status {
			t.Errorf("pull read %d after token refresh = %+v, want %+v", i+1, got, want)
		}
	}
}

func TestRunningSuiteDiscardsTheValidatorAfterAnInvalid304ETag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fields []string
	}{
		{"wildcard", []string{"*"}},
		{"multiple fields", []string{`"one"`, `"two"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := runningSuiteHarness(t)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			request := h.waitForRequest(0)
			advance := h.clockAt(h.ciClock.Now())
			h.verifyPass()
			etag := h.github.etagOf(namedPullPath)
			if etag == "" {
				t.Fatal("the first response did not supply a validator")
			}
			h.github.mu.Lock()
			h.github.pull304ETags = tc.fields
			h.github.mu.Unlock()

			advance(30*time.Minute + time.Second)
			h.verifyPass()
			h.requireProofHold(request)
			h.github.setPull(gitHubRepository, 7, "closed", headSHA)
			advance(30*time.Minute + time.Second)
			h.verifyPass()

			logVerifyReplay(t, h.github, "after a malformed ETag on a 304", 0)
			reads := h.github.sincePath(0, namedPullPath)
			if len(reads) != 3 || reads[1].ifNoneMatch != etag || reads[1].status != http.StatusNotModified ||
				reads[2].ifNoneMatch != "" || reads[2].status != http.StatusOK {
				t.Fatalf("pull reads after an invalid 304 ETag = %+v, want the next read to be unconditional", reads)
			}
			h.requireProofStop(request)
			h.requireProofRequestGone(request)
		})
	}
}

func logVerifyReplay(t *testing.T, github *fakeGitHub, phase string, from int) {
	t.Helper()
	byRoute := make(map[string][]int)
	for _, request := range github.received()[from:] {
		if request.status == 0 {
			t.Errorf("%s: no HTTP response recorded for %+v", phase, request)
		}
		byRoute[request.route] = append(byRoute[request.route], request.status)
	}
	t.Logf("replay %s: %v", phase, byRoute)
}
