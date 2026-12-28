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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Before the cutover a blocker is met only when it is done. Migration 20261227025657 keeps the
// done-only rule until deployment verifies the removal of the deploy-only starts
// (issue_planned_blocker_delivery_enabled() answers false, its lines 5-7), and its
// delivery_rank_queue_inputs queues no wake for a delivery input then (its lines 44-46). CORE-z
// inherits SIDE-a's rank through MID, a blocker edit that moves CORE's order with no status change
// (spec R68). No delivery input of MID moves that order: a protected merge of MID's pull request,
// a plan of two tasks, the binding of the pull request to a task, the cancellation of a task and a
// change of the protected base each leave CORE's rank revision and its published order as they
// were. MID's close is the input that moves it: SIDE-a no longer waits for MID, so CORE-z no longer
// inherits SIDE-a's rank, and CORE publishes its order once more, CORE-m first. The planned-delivery
// rule after the cutover is tested with the flag on (plan_dependency_graph_test.go,
// TestPlanDependencyANewerUnprotectedOutcomeTakesTheDeliveryBack).
func TestBeforeTheCutoverOnlyTheBlockersCloseWakesTheProjectWhoseBlockerInheritsRank(t *testing.T) {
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
	runTaskDependencyOutbox(t, tour)
	revision := func() int64 {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/rank-order", nil, "alice")
		return decodeBody[projectRankOrderAnswer](t, wantStatus(t, "the upstream order", response, http.StatusOK)).Revision
	}
	before := revision()
	unmoved := func(what string) {
		t.Helper()
		if after := revision(); after != before {
			t.Fatalf("%s moved CORE's rank revision from %d to %d before the cutover", what, before, after)
		}
		requirePublishedOrder(t, handler, database, what, "CORE", 1, owner[1], owner[0])
	}
	seedExec(t, database, "the default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now())`, closeRepo)
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, tour.served.deps.Events, delivery.PullRequestHead{
		Repo: closeRepo, Number: 71, HeadSHA: headCommit, HeadRef: "legion/work", BaseRef: "main", State: "merged",
		IssueKey: &middle, AttributionSource: "title", AttributionComplete: true, Title: "A protected change",
		URL: "https://github.com/acme/widgets/pull/71", MergeCommitSHA: baseMergeCommit,
	}); err != nil {
		t.Fatal(err)
	}
	dependencyEventAfter(t, tour, middle, delivery.FinalizedEventType, 0)
	unmoved("the protected merge")
	rig := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: middle}, daemon: outageByItsDaemon(t, tour, "MID", nil).As}
	rig.setPlan(t, map[string]any{"id": "one", "role": "implementer"}, map[string]any{"id": "two", "role": "implementer"})
	// No issue owns a plan's plan.recorded: the record is found by the issue its payload names.
	if recorded := planEventsOf(t, database, middle); len(recorded) != 1 {
		t.Fatalf("found %d committed plan.recorded events for %s, want one (%+v)", len(recorded), middle, recorded)
	}
	unmoved("the plan of two tasks")
	seedExec(t, database, "bind the first task without editing its slot", `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ($1, 71, $2, 'default/one')`, closeRepo, middle)
	unmoved("the binding of the pull request")
	seedExec(t, database, "the second integration was cancelled", `update workflow_task_slots set cancelled = true where issue_key = $1 and task_id = 'two'`, middle)
	unmoved("the cancellation")
	seedExec(t, database, "the protected base changed", `update merge_window_repositories set default_branch = 'other' where repo = $1`, closeRepo)
	unmoved("the protected base change")
	patchRankOrderIssue(t, handler, middle, map[string]any{"status": "done"})
	testwait.Until(t, "the close of "+middle+" to publish CORE's order", func() (int, bool) {
		var seen int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where project_key = 'CORE'
			and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object' and published_at is not null`).Scan(&seen); err != nil {
			t.Fatal(err)
		}
		return seen, seen >= 2
	})
	requirePublishedOrder(t, handler, database, "the close of "+middle, "CORE", 2, owner[0], owner[1])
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
	tour := newRouteTour(t)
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
	finalization := finalizeTaskDependencySource(t, tour, source.issue.Key)
	assertTaskDependencyReceipts(t, tour, client.JS(), finalization.ID, recipients)
}

func TestRemovedDependencyNotifiesTheRetainedPlanHolder(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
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
			TaskPlanDependents: workflowstore.DependentTaskPlanIssueKeys,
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
	wants := make(map[string]string, len(recipients))
	for key, project := range recipients {
		topic := contracts.DispatchIssueSubject(project, key, kind)
		wants[topic] = key
	}
	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	if stream.State.Msgs == 0 {
		t.Fatal("the notification stream stored no messages")
	}
	eventID := fmt.Sprintf("dispatch-%d", id)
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
		if item.EventID != eventID || !strings.HasSuffix(message.Subject, "."+kind) {
			continue
		}
		seen[message.Subject]++
		key, ok := wants[message.Subject]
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
		if payload.ID != id || payload.IssueKey != key || payload.Project != recipients[key] || payload.Type != kind ||
			item.SourceSession != "" || item.InReplyTo != "" ||
			item.PayloadSummary != key+" task dependency changed" || item.SourceEventID != fmt.Sprint(id) ||
			item.Topic != message.Subject || item.DedupeKey != eventID+":dependency:"+key {
			t.Errorf("wake on %s includes the wrong identity or source evidence: %+v", message.Subject, item)
		}
	}
	receipts := publishedDestinations(t, tour.database, id)
	t.Logf("source event %d JetStream wakes = %v, Postgres receipts = %v", id, seen, receipts)
	for subject := range wants {
		if seen[subject] != 1 || !slices.Contains(receipts, subject) {
			t.Errorf("source event %d has %d JetStream wakes for %s, want exactly one and a Postgres receipt",
				id, seen[subject], subject)
		}
	}
}
