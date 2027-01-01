//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestGeneratedProductionChecksTheVerifiedProtectedDelivery drives a generated production check
// through its real routes, from take and launch confirmation through report and standing to the
// verified close. The check's one subject is the verified protected delivery of its input's pull
// request (workflowstore.TaskWorkflow.ProductionMerge): the pull request's own protected merge, or
// the merge of the pull request it merged through when that one delivers it. An intermediate merge
// is refused at launch and at report, and an input whose delivery is not yet proven holds the close
// with no check to run.
func TestGeneratedProductionChecksTheVerifiedProtectedDelivery(t *testing.T) {
	const joiner = apitest.SettlementPull + 100
	own, intermediate, joined := strings.Repeat("a", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	for _, tc := range []struct {
		name                  string
		joins, joinerMerged   bool
		subject, refusedMerge string
		offDefault, renamed   bool
		legacyLaunch          bool
		newerIncomplete       bool
	}{
		{name: "a direct delivery checks its own protected merge", subject: own},
		{name: "the original repository was renamed", subject: own, renamed: true},
		{name: "an existing launch without numeric identity can replay and restart", subject: own, legacyLaunch: true},
		{name: "a newer incomplete original holds the close across rename", renamed: true, newerIncomplete: true},
		{name: "a merged-through input checks the joiner's delivered merge", joins: true, joinerMerged: true, subject: joined},
		{name: "an intermediate merge is refused", joins: true, joinerMerged: true, subject: joined, refusedMerge: intermediate},
		{name: "an unproven delivery holds the close", joins: true},
		{name: "a merge outside the recorded default branch holds the close", offDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			rig.HoldSettlementRepository(t)
			const projectRole = "tester"
			apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "register the plan with production verification",
				f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
					"source": "default", "generation": 1, "production_check_role": projectRole,
					"tasks": []map[string]any{{"id": "input", "role": "implementer", "merges": true}},
				}), http.StatusOK))
			if _, err := f.Database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull); err != nil {
				t.Fatal(err)
			}
			implementer := f.Worker(t, "session-production-input")
			input := f.Take(t, "input", f.Team)
			f.ReportFor(t, input, f.Confirm(t, input, f.Team, implementer), implementer, report.Facts{
				Summary: "Work published", Body: "{}", Commit: apitest.TaskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			})

			// GitHub's facts: the input lands on main, at its own merge or at a commit that is the
			// head of the joiner it merged through; the joiner is merged into main or still open.
			if tc.offDefault {
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "release", own)
			} else if !tc.joins {
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", own)
			} else {
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", intermediate)
				if tc.joinerMerged {
					apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, joiner, intermediate, "", "main", joined)
				} else {
					apitest.WriteHead(t, f.Database, apitest.SettlementRepo, joiner, intermediate, "open", "")
				}
			}
			repository := apitest.SettlementRepo
			if tc.renamed {
				repository = "acme/widgets-renamed"
				apitest.SeedExec(t, f.Database, "record the original pull at the provider's renamed repository", `update pull_request_heads
					set repo = $3 where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, repository)
				apitest.SeedExec(t, f.Database, "read the default branch of the renamed original repository", `insert into merge_window_repositories
					(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, repository, strings.Repeat("b", 40))
			}
			apitest.VerifyFixturePullRepository(t, f.Database, repository, apitest.SettlementPull)
			if tc.newerIncomplete {
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", own)
				apitest.SeedExec(t, f.Database, "record a newer original-name read without a pull ID", `
					update pull_request_heads original
					set pull_repository_id = renamed.pull_repository_id, pull_request_id = null,
						event_at = renamed.event_at + interval '1 second',
						checked_at = renamed.event_at + interval '1 second'
					from pull_request_heads renamed
					where original.repo = $1 and renamed.repo = $2 and original.number = $3 and renamed.number = $3`,
					apitest.SettlementRepo, repository, apitest.SettlementPull)
			}
			// The Verification configures work after the merge, so a production duty that is not offered
			// for an unproven delivery is the store's answer, not the Verification's.
			apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckAfterMerge)

			productionSlots := func() []workflowstore.TaskSlot {
				var slots []workflowstore.TaskSlot
				for _, slot := range f.Workflow(t).Tasks {
					if slot.Role == projectRole && slot.Serves != nil {
						slots = append(slots, slot)
					}
				}
				return slots
			}
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			if tc.subject == "" {
				if slots := productionSlots(); len(slots) != 0 {
					t.Fatalf("an input with no proven protected delivery yielded production duties %+v", slots)
				}
				if row := apitest.TaskAttemptIn(t, f.Workflow(t), input); row.Delivered {
					t.Fatalf("an input whose joiner is still open counts as delivered: %+v", row)
				}
				reason := "waiting for the protected merge"
				if tc.offDefault || tc.newerIncomplete {
					reason = "default branch with a merge commit"
				}
				testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)),
					apicode.CloseDeliveryMissing, "input", reason)
				if state := close.CloseState(t, close.Daemon); state.State != "open" || close.Events(t, "issue.closed") != 0 {
					t.Fatalf("an unproven delivery let the issue close: %+v", state)
				}
				return
			}
			slots := productionSlots()
			if len(slots) != 1 || !slots[0].Ready {
				t.Fatalf("the protected delivery yielded production duties %+v, want one ready duty", slots)
			}
			check := testserver.TakeGeneratedRolesTask(t, f, slots[0])
			worker := f.Worker(t, "session-production-tester")
			binding := uuid.NewString()
			launch := map[string]any{
				"team_run": f.Team, "session": worker.Token, "binding_id": binding,
				"repository": repository, "pull_request": apitest.SettlementPull, "readiness_revision": f.LaunchRevision(t, check),
			}
			path := "/runs/" + check + "/launches/1" + apitest.DurableReportBind
			apitest.WantStatus(t, "refuse production confirmation on the pull request head",
				f.Call(t, http.MethodPut, path, f.Daemon, apitest.WithFields(launch, map[string]any{"revision": apitest.TaskWorkflowHead})), http.StatusConflict)
			if tc.refusedMerge != "" {
				apitest.WantStatus(t, "refuse production confirmation on the intermediate merge",
					f.Call(t, http.MethodPut, path, f.Daemon, apitest.WithFields(launch, map[string]any{"revision": tc.refusedMerge})), http.StatusConflict)
			}
			proposal := apitest.WithFields(launch, map[string]any{"revision": tc.subject})
			if tc.renamed || tc.joins {
				delete(proposal, "repository")
				delete(proposal, "pull_request")
				delete(proposal, "revision")
			}
			confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm on the verified protected delivery",
				f.Call(t, http.MethodPut, path, f.Daemon, proposal), http.StatusOK))
			if pin := confirmed.Placement; pin == nil || pin.Repository != repository || pin.PullRequest != apitest.SettlementPull || pin.Revision != tc.subject {
				t.Fatalf("production launch placement %+v does not pin the verified protected delivery %s", confirmed.Placement, tc.subject)
			}
			wantRepositoryID, wantPullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			if pin := confirmed.Placement; pin.RepositoryID != wantRepositoryID || pin.PullID != wantPullID {
				t.Fatalf("production launch lost its protected pull identity: got %d/%d, want %d/%d",
					pin.RepositoryID, pin.PullID, wantRepositoryID, wantPullID)
			}
			if tc.legacyLaunch {
				apitest.SeedExec(t, f.Database, "load the placement format stored by an older daemon",
					`update workflow_run_launches set placement = placement - 'repository_id' - 'pull_id'
					where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, check)
				replayed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the existing launch",
					f.Call(t, http.MethodPut, path, f.Daemon, proposal), http.StatusOK))
				legacy := *confirmed.Placement
				legacy.RepositoryID, legacy.PullID = 0, 0
				if replayed.Placement == nil || *replayed.Placement != legacy {
					t.Fatalf("the existing launch changed on replay: %+v, want %+v", replayed.Placement, legacy)
				}
				firstLaunch := strings.TrimSuffix(path, apitest.DurableReportBind)
				apitest.WantStatus(t, "end the existing launch", f.Call(t, http.MethodDelete, firstLaunch, f.Daemon, nil), http.StatusOK)
				replacement := f.Worker(t, "session-replacement-production-tester")
				proposal["binding_id"] = uuid.NewString()
				proposal["session"] = replacement.Token
				proposal["readiness_revision"] = f.LaunchRevision(t, check)
				restarted := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm a new launch of the same attempt",
					f.Call(t, http.MethodPut, strings.TrimSuffix(firstLaunch, "/1")+"/2"+apitest.DurableReportBind, f.Daemon, proposal), http.StatusOK))
				if restarted.Placement == nil || *restarted.Placement != *confirmed.Placement {
					t.Fatalf("the new launch did not restore the original protected pull identity: %+v", restarted.Placement)
				}
				return
			}
			facts := report.Facts{Summary: "Check of the protected delivery", Body: "{}", Commit: apitest.TaskWorkflowHead, Verdict: "pass"}
			apitest.WantStatus(t, "refuse a production report on the pull request head", f.Submit(t, check, binding, worker, facts), http.StatusBadRequest)
			if tc.refusedMerge != "" {
				facts.Commit = tc.refusedMerge
				apitest.WantStatus(t, "refuse a production report on the intermediate merge", f.Submit(t, check, binding, worker, facts), http.StatusBadRequest)
				if row := apitest.TaskAttemptIn(t, f.Workflow(t), check); row.Report != nil || row.PassStands {
					t.Fatalf("a refused intermediate report left a result: %+v", row)
				}
				testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, slots[0].Key)
				return
			}
			if tc.renamed {
				if state := close.CloseState(t, close.Daemon); !slices.ContainsFunc(state.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
					return blocker.Rule == apicode.CloseCheckPending.Name() && slices.Contains(blocker.Keys, slots[0].Key)
				}) {
					t.Fatalf("the production task with no report does not hold the close: %+v", state.Blockers)
				}
			}
			facts.Commit = tc.subject
			f.ReportFor(t, check, binding, worker, facts)
			if row := apitest.TaskAttemptIn(t, f.Workflow(t), check); !row.PassStands || row.Decision != "pass" || row.Report == nil || row.Report.Commit != tc.subject {
				t.Fatalf("the pass at the verified protected delivery did not stand: %+v", row)
			}
			// The production report is bound to the protected merge; the Verification check k1 is not, and
			// it needs its own standing pass at that merge. With no result, and with a pass at a head that
			// is not on the branch, k1 holds the close.
			testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")
			if tc.renamed {
				// Dispatch does not yet place an after_merge result whose merge is in a renamed repository,
				// so k1 cannot pass here. The exact-merge production report released its task's hold: k1
				// is the only blocker left.
				if state := close.CloseState(t, close.Daemon); len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckPending.Name() ||
					!slices.Equal(state.Blockers[0].Keys, []string{"k1"}) {
					t.Fatalf("after the exact-merge production report the close has blockers %+v, want only k1 pending", state.Blockers)
				}
				return
			}
			recordPassAt(t, f, "k1", apitest.TaskWorkflowHead, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"status": "diverged"})
			})
			testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")
			passAfterMerge(t, f, "k1", tc.subject)
			testserver.WantClosed(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
			close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t))
			if state := close.CloseState(t, close.Daemon); state.State != "closed" || state.Disposition == nil || *state.Disposition != "verified" ||
				close.Events(t, "issue.closed") != 1 {
				t.Fatalf("the standing production pass did not verify close: %+v", state)
			}
		})
	}
}
