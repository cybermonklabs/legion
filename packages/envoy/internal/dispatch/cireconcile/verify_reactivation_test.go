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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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

func TestOneTakeUpRestoresTheSameSHAWithoutAWebhookAndPublishesOnlyTheNewEpisode(t *testing.T) {
	t.Parallel()
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, false)
	originalRuns, err := json.Marshal(stopped.Checks)
	if err != nil {
		t.Fatal(err)
	}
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

func TestARetiredHeadWithoutTakeUpDoesNotRetry(t *testing.T) {
	t.Parallel()
	for _, ttlOld := range []bool{false, true} {
		name := "recent observation"
		if ttlOld {
			name = "TTL-old stop"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, _, stopped := stoppedProofHarness(t, ttlOld)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			h.github.setCheckSuites(gitHubRepository, headSHA)
			h.advanceSummaryTo(h.ciClock.Now().Add(31 * time.Minute))
			h.noSettlement(settlements, "without take-up of a current but retired head")
			if after, _, _ := h.record(); !reflect.DeepEqual(after, stopped) || stopped.VerifyRetryAt != 0 {
				t.Fatalf("a retirement restarted without a take-up: before %+v, after %+v", stopped, after)
			}
			h.requireProofReads(1, 1)
			if got := h.verifyRequestWrites(writes); got != 1 {
				t.Fatalf("request puts = %d, want the retired episode alone", got)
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
		name := "a later stop of a changed snapshot"
		if repeats {
			name = "clear claim stop repeats count one retry zero"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, settlements, writes, oldRequest, earlier := stoppedProofHarness(t, repeats)
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			writer := h.interposeProofWriter()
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
					run := checkRun(2, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:06:00Z")
					h.post("check_run", webhookFor("check_run", run, 7), "change-the-snapshot-before-the-clear")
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
			if got := h.verifyRequestWrites(writes); got != 2 {
				t.Fatalf("request puts = %d, want one for each of the two stopped episodes", got)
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

func TestARefusedClearIsReadAgainAtTheNextPass(t *testing.T) {
	t.Parallel()
	h, settlements, writes, retired, stopped := stoppedProofHarness(t, true)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	writer := h.interposeProofWriter()
	h.reconciler.startRead = true
	var raced uint64
	writer.afterCarriage = func(carriage cistore.Carriage) {
		if !carriage.Stopped {
			return
		}
		writer.afterCarriage = nil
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
	h.requireProofReads(4, 3)
}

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

func TestAClearRefusedByAChangedStreamIsReadAgainAtTheNextPass(t *testing.T) {
	t.Parallel()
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
	h.reconciler.Open = h.openWriter(h.ciClock.Now)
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
	h.requireProofReads(4, 3)
}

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

func TestWorkflowListingFailureKeepsStoppedHeadRecovery(t *testing.T) {
	t.Parallel()
	for _, raced := range []bool{false, true} {
		t.Run(fmt.Sprintf("raced=%t", raced), func(t *testing.T) {
			t.Parallel()
			h, _, _, _, stopped := stoppedProofHarness(t, false)
			run := stopped.Checks["ci-ok"]
			run.AppID = contracts.GithubActionsAppID
			stopped.Checks["ci-ok"] = run
			stopped.VerifyStopped = stopped.Hash()
			h.putProofRecord(stopped)
			h.reconciler.startRead = true
			h.github.setPull(gitHubRepository, 7, "open", headSHA)
			h.github.setCheckSuites(gitHubRepository, headSHA)
			h.github.setCheckRuns(gitHubRepository, headSHA,
				checkRun(1, "ci-ok", "completed", "success", githubActionsApp, "2026-11-22T00:05:00Z"))
			h.github.answerStatus(workflowRunsPath, http.StatusForbidden)
			h.askWholeRead(fakePull{number: 7, sha: headSHA})
			if raced {
				writer := h.interposeProofWriter()
				writer.afterCarriage = func(carriage cistore.Carriage) {
					if carriage.Stopped {
						writer.afterCarriage = nil
						h.putProofRecord(stopped)
					}
				}
			}

			h.pass()
			after, _, _ := h.record()
			if raced {
				if after.VerifyStopped == "" {
					t.Fatal("the raced clear removed a stop from a newer revision")
				}
				h.advanceSummaryTo(h.ciClock.Now().Add(Interval))
				h.pass()
				after, _, _ = h.record()
			}
			if after.VerifyStopped != "" {
				t.Fatalf("the workflow-only failure prevented guarded stopped-head recovery: %+v", after)
			}
			var request *string
			if err := h.pool.QueryRow(h.ctx,
				`select ci_read_whole_sha from pull_request_heads where repo = $1 and number = 7`,
				gitHubRepository).Scan(&request); err != nil {
				t.Fatal(err)
			}
			if request == nil || *request != headSHA {
				t.Fatalf("the failed workflow listing cleared the pending whole-read request: %v", request)
			}
			before := h.github.count()
			h.advanceSummaryTo(h.ciClock.Now().Add(Interval))
			h.pass()
			if calls := len(h.github.sincePath(before, checkRunsPath)); calls != 0 {
				t.Fatalf("the recovered head was read %d times inside its workflow-listing wait", calls)
			}
		})
	}
}

func stoppedHeadOnTwoWindows(t *testing.T) (*harness, time.Time) {
	t.Helper()
	h, _, _, _, _ := stoppedProofHarness(t, false)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	h.github.mu.Lock()
	h.github.countable, h.github.used = true, 1
	h.github.mu.Unlock()
	h.github.answerOnWindow(checkRunsPath, 40*time.Minute)
	h.github.answerOnWindow(checkSuitesPath, 40*time.Minute)
	h.github.answerOnWindow(namedPullPath, 15*time.Minute)
	h.github.rateLimitNext(namedPullPath)
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithRateCounter(githubrate.NewCounterWithClock(h.github.clock.Now)))
	return h, h.github.clock.Now().Add(15 * time.Minute)
}

// A window's hold on a stopped head's pull request read holds the head until the window's limit
// ends. The pass that takes a stopped head up reads it whole, then reads its pull request
// (reactivateHead). Where GitHub charges the whole read to one window and the pull request read to
// another, Y, whose refusal holds it, a pass inside Y's hold would read the head whole again, its
// check runs and suites sent on the other window and thrown away at the held pull request read,
// and end at the same head again. The first pass's stop comes from the read's own classification
// (CheckRepositoryResponse), whose wait is read against time.Now while the stand-in's clock is
// fake, so it holds the head for a moment only; the second pass meets the ledger's hold (Held),
// whose wait is the window's; the third pass is inside that hold, and reads no check runs.
func TestAWindowHoldOnAStoppedHeadsPullRequestReadStopsThePassesReadsUntilItEnds(t *testing.T) {
	t.Parallel()
	h, _ := stoppedHeadOnTwoWindows(t)
	before := h.github.count()
	runs := func() int { return len(h.github.sincePath(before, checkRunsPath)) }
	pulls := func() int { return len(h.github.sincePath(before, namedPullPath)) }

	h.pass()
	runs1, pulls1 := runs(), pulls()
	h.pass()
	runs2 := runs()
	h.pass()
	runs3 := runs()

	if runs1 != 1 || pulls1 != 1 {
		t.Fatalf("the first pass read check runs %d times and the pull request %d times, want each once (the setup did not reach the pull request read)", runs1, pulls1)
	}
	if runs3 != runs2 {
		t.Fatalf("a pass inside Y's hold read the stopped head's check runs again (%d after pass 2, %d after pass 3): it read the head whole and threw the read away at the held pull request read", runs2, runs3)
	}
}

// A window's hold on a stopped head's pull request read ends no pass: the pass line reports no limit,
// and the line that says the pass leaves the installation's heads names the window's scope, which
// is what the shared ledger holds, not the installation's. The pull request read is raw
// (Client.Read), and its refusal is built from GitHub's answer (CheckRepositoryResponse), which
// carries no scope of its own.
func TestAStoppedHeadsRefusedPullRequestReadNamesTheWindowsScope(t *testing.T) {
	t.Parallel()
	h, reset := stoppedHeadOnTwoWindows(t)

	h.pass()

	if line := h.passLine(); line["rate_limited"] == true {
		t.Fatalf("the pass line reports a limit that ended the pass, want none: a window's hold ends the installation's heads alone: %v", line)
	}
	want := githubapp.WindowScope(githubapp.InstallationScope(h.github.installationID()), githubrate.Core, reset)
	left := h.lines(installationLeftLine)
	if len(left) != 1 || left[0]["rate_limit_scope"] != want {
		t.Fatalf("the pass logged %v, want one line naming scope %s, the window Y's refusal named", left, want)
	}
}
