//go:build testhooks

package legion_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type recordedWaits struct {
	clock.Clock
	of []time.Duration
}

func (w *recordedWaits) Sleep(_ context.Context, d time.Duration) error {
	w.of = append(w.of, d)
	return nil
}

// TestTheSendOfRunRecordsSendsWhatARunStillLacks stores runs of tasks past the routes, as a build before
// these events did. The first send gives its event to each run that began, and to each older record whose
// run ended before an agent took it up. A later one sends only what changed since, and a run that lost its
// end and its result names both with their empty values. After each issue the send waits for as long as its
// events need at ten a second.
func TestTheSendOfRunRecordsSendsWhatARunStillLacks(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	waits := &recordedWaits{Clock: clock.Real()}
	deps.Clock = waits
	apitest.CreateAdviceProject(t, handler, "SEND")
	open := testserver.CreateAdviceIssue(t, handler, "SEND", "An open issue", nil).Key
	closed := testserver.CreateAdviceIssue(t, handler, "SEND", "A closed issue", nil).Key
	began, ended := apitest.StepStart, apitest.StepEnd

	imported, letGo := uuid.NewString(), uuid.NewString()
	for _, run := range []string{imported, letGo} {
		apitest.PutStepOK(t, handler, open, run, apitest.ImplementerStart(apitest.DaemonSessionOf("SEND")))
	}
	nodes := len(apitest.StepEventsOf(t, database, open))
	apitest.SeedTaskRun(t, database, apitest.TaskRun{ID: imported, Issue: open, TaskKey: "default/build", Role: "implementer", Type: "implementation",
		Started: began, Starts: []apitest.TaskRunStart{{Session: "builder", Ended: &ended}},
		Report: &apitest.TaskRunReport{Launch: 1, Decision: report.TaskPass, Accepted: ended}})
	apitest.SeedTaskRun(t, database, apitest.TaskRun{ID: letGo, Issue: open, TaskKey: "default/again", Role: "implementer", Type: "implementation",
		Started: began, Starts: []apitest.TaskRunStart{{Ended: &ended, Retired: true}}})
	stopped := apitest.SeedTaskRun(t, database, apitest.TaskRun{Issue: open, TaskKey: "default/check", Role: "tester", Type: "testing",
		Started: began, Starts: []apitest.TaskRunStart{{Session: "tester", Ended: &ended, Retired: true}}})
	apitest.SeedTaskRun(t, database, apitest.TaskRun{Issue: open, TaskKey: "default/waits", Role: "reviewer", Type: "review",
		Started: began, Starts: []apitest.TaskRunStart{{}}})
	finished := apitest.SeedTaskRun(t, database, apitest.TaskRun{Issue: closed, TaskKey: "default/build", Role: "implementer", Type: "implementation",
		Started: began, Starts: []apitest.TaskRunStart{{Session: "another-builder", Ended: &ended}},
		Report: &apitest.TaskRunReport{Launch: 1, Decision: report.TaskPass, Accepted: ended}})
	apitest.CloseIssue(t, handler, closed)

	send := func(t *testing.T, issue string, before int, runs ...string) []model.StepRecordedEventPayload {
		t.Helper()
		if err := usecases.SendRunRecords(t.Context(), deps); err != nil {
			t.Fatal(err)
		}
		if total := apitest.RequireRunRecords(t, database, handler, issue); total != before+len(runs) {
			t.Fatalf("%s has %d step.recorded events, want %d", issue, total, before+len(runs))
		}
		var sent []model.StepRecordedEventPayload
		for _, event := range apitest.StepEventsOf(t, database, issue)[before:] {
			if !slices.Contains(runs, event.Record.ID) {
				t.Errorf("%s got an event of the run %s, want one each of %v", issue, event.Record.ID, runs)
			}
			sent = append(sent, event.Record)
		}
		return sent
	}
	for _, record := range send(t, open, nodes, imported, letGo, stopped) {
		if record.EndedAt == nil || record.AgentProject == nil || *record.AgentProject != "SEND" {
			t.Errorf("the record of %s names the end %v and the project %v, want an end and SEND", record.ID, record.EndedAt, record.AgentProject)
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(waits.of)), []time.Duration{100 * time.Millisecond, 300 * time.Millisecond}) {
		t.Errorf("after an issue with three events and one with one the send waits %v, want 300 ms and 100 ms", waits.of)
	}
	waits.of = nil
	send(t, closed, 0, finished)
	send(t, open, nodes+3)
	if slices.ContainsFunc(waits.of, func(wait time.Duration) bool { return wait != 0 }) {
		t.Errorf("a send that finds nothing waits %v", waits.of)
	}

	apitest.SeedExec(t, database, "start the stopped run again", `
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ($1, $2::uuid, 2, $2, 'task', 0, 2, 'tester', gen_random_uuid())`, open, stopped)
	again := send(t, open, nodes+3, stopped)[0]
	if again.EndedAt != nil || again.Result != "" || !slices.Contains(again.Changed, "ended_at") || !slices.Contains(again.Changed, "result") {
		t.Errorf("the run that started again has the end %v and the result %q, and its event names %v; want neither, and both named",
			again.EndedAt, again.Result, again.Changed)
	}
	apitest.SeedExec(t, database, "end it an hour later", `
		update workflow_run_launches set ended_at = $2 where run_id = $1::uuid and launch = 2`, stopped, ended.Add(time.Hour))
	if last := send(t, open, nodes+4, stopped)[0]; last.EndedAt == nil || !last.EndedAt.Equal(ended.Add(time.Hour)) {
		t.Errorf("the record of the second end names %v, want %v", last.EndedAt, ended.Add(time.Hour))
	}
}
