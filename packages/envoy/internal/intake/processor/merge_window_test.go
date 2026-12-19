//go:build unix

package processor_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The merge window's App, which a row gives the processor (ENVOY_MERGE_WINDOW_APP_ID), and
// another App that posts a run of the same name: #7838's (internal/cistore/merge_window_test.go).
const (
	windowApp  = "5341305"
	foreignApp = "5341306"
)

// The summary loop's waits on a verify claim, as cistore keeps them (verifyTimeout and
// verifyClaimWindow, internal/cistore/verify.go), and how long it waits before it names what holds
// a head it does not settle (heldAfter, internal/cistore/loop.go).
const (
	verifyTimeout     = 2 * time.Minute
	verifyClaimWindow = 2 * verifyTimeout
	heldAfter         = 10 * time.Minute
)

// windowHeadOf is the pull request head every row's runs name.
var windowHeadOf = head{owner: "example-org", repo: "example-repo", number: "42", sha: "abcdef1234567890abcdef1234567890abcdef12"}

// windowCheck is a run of windowHeadOf: completed with conclusion where it is not empty, else in
// progress, posted by app ("" for a run whose App the record does not hold).
func windowCheck(name string, id uint64, conclusion, observedAt, app string) contracts.CIObservation {
	status := "completed"
	if conclusion == "" {
		status = "in_progress"
	}
	return contracts.CIObservation{
		Owner: windowHeadOf.owner, Repo: windowHeadOf.repo, Number: windowHeadOf.number, SHA: windowHeadOf.sha,
		CheckName: name, CheckRunID: id, URL: fmt.Sprintf("https://github.com/example-org/example-repo/runs/%d", id),
		Status: status, Conclusion: conclusion, ObservedAt: observedAt, AppID: app,
	}
}

// windowRun is a finished run named merge-window, posted by app.
func windowRun(id uint64, conclusion, observedAt, app string) contracts.CIObservation {
	return windowCheck("merge-window", id, conclusion, observedAt, app)
}

// checkRunBody is the check_run delivery GitHub sends of run, which the processor's mapper reads
// back as run.
func checkRunBody(t *testing.T, run contracts.CIObservation) []byte {
	t.Helper()
	object := map[string]any{
		"id": run.CheckRunID, "name": run.CheckName, "head_sha": run.SHA, "status": run.Status, "html_url": run.URL,
		"conclusion": run.Conclusion, "completed_at": run.ObservedAt,
		"pull_requests": []any{map[string]any{"number": 42, "head": map[string]any{"sha": run.SHA}}},
	}
	if run.Conclusion == "" {
		object["conclusion"], object["completed_at"], object["started_at"] = nil, nil, run.ObservedAt
	}
	if run.AppID != "" {
		app, err := strconv.ParseInt(run.AppID, 10, 64)
		require.NoError(t, err)
		object["app"] = map[string]any{"id": app}
	}
	data, err := json.Marshal(map[string]any{
		"action": "completed", "check_run": object,
		"repository": map[string]any{"name": run.Repo, "full_name": run.Owner + "/" + run.Repo, "owner": map[string]any{"login": run.Owner}},
	})
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Equal(t, []contracts.CIObservation{run}, contracts.GithubCIObservations("check_run", decoded, ""), "the delivery does not map back to its run")
	return data
}

// windowRig is one row's processor hosting the fold with ENVOY_CI_VERIFY on and the merge
// window's App it was given, on a fake clock, the receiver its runs reach it through, and
// Dispatch's writer of the same bucket, which answers the summary loop's verify requests.
type windowRig struct {
	rig      *proctest.Rig
	receiver *intaketest.Receiver
	fake     *clocktest.Fake
	writer   *cistore.Writer
	running  *proctest.Processor
}

func newWindowRig(t *testing.T) *windowRig {
	t.Helper()
	rig := proctest.NewRig(t)
	w := &windowRig{rig: rig, receiver: rig.StartReceiver(t, intaketest.ReceiverSetup{}), fake: clocktest.New(time.Now())}
	logger := logging.NewWithWriter("dispatch", rig.Logs)
	requests := cistore.NewVerifyWatch(logger)
	ended := testwait.Context(t)
	t.Cleanup(func() { requests.End(ended) })
	writer, err := cistore.OpenWriter(rig.Conn, rig.JS, logger, requests, cistore.WithWriterClock(clocktest.WithNow(clock.Real(), w.fake.Now)))
	require.NoError(t, err)
	w.writer = writer
	return w
}

// start runs a processor hosting the fold, ENVOY_CI_VERIFY verify, ENVOY_MERGE_WINDOW_APP_ID app.
func (w *windowRig) start(t *testing.T, holder, app string, verify bool) {
	t.Helper()
	w.running = w.rig.StartProcessor(t, proctest.ProcessorSetup{Holder: holder, Fold: true, Verify: verify, MergeWindowApp: app, Clock: w.fake})
}

// record is windowHeadOf's record in envoy_ci_state.
func (w *windowRig) record(t *testing.T) cistore.State {
	t.Helper()
	state, _ := record(t, w.rig, windowHeadOf)
	require.NotNil(t, state, "the bucket holds no record of the head")
	return *state
}

// observe sends run through the receiver, as GitHub's webhook does, and waits until the
// processor has recorded it.
func (w *windowRig) observe(t *testing.T, run contracts.CIObservation) cistore.State {
	t.Helper()
	requireStored(t, send(t, w.receiver, githubDelivery{event: "check_run", id: id.New(), body: checkRunBody(t, run)}), "the run "+run.CheckName)
	return testwait.Until(t, fmt.Sprintf("the record of the run %s %d", run.CheckName, run.CheckRunID), func() (cistore.State, bool) {
		state, _ := record(t, w.rig, windowHeadOf)
		if state == nil {
			return cistore.State{}, false
		}
		check := state.Checks[run.CheckName]
		return *state, uint64(check.CheckRunID) == run.CheckRunID && check.Status == run.Status && w.rig.Stored(t) == 0
	})
}

// requests is each verify request of windowHeadOf the bucket holds, as Dispatch's verify loop
// lists them.
func (w *windowRig) requests(t *testing.T) []contracts.CIVerifyRequest {
	t.Helper()
	listed, err := w.writer.VerifyRequests(testwait.Context(t))
	require.NoError(t, err)
	var mine []contracts.CIVerifyRequest
	for _, request := range listed {
		if request.Head == (contracts.CIHead{Owner: windowHeadOf.owner, Repo: windowHeadOf.repo, Number: windowHeadOf.number, SHA: windowHeadOf.sha}) {
			mine = append(mine, request)
		}
	}
	return mine
}

// noRequest waits until the bucket holds no verify request of the head, as Dispatch's verify loop
// lists them: a request written and never answered stays, and fails it.
func (w *windowRig) noRequest(t *testing.T, when string) {
	t.Helper()
	testwait.Until(t, "no verify request of the head "+when, func() ([]contracts.CIVerifyRequest, bool) {
		listed := w.requests(t)
		return listed, len(listed) == 0
	})
}

// until moves the processor's fake clock on one summary tick at a time until done.
func (w *windowRig) until(t *testing.T, what string, done func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (struct{}, bool) {
		if done() {
			return struct{}{}, true
		}
		w.fake.Advance(processor.SummaryTick)
		return struct{}{}, false
	})
}

// asked waits until the summary loop has claimed the head and written a verify request past
// after, and answers it.
func (w *windowRig) asked(t *testing.T, after uint64) contracts.CIVerifyRequest {
	t.Helper()
	var asked contracts.CIVerifyRequest
	w.until(t, fmt.Sprintf("a verify request past %d", after), func() bool {
		for _, request := range w.requests(t) {
			if request.Revision > after {
				asked = request
				return true
			}
		}
		return false
	})
	return asked
}

// answer is Dispatch's answer to request: it writes the runs it read of the head from GitHub
// (Writer.RecordRuns), which change nothing, and then the request's revision as the record's
// verified revision.
func (w *windowRig) answer(t *testing.T, request contracts.CIVerifyRequest, runs ...contracts.CIObservation) {
	t.Helper()
	changed, err := w.writer.RecordRuns(testwait.Context(t), runs)
	require.NoError(t, err)
	require.False(t, changed, "Dispatch's read of the runs the record holds changed it: %+v", w.record(t).Checks)
	_, err = w.writer.MarkVerified(testwait.Context(t), request.Head, request.Revision, request.Stream)
	require.NoError(t, err)
}

// settlements is each settlement of windowHeadOf the processor published, in order.
func (w *windowRig) settlements(t *testing.T) []cistore.Summary {
	t.Helper()
	var summaries []cistore.Summary
	for _, item := range settlementsOf(t, w.rig, windowHeadOf) {
		var summary cistore.Summary
		require.NoError(t, json.Unmarshal([]byte(item.Payload), &summary))
		summaries = append(summaries, summary)
	}
	return summaries
}

// settled waits until the processor has published n settlements of the head and marked the
// last, and answers them.
func (w *windowRig) settled(t *testing.T, n int) []cistore.Summary {
	t.Helper()
	w.until(t, fmt.Sprintf("%d settlements of the head, the last marked", n), func() bool {
		state := w.record(t)
		return len(w.settlements(t)) >= n && state.SettledEmitted && state.Claim == nil
	})
	summaries := w.settlements(t)
	require.Len(t, summaries, n)
	return summaries
}

// heldLine waits, the clock moved past heldAfter, until the summary loop names what holds the
// head: a pass after every pass that could have settled it.
func (w *windowRig) heldLine(t *testing.T) map[string]any {
	t.Helper()
	w.fake.Advance(heldAfter + time.Minute)
	return testwait.Until(t, "the summary loop to name what holds the head", func() (map[string]any, bool) {
		for _, line := range intaketest.LinesOf(t, w.rig.Logs, "checks held a head") {
			if line["sha"] == windowHeadOf.sha {
				return line, true
			}
		}
		w.fake.Advance(processor.SummaryTick)
		return nil, false
	})
}

// windowHead is a head with a succeeded ci-ok run 1 and the window's failed run 2, recorded
// through a processor given app as the merge window's App, whose summary loop has claimed the head
// and written the claim's one verify request.
type windowHead struct {
	*windowRig
	ciOK, window contracts.CIObservation
	claimed      cistore.State
	request      contracts.CIVerifyRequest
}

func claimWindowHead(t *testing.T, app string) *windowHead {
	t.Helper()
	h := &windowHead{
		windowRig: newWindowRig(t),
		ciOK:      windowCheck("ci-ok", 1, "success", "2026-11-22T00:05:00Z", ""),
		window:    windowRun(2, "failure", "2026-11-22T00:06:00Z", windowApp),
	}
	h.start(t, "window-processor", app, true)
	h.observe(t, h.ciOK)
	h.observe(t, h.window)
	h.request = h.asked(t, 0)
	h.claimed = h.record(t)
	require.NotNil(t, h.claimed.Claim, "the summary loop claimed nothing")
	require.Equal(t, h.claimed.Generation, h.claimed.Claim.Generation)
	require.Empty(t, h.settlements(t), "a settlement before any answer")
	return h
}

// requireClaimStands requires that the record still holds claimed's claim, at claimed's
// generation and snapshot, and the bucket the claim's one request: what after did took nothing away.
func (h *windowHead) requireClaimStands(t *testing.T, claimed cistore.State, request contracts.CIVerifyRequest, after string) {
	t.Helper()
	state := h.record(t)
	require.Equal(t, claimed.Generation, state.Generation, "%s moved the claim's generation", after)
	require.NotNil(t, state.Claim, "%s took the claim away", after)
	require.Equal(t, *claimed.Claim, *state.Claim, "%s changed the claim", after)
	require.Equal(t, []contracts.CIVerifyRequest{request}, h.requests(t), "%s changed the claim's one verify request", after)
}

// dropMarks rewrites the head's record as a writer of an earlier release leaves it: each check
// loses its App and its mark, and nothing else of the record changes.
func (h *windowHead) dropMarks(t *testing.T) {
	t.Helper()
	kv, err := h.rig.JS.KeyValue(bus.CIStateBucket)
	require.NoError(t, err)
	key := cistore.Key(windowHeadOf.owner, windowHeadOf.repo, windowHeadOf.number, windowHeadOf.sha)
	entry, err := kv.Get(key)
	require.NoError(t, err)
	var stored map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(entry.Value(), &stored))
	var checks map[string]map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(stored["checks"], &checks))
	for _, check := range checks {
		delete(check, "app_id")
		delete(check, "merge_window")
	}
	stored["checks"], err = json.Marshal(checks)
	require.NoError(t, err)
	raw, err := json.Marshal(stored)
	require.NoError(t, err)
	_, err = kv.Update(key, raw, entry.Revision())
	require.NoError(t, err)
}

// runs is each check run a settlement names.
func runs(summary cistore.Summary) []cistore.CheckRunRef { return summary.CheckRuns }

// The processor's fold treats the merge window's runs as the listener does at #7838's head
// (spec version 89, R9): given ENVOY_MERGE_WINDOW_APP_ID, it passes it to
// cistore.WithMergeWindowApp. One row is named for each test of #7838's
// internal/cistore/merge_window_test.go, run with the setting set, each with that case's runs,
// claim, requests and settlements, the runs reaching the processor as GitHub's check_run
// deliveries through the receiver, Dispatch's writer answering the summary loop's verify requests;
// and the plan's three rows: a marked run that replaces an ordinary run of that name re-arms the
// record and clears its settled hash, another App's run of that name is not marked, and with the
// setting unset no run is marked.
func TestTheProcessorMarksTheMergeWindowsRuns(t *testing.T) {
	t.Parallel()

	t.Run("TestAMergeWindowRunLeavesTheClaimInPlace", func(t *testing.T) {
		t.Parallel()
		t.Run("pending", func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, windowApp)
			newer := windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp)
			state := h.observe(t, newer)
			require.True(t, state.Checks["merge-window"].MergeWindow, "the window's run is not marked")
			require.Equal(t, h.claimed.Hash(), state.Hash(), "the window's run moved the snapshot")
			h.requireClaimStands(t, h.claimed, h.request, "the window's run")
			for range 2 {
				h.fake.Advance(verifyTimeout)
				h.fake.Advance(processor.SummaryTick)
			}
			h.answer(t, h.request, h.ciOK, newer)
			settled := h.settled(t, 1)
			require.Equal(t, []cistore.CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 3, Conclusion: "success"}}, runs(settled[0]),
				"the answer to the claim's first request does not settle the head naming the window's newest run")
			require.Zero(t, settled[0].Failed.Count)
		})
		t.Run("CI-run", func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, windowApp)
			lint := windowCheck("lint", 3, "success", "2026-11-22T00:08:00Z", "")
			require.NotEqual(t, h.claimed.Generation, h.observe(t, lint).Generation, "the lint run left the claim in place")
			h.answer(t, h.request, h.ciOK, h.window, lint)
			renewed := h.asked(t, h.request.Revision)
			require.Empty(t, h.settlements(t), "the answer to a claim the lint run took away published")
			h.answer(t, renewed, h.ciOK, h.window, lint)
			h.settled(t, 1)
		})
		t.Run("settled", func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, windowApp)
			h.answer(t, h.request, h.ciOK, h.window)
			first := h.settled(t, 1)[0]
			require.Equal(t, []string{"merge-window"}, first.Failed.Checks)
			h.noRequest(t, "after the head settled")
			newer := windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp)
			h.observe(t, newer)
			again := h.settled(t, 2)[1]
			require.Equal(t, []cistore.CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 3, Conclusion: "success"}}, runs(again))
			require.Zero(t, again.Failed.Count)
			require.Greater(t, again.Generation, first.Generation)
			h.noRequest(t, "after the window's run on a settled head")
		})
		t.Run("foreign-App", func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, windowApp)
			foreign := windowRun(3, "success", "2026-11-22T00:08:00Z", foreignApp)
			state := h.observe(t, foreign)
			require.NotEqual(t, h.claimed.Generation, state.Generation, "another App's merge-window run left the claim in place")
			require.False(t, state.Checks["merge-window"].MergeWindow, "another App's merge-window run is marked")
			h.answer(t, h.request, h.ciOK, foreign)
			renewed := h.asked(t, h.request.Revision)
			require.Empty(t, h.settlements(t), "the answer to a claim another App's run took away published")
			h.answer(t, renewed, h.ciOK, foreign)
			h.settled(t, 1)
		})
	})

	t.Run("TestARunNamingItsAppAgainLeavesTheClaimInPlace", func(t *testing.T) {
		t.Parallel()
		h := claimWindowHead(t, windowApp)
		read := h.ciOK
		read.AppID = contracts.GithubActionsAppID
		changed, err := h.writer.RecordRuns(testwait.Context(t), []contracts.CIObservation{read})
		require.NoError(t, err)
		require.True(t, changed, "Dispatch's read naming the run's App wrote nothing")
		require.Equal(t, read.AppID, h.record(t).Checks["ci-ok"].AppID)
		h.requireClaimStands(t, h.claimed, h.request, "Dispatch's read naming the run's App")
		h.answer(t, h.request, read, h.window)
		h.settled(t, 1)
	})

	t.Run("TestAHeldRunKeepsItsMark", func(t *testing.T) {
		t.Parallel()
		t.Run("unmarked", func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, "")
			require.False(t, h.claimed.Checks["merge-window"].MergeWindow, "a processor given no merge window App marked the window's run")
			changed, err := h.writer.RecordRuns(testwait.Context(t), []contracts.CIObservation{h.ciOK, h.window})
			require.NoError(t, err)
			require.False(t, changed, "Dispatch's read of the runs the record holds changed it")
			h.requireClaimStands(t, h.claimed, h.request, "Dispatch's read of the unmarked run")
			h.answer(t, h.request, h.ciOK, h.window)
			h.settled(t, 1)
		})
		t.Run("dropped", func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, windowApp)
			h.dropMarks(t)
			h.fake.Set(time.UnixMilli(h.claimed.Claim.ClaimedAt).Add(verifyClaimWindow + time.Minute))
			renewed := h.asked(t, h.request.Revision)
			retaken := h.record(t)
			require.NotNil(t, retaken.Claim)
			require.Greater(t, retaken.Generation, h.claimed.Generation)
			require.Equal(t, retaken.Generation, retaken.Claim.Generation)
			require.Equal(t, retaken.Hash(), retaken.Claim.Hash)
			require.NotEqual(t, h.claimed.Hash(), retaken.Hash(), "the dropped mark left the snapshot")
			changed, err := h.writer.RecordRuns(testwait.Context(t), []contracts.CIObservation{h.ciOK, h.window})
			require.NoError(t, err)
			require.True(t, changed, "Dispatch's read naming the window run's App wrote nothing")
			h.requireClaimStands(t, retaken, renewed, "Dispatch's read of the run that lost its mark")
			require.False(t, h.record(t).Checks["merge-window"].MergeWindow, "Dispatch's read restored the mark")
			require.Equal(t, windowApp, h.record(t).Checks["merge-window"].AppID)
			h.answer(t, renewed, h.ciOK, h.window)
			h.settled(t, 1)
		})
	})

	t.Run("TestAWindowRunFirstReadByDispatchRemainsOrdinary", func(t *testing.T) {
		t.Parallel()
		h := claimWindowHead(t, windowApp)
		newer := windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp)
		changed, err := h.writer.RecordRuns(testwait.Context(t), []contracts.CIObservation{h.ciOK, newer})
		require.NoError(t, err)
		require.True(t, changed, "Dispatch's read of an unseen window run wrote nothing")
		discovered := h.record(t)
		require.False(t, discovered.Checks["merge-window"].MergeWindow, "the run Dispatch read first is marked")
		require.Greater(t, discovered.Generation, h.claimed.Generation)
		require.NotEqual(t, h.claimed.Hash(), discovered.Hash())
		repeated := h.observe(t, newer)
		require.False(t, repeated.Checks["merge-window"].MergeWindow, "the same run's webhook marked it")
		require.Equal(t, discovered.Generation, repeated.Generation, "the same run's webhook re-armed the record")
		require.Equal(t, discovered.Hash(), repeated.Hash())
		h.answer(t, h.request, h.ciOK, newer)
		renewed := h.asked(t, h.request.Revision)
		require.Empty(t, h.settlements(t), "the old answer published")
		h.answer(t, renewed, h.ciOK, newer)
		settled := h.settled(t, 1)
		require.Equal(t, []cistore.CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 3, Conclusion: "success"}}, runs(settled[0]))
	})

	t.Run("TestAnUnverifiedSettlementNeedsAVerifyRequestBeforeResettling", func(t *testing.T) {
		t.Parallel()
		w := newWindowRig(t)
		ciOK := windowCheck("ci-ok", 1, "success", "2026-11-22T00:05:00Z", "")
		w.start(t, "verify-off", windowApp, false)
		w.observe(t, ciOK)
		w.settled(t, 1)
		first := w.record(t)
		require.True(t, first.SettledEmitted)
		require.Empty(t, first.SettledHash, "a settlement published with verify off set a verified snapshot")
		w.noRequest(t, "after a settlement published with verify off")
		w.running.Kill(t)

		w.start(t, "verify-on", windowApp, true)
		window := windowRun(2, "success", "2026-11-22T00:08:00Z", windowApp)
		rearmed := w.observe(t, window)
		require.True(t, rearmed.Checks["merge-window"].MergeWindow)
		require.Equal(t, first.Hash(), rearmed.Hash())
		require.False(t, rearmed.SettledEmitted)
		request := w.asked(t, 0)
		claimed := w.record(t)
		require.NotNil(t, claimed.Claim)
		require.True(t, claimed.Claim.Verify, "the verifying processor settles again with no verify request")
		require.Len(t, w.settlements(t), 1)
		w.fake.Advance(verifyTimeout)
		w.fake.Advance(processor.SummaryTick)
		w.answer(t, request, ciOK, window)
		settled := w.settled(t, 2)
		state := w.record(t)
		require.Equal(t, first.Hash(), state.SettledHash)
		require.Equal(t, uint64(2), state.EmittedCount)
		require.Equal(t, []cistore.CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 2, Conclusion: "success"}}, runs(settled[1]))
	})

	t.Run("TestAVerifiedSnapshotSurvivesRepeatedNoRequestResettlements", func(t *testing.T) {
		t.Parallel()
		h := claimWindowHead(t, windowApp)
		h.answer(t, h.request, h.ciOK, h.window)
		h.settled(t, 1)
		previous := h.record(t)
		require.Equal(t, previous.Hash(), previous.SettledHash)
		verified := previous.SettledHash
		for i, conclusion := range []string{"success", "failure", "success"} {
			run := windowRun(uint64(i+3), conclusion, fmt.Sprintf("2026-11-22T00:%02d:00Z", i+8), windowApp)
			rearmed := h.observe(t, run)
			require.False(t, rearmed.SettledEmitted, "window run %d did not re-arm the head", run.CheckRunID)
			require.Equal(t, verified, rearmed.SettledHash, "window run %d lost the verified snapshot", run.CheckRunID)
			require.Equal(t, verified, rearmed.Hash())
			summaries := h.settled(t, i+2)
			settled := h.record(t)
			require.Equal(t, verified, settled.SettledHash)
			require.Greater(t, settled.Generation, previous.Generation)
			require.Equal(t, uint64(i+2), settled.EmittedCount)
			h.noRequest(t, fmt.Sprintf("after window run %d", run.CheckRunID))
			require.Equal(t, []cistore.CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: run.CheckRunID, Conclusion: conclusion}}, runs(summaries[i+1]))
			previous = settled
		}
	})

	t.Run("TestNoRequestResettlementRefusesUnreadyRecords", func(t *testing.T) {
		t.Parallel()
		t.Run("overflowed", func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, windowApp)
			h.answer(t, h.request, h.ciOK, h.window)
			h.settled(t, 1)
			h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
			many := make([]contracts.CIObservation, 0, 200)
			for i := range 200 {
				many = append(many, windowCheck(fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), uint64(1000+i), "success", "2026-11-22T00:09:00Z", ""))
			}
			_, err := h.writer.RecordRuns(testwait.Context(t), many)
			require.True(t, errors.Is(err, bus.ErrTooLarge), "the over-bound read = %v, want bus.ErrTooLarge", err)
			require.True(t, h.record(t).Overflowed)
			line := h.heldLine(t)
			require.Equal(t, true, line["overflowed"])
			require.Len(t, h.settlements(t), 1, "the processor settled an overflowed record again")
		})
		t.Run("in-progress-window-run", func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, windowApp)
			h.answer(t, h.request, h.ciOK, h.window)
			h.settled(t, 1)
			h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
			running := windowRun(4, "", "2026-11-22T00:09:00Z", windowApp)
			h.observe(t, running)
			h.heldLine(t)
			require.Len(t, h.settlements(t), 1, "the processor settled a head whose merge-window run is in progress")
			h.observe(t, windowRun(4, "success", "2026-11-22T00:10:00Z", windowApp))
			settled := h.settled(t, 2)
			require.Equal(t, []cistore.CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 4, Conclusion: "success"}}, runs(settled[1]),
				"the settlement after the run in progress names another run")
		})
	})

	t.Run("a marked run that replaces an ordinary run re-arms the record and clears its settled hash", func(t *testing.T) {
		t.Parallel()
		h := claimWindowHead(t, windowApp)
		ordinary := windowRun(3, "success", "2026-11-22T00:07:00Z", windowApp)
		changed, err := h.writer.RecordRuns(testwait.Context(t), []contracts.CIObservation{h.ciOK, ordinary})
		require.NoError(t, err)
		require.True(t, changed)
		renewed := h.asked(t, h.request.Revision)
		h.answer(t, renewed, h.ciOK, ordinary)
		h.settled(t, 1)
		settled := h.record(t)
		require.False(t, settled.Checks["merge-window"].MergeWindow, "the run Dispatch read first is marked")
		require.Equal(t, settled.Hash(), settled.SettledHash)
		marked := windowRun(4, "success", "2026-11-22T00:09:00Z", windowApp)
		rearmed := h.observe(t, marked)
		require.True(t, rearmed.Checks["merge-window"].MergeWindow, "the App's new run is not marked")
		require.False(t, rearmed.SettledEmitted, "the marked run did not re-arm the record")
		require.Greater(t, rearmed.Generation, settled.Generation)
		require.Empty(t, rearmed.SettledHash, "the marked run that replaced an ordinary run kept the settled hash")
		require.NotEqual(t, settled.Hash(), rearmed.Hash())
		again := h.asked(t, renewed.Revision)
		h.answer(t, again, h.ciOK, marked)
		summaries := h.settled(t, 2)
		require.Equal(t, []cistore.CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 4, Conclusion: "success"}}, runs(summaries[1]))
	})

	t.Run("another App's run of that name is not marked", func(t *testing.T) {
		t.Parallel()
		w := newWindowRig(t)
		w.start(t, "window-processor", windowApp, true)
		state := w.observe(t, windowRun(2, "success", "2026-11-22T00:06:00Z", foreignApp))
		require.False(t, state.Checks["merge-window"].MergeWindow, "App %s's merge-window run is marked", foreignApp)
		state = w.observe(t, windowRun(3, "success", "2026-11-22T00:07:00Z", windowApp))
		require.True(t, state.Checks["merge-window"].MergeWindow, "control: the window App's run is not marked")
	})

	t.Run("the setting unset: no run is marked", func(t *testing.T) {
		t.Parallel()
		w := newWindowRig(t)
		w.start(t, "window-processor", "", true)
		state := w.observe(t, windowRun(2, "success", "2026-11-22T00:06:00Z", windowApp))
		require.False(t, state.Checks["merge-window"].MergeWindow, "a processor given no merge window App marked a run")
	})
}
