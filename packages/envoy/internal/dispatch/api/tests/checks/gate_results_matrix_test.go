//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestReadinessDirectResultsMatrix(t *testing.T) {
	t.Parallel()
	ready := mergebot.Readiness{Ready: true}
	notPassed := mergebot.Readiness{Reason: mergebot.LeftOutIssueResultsNotPassed}
	unread := mergebot.Readiness{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactIssueResults}
	k1, c1 := []string{"k1"}, []string{"c1"}

	t.Run("interim_absent", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, ciEachHeadVerification)
		r.github.Deliver(t, r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "unrelated-job", "success"))
		check := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "c1")
		requireMatrixCI(t, check, "absent", model.PassStandsNo, model.PassStandsReasonNoResult)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, notPassed, c1, nil)
	})
	t.Run("interim_not_proved", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateCheck)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, ready, k1, k1)
	})
	t.Run("interim_failed", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateCheck)
		response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 1}))
		if response.Code != http.StatusCreated {
			t.Fatalf("record the failed result: HTTP %d, %s", response.Code, response.Body.String())
		}
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, notPassed, k1, nil)
	})
	t.Run("interim_unread", func(t *testing.T) {
		t.Parallel()
		r := newMatrixLegacyGateRig(t, ciEachHeadVerification, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"message":"Forbidden"}`, http.StatusForbidden)
		})
		recordMatrixAssigneeAcceptance(t, r, 70, apitest.HeadCommit)
		check := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "c1")
		requireMatrixCI(t, check, "github_unreadable", model.PassStandsUnknown, model.PassStandsReasonReadFailed)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, []displaymodel.CheckBlock{check}, unread, c1, nil)
	})
	t.Run("interim_in_progress", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, ciEachHeadVerification)
		r.github.Deliver(t, r.repo, apitest.HeadCommit, apitest.PendingRun(81, "go-checks", "in_progress"))
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, notPassed, c1, nil)
		check := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "c1")
		requireMatrixCI(t, check, "not_completed", model.PassStandsNo, model.PassStandsReasonNoResult)
	})
	t.Run("interim_wrong_derived_head", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, ciEachHeadVerification)
		r.Head(t, 70, "legion/work", apitest.NewHeadCommit, nil)
		r.github.Deliver(t, r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
		r.github.Deliver(t, r.repo, apitest.NewHeadCommit, apitest.CompletedRun(82, "go-checks", "success"))
		check := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "c1")
		requireMatrixCI(t, check, "not_derived_at", model.PassStandsNo, model.PassStandsReasonNoResult)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, notPassed, c1, nil)
		classified, _ := api.GateResultsOfForTest([]displaymodel.CheckBlock{check}, c1, true, nil)
		classified.AcceptanceRequired, classified.AcceptancePassed = true, true
		requireMatrixReadiness(t, classified, botReadiness(r.issue, apitest.HeadCommit, 70, classified), notPassed, c1, nil)
	})
	t.Run("interim_no_head", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, ciEachHeadVerification)
		apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, r.repo, 70, apitest.HeadCommit, "open", "")
		tag, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `delete from issue_external_links where issue_key = $1 and url = $2`,
			r.issue, "https://github.com/acme/widgets/pull/70")
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("remove the issue's only head link: removed %d, error %v", tag.RowsAffected(), err)
		}
		check := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "c1")
		requireMatrixCI(t, check, "no_head", model.PassStandsNo, model.PassStandsReasonNoResult)
		results, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
		if err == nil || !strings.Contains(err.Error(), "acme/widgets#70") {
			t.Fatalf("gate with no stored head for the issue: results=%+v error=%v; want the missing head of acme/widgets#70", results, err)
		}
		classified, _ := api.GateResultsOfForTest([]displaymodel.CheckBlock{check}, c1, true, nil)
		classified.AcceptanceRequired, classified.AcceptancePassed = true, true
		requireMatrixReadiness(t, classified, botReadiness(r.issue, apitest.HeadCommit, 70, classified), notPassed, c1, nil)
	})
	t.Run("interim_ends_with_branch", func(t *testing.T) {
		t.Parallel()
		const wholeBranch = "legion/GATE-1"
		r := newMatrixGateRig(t, gateCheck)
		r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
		r.Head(t, 71, wholeBranch, apitest.NewHeadCommit, nil)
		acceptancePlan(t, r, []string{"implementer"}, 1)
		recordGateDaemonRun(t, r, 71, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, apitest.NewHeadCommit, time.Now())
		requireMatrixGate(t, r, apitest.NewHeadCommit, 71, nil, ready, k1, k1)

		apitest.UploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, "verification.md", gateCheck+"\n"+gateBranchCICheck)
		merged := time.Now()
		r.Head(t, 70, gateBranch, apitest.HeadCommit, &merged)
		var state, branch string
		err := api.ServerDepsForTest(r.served).Store.Pool.QueryRow(t.Context(), `select state, head_ref from pull_request_heads where repo = $1 and number = 70`, r.repo).Scan(&state, &branch)
		if err != nil || state != "merged" || branch != gateBranch {
			t.Fatalf("store the only pull request on the named branch as merged: state=%q branch=%q error=%v", state, branch, err)
		}
		requireMatrixGate(t, r, apitest.NewHeadCommit, 71, nil, notPassed, k1, nil)
	})
	t.Run("interim_no_route_mask", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateCheck)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, ready, k1, k1)
		requireMatrixNoResult(t, apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "k1"))
		response := apitest.DispatchRequest(t, r.handler, http.MethodGet, "/api/v2/issues/"+r.issue+"/checks?at="+apitest.HeadCommit, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read v2 checks: HTTP %d, %s", response.Code, response.Body.String())
		}
		items := apitest.DecodeBody[core.PageForTest[displaymodel.CheckBlock]](t, response).Items
		requireMatrixNoResult(t, apitest.CheckOf(t, apitest.IssueResults{Checks: items}, "k1"))
	})
	t.Run("branched_old_head", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateBranchCheck)
		r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
		r.Pass(t, "k1", apitest.HeadCommit)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, ready, nil, nil)
		r.Head(t, 70, gateBranch, apitest.NewHeadCommit, nil)
		recordMatrixAssigneeAcceptance(t, r, 70, apitest.NewHeadCommit)
		requireMatrixGate(t, r, apitest.NewHeadCommit, 70, nil, notPassed, k1, nil)
	})
	t.Run("retracted", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateBranchCheck)
		r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
		id := r.Pass(t, "k1", apitest.HeadCommit)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, ready, nil, nil)
		response := apitest.RetractAsPerson(t, r.handler, id, "The run tested the wrong branch.")
		if response.Code != http.StatusCreated {
			t.Fatalf("retract pass %s: HTTP %d, %s", id, response.Code, response.Body.String())
		}
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, notPassed, k1, nil)
	})
	t.Run("moved_words", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateBranchCheck)
		r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
		r.Pass(t, "k1", apitest.HeadCommit)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, ready, nil, nil)
		apitest.UploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, "verification.md", gateBranchCheckReworded)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, notPassed, k1, nil)
		check := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "k1")
		if len(check.Results) != 1 || check.Results[0].CheckWordsMoved == nil || !*check.Results[0].CheckWordsMoved {
			t.Fatalf("read the pass against the new words: results=%+v; want the old pass marked as using changed words", check.Results)
		}
	})
	t.Run("ci_proved", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateBranchCICheck)
		r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
		r.github.Deliver(t, r.repo, apitest.HeadCommit, apitest.CompletedRun(81, "go-checks", "success"))
		requireMatrixGate(t, r, apitest.HeadCommit, 70, nil, ready, nil, nil)
		check := apitest.CheckOf(t, readResultsAt(t, r.handler, r.issue, apitest.HeadCommit), "c1")
		requireMatrixCI(t, check, "success", model.PassStandsYes, "")
		if len(check.Results) != 1 || check.Results[0].CommitSHA != apitest.HeadCommit || check.Results[0].Verdict != "pass" {
			t.Fatalf("derived a result of c1: %+v; want one pass of go-checks at %s", check.Results, apitest.HeadCommit)
		}
	})
	t.Run("ci_ok_cutover", func(t *testing.T) {
		t.Parallel()
		end := contracts.CIOKEvidenceEnd
		r := newLegacyGateRig(t, "# Verification\n")
		r.legacy.Set(r.repo, apitest.HeadCommit, ciOKRunStarted(81, "ci-ok", "success", end.Add(-time.Hour)))
		r.legacy.Set(r.repo, apitest.NewHeadCommit, ciOKRunStarted(82, "ci-ok", "success", end))
		r.Head(t, 70, gateBranch, apitest.HeadCommit, nil)
		r.legacy.Deliver(t, r.repo, 70, apitest.HeadCommit)
		recordMatrixAssigneeAcceptance(t, r, 70, apitest.HeadCommit)
		legacy := ciOKCheckOf(r.issue, "ci-ok")
		legacy.Branches = []string{gateBranch}
		before := matrixReadLegacyCheck(t, t.Context(), r, apitest.HeadCommit, legacy, nil)
		ciOKWants(t, "ci-ok before the cutover", before, apitest.HeadCommit, "pass", "success", "pass", 81)
		requireMatrixGate(t, r, apitest.HeadCommit, 70, []displaymodel.CheckBlock{before}, ready, nil, nil)

		r.Head(t, 70, gateBranch, apitest.NewHeadCommit, nil)
		r.legacy.Deliver(t, r.repo, 70, apitest.NewHeadCommit)
		recordMatrixAssigneeAcceptance(t, r, 70, apitest.NewHeadCommit)
		after := matrixReadLegacyCheck(t, t.Context(), r, apitest.NewHeadCommit, legacy, nil)
		ciOKWants(t, "ci-ok at the cutover", after, apitest.NewHeadCommit, "no_result", "absent", "", 0)
		requireMatrixGate(t, r, apitest.NewHeadCommit, 70, []displaymodel.CheckBlock{after}, notPassed, c1, nil)

		var fromSnapshot displaymodel.CheckBlock
		view := mergebot.View{Bot: &mergebot.Bot{
			Modes: mergebot.Modes{r.repo: mergebot.ModePrint},
			Results: func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
				fromSnapshot = matrixReadLegacyCheck(t, ctx, r, head, legacy, &core.CiGateForTest{})
				return r.gate.ResultsAt(ctx, issue, head, repo, base, number)
			},
		}}
		pr := gatePullRequest(r.issue, apitest.NewHeadCommit, 70)
		pr.SuccessfulChecks = []string{"ci-ok"}
		view.WouldTake(t.Context(), mergewindow.Snapshot{Repo: r.repo, DefaultBranch: "main"}, pr, "base")
		if fromSnapshot.CI == nil {
			t.Fatal("the merge bot did not read its legacy CI snapshot")
		}
		ciOKWants(t, "ci-ok success in the snapshot without a run start", fromSnapshot, apitest.NewHeadCommit, "no_result", "absent", "", 0)
		requireMatrixGate(t, r, apitest.NewHeadCommit, 70, []displaymodel.CheckBlock{fromSnapshot}, notPassed, c1, nil)
	})

	for _, row := range []struct {
		name                       string
		ownCommit, wrongPR, legion bool
		want                       bool
	}{
		{name: "assignee_current", want: true},
		{name: "assignee_old_head", ownCommit: true},
		{name: "assignee_wrong_pr", wrongPR: true},
		{name: "legion_requires_daemon", legion: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, h := newAcceptanceGateRig(t, true)
			accepted := h.Origin.SHA("p11")
			r.Head(t, 70, "b70", accepted, nil)
			if row.legion {
				recordGateDaemonRun(t, r, 70, 1, "implementer", "", "", h.Clock.Now())
			}
			number := 70
			if row.wrongPR {
				number = 71
				r.Head(t, number, "b71", accepted, nil)
			}
			recordMatrixAssigneeAcceptance(t, r, number, accepted)
			head := accepted
			if row.ownCommit {
				requireMatrixAcceptance(t, r, accepted, 70, true)
				head = h.Origin.Commit(t, h.Origin.Clone(t), accepted, "change after acceptance", map[string]string{"own.txt": "an own change\n"})
				r.Head(t, 70, "b70", head, nil)
			}
			if row.wrongPR {
				requireMatrixAcceptance(t, r, accepted, 71, true)
			}
			requireMatrixAcceptance(t, r, head, 70, row.want)
		})
	}
	for _, row := range []struct {
		name            string
		legion, wrongPR bool
	}{
		{name: "no_steps_legion", legion: true},
		{name: "no_steps_non_legion"},
		{name: "no_steps_wrong_pr", wrongPR: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, h := newAcceptanceGateRig(t, false)
			head := h.Origin.SHA("p11")
			r.Head(t, 70, "b70", head, nil)
			requireMatrixAcceptance(t, r, head, 70, false)
			if row.legion {
				recordMatrixAssigneeAcceptance(t, r, 70, head)
				requireMatrixAcceptance(t, r, head, 70, true)
				r.Head(t, 70, "legion/"+r.issue, head, nil)
				requireMatrixAcceptance(t, r, head, 70, false)
				recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, head, h.Clock.Now())
			} else {
				if row.wrongPR {
					r.Head(t, 71, "b71", head, nil)
					recordMatrixAssigneeAcceptance(t, r, 71, head)
					requireMatrixAcceptance(t, r, head, 71, true)
					requireMatrixAcceptance(t, r, head, 70, false)
				}
				recordMatrixAssigneeAcceptance(t, r, 70, head)
			}
			requireMatrixAcceptance(t, r, head, 70, true)
		})
	}
	t.Run("plan_steps_passed_for_another_pr", func(t *testing.T) {
		t.Parallel()
		r, h := newAcceptanceGateRig(t, true)
		head := h.Origin.SHA("p11")
		r.Head(t, 70, "legion/"+r.issue, head, nil)
		r.Head(t, 71, "legion/"+r.issue+".other", head, nil)
		recordGateDaemonRun(t, r, 71, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, head, h.Clock.Now())
		requireMatrixAcceptance(t, r, head, 71, true)
		requireMatrixAcceptance(t, r, head, 70, false)
		h.Clock.Advance(time.Second)
		recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, head, h.Clock.Now())
		requireMatrixAcceptance(t, r, head, 70, true)
	})
}

func newMatrixGateRig(t *testing.T, verification string) gateRig {
	t.Helper()
	r := newGateRig(t, verification)
	recordMatrixAssigneeAcceptance(t, r, 70, apitest.HeadCommit)
	return r
}

func newMatrixLegacyGateRig(t *testing.T, verification string, checkRuns http.HandlerFunc) gateRig {
	t.Helper()
	const repo = "acme/widgets"
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: checkRuns})
	options.StagedCI = true
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "GATE", repo, "The gate's answer at a head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	r := gateRig{handler: handler, served: served, gate: api.NewGateReader((*api.ServerDepsForTest(served)), nil), issue: issue.Key, repo: repo}
	r.Head(t, 70, "legion/work", apitest.HeadCommit, nil)
	return r
}

func requireMatrixGate(t *testing.T, r gateRig, head string, number int, checks []displaymodel.CheckBlock, want mergebot.Readiness, failing, exempt []string) {
	t.Helper()
	var result mergebot.IssueResults
	var decision mergebot.Readiness
	if checks == nil {
		result, decision = r.readinessAt(t, head, number)
	} else {
		var err error
		claims := core.NewGateOpenHeadsForTest(core.GateOpenHeadsFieldsForTest{Repo: r.repo, Number: number})
		result, err = api.GateReaderResultsOfChecksForTest(r.gate, t.Context(), r.issue, head, r.repo, r.base, number, core.IssueCheckResultsForTest{Checks: checks}, claims, nil, nil)
		if err != nil {
			t.Fatalf("classify checks at #%d's head %s: %v", number, head, err)
		}
		decision = botReadiness(r.issue, head, number, result)
	}
	requireMatrixReadiness(t, result, decision, want, failing, exempt)
}

func requireMatrixReadiness(t *testing.T, results mergebot.IssueResults, decision, want mergebot.Readiness, failing, exempt []string) {
	t.Helper()
	wantRead := want.Reason != mergebot.LeftOutFactNotRead
	if results.Read != wantRead || !slices.Equal(results.Failing, failing) || !slices.Equal(results.NoBranchNoResult, exempt) || decision != want {
		t.Fatalf("results=%+v readiness=%+v; want read=%t, failing=%v, interim exceptions=%v, readiness=%+v",
			results, decision, wantRead, failing, exempt, want)
	}
}

func requireMatrixCI(t *testing.T, check displaymodel.CheckBlock, ciCase, answer, reason string) {
	t.Helper()
	if check.CI == nil || check.CI.Case != ciCase || check.PassStands.Answer != answer || check.PassStands.Reason != reason {
		t.Fatalf("check %s has ci=%+v pass_stands=%+v; want CI case %q and answer %q for %q",
			check.BlockID, check.CI, check.PassStands, ciCase, answer, reason)
	}
}

func requireMatrixNoResult(t *testing.T, check displaymodel.CheckBlock) {
	t.Helper()
	if check.PassStands.Answer != model.PassStandsNo || check.PassStands.Reason != model.PassStandsReasonNoResult || len(check.Results) != 0 {
		t.Fatalf("raw route returned pass_stands=%+v results=%+v; want the unmasked no_result", check.PassStands, check.Results)
	}
}

func matrixReadLegacyCheck(t *testing.T, ctx context.Context, r gateRig, head string, check displaymodel.CheckBlock, gate *core.CiGateForTest) displaymodel.CheckBlock {
	t.Helper()
	checks := []displaymodel.CheckBlock{check}
	reader := api.NewComparisonReaderForTest(r.served, head, false, map[string]core.RepositoryAnswerForTest{})
	*core.ComparisonReaderGateHeadsForTest(reader) = core.NewGateOpenHeadsForTest(core.GateOpenHeadsFieldsForTest{Repo: r.repo, Number: 70})
	core.ComparisonReaderLearnForTest(reader, ctx, checks)
	answers, err := api.ServerDeriveCIResultsForTest(r.served, ctx, reader, r.issue, checks, gate)
	if heads := len(answers[check.BlockID]); err != nil || heads != 1 || checks[0].CI == nil {
		t.Fatalf("read legacy ci-ok check: heads=%d ci=%+v error=%v; want one head with a CI answer", heads, checks[0].CI, err)
	}
	*core.ComparisonReaderHeadCIForTest(reader) = answers
	if err := core.ComparisonReaderAnswerForTest(reader, ctx, &checks[0]); err != nil {
		t.Fatalf("read whether the legacy ci-ok result stands: %v", err)
	}
	return checks[0]
}

func requireMatrixAcceptance(t *testing.T, r gateRig, head string, number int, want bool) {
	t.Helper()
	results, decision := r.readinessAt(t, head, number)
	wantDecision := mergebot.Readiness{Reason: mergebot.LeftOutIssueAcceptanceNotPassed}
	if want {
		wantDecision = mergebot.Readiness{Ready: true}
	}
	if !results.Read || !results.AcceptanceRequired || results.AcceptancePassed != want || decision != wantDecision {
		t.Fatalf("#%d at %s: results=%+v readiness=%+v; want acceptance required, passed=%t and readiness=%+v",
			number, head, results, decision, want, wantDecision)
	}
}

func recordMatrixAssigneeAcceptance(t *testing.T, r gateRig, number int, head string) {
	t.Helper()
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.issue); err != nil {
		t.Fatalf("assign %s to Alice: %v", r.issue, err)
	}
	id := workflowstore.AcceptanceStepID(r.issue, r.repo, number, head)
	response := apitest.DispatchRequest(t, r.handler, http.MethodPut, "/api/v2/issues/"+r.issue+"/steps/"+id, map[string]any{
		"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": apitest.At(20), "repo": r.repo, "pull_request": number, "end_commit": head,
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("record assignee acceptance on #%d: HTTP %d, %s", number, response.Code, response.Body.String())
	}
}
