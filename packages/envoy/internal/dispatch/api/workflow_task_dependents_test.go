package api

import (
	"context"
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
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDeliveryInputsWakeTheProjectWhoseBlockerInheritsRank(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	handler, database := tour.handler, tour.database
	owner := rankOrderIssues(t, handler, database, "CORE", "m", "z")
	middle := rankOrderIssues(t, handler, database, "MID", "y")[0]
	lender := rankOrderIssues(t, handler, database, "SIDE", "a")[0]
	seedExec(t, database, "the upstream issues in todo", `update issues set status = 'todo' where key = any($1)`, owner)
	patchRankOrderIssue(t, handler, middle, map[string]any{"needs_add": []string{owner[1]}})
	patchRankOrderIssue(t, handler, lender, map[string]any{"needs_add": []string{middle}})
	requirePublishedOrder(t, handler, database, "the transitive dependency", "CORE", 1, owner[1], owner[0])
	enablePlannedBlockerDelivery(t, database)
	rig := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: middle}, daemon: outageByItsDaemon(t, tour, "MID", nil).As}
	rig.serveTaskPullIdentity(closeRepo, 71)
	setDefaultRepository(t, handler, "MID", closeRepo)
	one := map[string]any{"id": "one", "role": "implementer", "merges": true}
	rig.setPlan(t, one)
	revision := func() int64 {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/rank-order", nil, "alice")
		return decodeBody[projectRankOrderAnswer](t, wantStatus(t, "the upstream order", response, http.StatusOK)).Revision
	}
	before := revision()
	seedExec(t, database, "bind the selected first task without editing its slot", `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		select $1, 71, issue_key, task_key from workflow_task_slots
		where issue_key = $2 and task_key = 'default/one' and merges and not cancelled`, closeRepo, middle)
	if after := revision(); after <= before {
		t.Fatalf("the binding changed the upstream revision from %d to %d, want it advanced", before, after)
	}
	now := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, tour.served.deps.Events, withTestPullIDs(delivery.PullRequestHead{
		Repo: closeRepo, Number: 71, HeadSHA: headCommit, HeadRef: "legion/work", BaseRef: "main", State: "merged",
		IssueKey: &middle, AttributionSource: "title", AttributionComplete: true, Title: "A protected change",
		URL: "https://github.com/acme/widgets/pull/71", MergeCommitSHA: baseMergeCommit, MergedAt: &now,
		VerifiedHeadRepository: closeRepo, EventAt: &now, CheckedAt: &now,
	})); err != nil {
		t.Fatal(err)
	}
	checkFinalization := func(after int64, wantProtected bool) int64 {
		t.Helper()
		id := dependencyEventAfter(t, tour, middle, delivery.FinalizedEventType, after)
		var fact delivery.PullRequestFinalizedEventPayload
		if err := database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, id).Scan(&fact); err != nil ||
			fact.Repository != closeRepo || fact.Number != 71 || fact.Head != headCommit || fact.Merge != baseMergeCommit ||
			fact.State != "merged" || fact.Base != "main" || fact.Protected != wantProtected {
			t.Fatalf("finalization %d = %+v, want the exact merge with protected=%t: %v", id, fact, wantProtected, err)
		}
		return id
	}
	finalized := checkFinalization(0, true)
	runTaskDependencyOutbox(t, tour)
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
		requirePublishedOrder(t, handler, database, what, "CORE", count, expected...)
	}
	wait(2, "the protected merge", owner[0], owner[1])
	two := map[string]any{"id": "two", "role": "implementer", "merges": true}
	wantStatus(t, "select the plan with a second planned merge", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon,
		map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{one, two}}), http.StatusOK)
	if recorded := planEventsOf(t, database, middle); len(recorded) != 2 {
		t.Fatalf("found %d committed plan.recorded events for %s, want two (%+v)", len(recorded), middle, recorded)
	}
	wait(3, "the second planned merge", owner[1], owner[0])
	seedExec(t, database, "the second integration was cancelled", `update workflow_task_slots set cancelled = true where issue_key = $1 and task_id = 'two'`, middle)
	wait(4, "the cancellation", owner[0], owner[1])
	rig.github.answer(http.MethodGet, "/repos/"+closeRepo, func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"id": testRepositoryIDOf(closeRepo), "full_name": closeRepo, "default_branch": "other"})
	})
	seedExec(t, database, "age the stored default branch past the refresh interval",
		`update repository_default_branches set read_at = now() - interval '2 hours' where repo = $1`, closeRepo)
	if err := delivery.RefreshRepositoryBranches(t.Context(), database.Pool, tour.served.deps.Events, tour.served.deps.GitHub); err != nil {
		t.Fatalf("refresh the changed default branch: %v", err)
	}
	checkFinalization(finalized, false)
	wait(5, "the protected base change", owner[1], owner[0])
}

func TestJoinedTerminalFinalizationWakesTheOriginalIssue(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	original, containing, other := tour.issue(t).Key, tour.issue(t).Key, tour.issue(t).Key
	makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(containing))
	wantStatus(t, "the original project does not read the containing issue",
		dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/issues/"+containing, nil, "bob"), http.StatusNotFound)
	seedExec(t, tour.database, "the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, closeRepo, headCommit)
	seedJoinedPulls(t, tour.database, original, &containing, true)
	finishJoinedPull(t, tour.database)
	client := runTaskDependencyOutbox(t, tour)

	terminal := delivery.PullRequestFinalizedEventPayload{
		Repository: closeRepo, Number: 1360, Head: integrationCommit, Merge: mergeCommit,
		State: "merged", Base: "main", Protected: true,
	}
	var wrong model.Event
	if err := pgx.BeginFunc(t.Context(), tour.database.Pool, func(tx pgx.Tx) error {
		var err error
		wrong, err = tour.served.deps.Events.Append(t.Context(), tx, issueOwner(other).event(
			delivery.FinalizedEventType, delivery.FinalizedEventActor, terminal))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertTaskDependencyReceipts(t, tour, client.JS(), wrong.ID, nil)

	after := eventHead(t, tour.database)
	at := time.Now().UTC()
	pull := withTestPullIDs(delivery.PullRequestHead{
		Repo: terminal.Repository, Number: terminal.Number, HeadSHA: terminal.Head, HeadRef: "legion/join",
		BaseRef: terminal.Base, State: terminal.State, MergeCommitSHA: terminal.Merge,
		IssueKey: &containing, AttributionComplete: true, AttributionSource: "title",
		VerifiedHeadRepository: closeRepo, MergedAt: &at, EventAt: &at, CheckedAt: &at,
	})
	if err := delivery.UpsertPullRequestHead(t.Context(), tour.database.Pool, tour.served.deps.Events, pull); err != nil {
		t.Fatal(err)
	}
	id := dependencyEventAfter(t, tour, containing, delivery.FinalizedEventType, after)
	assertTaskDependencyReceipts(t, tour, client.JS(), id, map[string]string{original: legionProjectOf(original)})
}

func TestTaskMutationWakesDependentIssues(t *testing.T) {
	tour := newRouteTour(t)
	project, foreign := tour.project(t), tour.project(t)
	parent := createAtCutIssue(t, tour.handler, project, "Parent waiting for its child", nil)
	child := createAtCutIssue(t, tour.handler, project, "Child with work", map[string]any{"parent": parent})
	direct := createAtCutIssue(t, tour.handler, foreign, "Issue blocked by the child and parent", map[string]any{
		"blocked_by": []string{child, parent},
	})
	throughParent := createAtCutIssue(t, tour.handler, project, "Issue blocked only by the parent", map[string]any{
		"blocked_by": []string{parent},
	})
	unrelated := createAtCutIssue(t, tour.handler, project, "Issue with no dependency", nil)
	unrelatedTopic := contracts.DispatchIssueSubject(project, unrelated, "issue.created")
	rig := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: child}, daemon: outageByItsDaemon(t, tour, project, nil).As}
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "consumer", "role": "implementer", "needs": []string{"work"}})
	snapshot := rig.snapshot(t)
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
	publisher := &recordingOutboxPublisher{}
	runOutboxBeside(t, tour.served.deps, publisher)
	waitForPublished := func(id int64) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("publication of Dispatch event %d", id), func() (bool, bool) {
			var published bool
			if err := tour.database.Pool.QueryRow(t.Context(), "select published_at is not null from events where id = $1", id).Scan(&published); err != nil {
				t.Fatalf("read publication of event %d: %v", id, err)
			}
			return published, published
		})
	}
	var unrelatedCreated int64
	if err := tour.database.Pool.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = 'issue.created'`, unrelated).Scan(&unrelatedCreated); err != nil {
		t.Fatal(err)
	}
	waitForPublished(unrelatedCreated)
	if _, seen := publisher.quietOf(t, unrelatedCreated)[unrelatedTopic]; !seen {
		t.Fatalf("the outbox never showed the unrelated issue's own creation on %s", unrelatedTopic)
	}

	assertChange := func(after int64, kind string) {
		t.Helper()
		var ids []int64
		if err := tour.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(id order by id), '{}')
			from events where issue_key = $1 and type = $2 and id > $3`, child, kind, after).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		if len(ids) != 1 {
			t.Fatalf("%s committed %d source events after %d, want one: %v", kind, len(ids), after, ids)
		}
		waitForPublished(ids[0])
		eventID := fmt.Sprintf("dispatch-%d", ids[0])
		publisher.mu.Lock()
		items := slices.Clone(publisher.items)
		publisher.mu.Unlock()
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
				if wake.ID != ids[0] || wake.IssueKey != target || wake.Type != dependentChange || wake.Seq != 0 || item.SourceSession != "" {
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
		receipts := publishedDestinations(t, tour.database, ids[0])
		for _, topic := range seen {
			if !slices.Contains(receipts, topic) {
				t.Errorf("source event %d has no publication receipt for %s", ids[0], topic)
			}
		}
	}

	team := uuid.NewString()
	after := eventHead(t, tour.database)
	attempt := rig.take(t, "work", team)
	assertChange(after, report.TaskChangedEvent)

	after = eventHead(t, tour.database)
	wantStatus(t, "reject a close for the wrong attempt", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon,
		map[string]any{"team_run": team, "attempt": uuid.NewString()}), http.StatusConflict)
	var changed bool
	if err := tour.database.Pool.QueryRow(t.Context(), `select exists(select 1 from events where issue_key = $1 and type = $2 and id > $3)`,
		child, report.TaskChangedEvent, after).Scan(&changed); err != nil || changed {
		t.Fatalf("wrong attempt unexpectedly produced a task change: %t, %v", changed, err)
	}

	wantStatus(t, "close the held task", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon,
		map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK)
	assertChange(after, report.TaskChangedEvent)

	after = eventHead(t, tour.database)
	finalization := finalizeTaskDependencySource(t, tour, child)
	assertChange(after, finalization.Type)

	after = eventHead(t, tour.database)
	asOfWrite(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "done"}, "alice")
	assertChange(after, "issue.closed")
}

func TestSelectedTaskDependenciesWakeCurrentConsumer(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	source := newDependencyPlanIssue(t, tour, "work")
	qualified := newDependencyPlanIssue(t, tour, "wait")
	historical := newDependencyPlanIssue(t, tour, "wait")
	project := legionProjectOf(source.issue.Key)
	foreign := legionProjectOf(qualified.issue.Key)
	parent := createAtCutIssue(t, tour.handler, project, "Parent delegating work", nil)
	wantStatus(t, "attach the original child", source.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"parent": parent}), http.StatusOK)
	delegate := graphTask("delegate")
	delegate["child_issue"] = source.issue.Key
	parentRig := taskWorkflowRig{tour, tourIssue{Key: parent}, source.daemon}
	parentRig.setPlan(t, delegate)
	blocker := createAtCutIssue(t, tour.handler, foreign, "Issue blocked by the child and parent", map[string]any{
		"blocked_by": []string{source.issue.Key, parent},
	})
	wantStatus(t, "select the older consumer", tour.serve(historical.selection(t, uuid.NewString(), 2,
		graphTask("wait", source.need("work")))), http.StatusOK)

	team := uuid.NewString()
	taskPath := selectedDependencyTaskPath(t, source, "work")
	take := decodeBody[taskTakeResult](t, wantStatus(t, "take the original child task", source.call(t, http.MethodPost,
		"/tasks/"+taskPath+"/take", source.daemon, takeTaskBody(team, uuid.NewString(), source.revision(t, "work"))), http.StatusOK))
	worker := source.worker(t, "session-0123456789abcdef")
	binding := source.confirm(t, take.Attempt, team, worker)
	after := eventHead(t, tour.database)
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the original child's report", source.submit(t, take.Attempt, binding, worker,
		report.Facts{Summary: "Original child evidence", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("source report = %+v, want an accepted report", receipt)
	}
	var reported int64
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select id from events where issue_key = $1 and type = $2 and id > $3 and payload->>'receipt' = $4
	`, source.issue.Key, report.Event, after, receipt.ID).Scan(&reported); err != nil {
		t.Fatalf("find the source's accepted report event: %v", err)
	}

	wantStatus(t, "retire the earlier consumer before publication", tour.serve(historical.selection(t, uuid.NewString(), 3,
		graphTask("wait"))), http.StatusOK)
	wantStatus(t, "select the foreign qualified task consumer after the source report", tour.serve(qualified.selection(t, uuid.NewString(), 2,
		graphTask("wait", source.need("work")))), http.StatusOK)
	client := runTaskDependencyOutbox(t, tour)
	recipients := map[string]string{parent: project, blocker: foreign, qualified.issue.Key: foreign}
	assertTaskDependencyReceipts(t, tour, client.JS(), reported, recipients)

	after = eventHead(t, tour.database)
	planID := uuid.NewString()
	selectPlan := func() {
		t.Helper()
		wantStatus(t, "select a new source plan", tour.serve(source.selection(t, planID, 2, graphTask("work"))), http.StatusOK)
	}
	selectPlan()
	// No issue owns a plan's plan.recorded: the wake source is found by the issue its payload names.
	// The record goes out on the record family alone, so it also wakes the plan's own issue, which
	// an event the issue owns, as the report above and the finalization below, never does.
	recorded := planEventAfter(t, tour, source.issue.Key, after)
	planRecipients := maps.Clone(recipients)
	planRecipients[source.issue.Key] = project
	assertTaskDependencyReceipts(t, tour, client.JS(), recorded, planRecipients)
	selectPlan()
	if again := planEventAfter(t, tour, source.issue.Key, after); again != recorded {
		t.Fatalf("replaying the plan write created a new source event %d after %d", again, recorded)
	}

	wantStatus(t, "select a qualified whole-issue need", tour.serve(qualified.selection(t, uuid.NewString(), 3,
		graphTask("wait", "dispatch://"+source.issue.Key))), http.StatusOK)
	if err := pgx.BeginFunc(t.Context(), tour.database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, tour.served.deps.Events, project, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("make the source project private after selection: %v", err)
	}
	var beforeSequence int
	if err := tour.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, qualified.issue.Key).Scan(&beforeSequence); err != nil {
		t.Fatal(err)
	}
	finalization := finalizeTaskDependencySource(t, tour, source.issue.Key)
	assertTaskDependencyReceipts(t, tour, client.JS(), finalization.ID, recipients)
	var afterSequence int
	if err := tour.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, qualified.issue.Key).Scan(&afterSequence); err != nil || afterSequence <= beforeSequence {
		t.Fatalf("target reconciliation did not advance its issue history: before=%d after=%d %v", beforeSequence, afterSequence, err)
	}
	stale := qualified.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"title": "stale target edit", "expected_sequence": beforeSequence,
	})
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"code":"ISSUE_CHANGED"`) {
		t.Fatalf("target reconciliation left a stale conditional write valid: %d %s", stale.Code, stale.Body.String())
	}
}

//nolint:paralleltest // The staged writer setting is process-wide.
func TestRemovedDependencyNotifiesTheRetainedPlanHolder(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	producer := newDependencyPlanIssue(t, tour, "target", "retained")
	waiting := newDependencyPlanIssue(t, tour, "wait")
	setDefaultRepository(t, tour.handler, legionProjectOf(waiting.issue.Key), "acme/source")
	wantStatus(t, "bind the original target", tour.serve(waiting.selection(t, uuid.NewString(), 2,
		graphTask("wait", producer.need("target")))), http.StatusOK)
	holder, team := activeTaskTeam(t, tour)
	before := readDependencyWorkflow(t, waiting.taskWorkflowRig)
	start := eventHead(t, tour.database)
	take := outsideTaskTakeBody(holder.issue.Key, team, before.PlanCustody.ReadinessRevision, "acme/source", "planner")
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the waiting issue's existing plan", waiting.call(t, http.MethodPost,
		"/tasks/@plan/take", holder.daemon, take), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("the foreign plan grant does not identify the taking team: %+v", grant)
	}
	makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(holder.issue.Key))
	client := runTaskDependencyOutbox(t, tour)
	taken := dependencyEventAfter(t, tour, waiting.issue.Key, report.TaskChangedEvent, start)
	assertTaskDependencyReceipts(t, tour, client.JS(), taken, map[string]string{holder.issue.Key: legionProjectOf(holder.issue.Key)})
	replayed := decodeBody[taskTakeResult](t, wantStatus(t, "replay the plan take", waiting.call(t, http.MethodPost,
		"/tasks/@plan/take", holder.daemon, take), http.StatusOK))
	if replayed != grant {
		t.Fatalf("replayed plan grant = %+v, want %+v", replayed, grant)
	}
	held := readDependencyWorkflow(t, waiting.taskWorkflowRig).PlanCustody
	if held.Attempt != grant.Attempt || held.LaunchReady {
		t.Fatalf("expected the retained plan grant without planner launch eligibility: %+v", held)
	}
	observation := withFields(takeTaskBody(team, uuid.NewString(), held.ReadinessRevision), map[string]any{
		"team_issue": holder.issue.Key, "architect_session": take["architect_session"], "held_attempt": grant.Attempt,
	})
	observed := decodeBody[taskTakeResult](t, wantStatus(t, "observe the held plan grant", waiting.call(t, http.MethodPost,
		"/tasks/@plan/take", holder.daemon, observation), http.StatusOK))
	if observed != grant {
		t.Fatalf("observed plan grant = %+v, want %+v", observed, grant)
	}
	if replay := dependencyEventAfter(t, tour, waiting.issue.Key, report.TaskChangedEvent, start); replay != taken {
		t.Fatalf("replaying grant %s produced another wake source %d", grant.Attempt, replay)
	}

	planID := uuid.NewString()
	for range 2 {
		wantStatus(t, "remove the target", tour.serve(producer.selection(t, planID, 2, graphTask("retained"))), http.StatusOK)
	}
	var targets []string
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(d.target order by e.id), '{}')
		from events e join delivery_intents d on d.event_id = e.id
		where e.issue_key = $1 and e.type = 'comment.created' and e.id > $2
		  and e.payload->>'body' like '%' || $3 || '%'
	`, waiting.issue.Key, taken, producer.need("target")).Scan(&targets); err != nil {
		t.Fatal(err)
	}
	want := "role:" + legionRoleTokenOf(holder.issue.Key, "architect")
	if len(targets) != 1 || targets[0] != want {
		t.Fatalf("the removal left durable notice targets %v, want only the original grant holder's architect %s", targets, want)
	}
	current := readDependencyWorkflow(t, waiting.taskWorkflowRig)
	if current.PlanCustody.Attempt != grant.Attempt || len(current.Tasks) != 1 || current.Tasks[0].Ready {
		t.Fatalf("target removal changed retained custody or released the waiting task: %+v", current.TaskWorkflow)
	}
}

func dependencyEventAfter(t *testing.T, tour *routeTour, issue, kind string, after int64) int64 {
	t.Helper()
	var ids []int64
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(id order by id), '{}') from events where issue_key = $1 and type = $2 and id > $3
	`, issue, kind, after).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 {
		t.Fatalf("found %d committed %s events for %s after %d, want one (%v)", len(ids), kind, issue, after, ids)
	}
	return ids[0]
}

// planEventAfter answers the one plan.recorded about issue committed after the event id after. No
// issue owns a plan's plan.recorded, so it is found by the issue its payload names (planEventsOf),
// not by issue_key as dependencyEventAfter finds an issue's own event.
func planEventAfter(t *testing.T, tour *routeTour, issue string, after int64) int64 {
	t.Helper()
	var ids []int64
	for _, row := range planEventsOf(t, tour.database, issue) {
		if row.ID > after {
			ids = append(ids, row.ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("found %d committed %s events about %s after %d, want one (%v)", len(ids), model.PlanRecordedEventType, issue, after, ids)
	}
	return ids[0]
}

func runTaskDependencyOutbox(t *testing.T, tour *routeTour) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect to the test notification stream: %v", err)
	}
	testcleanup.Add(t, func() { bustest.Close(t, client) })
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store:              tour.database,
			Publisher:          client,
			Broker:             tour.served.deps.Events,
			Listen:             tour.database.Pool.Listener,
			RunRankOrders:      tour.served.runRankOrders,
			TaskPlanDependents: workflowstore.DependentTaskPlanIssueKeysOfSources,
		}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the task dependency outbox to stop", stopped)
	})
	return client
}

func finalizeTaskDependencySource(t *testing.T, tour *routeTour, child string) model.Event {
	t.Helper()
	var finalization model.Event
	if err := pgx.BeginFunc(t.Context(), tour.database.Pool, func(tx pgx.Tx) error {
		var err error
		finalization, err = tour.served.deps.Events.Append(t.Context(), tx, issueOwner(child).event(
			"pull_request.finalized", model.Actor{Kind: "system", ID: "delivery"},
			map[string]any{
				"repository": "acme/widgets", "number": 7, "base": "main", "state": "merged", "protected": true,
				"head": taskWorkflowHead, "merge": "fedcba9876543210fedcba9876543210fedcba98",
			},
		))
		return err
	}); err != nil {
		t.Fatalf("commit the attributed pull request's finalization event: %v", err)
	}
	tour.served.publish(t.Context(), finalization)
	return finalization
}

func assertTaskDependencyReceipts(t *testing.T, tour *routeTour, js natsgo.JetStreamContext, id int64, recipients map[string]string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("publication of Dispatch event %d", id), func() (bool, bool) {
		var published bool
		if err := tour.database.Pool.QueryRow(t.Context(), "select published_at is not null from events where id = $1", id).Scan(&published); err != nil {
			t.Fatalf("read publication of event %d: %v", id, err)
		}
		return published, published
	})
	const kind = "workflow.task.dependency_changed"
	var sourceProject, sourceVisibility string
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select i.project_key, p.visibility from events e join issues i on i.key = coalesce(e.issue_key, e.payload->>'issue')
		join projects p on p.key = i.project_key where e.id = $1
	`, id).Scan(&sourceProject, &sourceVisibility); err != nil {
		t.Fatal(err)
	}
	type wantedWake struct {
		key     string
		id      int64
		created time.Time
	}
	wants := make(map[string]wantedWake, len(recipients))
	eventIDs := map[string]bool{events.EnvelopeEventID(id): true}
	for key, project := range recipients {
		topic := contracts.DispatchIssueSubject(project, key, kind)
		var targetVisibility string
		if err := tour.database.Pool.QueryRow(t.Context(), `select visibility from projects where key = $1`, project).Scan(&targetVisibility); err != nil {
			t.Fatal(err)
		}
		if targetVisibility == model.ProjectPrivate {
			topic = contracts.PrivateSubject(project, topic)
		}
		wake := wantedWake{key: key}
		var published bool
		if err := tour.database.Pool.QueryRow(t.Context(), `
			select coalesce(r.target_event_id, e.id), coalesce(target.created_at, e.created_at),
				coalesce(target.published_at, case when r.target_event_id is null then e.published_at end) is not null
			from events e left join outbox_task_reconciliations r on r.source_event_id = e.id and r.target_issue = $2
			left join events target on target.id = r.target_event_id where e.id = $1
		`, id, key).Scan(&wake.id, &wake.created, &published); err != nil {
			t.Fatal(err)
		}
		if hidden := sourceVisibility == model.ProjectPrivate && sourceProject != project; hidden != (wake.id != id) {
			t.Fatalf("source %d in %s (%s) target %s in %s has wrong receipt owner %d", id, sourceProject, sourceVisibility, key, project, wake.id)
		}
		if !published {
			testwait.Until(t, fmt.Sprintf("publication of target reconciliation %d", wake.id), func() (bool, bool) {
				if err := tour.database.Pool.QueryRow(t.Context(), `select published_at is not null from events where id = $1`, wake.id).Scan(&published); err != nil {
					t.Fatal(err)
				}
				return published, published
			})
		}
		wants[topic] = wake
		eventIDs[events.EnvelopeEventID(wake.id)] = true
	}
	rows, err := tour.database.Pool.Query(t.Context(), `select target_event_id from outbox_task_reconciliations where source_event_id = $1 and target_event_id is not null`, id)
	if err != nil {
		t.Fatal(err)
	}
	targetIDs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	for _, targetID := range targetIDs {
		eventIDs[events.EnvelopeEventID(targetID)] = true
	}
	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	if stream.State.Msgs == 0 {
		t.Fatal("the notification stream stored no messages")
	}
	seen := make(map[string]int)
	for seq := stream.State.FirstSeq; seq <= stream.State.LastSeq; seq++ {
		message, err := js.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read notification stream message %d: %v", seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode notification stream message %d: %v", seq, err)
		}
		if !eventIDs[item.EventID] || !strings.HasSuffix(message.Subject, "."+kind) {
			continue
		}
		seen[message.Subject]++
		wake, ok := wants[message.Subject]
		if !ok {
			t.Errorf("source event %d woke unexpected recipient %s", id, message.Subject)
			continue
		}
		var payload struct {
			ID       int64  `json:"id"`
			IssueKey string `json:"issue_key"`
			Project  string `json:"project"`
			Type     string `json:"type"`
		}
		decoder := json.NewDecoder(strings.NewReader(item.Payload))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			t.Fatalf("decode the wake on %s: %v", message.Subject, err)
		}
		eventID := events.EnvelopeEventID(wake.id)
		if payload.ID != wake.id || payload.IssueKey != wake.key || payload.Project != recipients[wake.key] || payload.Type != kind ||
			item.SourceSession != "" || item.InReplyTo != "" ||
			item.PayloadSummary != wake.key+" task dependency changed" || item.SourceEventID != fmt.Sprint(wake.id) ||
			item.EventID != eventID || item.TraceID != eventID || item.IssuedAt != wake.created.UnixMilli() ||
			item.Topic != message.Subject || item.DedupeKey != eventID+":dependency:"+wake.key {
			t.Errorf("wake on %s includes the wrong identity or source evidence: %+v", message.Subject, item)
		}
	}
	for subject, wake := range wants {
		receipts := publishedDestinations(t, tour.database, wake.id)
		if seen[subject] != 1 || !slices.Contains(receipts, subject) {
			t.Errorf("source event %d target %d has %d JetStream wakes for %s, want exactly one and its own Postgres receipt",
				id, wake.id, seen[subject], subject)
		}
	}
}
