//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAClosedMergerHoldsTheWorkItMergesUntilItsLaunchEnds launches a merger on the settlement pull
// request at TaskWorkflowHead: a generated merger of passing, reviewed work, or a merger that the
// import converted from the older workflow. A release closes the merger's task first and ends its
// launch after, so for a while the task is closed and the merger's worker still runs. In that
// window the verification's required check "CI / Startup" fails at that head. The failure starts
// no separate fix of the work the merger merges, because the merger's worker can still write to
// the pull request's branch. The hold ends when Dispatch retires the launch, by either of the
// daemon's two writes: it retires the launch, or it opens the task with the launch's end proof.
// A recorded end of the launch alone keeps the hold, so the merger's own failing report could still
// return the work; the daemon then opens the task. Then the held failure starts its fix. The
// control retires the launch before the check fails: nothing holds the work, and the failure
// starts the fix at once.
func TestAClosedMergerHoldsTheWorkItMergesUntilItsLaunchEnds(t *testing.T) {
	t.Parallel()
	const before = "ended before the failure"
	for _, kind := range []struct {
		name    string
		fixture func(*testing.T) boundMergerFixture
	}{
		{name: "generated", fixture: newBoundMergerFixture},
		{name: "converted", fixture: newConvertedMergerFixture},
	} {
		for _, end := range []string{"retired", "end recorded", "task opened", before} {
			t.Run(kind.name+" merger, launch "+end, func(t *testing.T) {
				t.Parallel()
				m := kind.fixture(t)
				task := "/tasks/" + url.PathEscape(apitest.TaskAttemptIn(t, m.Workflow(t), m.merger).TaskKey)
				closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the merger's task while its launch is live",
					m.Call(t, http.MethodPost, task+"/release/close", m.Daemon, report.TaskCloseInput{TeamRun: m.Team, Attempt: m.merger}), http.StatusOK))
				if closed.ClosedAt == nil || !slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: m.merger, Number: 1}}) {
					t.Fatalf("the close did not name the merger's live launch 1: %+v", closed)
				}
				endLaunch := func(end string) {
					t.Helper()
					switch end {
					case "retired":
						apitest.WantStatus(t, "the daemon retires the merger's launch 1", m.Call(t, http.MethodDelete,
							"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
					case "end recorded":
						apitest.WantStatus(t, "the daemon records the end of the merger's launch 1", m.Call(t, http.MethodPut,
							"/runs/"+m.merger+"/launches/1/execution", m.Daemon, report.LaunchExecution{
								TeamRun: m.Team, BindingID: m.binding, EndedAt: new(time.Now()),
							}), http.StatusOK)
						m.requireHeldFailure(t)
						fallthrough
					case "task opened":
						apitest.WantStatus(t, "the daemon opens the merger's task with the end proof of launch 1", m.Call(t, http.MethodPost,
							task+"/release/open", m.Daemon, report.TaskOpenInput{TeamRun: m.Team, ReleaseID: closed.ReleaseID,
								Ended: []report.LaunchEnd{{Attempt: m.merger, Number: 1, BindingID: m.binding}}}), http.StatusOK)
					}
				}
				if end == before {
					endLaunch("retired")
				}
				m.publish("no", "fail", "failure")
				if end != before {
					m.requireHeldFailure(t)
					endLaunch(end)
				}
				m.requireStartedFix(t)
			})
		}
	}
}

func newConvertedMergerFixture(t *testing.T) boundMergerFixture {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	apitest.SeedExec(t, f.Database, "record the fixture pull's applicability and attribution", `
		update pull_request_heads set attribution_complete = true, head_ref = 'checked'
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	verification := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("startup", apitest.CiCheckOrdinary+` ci_check="CI / Startup" branches="checked"`, "Check the startup banner."))
	m := boundMergerFixture{TaskSettlementFixture: f, work: uuid.NewString(), merger: uuid.NewString(), binding: uuid.NewString(),
		mergerWorker: f.Worker(t, "session-closed-converted-merger")}
	importConvertedSettlement(t, f, m.work, m.merger, m.binding, f.Worker(t, "session-closed-converted-implementer"), m.mergerWorker)
	m.publishHead = startupPublisher(t, f, verification.ID)
	m.publish = func(state, reason, conclusion string) {
		m.publishHead(apitest.TaskWorkflowHead, state, reason, conclusion)
	}
	return m
}

func (m boundMergerFixture) requireStartedFix(t *testing.T) {
	t.Helper()
	w := m.Workflow(t)
	fix := apitest.TaskSlotIn(t, w, "work").Attempt
	if returned := apitest.TaskAttemptIn(t, w, fix); fix == m.work || returned.Previous != m.work || returned.FixCheck != "startup" ||
		len(w.CIFailures) != 1 || w.CIFailures[0].Source != m.work || w.CIFailures[0].Fix != fix || w.CIFailures[0].Check != "startup" ||
		w.CIFailures[0].Head != apitest.TaskWorkflowHead {
		t.Fatalf("the failed check returned the merged work as %+v with CI failures %+v; want one fix of startup at %s from %s",
			returned, w.CIFailures, apitest.TaskWorkflowHead, m.work)
	}
}
