package cireconcile

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

const verifyReactivated = "ci reconcile reactivated a stopped head"

func stoppedProofHarness(t *testing.T, ttlOld bool) (*harness, *nats.Subscription, *nats.Subscription, contracts.CIVerifyRequest, cistore.State) {
	t.Helper()
	h, settlements, writes := runningSuiteHarness(t)
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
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

func retireFormerHeadAndRestartWithoutVerify(t *testing.T) (*harness, *nats.Subscription) {
	t.Helper()
	h, settlements, _ := runningSuiteHarness(t, cistore.WithTTL(24*time.Hour))
	request := h.waitForRequest(0)
	h.push(gitHubRepository, 7, headSHA, head(8).sha)
	h.github.setPull(gitHubRepository, 7, "open", head(8).sha)
	sent := h.github.count()
	h.verifyPass()
	stopped := h.requireProofStop(request)
	if !stopped.FormerHead || stopped.VerifyRetryAt != 0 {
		t.Fatalf("the former head does not have a durable stop without a retry: %+v", stopped)
	}
	h.requireProofRequestGone(request)
	if len(h.lines(verifyFormerEnded)) != 1 || h.github.count() != sent {
		t.Fatalf("the old head did not retire through Dispatch's former-head path without a GitHub read:\n%s", h.logs.String())
	}
	h.stopSummary()
	h.verify = false
	h.startListener(cistore.WithTTL(24*time.Hour))
	return h, settlements
}

func TestAFormerHeadCannotSettleAfterRestartWithoutVerify(t *testing.T) {
	t.Parallel()
	h, settlements := retireFormerHeadAndRestartWithoutVerify(t)
	h.advanceSummaryTo(h.ciClock.Now().Add(31 * time.Minute))
	h.noSettlement(settlements, "after the longest transient backoff has elapsed")

	run := checkRun(2, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:06:00Z")
	before, _, _ := h.record()
	h.post("check_run", webhookBody("check_run", run), "late-completion-for-the-former-head")
	after, _, _ := h.record()
	if after.Hash() == before.Hash() || !after.FormerHead {
		t.Fatalf("late observation did not change the snapshot and keep the former-head stop: before %+v, after %+v", before, after)
	}
	h.advanceSummaryTo(h.ciClock.Now().Add(31 * time.Minute))
	h.noSettlement(settlements, "after a different snapshot arrives for the same former head")
}

func TestAFormerHeadCanSettleAfterDispatchProvesItCurrentAgain(t *testing.T) {
	t.Parallel()
	h, settlements := retireFormerHeadAndRestartWithoutVerify(t)
	h.noSettlement(settlements, "before Dispatch proves it current")
	h.push(gitHubRepository, 7, head(8).sha, headSHA)
	// The pass selects candidates using the database clock, not the listener's virtual clock.
	if _, err := h.pool.Exec(h.ctx, `update pull_request_heads set event_at = now() - interval '11 minutes'
		where repo = $1 and number = 7 and state = 'open' and head_sha = $2`, gitHubRepository, headSHA); err != nil {
		t.Fatal(err)
	}
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.pass()
	if got := number(t, h.passLine(), "heads_unread"); got != 1 {
		t.Fatalf("the pass took up %d heads, want the one whose currentness it must prove", got)
	}
	lines := h.lines(verifyReactivated)
	if len(lines) != 1 || lines[0]["pull_state"] != "open" || lines[0]["pull_head_sha"] != headSHA {
		t.Fatalf("the pass did not prove the exact head current again: %v", lines)
	}
	if sum := h.settlement(settlements, "after the named current-pull proof"); sum.SHA != headSHA || sum.Passed.Count != 1 {
		t.Fatalf("unexpected settlement after the proof: %+v", sum)
	}
}

func TestTheSameCurrentHeadCanResettleWithoutVerify(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	first := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.post("check_run", webhookBody("check_run", first), "current-head-initial")
	initial := h.settlement(settlements, "the initial current head")
	second := checkRun(2, "ci-ok", "completed", "failure", otherApp, "2026-11-22T00:06:00Z")
	h.post("check_run", webhookBody("check_run", second), "current-head-rerun")
	resettled := h.settlement(settlements, "the same current head's rerun")
	if initial.SHA != headSHA || initial.SupersededSettlement != "" || initial.Passed.Count != 1 ||
		resettled.SHA != headSHA || resettled.SupersededSettlement != "true" || resettled.Failed.Count != 1 ||
		resettled.Generation <= initial.Generation {
		t.Fatalf("want a current green head and a superseding red settlement, got %+v then %+v", initial, resettled)
	}
}

// The pass restores the same bytes without a webhook. Its clear changes only the three stop
// fields, never the snapshot or generation, and does not answer the next episode's request.
func TestOneTakeUpRestoresTheSameSHAWithoutAWebhookAndPublishesOnlyTheNewEpisode(t *testing.T) {
	t.Parallel()
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, false)
	originalRuns, err := json.Marshal(stopped.Checks)
	if err != nil {
		t.Fatal(err)
	}
	// Retire another pull at the identical SHA. Its closed row is not candidacy for this take-up.
	otherSettlements := h.subscribeTo(8)
	h.seedHead(gitHubRepository, 8, headSHA, "closed", longAgo)
	h.github.setPull(gitHubRepository, 8, "closed", headSHA)
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.post("check_run", webhookFor("check_run", run, 8), "another-stopped-pull-at-the-same-sha")
	otherRequest := h.proofRequest("8", 0)
	h.verifyPass()
	otherBefore, otherRevision := h.recordAt(gitHubRepository, 8, headSHA)
	if otherBefore == nil || otherBefore.VerifyStopped == "" || otherBefore.Claim != nil {
		t.Fatalf("the sibling pull did not stop on its own evidence: %+v", otherBefore)
	}
	h.noSettlementAt(otherSettlements, "after retiring the sibling pull", gitHubOwner, gitHubName, "8")

	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	// The in-progress suite was never a stored observation. Removing it changes no record byte.
	h.github.setCheckSuites(gitHubRepository, headSHA)
	writer := h.interposeProofWriter()
	clears := 0
	writer.afterClear = func(cleared bool) {
		if !cleared {
			t.Fatal("one take-up did not clear the exact stop it read")
		}
		clears++
		after, _, _ := h.record()
		want := stopped
		want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
		if !reflect.DeepEqual(after, want) || after.Hash() != stopped.Hash() || after.Hash() != stopped.VerifyStopped {
			t.Fatalf("the clear changed more than its three fields:\nwant %+v\n got %+v", want, after)
		}
		encoded, err := json.Marshal(after.Checks)
		if err != nil || string(encoded) != string(originalRuns) {
			t.Fatalf("the no-webhook take-up changed the run bytes: before %s, after %s (%v)", originalRuns, encoded, err)
		}
		if other, revision := h.recordAt(gitHubRepository, 8, headSHA); revision != otherRevision || !reflect.DeepEqual(other, otherBefore) {
			t.Fatalf("clearing pull request 7 changed pull request 8 at the same SHA: before %+v at %d, after %+v at %d", otherBefore, otherRevision, other, revision)
		}
	}
	h.pass()
	if clears != 1 || len(h.lines(verifyReactivated)) != 1 {
		t.Fatalf("one take-up made %d clears and logged %d reactivations", clears, len(h.lines(verifyReactivated)))
	}
	line := h.lines(verifyReactivated)[0]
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
	settled, _ := h.settledRecord()
	if settled.EmittedCount != 1 || settled.Hash() != stopped.Hash() || settled.SettledHash != stopped.Hash() {
		t.Fatalf("the restored record was not settled exactly once on its own answer: %+v", settled)
	}
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "after the restored head's one settlement")
	h.noSettlementAt(otherSettlements, "while the sibling's new episode is unproved", gitHubOwner, gitHubName, "8")
	if h.proofEpisodeErrors(retired.Revision) != 0 || h.proofEpisodeErrors(otherRequest.Revision) != 0 {
		t.Fatalf("a retired episode logged an ERROR:\n%s", h.loopLogs.String())
	}
	if got := h.verifyRequestWrites(writes); got != 2 {
		t.Fatalf("pull request 7 puts = %d, want the retired request and the new episode's request", got)
	}
	h.requireProofReads(4, 2)
	if got := h.github.countPath("/repos/" + gitHubRepository + "/pulls/8"); got != 1 {
		t.Fatalf("sibling named-pull reads = %d, want its retirement alone", got)
	}
}

func TestAStoppedHeadWithoutTakeUpWaitsForItsRetry(t *testing.T) {
	t.Parallel()
	for _, ttlOld := range []bool{false, true} {
		name := "finite backoff"
		if ttlOld {
			name = "TTL-old stop"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, retired, stopped := stoppedProofHarness(t, ttlOld)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			h.github.setCheckSuites(gitHubRepository, headSHA)
			if ttlOld {
				h.advanceSummaryTo(h.ciClock.Now().Add(31 * time.Minute))
				h.noSettlement(settlements, "without take-up of a current but TTL-old stopped head")
				if after, _, _ := h.record(); !reflect.DeepEqual(after, stopped) || stopped.VerifyRetryAt != 0 {
					t.Fatalf("a TTL-old stop restarted without a take-up: before %+v, after %+v", stopped, after)
				}
				h.requireProofReads(1, 1)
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
				h.requireProofReads(2, 1)
				if got := h.verifyRequestWrites(writes); got != 2 {
					t.Fatalf("request puts = %d, want the retired and retry episodes", got)
				}
			}
			if len(h.lines(verifyReactivated)) != 0 {
				t.Fatal("a stop was cleared without a Dispatch take-up")
			}
			h.requireNoProofErrors()
		})
	}
}

func TestStoppedHeadReactivationRequiresConclusiveFreshEvidence(t *testing.T) {
	t.Parallel()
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
		{name: "whole read fails", setup: func(h *harness) { h.github.answerStatus(checkRunsPath, http.StatusBadGateway) }},
		{name: "missing row", setup: (*harness).removeProofRows},
		{name: "unreadable row", setup: (*harness).hideProofRows},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, _, stopped := stoppedProofHarness(t, true)
			_, beforeRevision, _ := h.record()
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			if row.status != 0 {
				h.github.answerStatus(namedPullPath, row.status)
			}
			if row.body != "" {
				h.github.setPullBody(gitHubRepository, 7, row.body)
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
			if len(h.lines(verifyReactivated)) != 0 || len(h.requests()) != 0 {
				t.Fatalf("inconclusive evidence reactivated the stopped head: %s", h.logs.String())
			}
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want the retired episode alone", got)
			}
			h.requireNoProofErrors()
			if got := h.github.countPath(namedPullPath); got != 1+row.pulls {
				t.Fatalf("named-pull reads = %d, want %d including the retirement", got, 1+row.pulls)
			}
			if got := h.github.countPath(checkSuitesPath); got != 1+row.whole {
				t.Fatalf("whole head reads = %d, want %d including the retirement", got, 1+row.whole)
			}
			wantRuns := 1 + row.whole
			if row.name == "whole read fails" {
				wantRuns++
			}
			if got := h.github.countPath(checkRunsPath); got != wantRuns {
				t.Fatalf("check-run reads = %d, want %d", got, wantRuns)
			}
		})
	}
}

func TestANewerStopWinsOverTheTakeUpsEarlierEvidence(t *testing.T) {
	t.Parallel()
	for _, repeats := range []bool{false, true} {
		name := "a later backoff stop"
		if repeats {
			name = "clear claim stop repeats count one retry zero"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, oldRequest, earlier := stoppedProofHarness(t, repeats)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			writer := h.interposeProofWriter()
			// A process's first pass reads every head's record in its start read (readStart)
			// before it takes any up. The race below belongs after the take-up's own read, so the
			// pass runs as a later pass of the process.
			h.reconciler.startRead = true
			var newer cistore.State
			var newerRevision uint64
			var newerRequest contracts.CIVerifyRequest
			writer.afterCarriage = func(carriage cistore.Carriage) {
				if !carriage.Stopped {
					return
				}
				writer.afterCarriage = nil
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
			if len(h.lines(verifyReactivated)) != 0 || h.proofEpisodeErrors(newerRequest.Revision) != 0 {
				t.Fatalf("the stale take-up reactivated or logged an ERROR for the newer stopped episode:\n%s\n%s", h.logs.String(), h.loopLogs.String())
			}
			h.requireProofReads(2, 2)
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

func TestARecreatedStreamWinsOverAStopReadBeforeTheTakeUp(t *testing.T) {
	t.Parallel()
	h, settlements, writes, _, stopped := stoppedProofHarness(t, true)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	oldStream := h.ciStreamInfo().Created.UnixNano()
	var madeRevision uint64
	h.duringProofRead(namedPullPath, h.pass, func() {
		h.recreateProofBucket()
		madeRevision = h.putProofRecord(stopped)
		if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
			t.Fatalf("rewatch the recreated stopped record: %v", err)
		}
		if h.ciStreamInfo().Created.UnixNano() == oldStream {
			t.Fatal("the stream recreation did not change its identity")
		}
	})
	if after, revision, _ := h.record(); revision != madeRevision || !reflect.DeepEqual(after, stopped) {
		t.Fatalf("old-stream evidence cleared the new stream's identical stop: %+v at %d, want %+v at %d", after, revision, stopped, madeRevision)
	}
	h.noSettlement(settlements, "after refusing a clear from the previous stream")
	h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
	h.noSettlement(settlements, "with the new stream's TTL-old stop still in force")
	if len(h.lines(verifyReactivated)) != 0 {
		t.Fatal("the previous stream's take-up logged a successful clear")
	}
	h.requireNoProofErrors()
	h.requireProofReads(2, 2)
	if got := h.verifyRequestWrites(writes); got != 1 {
		t.Fatalf("request puts = %d, want the original stopped episode alone", got)
	}
}

func TestASnapshotChangeAndReturnUnderATTLOldStopNeedsANewAnswer(t *testing.T) {
	t.Parallel()
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, true)
	failed := checkRun(1, "ci-ok", "completed", "failure", otherApp, "2026-11-22T00:06:00Z")
	returned := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:07:00Z")
	h.post("check_run", webhookBody("check_run", failed), "stopped-snapshot-changes")
	h.post("check_run", webhookBody("check_run", returned), "stopped-snapshot-returns")
	back, _, _ := h.record()
	if back.Hash() != stopped.Hash() || back.Generation <= stopped.Generation || back.Claim != nil || back.VerifyRetryAt != 0 {
		t.Fatalf("the change-and-return did not leave the old stopped snapshot under a later generation: before %+v, after %+v", stopped, back)
	}
	h.github.setCheckRuns(gitHubRepository, headSHA, returned)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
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
	h.requireProofReads(3, 2)
}

func TestAListenersGiveUpStopClearsOnlyAfterWholeAndCurrentReads(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"whole read fails", "currentness read is obsolete"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes := runningSuiteHarness(t)
			request := h.waitForRequest(0)
			writer, err := h.reconciler.Open()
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
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			if failure == "whole read fails" {
				h.github.answerStatus(checkRunsPath, http.StatusBadGateway)
			} else {
				h.github.setPull(gitHubRepository, 7, "closed", headSHA)
			}
			h.pass()
			if after, _, _ := h.record(); !reflect.DeepEqual(after, stopped) || len(h.lines(verifyReactivated)) != 0 {
				t.Fatalf("a give-up stop cleared without both reads: before %+v, after %+v", stopped, after)
			}
			if failure == "whole read fails" && h.github.countPath(namedPullPath) != 0 {
				t.Fatal("a failed whole read was followed by a currentness read")
			}
			h.github.answerStatus(checkRunsPath, 0)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			h.github.setCheckSuites(gitHubRepository, headSHA)
			// A fresh Dispatch process takes up the still-unread row without the failed pass's wait.
			replacement := h.replica()
			replacement.Logger = h.reconciler.Logger
			h.reconciler = replacement
			h.pass()
			if len(h.lines(verifyReactivated)) != 1 {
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
				if h.github.countPath(checkRunsPath) != 3 || h.github.countPath(checkSuitesPath) != 2 || h.github.countPath(namedPullPath) != 1 {
					t.Fatalf("failed whole read followed by recovery had the wrong reads: %v", h.github.byRoute())
				}
			} else {
				h.requireProofReads(3, 2)
			}
		})
	}
}

// The whole read may finish just before a budget limit or cancellation. Neither grants a
// named-pull read or a clear, even though this pass already has the stopped record and token.
func TestATakeUpLimitedOrCanceledAfterItsWholeReadKeepsTheStop(t *testing.T) {
	t.Parallel()
	for _, gate := range []string{"app", "installation", "cancellation"} {
		t.Run(gate, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, _, stopped := stoppedProofHarness(t, true)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			h.interposeProofWriter().afterRuns = func() { h.closeProofGate(gate, cancel) }
			h.reconciler.Pass(ctx)
			if after, _, _ := h.record(); !reflect.DeepEqual(after, stopped) {
				t.Fatalf("the limited or canceled whole read cleared the stop: before %+v, after %+v", stopped, after)
			}
			h.advanceSummaryTo(h.ciClock.Now().Add(11 * time.Minute))
			h.noSettlement(settlements, "after a limit or cancellation at the named-pull gate")
			h.requireNoProofErrors()
			h.requireProofReads(2, 1)
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want the original stopped episode alone", got)
			}
		})
	}
}

// A clear that another write refuses keeps the stop, and the next scheduled pass reads the head
// again: it reads fresh evidence and clears the stop, which no write moves since, with no webhook
// and no snapshot change. The refusal is no unrecorded head, which would wait 10 minutes and then
// up to 6 hours before the pass read it again.
func TestARefusedClearIsReadAgainAtTheNextPass(t *testing.T) {
	t.Parallel()
	// A TTL-old stop has no backoff: only Dispatch's clear restores the head.
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, true)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	writer := h.interposeProofWriter()
	// A process's first pass reads every head's record in its start read (readStart) before it
	// takes any up. The race below belongs after the take-up's own read, so the passes run as
	// later passes of the process.
	h.reconciler.startRead = true
	var raced uint64
	writer.afterCarriage = func(carriage cistore.Carriage) {
		if !carriage.Stopped {
			return
		}
		writer.afterCarriage = nil
		// Another write of the record between the take-up's read and its clear, which changes
		// none of its fields.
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
	if got := len(h.lines(verifyReactivated)); got != 0 {
		t.Fatalf("the refused clear logged %d reactivations", got)
	}

	h.advanceSummaryTo(h.ciClock.Now().Add(Interval))
	h.pass()
	if len(clears) != 2 || !clears[1] || len(h.lines(verifyReactivated)) != 1 {
		t.Fatalf("the next scheduled pass, %s after the refused clear, made the clears %v and logged %d reactivations; want it to read the head again and clear the stop",
			Interval, clears, len(h.lines(verifyReactivated)))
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
	h.requireProofReads(4, 3)
}

// An obsolete head under a TTL-old stop is taken up by the pass on the unrecorded heads' doubling
// wait, not at every pass: in the hour beside a listener that marks records (MarkWindow), with a
// pass each Interval and no webhook, the pass reads the closed head's runs and its named pull
// request at its first take-up and then after each doubling wait, and the head stays stopped and
// settles nothing. A refused clear, including a stream-changed refusal, leaves the head eligible
// at the next pass. Any other write error keeps the wait.
func TestAnObsoleteStoppedHeadKeepsTheUnrecordedWait(t *testing.T) {
	t.Parallel()
	h, settlements, _, _, stopped := stoppedProofHarness(t, true)
	wholeBefore, namedBefore := h.github.countPath(checkRunsPath), h.github.countPath(namedPullPath)
	start := h.ciClock.Now()
	var takeUps []time.Duration
	for at := time.Duration(0); at < MarkWindow; at += Interval {
		h.advanceSummaryTo(start.Add(at))
		whole := h.github.countPath(checkRunsPath)
		h.pass()
		if h.github.countPath(checkRunsPath) != whole {
			takeUps = append(takeUps, at)
		}
	}
	var want []time.Duration
	for at, reads := time.Duration(0), 1; at < MarkWindow; at, reads = at+unrecordedRetryAfter(reads), reads+1 {
		want = append(want, at)
	}
	if !reflect.DeepEqual(takeUps, want) {
		t.Fatalf("passes each %s for %s took the closed stopped head up at %v, want %v", Interval, MarkWindow, takeUps, want)
	}
	whole, named := h.github.countPath(checkRunsPath)-wholeBefore, h.github.countPath(namedPullPath)-namedBefore
	if whole != len(want) || named != len(want) {
		t.Fatalf("the passes made %d whole reads and %d named-pull reads of the closed stopped head, want %d of each", whole, named, len(want))
	}
	after, _, _ := h.record()
	if after.VerifyStopped != stopped.VerifyStopped || after.Claim != nil || len(h.lines(verifyReactivated)) != 0 {
		t.Fatalf("the closed head left its stop: %+v", after)
	}
	h.noSettlement(settlements, "over the passes over a closed stopped head")
}

// A clear that the bucket's stream refuses, because the CI bucket was created again between the
// take-up's read and its clear, keeps the stop, and the next scheduled pass reads the head again
// in the new stream: it reads fresh evidence and clears the stop the new stream holds, with no
// webhook and no snapshot change. A changed stream is a refused clear, not a write error, so it
// does not wait out the unrecorded heads' wait.
func TestAClearRefusedByAChangedStreamIsReadAgainAtTheNextPass(t *testing.T) {
	t.Parallel()
	// A TTL-old stop has no backoff: only Dispatch's clear restores the head.
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, true)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	oldStream := h.ciStreamInfo().Created.UnixNano()
	var madeRevision uint64
	h.duringProofRead(namedPullPath, h.pass, func() {
		h.recreateProofBucket()
		madeRevision = h.putProofRecord(stopped)
		if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
			t.Fatalf("rewatch the recreated stopped record: %v", err)
		}
		if h.ciStreamInfo().Created.UnixNano() == oldStream {
			t.Fatal("the stream recreation did not change its identity")
		}
	})
	if after, revision, _ := h.record(); revision != madeRevision || !reflect.DeepEqual(after, stopped) || len(h.lines(verifyReactivated)) != 0 {
		t.Fatalf("the take-up across the stream change left the record %+v at %d and logged %d reactivations; want the new stream's stop %+v kept at %d",
			after, revision, len(h.lines(verifyReactivated)), stopped, madeRevision)
	}

	h.advanceSummaryTo(h.ciClock.Now().Add(Interval))
	h.pass()
	if got := len(h.lines(verifyReactivated)); got != 1 {
		t.Fatalf("the next scheduled pass, %s after the clear the changed stream refused, logged %d reactivations; want it to read the head again and clear the new stream's stop",
			Interval, got)
	}
	restored, _, _ := h.record()
	want := stopped
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
	if !reflect.DeepEqual(restored, want) || restored.Hash() != stopped.Hash() {
		t.Fatalf("the clear at the next pass changed more than the three stop fields:\nwant %+v\n got %+v", want, restored)
	}
	// Rebind the verify watch on the recreated stream for the new episode's verify pass, keeping
	// the reconciler and its waits as both passes left them.
	h.reconciler.Open = h.openWriter(h.ciClock.Now)
	// The new stream numbers its revisions again, so the new episode's request is the only one.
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
	// The retirement, the refused take-up, the take-up at the next pass and the new episode's
	// answer each read the whole head once; the first three read the named pull request.
	h.requireProofReads(4, 3)
}

// clearFailure answers the first fail clears with err, a write error and not a guard refusal, and
// sends every later clear to the real CI writer.
type clearFailure struct {
	Writer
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
func TestAClearThatFailsWithAWriteErrorKeepsTheUnrecordedWait(t *testing.T) {
	t.Parallel()
	h, settlements, _, _, stopped := stoppedProofHarness(t, true)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("bind the real CI writer: %v", err)
	}
	failing := &clearFailure{Writer: writer, err: fmt.Errorf("write the cleared stop: %w", nats.ErrTimeout), fail: 1}
	h.reconciler.Open = func() (Writer, error) { return failing, nil }
	start := h.ciClock.Now()
	wait := unrecordedRetryAfter(1)
	var takeUps []time.Duration
	for at := time.Duration(0); at <= wait; at += Interval {
		h.advanceSummaryTo(start.Add(at))
		whole := h.github.countPath(checkRunsPath)
		h.pass()
		if h.github.countPath(checkRunsPath) != whole {
			takeUps = append(takeUps, at)
		}
	}
	if want := []time.Duration{0, wait}; !reflect.DeepEqual(takeUps, want) || failing.calls != 2 {
		t.Fatalf("passes each %s took the head up at %v with %d clears; want take-ups at %v, one clear each", Interval, takeUps, failing.calls, want)
	}
	if got := len(h.lines(verifyReactivated)); got != 1 {
		t.Fatalf("the take-up after the wait logged %d reactivations, want 1", got)
	}
	restored, _, _ := h.record()
	want := stopped
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
	if !reflect.DeepEqual(restored, want) {
		t.Fatalf("the clear after the wait changed more than the three stop fields:\nwant %+v\n got %+v", want, restored)
	}
	h.noSettlement(settlements, "after the clear and before an answer of the new episode")
}
