//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestAReturnAndItsRetryAreTakenTogetherAtBothAddressesOfTheTake(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	callers := newIssueCallers(rig.RouteTour, rig.Daemon)
	plain := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), rig.Revision(t, "work"))
	retry := apitest.WithFields(plain, map[string]any{"retry": map[string]any{
		"attempt": uuid.NewString(), "receipt": uuid.NewString(), "inputs": []any{}, "findings": []any{},
	}})
	send := func(body map[string]any) func(string) *http.Request {
		return callers.send(t, http.MethodPost, http.MethodPost, callers.daemon, body, "")
	}
	const take, returning = "/tasks/work/take", "/tasks/work/take?return=true"
	callers.requireSame(t,
		issueTarget{rig.Issue.Key, returning, returning, []addressedRequest{
			{"a return with no retry", http.StatusBadRequest, apicode.RunReportInput.Name(), send(plain)},
		}},
		issueTarget{rig.Issue.Key, take, take, []addressedRequest{
			{"a retry that asks for no return", http.StatusBadRequest, apicode.RunReportInput.Name(), send(retry)},
		}},
	)
	if attempts := rig.Snapshot(t).Attempts; len(attempts) != 0 {
		t.Fatalf("the refused takes left %d attempts, want none", len(attempts))
	}
}

func TestTheTakeRefusesABodyWithoutOneOfItsMembersAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	callers := newIssueCallers(rig.RouteTour, rig.Daemon)
	revision := rig.Revision(t, "work")
	const take, returning = "/tasks/work/take", "/tasks/work/take?return=true"
	refuses := func(target, name string, body map[string]any) issueTarget {
		return issueTarget{rig.Issue.Key, target, target, []addressedRequest{{name, http.StatusBadRequest, apicode.RunReportInput.Name(),
			callers.send(t, http.MethodPost, http.MethodPost, callers.daemon, body, "")}}}
	}
	for _, member := range []string{"team_run", "request_id", "readiness_revision"} {
		body := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), revision)
		delete(body, member)
		callers.requireSame(t, refuses(take, "a take without "+member, body))
	}
	for _, member := range []string{"attempt", "receipt"} {
		retry := map[string]any{"attempt": uuid.NewString(), "receipt": uuid.NewString(), "inputs": []any{}, "findings": []any{}}
		delete(retry, member)
		body := apitest.WithFields(apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), revision), map[string]any{"retry": retry})
		callers.requireSame(t, refuses(returning, "a return without its "+member, body))
	}
	if attempts := rig.Snapshot(t).Attempts; len(attempts) != 0 {
		t.Fatalf("the refused takes left %d attempts, want none", len(attempts))
	}
}

func TestTheInternalTakeTellsAnOmittedArchitectFromAnEmptyOne(t *testing.T) {
	t.Parallel()
	source, taker, team, _ := testserver.ManualOutsideTask(t)
	api.ServerDepsForTest(source.Served).AllowOmittedArchitectSession = true
	callers := newIssueCallers(source.RouteTour, taker.Daemon)
	omitted := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")
	delete(omitted, "architect_session")
	send := func(body map[string]any) func(string) *http.Request {
		return callers.send(t, http.MethodPost, http.MethodPost, callers.daemon, body, "")
	}
	const take = "/tasks/work/take"
	callers.requireSame(t, issueTarget{source.Issue.Key, take, take, []addressedRequest{
		{"the outside team's daemon, with an empty architect", http.StatusForbidden, apicode.RunReportForbidden.Name(),
			send(apitest.WithFields(omitted, map[string]any{"architect_session": ""}))},
	}})
	if attempts := source.Snapshot(t).Attempts; len(attempts) != 0 {
		t.Fatalf("the refused takes left %d attempts, want none", len(attempts))
	}
	path := "/issues/" + source.Issue.Key + take
	callers.requireWrittenOnce(t, "the outside team's take with no architect", core.InternalPrefix+path, "/api/v2"+path, send(omitted))
	if attempts := source.Snapshot(t).Attempts; len(attempts) != 1 {
		t.Fatalf("one authorized take and its repeats left %d attempts, want one", len(attempts))
	}
}

func TestTheInternalTakeReturnsFailedWorkOnlyToADaemonThatSendsNoGroupedReturns(t *testing.T) {
	t.Parallel()
	const head, take = apitest.TaskWorkflowHead, "/tasks/work/take"
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-internal-take-implementer")
	f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, head), implementer,
		report.Facts{Summary: "Implemented the work", Commit: head, Body: "{}"})
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-internal-take-reviewer")
	f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, head), reviewer, "fail")

	callers := newIssueCallers(f.RouteTour, f.Daemon)
	ordinary := callers.send(t, http.MethodPost, http.MethodPost, callers.daemon,
		apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "work")), "")
	grouped := func(path string) *http.Request {
		request := ordinary(path)
		request.Header.Set(report.TaskReturnModeHeader, report.GroupedTaskReturnMode)
		return request
	}
	callers.requireSame(t, issueTarget{f.Issue.Key, take, take, []addressedRequest{
		{"an ordinary take of failed work by a daemon with grouped returns", http.StatusConflict, apicode.RunReportConflict.Name(), grouped},
	}})
	if held := apitest.TaskSlotIn(t, f.Workflow(t), "work").Attempt; held != work {
		t.Fatalf("the refused takes left the work with attempt %s, want %s", held, work)
	}

	path := "/issues/" + f.Issue.Key + take
	callers.requireWrittenOnce(t, "an ordinary take of failed work by an earlier daemon", core.InternalPrefix+path, "/api/v2"+path, ordinary)
	after := f.Workflow(t)
	returned := apitest.TaskSlotIn(t, after, "work").Attempt
	if returned == work || apitest.TaskAttemptIn(t, after, returned).Previous != work {
		t.Fatalf("the earlier daemon's take left the work with attempt %s, want one that follows %s", returned, work)
	}
}
