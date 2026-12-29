package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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
			f.reportFor(t, input, f.confirm(t, input, f.team, implementer), implementer, report.Facts{
				Summary: "Work published", Body: "{}", Commit: taskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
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

func TestNativeProductionWaitsForExactProtectedMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		retainedBase    string
		providerHasDate bool
	}{
		{name: "prelaunch_merge_row", retainedBase: "main", providerHasDate: true},
		{name: "undated_merge_row", retainedBase: "main"},
		{name: "provider_close_supplies_missing_base", providerHasDate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const number, repository, base = 84, protectedDeliveryRepo, "main"
			head, merge := deliveryHeadSHA(number), strings.Repeat("a", 40)
			rig := newTaskWorkflowRig(t)
			issue := rig.issue.Key
			rig.serveTaskPullIdentity(repository, number)
			setDefaultRepository(t, rig.handler, legionProjectOf(issue), repository)
			writeMergeWindowRepository(t, rig.database, base)
			setIssueStatus(t, rig.handler, issue, "todo")
			f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
			wantStatus(t, "register the task and its production tester",
				f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
					"source": "default", "generation": 1, "production_check_role": "tester",
					"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": true}},
				}), http.StatusOK)

			opened := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
			pull := withTestPullIDs(delivery.PullRequestHead{
				Repo: repository, Number: number, HeadSHA: head, HeadRef: "legion/" + issue,
				BaseRef: base, State: "open", IssueKey: &issue, AttributionComplete: true, AttributionSource: "branch",
				VerifiedHeadRepository: repository, EventAt: &opened, CheckedAt: &opened,
			})
			observe := func() {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.served.deps.Events, pull); err != nil {
					t.Fatalf("record provider pull %s#%d in state %s: %v", repository, number, pull.State, err)
				}
			}
			observe()
			attemptID := reportTaskPull(t, rig, "work", f.team, f.worker(t, "session-flow-merge-author"), number)
			producer := taskAttemptIn(t, f.workflow(t), attemptID)
			if producer.Delivered || producer.Report == nil || len(producer.Launches) != 1 {
				t.Fatalf("expected a bound, reported producer before merge evidence: %+v", producer)
			}

			var reportedMergeAt *time.Time
			if tc.providerHasDate {
				reportedMergeAt = &opened
			}
			seedExec(t, f.database, "retain a merged row without a provider close observation", `
				update pull_request_heads set state = 'merged', base_ref = $3, merge_commit_sha = $4,
					merged_at = $5 where repo = $1 and number = $2`, repository, number, tc.retainedBase, merge, reportedMergeAt)
			checkKey := workflowstore.GeneratedProductionTaskKey(1, producer.TaskKey)
			close := closeRig{routeTour: f.routeTour, project: legionProjectOf(issue), issue: issue, daemon: f.daemon}
			awaitingProof := f.workflow(t)
			baseKnown := tc.retainedBase != ""
			if got := awaitingProof.Pull(repository, number); got == nil || got.State != "merged" || got.Head != head ||
				got.Merge != merge || got.Base != tc.retainedBase || got.Protected != baseKnown {
				t.Fatalf("stored pull %s#%d = %+v, want exact head %s, merge %s, base %q and protected=%t",
					repository, number, got, head, merge, tc.retainedBase, baseKnown)
			}
			if n := close.events(t, delivery.FinalizedEventType); n != 0 {
				t.Fatalf("the retained row already has %d provider finalizations; want none", n)
			}
			requireProduction := func(view workflowstore.TaskWorkflow, delivered bool) []workflowstore.TaskSlot {
				t.Helper()
				if got := taskAttemptIn(t, view, attemptID).Delivered; got != delivered {
					t.Fatalf("producer protected delivery = %t, want %t for %s#%d", got, delivered, repository, number)
				}
				var production []workflowstore.TaskSlot
				for _, slot := range view.Tasks {
					if slot.Key == checkKey {
						production = append(production, slot)
					}
					if slot.Role == "merger" && (slot.Ready || slot.LaunchReady || slot.Attempt != "") {
						t.Errorf("the stored pull opened an unexpected merger: %+v", slot)
					}
				}
				if delivered && (len(production) != 1 || !production[0].Ready) {
					t.Fatalf("production slots = %+v, want one ready slot for %s", production, checkKey)
				}
				if !delivered && slices.ContainsFunc(production, func(slot workflowstore.TaskSlot) bool {
					return slot.Ready || slot.LaunchReady || slot.Attempt != ""
				}) {
					t.Fatalf("production slots became runnable without a protected base: %+v", production)
				}
				return production
			}
			requireProduction(awaitingProof, baseKnown)
			response := close.close(t, close.daemon, uuid.NewString(), close.revision(t))
			if baseKnown {
				wantCloseRefused(t, response, apicode.CloseCheckPending, checkKey)
			} else {
				wantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work", "waiting for the protected merge")
			}

			seen := time.Now().UTC().Truncate(time.Microsecond)
			pull.BaseRef, pull.State, pull.MergeCommitSHA = base, "merged", merge
			pull.EventAt, pull.CheckedAt, pull.MergedAt = &seen, &seen, reportedMergeAt
			if tc.retainedBase == "" {
				pull.MergedAt = &seen
			}
			observe()
			confirmed := f.workflow(t)
			p := confirmed.Pull(repository, number)
			if p == nil || p.Head != head || p.Merge != merge || p.Base != base || !p.Protected || !taskAttemptIn(t, confirmed, attemptID).Delivered {
				t.Fatalf("the exact provider close did not deliver %s#%d at %s into %s: %+v", repository, number, merge, base, p)
			}
			var exact int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2
				and payload @> jsonb_build_object('repository', $3::text, 'number', $4::int,
					'head', $5::text, 'merge', $6::text, 'base', $7::text, 'state', 'merged', 'protected', true)`,
				issue, delivery.FinalizedEventType, repository, number, head, merge, base).Scan(&exact); err != nil || exact != 1 {
				t.Fatalf("exact protected provider finalizations = %d, want one: %v", exact, err)
			}
			production := requireProduction(confirmed, true)
			attempt := takeGeneratedRolesTask(t, f, production[0])
			worker := f.worker(t, "session-flow-merge-tester")
			binding := uuid.NewString()
			placement := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the production tester on the exact protected merge",
				f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
					"team_run": f.team, "session": worker.Token, "binding_id": binding,
					"repository": repository, "pull_request": number, "revision": merge, "readiness_revision": f.launchRevision(t, attempt),
				}), http.StatusOK)).Placement
			if placement == nil || placement.Repository != repository || placement.PullRequest != number || placement.Revision != merge {
				t.Fatalf("production launch placement = %+v, want %s#%d at %s", placement, repository, number, merge)
			}
			wantCloseRefused(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)), apicode.CloseCheckPending, checkKey)
			if close.events(t, "issue.closed") != 0 {
				t.Fatal("issuing the production work closed the issue before its report")
			}
		})
	}
}
