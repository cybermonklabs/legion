//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestWholeIssueDependencyRequiresTheAcceptedDeliverySubject(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	for _, example := range []struct {
		name    string
		changed bool
		carried bool
	}{
		{name: "exact reported head"},
		{name: "pull request advanced after the report", changed: true},
		{name: "merge gate proved the advanced head", changed: true, carried: true},
	} {
		t.Run(example.name, func(t *testing.T) {
			const repo = "acme/widgets"
			base := strings.Repeat("b", 40)
			tour := testserver.NewRouteTour(t)
			apitest.ActivateQualifiedNeedFixture(t, tour.Database)
			source := testserver.NewDependencyPlanIssue(t, tour, "deliver")
			source.ServeTaskPullIdentity(repo, 42)
			repositoryID, pullID := apitest.TestPullIDs(repo, 42)
			waiter := testserver.NewDependencyPlanIssue(t, tour, "wait")
			testserver.SetDefaultRepository(t, tour.Handler, core.LegionProjectOfForTest(source.Issue.Key), repo)
			ctx := t.Context()
			if _, err := tour.Database.Pool.Exec(ctx, `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, base); err != nil {
				t.Fatal(err)
			}
			producer := apitest.GraphTask("deliver")
			producer["merges"] = true
			apitest.WantStatus(t, "select a separately merging task", tour.Serve(source.Selection(t, uuid.NewString(), 2, producer)), http.StatusOK)
			apitest.WantStatus(t, "select a whole-issue need", tour.Serve(waiter.Selection(t, uuid.NewString(), 2,
				apitest.GraphTask("wait", "dispatch://"+source.Issue.Key))), http.StatusOK)
			wasReported := apitest.TaskWorkflowHead
			actual := wasReported
			if example.changed {
				actual = strings.Repeat("c", 40)
			}
			merge := strings.Repeat("d", 40)
			observePull := func(head, merged string) delivery.PullRequestHead {
				now := time.Now().UTC()
				pull := delivery.PullRequestHead{
					Repo: repo, Number: 42, HeadSHA: head, HeadRef: "work/delivery", BaseRef: "main",
					PullRepositoryID: repositoryID, PullRequestID: pullID,
					State: "open", IssueKey: &source.Issue.Key, AttributionComplete: true, AttributionSource: "title",
					VerifiedHeadRepository: repo, EventAt: &now, CheckedAt: &now,
				}
				if merged != "" {
					pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merged, &now
				}
				return pull
			}
			writePull := func(pull delivery.PullRequestHead, broker *events.Broker) {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(ctx, tour.Database.Pool, broker, pull); err != nil {
					t.Fatal(err)
				}
			}
			writePull(observePull(wasReported, ""), nil)
			team := uuid.NewString()
			key := testserver.SelectedDependencyTaskPath(t, source, "deliver")
			contract := testserver.NewTourContract(t)
			taken := apitest.WantStatus(t, "take original deliverable", source.Call(t, http.MethodPost,
				"/tasks/"+key+"/take", source.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), source.Revision(t, "deliver"))), http.StatusOK)
			contract.Hold(t, tour.RequireMounted(t, http.MethodPost, "/issues/{key}/tasks/{task}/take"), taken)
			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, taken)
			worker := source.Worker(t, "session-delivery-subject")
			binding := source.Confirm(t, grant.Attempt, team, worker)
			accepted := apitest.WantStatus(t, "accept the original reported commit", source.Submit(t, grant.Attempt, binding, worker, report.Facts{
				Summary: "Produced the deliverable", Commit: wasReported, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: 42},
			}), http.StatusOK)
			contract.Hold(t, tour.RequireMounted(t, http.MethodPut, "/issues/{key}/runs/{run}/reports"), accepted)
			receipt := apitest.DecodeBody[report.Receipt](t, accepted)
			if example.carried {
				writePull(observePull(actual, ""), nil)
				gate := api.NewGateReaderForTest(api.GateReaderFieldsForTest{S: tour.Served})
				snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), ctx, source.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				w := snapshot.TaskWorkflow
				evidence := *apiMoveDelivery.NewTaskGateResultForTest(apiMoveDelivery.TaskGateResultFieldsForTest{Snapshot: w, SourceTask: "deliver", Carried: []string{receipt.ID},
					Basis: w.EvidenceBasis(repo, 42, []string{receipt.ID})})
				if err := apiMoveDelivery.GateReaderRecordTaskCarryForTest(gate, ctx, source.Issue.Key, repo, 42, base, actual, evidence, true); err != nil {
					t.Fatalf("record the original report's checked head at the protected base: %v", err)
				}
			}
			landed := observePull(actual, merge)
			writePull(landed, nil)
			waiting := func() workflowstore.TaskSlot {
				t.Helper()
				for _, slot := range heldTaskWorkflow(t, contract, waiter.TaskWorkflowRig).Tasks {
					if slot.ID == "wait" && !slot.Cancelled {
						return slot
					}
				}
				t.Fatal("the selected waiting task is absent")
				return workflowstore.TaskSlot{}
			}
			if slot := waiting(); slot.Ready {
				t.Fatalf("a pull head without finalization released the whole-issue wait: %+v", slot)
			}
			writePull(landed, api.ServerDepsForTest(tour.Served).Events)
			finalized := testserver.DependencyEventAfter(t, tour, source.Issue.Key, delivery.FinalizedEventType, 0)
			var payload model.PullRequestFinalizedEventPayload
			if err := tour.Database.Pool.QueryRow(ctx, `select payload from events where id = $1`, finalized).Scan(&payload); err != nil ||
				payload != (model.PullRequestFinalizedEventPayload{
					Repository: repo, Number: 42, Head: actual, Merge: merge, Base: "main", State: "merged", Protected: true,
				}) {
				t.Fatalf("finalization %d = %+v, want the exact protected merge: %v", finalized, payload, err)
			}
			before := waiting()
			if example.changed && !example.carried {
				if before.Ready || len(before.DependencyInputs) != 0 {
					t.Fatalf("the unreported merged head %s released the wait for accepted commit %s: %+v", actual, wasReported, before)
				}
				return
			}
			if !before.Ready || len(before.DependencyInputs) != 1 || before.DependencyInputs[0].Attempt != grant.Attempt ||
				before.DependencyInputs[0].Revision != merge || before.DependencyInputs[0].Evidence != strconv.FormatInt(finalized, 10) {
				t.Fatalf("the exact protected delivery did not release the wait on attempt %s: %+v", grant.Attempt, before)
			}
			tx, err := tour.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := api.ServerDepsForTest(tour.Served).Events.Append(ctx, tx, core.OwnerEventForTest(core.IssueOwnerForTest(source.Issue.Key),
				delivery.FinalizedEventType, delivery.FinalizedEventActor, payload)); err != nil {
				t.Fatalf("store a replay of the real finalization: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if after := waiting(); !after.Ready || !slices.Equal(before.DependencyInputs, after.DependencyInputs) {
				t.Fatalf("identical replay changed the observed dependency from %+v to %+v", before.DependencyInputs, after.DependencyInputs)
			}
		})
	}
}

func TestTaskDependencyKeepsAcceptedLegacyPassUntilBlockersChange(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	legacyBlocker := rig.RouteTour.Issue(t)
	apitest.WantStatus(t, "finish an earlier blocker under the legacy board rules", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
		"/api/v2/issues/"+legacyBlocker.Key, map[string]string{"status": "done"}, "alice"), http.StatusOK)
	apitest.WantStatus(t, "declare the legacy prerequisite", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string][]string{"blocked_by": {legacyBlocker.Key}}), http.StatusOK)
	issue, attempt, binding := rig.Issue.Key, uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-legacy-blocked-work")
	rig.WriteStep(t, rig.Issue, attempt, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue))))
	apitest.WantStatus(t, "bind the earlier step launch", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
		report.Binding{Session: worker.Token, Start: 1, BindingID: binding}), http.StatusOK)
	accepted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept original work before import", rig.Submit(t, attempt, binding, worker,
		report.Facts{Summary: "Finished under the legacy dependency rule", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	importID, planID := uuid.NewString(), uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{apitest.GraphTask("change"), apitest.GraphTask("new-work")}},
		"attempts": []map[string]any{{"id": attempt, "task": "change", "team_run": uuid.NewString(), "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": map[string]any{"workspace": "issue", "place_key": "default/change"}}}}},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)
	check := func(pass, newWorkReady bool) {
		t.Helper()
		current := testserver.ReadDependencyWorkflow(t, rig)
		var found bool
		for _, got := range current.Attempts {
			if got.ID == attempt && got.Report != nil && got.Report.ID == accepted.ID && len(got.Definition.DependencyInputs) == 0 {
				found = true
				if got.PassStands != pass {
					t.Fatalf("legacy accepted attempt %s standing = %t, want %t (current=%t decision=%q)",
						attempt, got.PassStands, pass, got.Current, got.Decision)
				}
			}
		}
		if !found {
			t.Fatal("the actual accepted legacy receipt did not survive import")
		}
		found = false
		for _, slot := range current.Tasks {
			if slot.ID == "new-work" {
				found = true
				if slot.Ready != newWorkReady {
					t.Fatalf("new work ready = %t, want %t", slot.Ready, newWorkReady)
				}
			}
		}
		if !found {
			t.Fatal("the selected new task was missing")
		}
	}
	check(true, false)
	newBlocker := rig.RouteTour.Issue(t)
	apitest.WantStatus(t, "change the declared blocker after the accepted result", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string][]string{"blocked_by": {newBlocker.Key}}), http.StatusOK)
	check(false, false)
	apitest.WantStatus(t, "remove the changed blocker", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string][]string{"blocked_by": {}}), http.StatusOK)
	check(false, true)
}

func TestPlanDependencyNotifiesOnlyRetainedLocalWaiter(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	issue := testserver.NewDependencyPlanIssue(t, tour, "target", "unused", "wait", "leave", "independent")
	wait := apitest.GraphTask("wait", issue.Need("target"))
	leave := apitest.GraphTask("leave", issue.Need("unused"))
	independent := apitest.GraphTask("independent")
	apitest.WantStatus(t, "select two same-issue qualified waits", tour.Serve(issue.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("target"), apitest.GraphTask("unused"), wait, leave, independent)), http.StatusOK)
	path := testserver.SelectedDependencyTaskPath(t, issue, "independent")
	team := uuid.NewString()
	held := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "hold independent work", issue.Call(t, http.MethodPost,
		"/tasks/"+path+"/take", issue.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), issue.Revision(t, "independent"))), http.StatusOK))
	apitest.WantStatus(t, "remove both targets and one consumer", tour.Serve(issue.Selection(t, uuid.NewString(), 3, wait, independent)), http.StatusOK)
	current := testserver.ReadDependencyWorkflow(t, issue.TaskWorkflowRig)
	seen := make(map[string]bool)
	for _, slot := range current.Tasks {
		seen[slot.ID] = true
		switch slot.ID {
		case "wait":
			if slot.Ready || slot.Cancelled {
				t.Fatalf("the surviving local consumer did not stay waiting: %+v", slot)
			}
		case "independent":
			if slot.Attempt != held.Attempt || slot.TeamRun != team || slot.Cancelled || !slot.LaunchReady {
				t.Fatalf("the independent grant changed during target removal: %+v", slot)
			}
		}
	}
	if !seen["wait"] || !seen["independent"] {
		t.Fatalf("selected waiter or independent grant missing from snapshot: %v", seen)
	}
	var notices []string
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(e.payload->>'body'), '{}'::text[])
		from events e join delivery_intents d on d.event_id = e.id
		where e.issue_key = $1 and e.type = 'comment.created' and d.target = $2
	`, issue.Issue.Key, "role:"+core.LegionRoleTokenOfForTest(issue.Issue.Key, "architect")).Scan(&notices); err != nil ||
		len(notices) != 1 || !strings.Contains(notices[0], issue.Need("target")) || strings.Contains(notices[0], issue.Need("unused")) {
		t.Fatalf("durable notices = %v, err=%v, want one for the retained dependency on %s", notices, err, issue.Need("target"))
	}
}

func heldTaskWorkflow(t *testing.T, contract *testserver.TourContract, rig testserver.TaskWorkflowRig) workflowstore.TaskWorkflow {
	t.Helper()
	response := apitest.WantStatus(t, "read the issue's task workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
	contract.Hold(t, rig.RequireMounted(t, http.MethodGet, "/issues/{key}/workflow"), response)
	return *apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, response).TaskWorkflow
}
