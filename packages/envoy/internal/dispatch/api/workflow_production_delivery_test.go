package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	const joiner = settlementPull + 100
	own, intermediate, joined := strings.Repeat("a", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	for _, tc := range []struct {
		name                  string
		joins, joinerMerged   bool
		subject, refusedMerge string
		offDefault, renamed   bool
	}{
		{name: "a direct delivery checks its own protected merge", subject: own},
		{name: "the original repository was renamed", subject: own, renamed: true},
		{name: "a merged-through input checks the joiner's delivered merge", joins: true, joinerMerged: true, subject: joined},
		{name: "an intermediate merge is refused", joins: true, joinerMerged: true, subject: joined, refusedMerge: intermediate},
		{name: "an unproven delivery holds the close", joins: true},
		{name: "a merge outside the recorded default branch holds the close", offDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
			rig.holdSettlementRepository(t)
			rig.serveTaskPullIdentity(settlementRepo, joiner)
			const projectRole = "tester"
			decodeBody[model.PlanRecord](t, wantStatus(t, "register the plan with production verification",
				f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
					"source": "default", "generation": 1, "production_check_role": projectRole,
					"tasks": []map[string]any{{"id": "input", "role": "implementer", "merges": true}},
				}), http.StatusOK))
			if _, err := f.database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			writeHead(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, "open", f.issue.Key)
			verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
			if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2`, settlementRepo, settlementPull); err != nil {
				t.Fatal(err)
			}
			implementer := f.worker(t, "session-production-input")
			input := f.take(t, "input", f.team)
			repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
			f.reportFor(t, input, f.confirm(t, input, f.team, implementer), implementer, report.Facts{
				Summary: "Work published", Body: "{}", Commit: taskWorkflowHead,
				PullRequest: &report.ResultPullRequest{
					Repository: settlementRepo, Number: settlementPull, RepositoryID: repositoryID, PullID: pullID,
				},
			})

			// GitHub's facts: the input lands on main, at its own merge or at a commit that is the
			// head of the joiner it merged through; the joiner is merged into main or still open.
			if tc.offDefault {
				writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, f.issue.Key, "release", own)
			} else if !tc.joins {
				writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, f.issue.Key, "main", own)
			} else {
				writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, f.issue.Key, "main", intermediate)
				if tc.joinerMerged {
					writeKnownMergeOnBase(t, f.database, settlementRepo, joiner, intermediate, "", "main", joined)
				} else {
					writeHead(t, f.database, settlementRepo, joiner, intermediate, "open", "")
				}
			}
			repository := settlementRepo
			if tc.renamed {
				repository = "acme/widgets-renamed"
				seedExec(t, f.database, "record the original pull at the provider's renamed repository", `update pull_request_heads
					set repo = $3 where repo = $1 and number = $2`, settlementRepo, settlementPull, repository)
				seedExec(t, f.database, "read the default branch of the renamed original repository", `insert into merge_window_repositories
					(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, repository, strings.Repeat("b", 40))
			}
			verifyFixturePullRepository(t, f.database, repository, settlementPull)

			productionSlots := func() []workflowstore.TaskSlot {
				var slots []workflowstore.TaskSlot
				for _, slot := range f.workflow(t).Tasks {
					if slot.Role == projectRole && slot.Serves != nil {
						slots = append(slots, slot)
					}
				}
				return slots
			}
			close := closeRig{routeTour: f.routeTour, project: legionProjectOf(f.issue.Key), issue: f.issue.Key, daemon: f.daemon}
			if tc.subject == "" {
				if slots := productionSlots(); len(slots) != 0 {
					t.Fatalf("an input with no proven protected delivery yielded production duties %+v", slots)
				}
				if row := taskAttemptIn(t, f.workflow(t), input); row.Delivered {
					t.Fatalf("an input whose joiner is still open counts as delivered: %+v", row)
				}
				reason := "waiting for the protected merge"
				if tc.offDefault {
					reason = "default branch with a merge commit"
				}
				wantCloseRefused(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)),
					apicode.CloseDeliveryMissing, "input", reason)
				if state := close.closeState(t, close.daemon); state.State != "open" || close.events(t, "issue.closed") != 0 {
					t.Fatalf("an unproven delivery let the issue close: %+v", state)
				}
				return
			}
			slots := productionSlots()
			if len(slots) != 1 || !slots[0].Ready {
				t.Fatalf("the protected delivery yielded production duties %+v, want one ready duty", slots)
			}
			check := takeGeneratedRolesTask(t, f, slots[0])
			worker := f.worker(t, "session-production-tester")
			binding := uuid.NewString()
			launch := map[string]any{
				"team_run": f.team, "session": worker.Token, "binding_id": binding,
				"repository": repository, "pull_request": settlementPull, "readiness_revision": f.launchRevision(t, check),
			}
			path := "/runs/" + check + "/launches/1" + durableReportBind
			wantStatus(t, "refuse production confirmation on the pull request head",
				f.call(t, http.MethodPut, path, f.daemon, withFields(launch, map[string]any{"revision": taskWorkflowHead})), http.StatusConflict)
			if tc.refusedMerge != "" {
				wantStatus(t, "refuse production confirmation on the intermediate merge",
					f.call(t, http.MethodPut, path, f.daemon, withFields(launch, map[string]any{"revision": tc.refusedMerge})), http.StatusConflict)
			}
			proposal := withFields(launch, map[string]any{"revision": tc.subject})
			if tc.renamed || tc.joins {
				delete(proposal, "repository")
				delete(proposal, "pull_request")
				delete(proposal, "revision")
			}
			confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm on the verified protected delivery",
				f.call(t, http.MethodPut, path, f.daemon, proposal), http.StatusOK))
			if pin := confirmed.Placement; pin == nil || pin.Repository != repository || pin.PullRequest != settlementPull || pin.Revision != tc.subject {
				t.Fatalf("production launch placement %+v does not pin the verified protected delivery %s", confirmed.Placement, tc.subject)
			}
			facts := report.Facts{Summary: "Check of the protected delivery", Body: "{}", Commit: taskWorkflowHead, Verdict: "pass"}
			wantStatus(t, "refuse a production report on the pull request head", f.submit(t, check, binding, worker, facts), http.StatusBadRequest)
			if tc.refusedMerge != "" {
				facts.Commit = tc.refusedMerge
				wantStatus(t, "refuse a production report on the intermediate merge", f.submit(t, check, binding, worker, facts), http.StatusBadRequest)
				if row := taskAttemptIn(t, f.workflow(t), check); row.Report != nil || row.PassStands {
					t.Fatalf("a refused intermediate report left a result: %+v", row)
				}
				wantCloseRefused(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)), apicode.CloseCheckPending, slots[0].Key)
				return
			}
			facts.Commit = tc.subject
			f.reportFor(t, check, binding, worker, facts)
			if row := taskAttemptIn(t, f.workflow(t), check); !row.PassStands || row.Decision != "pass" || row.Report == nil || row.Report.Commit != tc.subject {
				t.Fatalf("the pass at the verified protected delivery did not stand: %+v", row)
			}
			wantClosed(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)), closeOutcomeClosed)
			if state := close.closeState(t, close.daemon); state.State != "closed" || state.Disposition == nil || *state.Disposition != "verified" ||
				close.events(t, "issue.closed") != 1 {
				t.Fatalf("the standing production pass did not verify close: %+v", state)
			}
		})
	}
}
