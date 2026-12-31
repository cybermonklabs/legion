//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDeliveryInputsWakeTheProjectWhoseBlockerInheritsRank(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	handler, database := tour.Handler, tour.Database
	owner := apitest.RankOrderIssues(t, handler, database, "CORE", "m", "z")
	middle := apitest.RankOrderIssues(t, handler, database, "MID", "y")[0]
	lender := apitest.RankOrderIssues(t, handler, database, "SIDE", "a")[0]
	apitest.SeedExec(t, database, "the upstream issues in todo", `update issues set status = 'todo' where key = any($1)`, owner)
	apitest.PatchRankOrderIssue(t, handler, middle, map[string]any{"needs_add": []string{owner[1]}})
	apitest.PatchRankOrderIssue(t, handler, lender, map[string]any{"needs_add": []string{middle}})
	testserver.RequirePublishedOrder(t, handler, database, "the transitive dependency", "CORE", 1, owner[1], owner[0])
	apitest.EnablePlannedBlockerDelivery(t, database)
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: middle}, Daemon: testserver.OutageByItsDaemon(t, tour, "MID", nil).As}
	rig.ServeTaskPullIdentity(apitest.CloseRepo, 71)
	testserver.SetDefaultRepository(t, handler, "MID", apitest.CloseRepo)
	one := map[string]any{"id": "one", "role": "implementer", "merges": true}
	rig.SetPlan(t, one)
	revision := func() int64 {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/rank-order", nil, "alice")
		return apitest.DecodeBody[api.ProjectRankOrderAnswerForTest](t, apitest.WantStatus(t, "the upstream order", response, http.StatusOK)).Revision
	}
	before := revision()
	apitest.SeedExec(t, database, "bind the selected first task without editing its slot", `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		select $1, 71, issue_key, task_key from workflow_task_slots
		where issue_key = $2 and task_key = 'default/one' and merges and not cancelled`, apitest.CloseRepo, middle)
	if after := revision(); after <= before {
		t.Fatalf("the binding changed the upstream revision from %d to %d, want it advanced", before, after)
	}
	now := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, api.ServerDepsForTest(tour.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.CloseRepo, Number: 71, HeadSHA: apitest.HeadCommit, HeadRef: "legion/work", BaseRef: "main", State: "merged",
		IssueKey: &middle, AttributionSource: "title", AttributionComplete: true, Title: "A protected change",
		URL: "https://github.com/acme/widgets/pull/71", MergeCommitSHA: apitest.BaseMergeCommit, MergedAt: &now,
		VerifiedHeadRepository: apitest.CloseRepo, EventAt: &now, CheckedAt: &now,
	})); err != nil {
		t.Fatal(err)
	}
	checkFinalization := func(after int64, wantProtected bool) int64 {
		t.Helper()
		id := testserver.DependencyEventAfter(t, tour, middle, delivery.FinalizedEventType, after)
		var fact model.PullRequestFinalizedEventPayload
		if err := database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, id).Scan(&fact); err != nil ||
			fact.Repository != apitest.CloseRepo || fact.Number != 71 || fact.Head != apitest.HeadCommit || fact.Merge != apitest.BaseMergeCommit ||
			fact.State != "merged" || fact.Base != "main" || fact.Protected != wantProtected {
			t.Fatalf("finalization %d = %+v, want the exact merge with protected=%t: %v", id, fact, wantProtected, err)
		}
		return id
	}
	finalized := checkFinalization(0, true)
	testserver.RunTaskDependencyOutbox(t, tour)
	wait := func(count int, what string, expected ...string) {
		t.Helper()
		testwait.Until(t, what, func() (bool, bool) {
			var seen int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where project_key = 'CORE'
				and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object' and published_at is not null`).Scan(&seen); err != nil {
				t.Fatal(err)
			}
			return seen >= count, seen >= count
		})
		testserver.RequirePublishedOrder(t, handler, database, what, "CORE", count, expected...)
	}
	wait(2, "the protected merge", owner[0], owner[1])
	two := map[string]any{"id": "two", "role": "implementer", "merges": true}
	apitest.WantStatus(t, "select the plan with a second planned merge", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
		map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{one, two}}), http.StatusOK)
	if recorded := apitest.PlanEventsOf(t, database, middle); len(recorded) != 2 {
		t.Fatalf("found %d committed plan.recorded events for %s, want two (%+v)", len(recorded), middle, recorded)
	}
	wait(3, "the second planned merge", owner[1], owner[0])
	apitest.SeedExec(t, database, "the second integration was cancelled", `update workflow_task_slots set cancelled = true where issue_key = $1 and task_id = 'two'`, middle)
	wait(4, "the cancellation", owner[0], owner[1])
	rig.Github.Answer(http.MethodGet, "/repos/"+apitest.CloseRepo, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"id": apitest.TestRepositoryIDOf(apitest.CloseRepo), "full_name": apitest.CloseRepo, "default_branch": "other"})
	})
	apitest.SeedExec(t, database, "age the stored default branch past the refresh interval",
		`update repository_default_branches set read_at = now() - interval '2 hours' where repo = $1`, apitest.CloseRepo)
	if err := delivery.RefreshRepositoryBranches(t.Context(), database.Pool, api.ServerDepsForTest(tour.Served).Events, api.ServerDepsForTest(tour.Served).GitHub); err != nil {
		t.Fatalf("refresh the changed default branch: %v", err)
	}
	checkFinalization(finalized, false)
	wait(5, "the protected base change", owner[1], owner[0])
}

func TestJoinedTerminalFinalizationWakesTheOriginalIssue(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	original, containing, other := tour.Issue(t).Key, tour.Issue(t).Key, tour.Issue(t).Key
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(containing))
	apitest.WantStatus(t, "the original project does not read the containing issue",
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+containing, nil, "bob"), http.StatusNotFound)
	apitest.SeedExec(t, tour.Database, "the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.CloseRepo, apitest.HeadCommit)
	apitest.SeedJoinedPulls(t, tour.Database, original, &containing, true)
	apitest.FinishJoinedPull(t, tour.Database)
	client := testserver.RunTaskDependencyOutbox(t, tour)

	terminal := model.PullRequestFinalizedEventPayload{
		Repository: apitest.CloseRepo, Number: 1360, Head: apitest.IntegrationCommit, Merge: apitest.MergeCommit,
		State: "merged", Base: "main", Protected: true,
	}
	var wrong model.Event
	if err := pgx.BeginFunc(t.Context(), tour.Database.Pool, func(tx pgx.Tx) error {
		var err error
		wrong, err = api.ServerDepsForTest(tour.Served).Events.Append(t.Context(), tx, core.OwnerEventForTest(core.IssueOwnerForTest(other),
			delivery.FinalizedEventType, delivery.FinalizedEventActor, terminal))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), wrong.ID, nil)

	after := apitest.EventHead(t, tour.Database)
	at := time.Now().UTC()
	pull := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: terminal.Repository, Number: terminal.Number, HeadSHA: terminal.Head, HeadRef: "legion/join",
		BaseRef: terminal.Base, State: terminal.State, MergeCommitSHA: terminal.Merge,
		IssueKey: &containing, AttributionComplete: true, AttributionSource: "title",
		VerifiedHeadRepository: apitest.CloseRepo, MergedAt: &at, EventAt: &at, CheckedAt: &at,
	})
	if err := delivery.UpsertPullRequestHead(t.Context(), tour.Database.Pool, api.ServerDepsForTest(tour.Served).Events, pull); err != nil {
		t.Fatal(err)
	}
	id := testserver.DependencyEventAfter(t, tour, containing, delivery.FinalizedEventType, after)
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), id, map[string]string{original: core.LegionProjectOfForTest(original)})
}

func TestTaskMutationWakesDependentIssues(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	project, foreign := tour.Project(t), tour.Project(t)
	parent := apitest.CreateAtCutIssue(t, tour.Handler, project, "Parent waiting for its child", nil)
	child := apitest.CreateAtCutIssue(t, tour.Handler, project, "Child with work", map[string]any{"parent": parent})
	direct := apitest.CreateAtCutIssue(t, tour.Handler, foreign, "Issue blocked by the child and parent", map[string]any{
		"blocked_by": []string{child, parent},
	})
	throughParent := apitest.CreateAtCutIssue(t, tour.Handler, project, "Issue blocked only by the parent", map[string]any{
		"blocked_by": []string{parent},
	})
	unrelated := apitest.CreateAtCutIssue(t, tour.Handler, project, "Issue with no dependency", nil)
	unrelatedTopic := contracts.DispatchIssueSubject(project, unrelated, "issue.created")
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: child}, Daemon: testserver.OutageByItsDaemon(t, tour, project, nil).As}
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "consumer", "role": "implementer", "needs": []string{"work"}})
	snapshot := rig.Snapshot(t)
	consumerWaiting := false
	for _, task := range snapshot.Tasks {
		if task.ID == "consumer" {
			consumerWaiting = !task.Ready
		}
	}
	if !consumerWaiting {
		t.Fatalf("the authored consumer should wait for work, got %+v", snapshot.Tasks)
	}

	const dependentChange = "workflow.task.dependency_changed"
	waitingIssues := map[string]string{
		contracts.DispatchIssueSubject(project, parent, dependentChange):        parent,
		contracts.DispatchIssueSubject(foreign, direct, dependentChange):        direct,
		contracts.DispatchIssueSubject(project, throughParent, dependentChange): throughParent,
	}
	publisher := &apitest.RecordingOutboxPublisher{}
	testserver.RunOutboxBeside(t, (*api.ServerDepsForTest(tour.Served)), publisher)
	waitForPublished := func(id int64) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("publication of Dispatch event %d", id), func() (bool, bool) {
			var published bool
			if err := tour.Database.Pool.QueryRow(t.Context(), "select published_at is not null from events where id = $1", id).Scan(&published); err != nil {
				t.Fatalf("read publication of event %d: %v", id, err)
			}
			return published, published
		})
	}
	var unrelatedCreated int64
	if err := tour.Database.Pool.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = 'issue.created'`, unrelated).Scan(&unrelatedCreated); err != nil {
		t.Fatal(err)
	}
	waitForPublished(unrelatedCreated)
	if _, seen := publisher.QuietOf(t, unrelatedCreated)[unrelatedTopic]; !seen {
		t.Fatalf("the outbox never showed the unrelated issue's own creation on %s", unrelatedTopic)
	}

	assertChange := func(after int64, kind string) {
		t.Helper()
		var ids []int64
		if err := tour.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(id order by id), '{}')
			from events where issue_key = $1 and type = $2 and id > $3`, child, kind, after).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		if len(ids) != 1 {
			t.Fatalf("%s committed %d source events after %d, want one: %v", kind, len(ids), after, ids)
		}
		waitForPublished(ids[0])
		eventID := fmt.Sprintf("dispatch-%d", ids[0])
		publisher.Mu.Lock()
		items := slices.Clone(publisher.Items)
		publisher.Mu.Unlock()
		wants := []string{contracts.LegacyDispatchIssueSubject(child, kind), contracts.DispatchIssueSubject(project, child, kind)}
		for topic := range waitingIssues {
			wants = append(wants, topic)
		}
		var seen []string
		keys := make(map[string]string)
		for _, item := range items {
			if item.EventID != eventID {
				continue
			}
			seen = append(seen, item.Topic)
			if target, waiting := waitingIssues[item.Topic]; waiting {
				var wake struct {
					ID       int64  `json:"id"`
					IssueKey string `json:"issue_key"`
					Seq      int64  `json:"seq"`
					Type     string `json:"type"`
				}
				if err := json.Unmarshal([]byte(item.Payload), &wake); err != nil {
					t.Fatal(err)
				}
				if wake.ID != ids[0] || wake.IssueKey != target || wake.Type != dependentChange || wake.Seq != 1 || item.SourceSession != "" {
					t.Errorf("the wake for %s did not carry just its target and source event identity: %+v", target, item)
				}
				if other, duplicate := keys[item.DedupeKey]; duplicate {
					t.Errorf("%s and %s share dedupe key %q", other, item.Topic, item.DedupeKey)
				}
				keys[item.DedupeKey] = item.Topic
			}
		}
		slices.Sort(wants)
		slices.Sort(seen)
		if !slices.Equal(seen, wants) {
			t.Errorf("published %s %d to %v, want %v", kind, ids[0], seen, wants)
		}
		receipts := apitest.PublishedDestinations(t, tour.Database, ids[0])
		for _, topic := range seen {
			if !slices.Contains(receipts, topic) {
				t.Errorf("source event %d has no publication receipt for %s", ids[0], topic)
			}
		}
	}

	team := uuid.NewString()
	after := apitest.EventHead(t, tour.Database)
	attempt := rig.Take(t, "work", team)
	assertChange(after, report.TaskChangedEvent)

	after = apitest.EventHead(t, tour.Database)
	apitest.WantStatus(t, "reject a close for the wrong attempt", rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon,
		map[string]any{"team_run": team, "attempt": uuid.NewString()}), http.StatusConflict)
	var changed bool
	if err := tour.Database.Pool.QueryRow(t.Context(), `select exists(select 1 from events where issue_key = $1 and type = $2 and id > $3)`,
		child, report.TaskChangedEvent, after).Scan(&changed); err != nil || changed {
		t.Fatalf("wrong attempt unexpectedly produced a task change: %t, %v", changed, err)
	}

	apitest.WantStatus(t, "close the held task", rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon,
		map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK)
	assertChange(after, report.TaskChangedEvent)

	after = apitest.EventHead(t, tour.Database)
	finalization := finalizeTaskDependencySource(t, tour, child)
	assertChange(after, finalization.Type)

	after = apitest.EventHead(t, tour.Database)
	apitest.AsOfWrite(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "done"}, "alice")
	assertChange(after, "issue.closed")
}

func TestSelectedTaskDependenciesWakeCurrentConsumer(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.NewDependencyPlanIssue(t, tour, "work")
	qualified := testserver.NewDependencyPlanIssue(t, tour, "wait")
	historical := testserver.NewDependencyPlanIssue(t, tour, "wait")
	project := core.LegionProjectOfForTest(source.Issue.Key)
	foreign := core.LegionProjectOfForTest(qualified.Issue.Key)
	parent := apitest.CreateAtCutIssue(t, tour.Handler, project, "Parent delegating work", nil)
	apitest.WantStatus(t, "attach the original child", source.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parent}), http.StatusOK)
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = source.Issue.Key
	parentRig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: parent}, Daemon: source.Daemon}
	parentRig.SetPlan(t, delegate)
	blocker := apitest.CreateAtCutIssue(t, tour.Handler, foreign, "Issue blocked by the child and parent", map[string]any{
		"blocked_by": []string{source.Issue.Key, parent},
	})
	apitest.WantStatus(t, "select the older consumer", tour.Serve(historical.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("wait", source.Need("work")))), http.StatusOK)

	team := uuid.NewString()
	taskPath := testserver.SelectedDependencyTaskPath(t, source, "work")
	take := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the original child task", source.Call(t, http.MethodPost,
		"/tasks/"+taskPath+"/take", source.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), source.Revision(t, "work"))), http.StatusOK))
	worker := source.Worker(t, "session-0123456789abcdef")
	binding := source.Confirm(t, take.Attempt, team, worker)
	after := apitest.EventHead(t, tour.Database)
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the original child's report", source.Submit(t, take.Attempt, binding, worker,
		report.Facts{Summary: "Original child evidence", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("source report = %+v, want an accepted report", receipt)
	}
	var reported int64
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select id from events where issue_key = $1 and type = $2 and id > $3 and payload->>'receipt' = $4
	`, source.Issue.Key, report.Event, after, receipt.ID).Scan(&reported); err != nil {
		t.Fatalf("find the source's accepted report event: %v", err)
	}

	apitest.WantStatus(t, "retire the earlier consumer before publication", tour.Serve(historical.Selection(t, uuid.NewString(), 3,
		apitest.GraphTask("wait"))), http.StatusOK)
	apitest.WantStatus(t, "select the foreign qualified task consumer after the source report", tour.Serve(qualified.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("wait", source.Need("work")))), http.StatusOK)
	client := testserver.RunTaskDependencyOutbox(t, tour)
	recipients := map[string]string{parent: project, blocker: foreign, qualified.Issue.Key: foreign}
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), reported, recipients)

	after = apitest.EventHead(t, tour.Database)
	planID := uuid.NewString()
	selectPlan := func() {
		t.Helper()
		apitest.WantStatus(t, "select a new source plan", tour.Serve(source.Selection(t, planID, 2, apitest.GraphTask("work"))), http.StatusOK)
	}
	selectPlan()
	// No issue owns a plan's plan.recorded: the wake source is found by the issue its payload names.
	// The record goes out on the record family alone, so it also wakes the plan's own issue, which
	// an event the issue owns, as the report above and the finalization below, never does.
	recorded := planEventAfter(t, tour, source.Issue.Key, after)
	planRecipients := maps.Clone(recipients)
	planRecipients[source.Issue.Key] = project
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), recorded, planRecipients)
	selectPlan()
	if again := planEventAfter(t, tour, source.Issue.Key, after); again != recorded {
		t.Fatalf("replaying the plan write created a new source event %d after %d", again, recorded)
	}

	apitest.WantStatus(t, "select a qualified whole-issue need", tour.Serve(qualified.Selection(t, uuid.NewString(), 3,
		apitest.GraphTask("wait", "dispatch://"+source.Issue.Key))), http.StatusOK)
	if err := pgx.BeginFunc(t.Context(), tour.Database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(tour.Served).Events, project, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("make the source project private after selection: %v", err)
	}
	var beforeSequence int
	if err := tour.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, qualified.Issue.Key).Scan(&beforeSequence); err != nil {
		t.Fatal(err)
	}
	finalization := finalizeTaskDependencySource(t, tour, source.Issue.Key)
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), finalization.ID, recipients)
	var afterSequence int
	if err := tour.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, qualified.Issue.Key).Scan(&afterSequence); err != nil || afterSequence <= beforeSequence {
		t.Fatalf("target reconciliation did not advance its issue history: before=%d after=%d %v", beforeSequence, afterSequence, err)
	}
	stale := qualified.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"title": "stale target edit", "expected_sequence": beforeSequence,
	})
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"code":"ISSUE_CHANGED"`) {
		t.Fatalf("target reconciliation left a stale conditional write valid: %d %s", stale.Code, stale.Body.String())
	}
}

//nolint:paralleltest // The staged writer setting is process-wide.
func TestRemovedDependencyNotifiesTheRetainedPlanHolder(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	producer := testserver.NewDependencyPlanIssue(t, tour, "target", "retained")
	waiting := testserver.NewDependencyPlanIssue(t, tour, "wait")
	testserver.SetDefaultRepository(t, tour.Handler, core.LegionProjectOfForTest(waiting.Issue.Key), "acme/source")
	apitest.WantStatus(t, "bind the original target", tour.Serve(waiting.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("wait", producer.Need("target")))), http.StatusOK)
	holder, team := testserver.ActiveTaskTeam(t, tour)
	before := testserver.ReadDependencyWorkflow(t, waiting.TaskWorkflowRig)
	start := apitest.EventHead(t, tour.Database)
	take := apitest.OutsideTaskTakeBody(holder.Issue.Key, team, before.PlanCustody.ReadinessRevision, "acme/source", "planner")
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the waiting issue's existing plan", waiting.Call(t, http.MethodPost,
		"/tasks/@plan/take", holder.Daemon, take), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("the foreign plan grant does not identify the taking team: %+v", grant)
	}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(holder.Issue.Key))
	client := testserver.RunTaskDependencyOutbox(t, tour)
	taken := testserver.DependencyEventAfter(t, tour, waiting.Issue.Key, report.TaskChangedEvent, start)
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), taken, map[string]string{holder.Issue.Key: core.LegionProjectOfForTest(holder.Issue.Key)})
	replayed := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "replay the plan take", waiting.Call(t, http.MethodPost,
		"/tasks/@plan/take", holder.Daemon, take), http.StatusOK))
	if replayed != grant {
		t.Fatalf("replayed plan grant = %+v, want %+v", replayed, grant)
	}
	held := testserver.ReadDependencyWorkflow(t, waiting.TaskWorkflowRig).PlanCustody
	if held.Attempt != grant.Attempt || held.LaunchReady {
		t.Fatalf("expected the retained plan grant without planner launch eligibility: %+v", held)
	}
	observation := apitest.WithFields(apitest.TakeTaskBody(team, uuid.NewString(), held.ReadinessRevision), map[string]any{
		"team_issue": holder.Issue.Key, "architect_session": take["architect_session"], "held_attempt": grant.Attempt,
	})
	observed := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "observe the held plan grant", waiting.Call(t, http.MethodPost,
		"/tasks/@plan/take", holder.Daemon, observation), http.StatusOK))
	if observed != grant {
		t.Fatalf("observed plan grant = %+v, want %+v", observed, grant)
	}
	if replay := testserver.DependencyEventAfter(t, tour, waiting.Issue.Key, report.TaskChangedEvent, start); replay != taken {
		t.Fatalf("replaying grant %s produced another wake source %d", grant.Attempt, replay)
	}

	planID := uuid.NewString()
	for range 2 {
		apitest.WantStatus(t, "remove the target", tour.Serve(producer.Selection(t, planID, 2, apitest.GraphTask("retained"))), http.StatusOK)
	}
	type notice struct{ Issue, Target string }
	rows, err := tour.Database.Pool.Query(t.Context(), `
		select e.issue_key, d.target
		from events e join delivery_intents d on d.event_id = e.id
		where e.issue_key = any($1) and e.type = 'comment.created' and e.id > $2
		  and e.payload->>'body' like '%' || $3 || '%'
		order by e.id
	`, []string{waiting.Issue.Key, holder.Issue.Key}, taken, producer.Need("target"))
	if err != nil {
		t.Fatal(err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[notice])
	if err != nil {
		t.Fatal(err)
	}
	want := notice{Issue: holder.Issue.Key, Target: "role:" + api.LegionRoleTokenOfForTest(holder.Issue.Key, "architect")}
	if len(notices) != 1 || notices[0] != want {
		t.Fatalf("the removal left durable notices %+v, want one on the private team's own issue to the original grant holder's architect %+v", notices, want)
	}
	current := testserver.ReadDependencyWorkflow(t, waiting.TaskWorkflowRig)
	if current.PlanCustody.Attempt != grant.Attempt || len(current.Tasks) != 1 || current.Tasks[0].Ready {
		t.Fatalf("target removal changed retained custody or released the waiting task: %+v", current.TaskWorkflow)
	}
}

// planEventAfter answers the one plan.recorded about issue committed after the event id after. No
// issue owns a plan's plan.recorded, so it is found by the issue its payload names (planEventsOf),
// not by issue_key as dependencyEventAfter finds an issue's own event.
func planEventAfter(t *testing.T, tour *testserver.RouteTour, issue string, after int64) int64 {
	t.Helper()
	var ids []int64
	for _, row := range apitest.PlanEventsOf(t, tour.Database, issue) {
		if row.ID > after {
			ids = append(ids, row.ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("found %d committed %s events about %s after %d, want one (%v)", len(ids), model.PlanRecordedEventType, issue, after, ids)
	}
	return ids[0]
}

func finalizeTaskDependencySource(t *testing.T, tour *testserver.RouteTour, child string) model.Event {
	t.Helper()
	var finalization model.Event
	if err := pgx.BeginFunc(t.Context(), tour.Database.Pool, func(tx pgx.Tx) error {
		var err error
		finalization, err = api.ServerDepsForTest(tour.Served).Events.Append(t.Context(), tx, core.OwnerEventForTest(core.IssueOwnerForTest(child),
			"pull_request.finalized", model.Actor{Kind: "system", ID: "delivery"},
			model.PullRequestFinalizedEventPayload{
				Repository: "acme/widgets", Number: 7, Base: "main", State: "merged", Protected: true,
				Head: apitest.TaskWorkflowHead, Merge: "fedcba9876543210fedcba9876543210fedcba98",
			},
		))
		return err
	}); err != nil {
		t.Fatalf("commit the attributed pull request's finalization event: %v", err)
	}
	api.ServerPublishForTest(tour.Served, t.Context(), finalization)
	return finalization
}
