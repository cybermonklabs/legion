//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// carriedEverywhere answers the decision's GitHub reads: each accepted commit carries to the head,
// and each joined head keeps its inputs. With it a test holds the reads still while the workflow
// changes between the decision and its write.
type carriedEverywhere struct{}

func (carriedEverywhere) Carries(context.Context, string, string) (bool, error) { return true, nil }

func (carriedEverywhere) JoinedContains(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func (carriedEverywhere) JoinedTree(context.Context, string, string, []workflowstore.JoinedContentScope) (string, error) {
	return "", nil
}

// TestTaskCarryRefusesADecidingReportThatChangedAfterTheDecision decides a joined delivery whose
// review passed at the pull request's head, so the review's receipt decides the merge but is not
// carried. Between the decision and its write, the review's pass changes at the same head: a
// cancellation retires its launch. The write under the issue lock must refuse with
// RUN_REPORT_CONFLICT and record no carried head. A fresh decision after the change is accepted
// again, and its write records the carry. A task receipt is never returned
// (workflowstore.SetRunReportDisposition) and a launch holds one current receipt, so the task
// path has no correction that gives the review a new receipt at the same head.
//
// Red control: lockMergeEvidence skips MergeEvidenceStands (rc11-carry-skips-locked-recheck.patch).
// The carried receipt is the joined task's, which still stands, so the refusal then records a
// carried head and the row fails.
func TestTaskCarryRefusesADecidingReportThatChangedAfterTheDecision(t *testing.T) {
	for _, change := range []string{"same_head_cancellation"} {
		t.Run(change, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
			h := mergewindowtest.NewHarness(t, f.Database)
			const repo, head = mergewindowtest.Repo, apitest.TaskWorkflowHead
			f.ServeTaskPullIdentity(repo, apitest.SettlementPull)
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			h.Open(apitest.SettlementPull, f.Issue.Key, apitest.LifecycleNextHead, "joined", "main")
			apitest.VerifyFixturePullRepository(t, f.Database, repo, apitest.SettlementPull)
			base := h.Origin.SHA("main")
			joined := f.Take(t, "join", f.Team)
			joiner := f.Worker(t, "session-joiner")
			joinReceipt := f.ReportFor(t, joined, f.ConfirmAuthor(t, joined, f.Team, joiner), joiner, report.Facts{
				Summary: "Joined work", Commit: apitest.LifecycleNextHead,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: apitest.SettlementPull},
			})
			h.Push(apitest.SettlementPull, head)
			apitest.VerifyFixturePullRepository(t, f.Database, repo, apitest.SettlementPull)
			review := f.Take(t, "review", f.Team)
			reviewer := f.Worker(t, "session-reviewer")
			binding := uuid.NewString()
			apitest.WantStatus(t, "confirm the review at the carried head", f.Call(t, http.MethodPut,
				"/runs/"+review+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
					TeamRun: f.Team, Session: reviewer.Token, AgentKey: reviewer.Token, BindingID: binding,
					Repository: repo, Revision: head, ReadinessRevision: f.LaunchRevision(t, review),
				}), http.StatusOK)
			passed := f.ReportReview(t, review, binding, reviewer, "pass")
			apitest.WantStatus(t, "apply the review's pass", f.Call(t, http.MethodPut,
				"/runs/"+review+"/report-applications/"+passed.ID, f.Daemon, nil), http.StatusOK)
			gate := delivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
			decide := func(when string, receipt string) delivery.TaskGateResultForTest {
				t.Helper()
				snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), f.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				w := snapshot.TaskWorkflow
				decided, err := w.MergeEvidence(t.Context(), carriedEverywhere{}, head, repo, base, apitest.SettlementPull)
				if err != nil || !decided.Accepted || len(decided.Missing) != 0 || !slices.Equal(decided.Carried, []string{joinReceipt.ID}) {
					t.Fatalf("%s: the decision at %s = %+v, %v; want it accepted, with no missing evidence, carrying %s alone",
						when, head, decided, err, joinReceipt.ID)
				}
				if decided.Basis.Producer.Receipt != joinReceipt.ID || !slices.ContainsFunc(decided.Basis.Reports, func(r workflowstore.DecidingReport) bool {
					return r.Attempt == review && r.Receipt == receipt && r.Commit == head && r.Pass
				}) {
					t.Fatalf("%s: the decision's basis %+v does not name the review's pass %s at %s", when, decided.Basis, receipt, head)
				}
				return delivery.TaskGateResultOfForTest(w, decided)
			}
			carriedHeads := func() int64 {
				t.Helper()
				return apitest.CountRows(t, f.Database, `select count(*) from workflow_task_carried_heads where issue_key = $1`, f.Issue.Key)
			}
			evidence := decide("before the change", passed.ID)
			apitest.WantStatus(t, "cancel the review's launch", f.Call(t, http.MethodDelete,
				"/runs/"+review+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
			err := delivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), f.Issue.Key, repo, apitest.SettlementPull, base, head, evidence, true)
			var refusal *apicode.Refused
			if !errors.Is(err, core.ErrReportStaleForTest) || !errors.As(err, &refusal) || refusal.Code.Name() != "RUN_REPORT_CONFLICT" {
				t.Fatalf("the carry after the %s: err=%v, want 409 RUN_REPORT_CONFLICT", change, err)
			}
			if got := carriedHeads(); got != 0 {
				t.Fatalf("the refused carry after the %s left %d carried heads, want none", change, got)
			}
			fresh := decide("after the change", passed.ID)
			if err := delivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), f.Issue.Key, repo, apitest.SettlementPull, base, head, fresh, true); err != nil {
				t.Fatalf("the carry of a fresh decision after the %s: %v", change, err)
			}
			if got := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_carried_heads
				where issue_key = $1 and receipt_id = $2::uuid and head_sha = $3`, f.Issue.Key, joinReceipt.ID, head); got != 1 || carriedHeads() != 1 {
				t.Fatalf("the fresh carry after the %s recorded %d heads for %s at %s (%d in all), want that one", change, got, joinReceipt.ID, head, carriedHeads())
			}
		})
	}
}

// TestTheGateFailsOnMissingEvidenceItCannotTrust gives the gate's mapping a decision whose list
// holds an item of a kind that is not declared and a joined_input item without its task and
// input. Neither may reach IssueResults or Failing as it is. Each becomes an invalid_evidence
// item, and the gate fails although the decision says accepted.
//
// Red control: checkedEvidence returns each item as it is (rc12-no-evidence-validation.patch).
// The two items then reach the list unchanged, with the Failing words unsigned_review and
// joined_input:a.
func TestTheGateFailsOnMissingEvidenceItCannotTrust(t *testing.T) {
	const head = apitest.TaskWorkflowHead
	producer := &workflowstore.TaskAttempt{ID: uuid.NewString(), Task: "join", TaskKey: "join-key", Report: &report.Receipt{ID: uuid.NewString()}}
	got := delivery.TaskGateResultOfForTest(&workflowstore.TaskWorkflow{}, workflowstore.MergeEvidence{Head: head, Producer: producer, Accepted: true,
		Missing: []workflowstore.MissingEvidence{
			{Kind: "unsigned_review", Task: "join-key"},
			{Kind: workflowstore.MissingJoinedInput, Slug: "a", Expected: apitest.LifecycleNextHead},
		}})
	want := []workflowstore.MissingEvidence{
		{Kind: workflowstore.MissingInvalidEvidence, Task: "join-key", Invalid: `the kind "unsigned_review" is not declared`},
		{Kind: workflowstore.MissingInvalidEvidence, Slug: "a", Expected: apitest.LifecycleNextHead, Invalid: "joined_input lacks Task, Input"},
	}
	if !slices.Equal(delivery.TaskGateResultMissingForTest(&got), want) {
		t.Fatalf("the gate's typed list is %+v; want %+v", delivery.TaskGateResultMissingForTest(&got), want)
	}
	if !slices.Equal(delivery.TaskGateResultFailingForTest(&got), []string{workflowstore.MissingInvalidEvidence, workflowstore.MissingInvalidEvidence}) {
		t.Fatalf("the gate's failing words are %v; want invalid_evidence twice", delivery.TaskGateResultFailingForTest(&got))
	}
	results := mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: delivery.TaskGateResultAcceptedForTest(&got),
		Failing: delivery.TaskGateResultFailingForTest(&got), MissingEvidence: delivery.TaskGateResultMissingForTest(&got), EvidenceHead: delivery.TaskGateResultEvidenceHeadForTest(&got)}
	if r := botReadiness("GATE-1", head, apitest.SettlementPull, results); r.Ready || r.Reason != mergebot.LeftOutIssueResultsNotPassed {
		t.Fatalf("the bot reads the untrusted evidence as %+v; want %s", r, mergebot.LeftOutIssueResultsNotPassed)
	}
}

func TestTheMergersWaitAtAMergeOfMainIsNoWaitWhileATaskStepFails(t *testing.T) {
	t.Parallel()
	const producer, head = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	check := func(id, ci, reason string) displaymodel.CheckBlock {
		return displaymodel.CheckBlock{BlockID: id, When: docs.CheckWhenBeforeMerge, CICheck: ci,
			PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: reason}}
	}
	manual := check("m1", "", model.PassStandsReasonNoResult)
	shared := check(workflowstore.MissingJoinedMergeContent, "", model.PassStandsReasonNoResult)
	for _, row := range []struct {
		name        string
		taskFailing []string
		checks      []displaymodel.CheckBlock
		failing     []string
		want        bool
	}{
		{name: "only a manual check with no result fails", checks: []displaymodel.CheckBlock{manual}, failing: []string{"m1"}, want: true},
		{name: "a task step fails beside it", taskFailing: []string{workflowstore.MissingDeliveryHead},
			checks: []displaymodel.CheckBlock{manual}, failing: []string{"m1", workflowstore.MissingDeliveryHead}},
		{name: "a task step fails under the name of a manual check with no result", taskFailing: []string{workflowstore.MissingJoinedMergeContent},
			checks: []displaymodel.CheckBlock{shared}, failing: []string{workflowstore.MissingJoinedMergeContent, workflowstore.MissingJoinedMergeContent}},
		{name: "a manual check failed", checks: []displaymodel.CheckBlock{check("m1", "", model.PassStandsReasonFail)}, failing: []string{"m1"}},
		{name: "a check that CI proves has no result", checks: []displaymodel.CheckBlock{check("c1", "ci", model.PassStandsReasonNoResult)}, failing: []string{"c1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var applicable []string
			for _, c := range row.checks {
				applicable = append(applicable, c.BlockID)
			}
			evidence := delivery.NewTaskGateResultForTest(delivery.TaskGateResultFieldsForTest{Accepted: true, Carried: []string{"r1"}, Failing: row.taskFailing,
				Basis: workflowstore.MergeEvidenceBasis{Producer: workflowstore.DecidingReport{Commit: producer}}})
			if got := delivery.AwaitsManualResultsForTest(*evidence, head, row.checks, applicable, row.failing); got != row.want {
				t.Fatalf("with task steps %v failing and the gate failing %v, the merger's wait answers %t; want %t", row.taskFailing, row.failing, got, row.want)
			}
		})
	}
}
