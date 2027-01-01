//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestSignedAuthoredChecksStandIndependentlyOnTheNamedVerificationDelivery(t *testing.T) {
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		blocks := [2]string{"protected", "other"}
		t.Run(blocks[order[0]]+"_first", func(t *testing.T) {
			const unassigned = "production-smoke"
			var approved apitest.UploadedArtifact
			f, architect, custody := authoredCheckFixture(t, func(f testserver.TaskSettlementFixture) {
				attributes := fmt.Sprintf("when=\"after_merge\" serves=%q", "dispatch://"+f.Issue.Key+"/spec#b-outcome")
				checks := apitest.CheckStatesBlock(blocks[0], attributes, "Check the protected delivery.") +
					"\n" + apitest.CheckStatesBlock(blocks[1], attributes, "Check the same requirement independently.") +
					"\n" + apitest.CheckStatesBlock(unassigned, attributes, "Run the production smoke check on the delivery.")
				approved = apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", checks)
				testserver.AwaitSettled(t, f.Database, approved.Artifact.ID)
				apitest.ApproveVersion(t, f.Handler, approved.Artifact.ID, "alice", approved.Version.Number)
			})
			const repo, number, head, merge = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, apitest.MergeCommit
			const all = "all"
			issuePath := "/api/v2/issues/{key}"
			readRoute := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: issuePath + "/close"}})
			resultRoute := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: issuePath + "/results"}})
			issueParam := map[string]string{"key": f.Issue.Key}
			type verificationDelivery struct {
				issuekit.IssueCloseVerificationDelivery
				AssignedChecksPending bool `json:"assigned_checks_pending"`
			}
			type verificationCloseState struct {
				Issue        string                       `json:"issue"`
				State        string                       `json:"state"`
				Blockers     []issuekit.IssueCloseBlocker `json:"blockers"`
				Verification *struct {
					Deliveries []json.RawMessage `json:"deliveries"`
				} `json:"verification"`
			}
			outstanding := func(stage, selection string, hasResult bool, names ...string) verificationDelivery {
				t.Helper()
				response := f.Send(t, readRoute, testserver.TourRequest{Path: issueParam, As: f.Daemon, Query: url.Values{"verification": {selection}}}, "")
				state := apitest.DecodeBody[verificationCloseState](t, apitest.WantStatus(t, stage, response, http.StatusOK))
				if state.Issue != f.Issue.Key || state.State != "open" || state.Verification == nil || len(state.Verification.Deliveries) != 1 {
					t.Fatalf("%s: verification=%s: want exactly one protected delivery on the open issue, got %+v, verification %+v", stage, selection, state, state.Verification)
				}
				raw := state.Verification.Deliveries[0]
				var delivered verificationDelivery
				if err := json.Unmarshal(raw, &delivered); err != nil {
					t.Fatalf("%s: decode the verification delivery: %v", stage, err)
				}
				t.Logf("%s: verification=%s delivery %s", stage, selection, raw)
				if delivered.Repository != repo || delivered.PullRequest != number || delivered.MergeCommit != merge || delivered.HasResult != hasResult {
					t.Fatalf("%s: verification=%s: delivery %+v, want %s#%d at %s with has_result=%t", stage, selection, delivered, repo, number, merge, hasResult)
				}
				var got []string
				for _, check := range delivered.Checks {
					got = append(got, check.Check)
				}
				slices.Sort(got)
				want := append(slices.Clone(names), unassigned)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("%s: verification=%s: outstanding checks on %s#%d at %s = %v, want %v", stage, selection, repo, number, merge, got, want)
				}
				if delivered.AssignedChecksPending != (len(names) != 0) {
					t.Errorf("%s: verification=%s: assigned_checks_pending=%t, want %t", stage, selection, delivered.AssignedChecksPending, len(names) != 0)
				}
				var blocked []string
				for _, blocker := range state.Blockers {
					if blocker.Rule == "CLOSE_CHECK_PENDING" {
						blocked = append(blocked, blocker.Keys...)
					}
				}
				slices.Sort(blocked)
				if !slices.Equal(blocked, want) {
					t.Errorf("%s: Close blocks on %v, want %v", stage, blocked, want)
				}
				return delivered
			}

			tasks := [2]string{"verify", "verify-other"}
			ref := "dispatch://" + f.Issue.Key + "/artifact/"
			markdown := authoredCheckPlan(f.Issue.Key, blocks[0], false, false) + fmt.Sprintf(
				"\n:::plan_task{#verify-other role=\"verify\" needs=%q check=%q}\nVerify storage independently.\n:::\n",
				ref+"plan-md#b-deliver "+ref+"plan-md#b-review", ref+"verification-md#b-"+blocks[1])
			doc := uploadAuthoredCheckPlan(t, f, architect, markdown)
			testserver.AwaitSettled(t, f.Database, doc.Artifact.ID)
			plan := uuid.NewString()
			apitest.WantStatus(t, "select the two signed assignments on deliver", f.Call(t, http.MethodPut, "/plans/"+plan, architect, map[string]any{
				"source": "owner", "generation": 1, "merge_mode": "explicit", "artifact_id": doc.Artifact.ID, "version": doc.Version.Number,
				"plan_attempt": custody, "architect_session": architect.Token,
				"tasks": []map[string]any{
					{"id": "work", "role": "implementer"},
					{"id": "review", "role": "reviewer", "attests": []string{"work"}},
					{"id": "deliver", "role": "merger", "merge_of": "work", "needs": []string{"review"}},
					{"id": tasks[0], "role": "verify", "type": "reviewing", "needs": []string{"deliver", "review"}},
					{"id": tasks[1], "role": "verify", "type": "reviewing", "needs": []string{"deliver", "review"}},
				},
			}), http.StatusOK)

			apitest.SeedExec(t, f.Database, "record protected base", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now()) on conflict do nothing`, repo, strings.Repeat("b", 40))
			observe := func(merged bool) delivery.PullRequestHead {
				t.Helper()
				at := testserver.DatabaseNow(t, f.Database.Pool)
				pull := apitest.WithTestPullIDs(delivery.PullRequestHead{Repo: repo, Number: number, HeadSHA: head,
					HeadRef: "legion/" + f.Issue.Key, BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch",
					AttributionComplete: true, State: "open", VerifiedHeadRepository: repo, EventAt: &at, CheckedAt: &at})
				if merged {
					pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &at
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, pull); err != nil {
					t.Fatalf("observe the pull: %v", err)
				}
				return pull
			}
			original := observe(false)
			pull := report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: original.PullRepositoryID, PullID: original.PullRequestID}
			work := takeAuthoredCheckFixtureTask(t, f, "work")
			implementer := f.Worker(t, "session-implementer")
			f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, head), implementer, report.Facts{Summary: "Publish the implementation", Body: "{}", Commit: head, PullRequest: &pull})
			review := takeAuthoredCheckFixtureTask(t, f, "review")
			reviewer := f.Worker(t, "session-reviewer")
			f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, head), reviewer, "pass")
			settleAuthoredCheckFixture(t, f)
			merger := takeAuthoredCheckFixtureTask(t, f, "deliver")
			mergerKey := apitest.TaskSlotIn(t, f.Workflow(t), "deliver").Key
			mergeWorker := f.Worker(t, "session-merger")
			mergeBinding := f.ConfirmAt(t, merger, mergeWorker, head)
			beforeMerge := f.Workflow(t)
			for _, task := range tasks {
				if slot := apitest.TaskSlotIn(t, beforeMerge, task); slot.Ready || len(slot.DependencyInputs) != 0 {
					t.Fatalf("%s could run before protected finalization: %+v", task, slot)
				}
			}
			observe(true)
			pull.MergeCommit = merge
			f.ReportFor(t, merger, mergeBinding, mergeWorker, report.Facts{Summary: "Deliver the reviewed change", Commit: head, PullRequest: &pull})
			outstanding("initial pending assignments", all, false, blocks[:]...)

			var workers [2]testserver.TourCaller
			var runs, bindings [2]string
			var receipts [2]report.Receipt
			var assignments [2]report.PlanCheck
			var evidence report.TaskDependencyResult
			facts := report.Facts{Summary: "Checked the named protected revision", Verdict: "pass"}
			for i, task := range tasks {
				workers[i] = f.Worker(t, "session-"+task)
				runs[i] = takeAuthoredCheckFixtureTask(t, f, task)
				bindings[i] = uuid.NewString()
				binding := report.Binding{TeamRun: f.Team, Session: workers[i].Token, AgentKey: workers[i].Token, BindingID: bindings[i],
					RoleType: "reviewing", Repository: repo, Revision: merge, ReadinessRevision: f.LaunchRevision(t, runs[i])}
				path := "/runs/" + runs[i] + "/launches/1" + apitest.DurableReportBind
				confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm "+task+" on its protected checkout", f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK))
				if place := confirmed.Placement; place == nil || place.PullRequest != 0 || place.RepositoryID != pull.RepositoryID || place.Revision != merge {
					t.Fatalf("%s bound outside the protected checkout: %+v", task, place)
				}
				wrongReport := facts
				wrongReport.Commit = head
				apitest.RequireRefused(t, f.Submit(t, runs[i], bindings[i], workers[i], wrongReport), http.StatusBadRequest, "RUN_REPORT_INPUT")
				accepted := apitest.WantStatus(t, "accept the original signed report for "+task, f.Submit(t, runs[i], bindings[i], workers[i], facts), http.StatusOK)
				requireIgnoredAuthoredVerdict(t, accepted)
				receipts[i] = apitest.DecodeBody[report.Receipt](t, accepted)
				attempt := apitest.TaskAttemptIn(t, f.Workflow(t), runs[i])
				check := attempt.Definition.Check
				if check == nil || check.Block != blocks[i] || check.Issue != f.Issue.Key || check.Artifact != approved.Artifact.ID ||
					check.ApprovedVersion != approved.Version.Number || check.Merger != "deliver" || check.Reference != ref+"verification-md#b-"+blocks[i] || check.Words == "" {
					t.Fatalf("%s did not take its exact approved assignment: %+v", task, check)
				}
				assignments[i] = *check
				bound := report.CheckDelivery(attempt.Definition.DependencyInputs)
				if bound == nil || bound.TaskKey != mergerKey || bound.Repository != repo || bound.Revision != merge ||
					bound.RepositoryID != pull.RepositoryID || bound.PullRequest != number || bound.PullID != pull.PullID || bound.Evidence == "" {
					t.Fatalf("%s did not take the named protected delivery: %+v", task, bound)
				}
				if i == 0 {
					evidence = *bound
					requireAuthoredProtectedFinalization(t, f, evidence.Evidence, repo, number, head, merge)
				} else if *bound != evidence {
					t.Fatalf("the two signed assignments took different deliveries: %+v and %+v", evidence, bound)
				}
			}
			if receipts[0].ID == receipts[1].ID || workers[0].Token == workers[1].Token || runs[0] == runs[1] {
				t.Fatal("the two assignments share a session, attempt or receipt")
			}
			wantAttempts := func(decisions [2]report.TaskDecision) [2]int64 {
				t.Helper()
				var serials [2]int64
				snapshot := f.Workflow(t)
				for i, decision := range decisions {
					attempt := apitest.TaskAttemptIn(t, snapshot, runs[i])
					bound, receipt := report.CheckDelivery(attempt.Definition.DependencyInputs), receipts[i]
					if !receipt.ForLaunch(f.Issue.Key, runs[i], 1, workers[i].Token) || receipt.Status != report.Accepted || receipt.Commit != merge || receipt.PullRequest != nil ||
						!attempt.Current || attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Report.Status != receipt.Status ||
						!attempt.Report.ForLaunch(f.Issue.Key, runs[i], 1, workers[i].Token) || attempt.Report.Commit != merge || attempt.Report.PullRequest != nil ||
						attempt.Definition.Check == nil || *attempt.Definition.Check != assignments[i] || bound == nil || *bound != evidence ||
						attempt.Decision != decision || attempt.PassStands != (decision == report.TaskPass) || attempt.Delivered {
						t.Fatalf("%s: original signed receipt %s should be %s on %s#%d at %s: %+v, report %+v, delivery %+v",
							tasks[i], receipt.ID, decision, repo, number, merge, attempt, attempt.Report, bound)
					}
					serials[i] = attempt.CheckSerial
				}
				return serials
			}
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			cannotClose := func() {
				t.Helper()
				apitest.RequireRefused(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), http.StatusConflict, "CLOSE_CHECK_PENDING")
				if count := close.Events(t, "issue.closed"); count != 0 {
					t.Fatalf("an issue closed while a verification check was pending: %d close events", count)
				}
			}
			f.Github.Answer(http.MethodGet, "/repos/"+repo+"/commits/"+merge, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"sha": merge})
			})
			recordPass := func(writer testserver.TourCaller, i int, key string) apitest.RecordedResult {
				t.Helper()
				body := apitest.ResultBody(blocks[i], "pass", merge, nil)
				delete(body, "role")
				response := f.Send(t, resultRoute, testserver.TourRequest{Path: issueParam, As: writer, Body: body}, key)
				recorded := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the signed ordinary result", response, http.StatusCreated))
				if result := recorded.Result; result.ID == "" || result.EventSeq == nil || result.Session != writer.Token || result.Verdict != "pass" ||
					result.IssueKey != f.Issue.Key || result.CheckIssueKey != f.Issue.Key || result.CommitSHA != merge ||
					result.CheckBlockID != blocks[i] || result.CheckArtifactID != assignments[i].Artifact || result.CheckSHA256 != assignments[i].Words {
					t.Fatalf("the result lost the signed actor, approved check or tested build: %+v", result)
				}
				return recorded
			}

			decisions := [2]report.TaskDecision{report.TaskWaiting, report.TaskWaiting}
			wantAttempts(decisions)
			outstanding("after both signed reports without results", all, false, blocks[:]...)
			cannotClose()
			first, last := order[0], order[1]
			outside := recordPass(architect, first, uuid.NewString())
			settleAuthoredCheckFixture(t, f)
			wantAttempts(decisions)
			cannotClose()
			outstanding("architect result cannot substitute for its assignment", outside.Result.ID, true, blocks[:]...)
			outstanding("publication reread after the architect result", all, true, blocks[:]...)

			var results [2]apitest.RecordedResult
			for _, i := range order {
				key := uuid.NewString()
				results[i] = recordPass(workers[i], i, key)
				wantAttempts(decisions)
				cannotClose()
				selection := results[i].Result.ID
				beforeSettlement := blocks[:]
				if i == last {
					beforeSettlement = []string{blocks[last]}
				}
				outstanding("result wake before its assigned receipt settles", selection, true, beforeSettlement...)
				settleAuthoredCheckFixture(t, f)
				decisions[i] = report.TaskPass
				serials := wantAttempts(decisions)
				f.RequireStoredDecision(t, receipts[i].ID, string(report.TaskPass))
				var pending []string
				if i == first {
					pending = []string{blocks[last]}
					cannotClose()
				}
				originalProjection := outstanding("after the assigned result", selection, true, pending...)
				if current := outstanding("publication reread after the assigned result", all, true, pending...); !reflect.DeepEqual(current, originalProjection) {
					t.Fatalf("the publication reread and the result-triggered read disagree: %+v and %+v", current, originalProjection)
				}
				if replayed := recordPass(workers[i], i, key); replayed.Result.ID != selection || *replayed.Result.EventSeq != *results[i].Result.EventSeq {
					t.Fatalf("the signed result replay changed its original ID or event: %+v, want %+v", replayed.Result, results[i].Result)
				}
				replayed := f.ReportFor(t, runs[i], bindings[i], workers[i], facts)
				if replayed.ID != receipts[i].ID || !replayed.ForLaunch(f.Issue.Key, runs[i], 1, workers[i].Token) || replayed.Commit != merge || replayed.PullRequest != nil {
					t.Fatalf("the signed report replay changed the original receipt: %+v, want %+v", replayed, receipts[i])
				}
				settleAuthoredCheckFixture(t, f)
				if got := wantAttempts(decisions); got != serials {
					t.Fatalf("replay changed the settlement serials from %v to %v", serials, got)
				}
				if replayedProjection := outstanding("after replay of the result and receipt", selection, true, pending...); !reflect.DeepEqual(replayedProjection, originalProjection) {
					t.Fatalf("replay changed the protected delivery: %+v, want %+v", replayedProjection, originalProjection)
				}
				if current := outstanding("publication reread after replay", all, true, pending...); !reflect.DeepEqual(current, originalProjection) {
					t.Fatalf("replay changed the delivery on the publication reread: %+v, want %+v", current, originalProjection)
				}
				if i == first {
					sibling := recordPass(workers[first], last, uuid.NewString())
					settleAuthoredCheckFixture(t, f)
					if got := wantAttempts(decisions); got != serials {
						t.Fatalf("a same-build sibling changed the settlement serials from %v to %v", serials, got)
					}
					cannotClose()
					outstanding("same-build sibling result cannot substitute for the second assignment", sibling.Result.ID, true, pending...)
					outstanding("publication reread after the sibling result", all, true, pending...)
				}
			}

			for i, recorded := range results {
				result := recorded.Result
				var accepted, resultEvents, settled int
				var acceptedSeq, resultSeq int64
				if err := f.Database.Pool.QueryRow(t.Context(), `select
					count(*) filter (where type = 'workflow.report.accepted' and payload->>'run' = $2),
					coalesce(min(seq) filter (where type = 'workflow.report.accepted' and payload->>'run' = $2 and payload->>'receipt' = $3), 0),
					count(*) filter (where type = 'result.recorded' and actor->>'id' = $4 and payload->>'check_block_id' = $5),
					coalesce(min(seq) filter (where type = 'result.recorded' and actor->>'id' = $4 and actor->>'proven' = 'true'
						and payload->>'result_id' = $6 and payload->>'check_block_id' = $5), 0),
					count(*) filter (where type = 'workflow.task.changed' and payload->>'task' = $7 and seq > $8
						and actor->>'kind' = 'system' and actor->>'id' = $9)
					from events where issue_key = $1`, f.Issue.Key, runs[i], receipts[i].ID, workers[i].Token, blocks[i], result.ID, tasks[i], *result.EventSeq, model.CheckStatesActor.ID).
					Scan(&accepted, &acceptedSeq, &resultEvents, &resultSeq, &settled); err != nil || accepted != 1 || acceptedSeq <= 0 ||
					acceptedSeq >= resultSeq || resultEvents != 1 || resultSeq != *result.EventSeq || settled != 1 {
					t.Fatalf("%s: original receipt %s and result %s produced %d acceptance events at %d, %d signed result events at %d, and %d settlement events (%v)",
						tasks[i], receipts[i].ID, result.ID, accepted, acceptedSeq, resultEvents, resultSeq, settled, err)
				}
			}
			cannotClose()
		})
	}
}
