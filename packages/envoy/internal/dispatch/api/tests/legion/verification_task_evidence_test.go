//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type taskVerification struct {
	Pass     bool                      `json:"pass"`
	LegionPR bool                      `json:"legion_pr"`
	Counted  []taskVerificationRecord  `json:"counted"`
	Missing  []taskVerificationMissing `json:"missing"`
}

type taskVerificationRecord struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Commit string `json:"commit"`
	Source string `json:"source"`
	Detail string `json:"detail"`
}

type taskVerificationMissing struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// taskVerificationRig is the merge gate's task settlement fixture for acme/widgets#70, whose stored
// head names no Legion branch and which no step record names: only its task attempts' launches
// name it. Its plan joins the work in join, which merges, and review attests join; accept, an
// acceptance task after review, is in the plan where acceptance is set. The design gate is open
// and DISPATCH_VERIFICATION is on, so the merge gate and the decision read the same evidence.
type taskVerificationRig struct {
	testserver.TaskSettlementFixture
	gate *api.GateReader
}

func newTaskVerificationRig(t *testing.T, acceptance bool) taskVerificationRig {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	text := ":::plan_task{#join}\nJoin the work.\n:::\n\n:::plan_task{#review}\nReview the work.\n:::\n"
	review := apitest.ReviewOfJoin("review")
	review["merges"] = false
	tasks := []map[string]any{apitest.JoinedTask(), review}
	if acceptance {
		text += "\n:::plan_task{#accept}\nAccept the work.\n:::\n"
		tasks = append(tasks, map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review"}})
	}
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", text)
	apitest.WantStatus(t, "select the owner plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "tasks": tasks,
	}), http.StatusOK)
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Database.Pool.Exec(t.Context(), `insert into design_gate_publications(issue, published_at, open, open_present)
		values ($1, now(), true, true)`, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	api.ServerDepsForTest(f.Served).Verification = true
	return taskVerificationRig{TaskSettlementFixture: f, gate: api.NewGateReader(*api.ServerDepsForTest(f.Served), nil)}
}

// both reads the merge gate and the decision of #70 at the fixture's head, one after the other.
func (r taskVerificationRig) both(t *testing.T) (mergebot.IssueResults, taskVerification) {
	t.Helper()
	gated, err := r.gate.ResultsAt(t.Context(), r.Issue.Key, apitest.TaskWorkflowHead, apitest.SettlementRepo, "", apitest.SettlementPull)
	if err != nil {
		t.Fatalf("the merge gate at %s: %v", apitest.TaskWorkflowHead, err)
	}
	response := apitest.DispatchRequest(t, r.Handler, http.MethodGet, "/api/v2/verification?"+url.Values{
		"repo": {apitest.SettlementRepo}, "number": {strconv.Itoa(apitest.SettlementPull)}}.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET the verification of #%d = HTTP %d %s; want 200", apitest.SettlementPull, response.Code, response.Body.String())
	}
	var decided taskVerification
	if err := json.Unmarshal(response.Body.Bytes(), &decided); err != nil {
		t.Fatalf("decode the decision %s: %v", response.Body.String(), err)
	}
	return gated, decided
}

func gatePasses(results mergebot.IssueResults) bool {
	return results.Read && results.AcceptancePassed && len(results.Failing) == 0
}

// TestTheVerificationDecisionReadsTheTaskEvidenceTheGateReads decides #70 under a task plan with
// no acceptance task, at one head beside the merge gate. Before review reports, both fail on
// review's missing check (task_check:review). Once review passes, the gate passes and the decision
// counts review's report as join's attestation, with its session, attempt and report, and fails
// on the acceptance alone: the decision needs an acceptance task's report at the head, where the
// gate reads a plan with no acceptance task as accepted. #70 is a Legion pull request though no
// Legion branch and no step record names it, so the assignee's acceptance of #70 counts for nothing.
func TestTheVerificationDecisionReadsTheTaskEvidenceTheGateReads(t *testing.T) {
	r := newTaskVerificationRig(t, false)
	join := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "join"))
	r.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	review := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "review"))
	reviewer := r.Worker(t, "session-gate-reviewer")
	binding := r.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)

	gated, decided := r.both(t)
	missingReview := slices.ContainsFunc(decided.Missing, func(m taskVerificationMissing) bool {
		return m.Kind == "attestation" && strings.HasPrefix(m.Detail, "task_check:review")
	})
	if !slices.Contains(gated.Failing, "task_check:review") || decided.Pass || !decided.LegionPR || !missingReview {
		t.Fatalf("before review reports: the gate answers %+v and the decision %+v; want both failing on task_check:review, the decision for a Legion pull request", gated, decided)
	}

	reviewed := r.ReportReview(t, review, binding, reviewer, "pass")
	gated, decided = r.both(t)
	wantMissing := []taskVerificationMissing{{Kind: "acceptance",
		Detail: "no report of an acceptance task accepts #" + strconv.Itoa(apitest.SettlementPull) + " at " + apitest.TaskWorkflowHead[:10]}}
	attested := slices.ContainsFunc(decided.Counted, func(record taskVerificationRecord) bool {
		return record.Kind == "attestation" && record.ID == reviewed.ID && record.Commit == apitest.TaskWorkflowHead &&
			record.Source == "session session-gate-reviewer (attempt "+review+", report "+reviewed.ID+")" &&
			record.Detail == "task review (reviewer) attests join: pass"
	})
	if !gatePasses(gated) || decided.Pass || !decided.LegionPR || !slices.Equal(decided.Missing, wantMissing) || !attested {
		t.Fatalf("after review passes: the gate answers %+v and the decision %+v; want the gate passing, and the decision counting review's report %s and missing %+v",
			gated, decided, reviewed.ID, wantMissing)
	}

	if _, err := r.Database.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.Issue.Key); err != nil {
		t.Fatal(err)
	}
	id := workflowstore.AcceptanceStepID(r.Issue.Key, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "the assignee accepts #70", apitest.DispatchRequest(t, r.Handler, http.MethodPut, "/api/v2/issues/"+r.Issue.Key+"/steps/"+id, map[string]any{
		"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1, "result": "passed",
		"ended_at": apitest.At(15), "repo": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "end_commit": apitest.TaskWorkflowHead,
	}, "alice"), http.StatusOK)
	if _, decided = r.both(t); decided.Pass || !decided.LegionPR || !slices.Equal(decided.Missing, wantMissing) {
		t.Fatalf("with the assignee's acceptance of #70: %+v; want a Legion pull request still missing %+v", decided, wantMissing)
	}
}

// TestTheVerificationDecisionCountsTheAcceptanceTasksReport decides #70 under a task plan whose
// accept task accepts the reviewed work. Once accept's report at the head stands, the merge gate
// and the decision both pass at that head, and the decision counts accept's report as the
// acceptance with the architect's session.
func TestTheVerificationDecisionCountsTheAcceptanceTasksReport(t *testing.T) {
	r := newTaskVerificationRig(t, true)
	join := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "join"))
	r.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	review := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "review"))
	reviewer := r.Worker(t, "session-gate-reviewer")
	r.ReportReview(t, review, r.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
	if _, decided := r.both(t); decided.Pass || !slices.ContainsFunc(decided.Missing, func(m taskVerificationMissing) bool { return m.Kind == "acceptance" }) {
		t.Fatalf("before accept reports: the decision %+v; want the acceptance missing", decided)
	}

	owner := r.Worker(t, "session-task-architect")
	apitest.WantStatus(t, "the daemon names the architect", r.Call(t, http.MethodPut, "/role-holder-session-set", r.Daemon,
		map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	accept := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "accept"))
	accepted := r.ReportFor(t, accept, r.ConfirmAt(t, accept, owner, apitest.TaskWorkflowHead), owner,
		report.Facts{Summary: "Accepted the work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	gated, decided := r.both(t)
	counted := slices.ContainsFunc(decided.Counted, func(record taskVerificationRecord) bool {
		return record.Kind == "acceptance" && record.ID == accepted.ID && record.Commit == apitest.TaskWorkflowHead &&
			record.Source == "session "+owner.Token+" (attempt "+accept+", report "+accepted.ID+")"
	})
	if !gatePasses(gated) || !decided.Pass || !decided.LegionPR || len(decided.Missing) != 0 || !counted {
		t.Fatalf("after accept passes: the gate answers %+v and the decision %+v; want both passing, with accept's report %s counted as the acceptance",
			gated, decided, accepted.ID)
	}
}
