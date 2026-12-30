package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestAnEventPublishedInItsStateRowAloneIsNotOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activateStateOnly(t, database)
	seedIssue(t, database, "T-1", new("session:s1"))
	written := messagesOn(t, database, "T-1", 3)
	deps := withHeldRoles(Deps{Store: database})
	publishThrough := func(id int64) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = now() where id <= $1`, id); err != nil {
			t.Fatal(err)
		}
		var unpublished int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where published_at is null`).Scan(&unpublished); err != nil || unpublished != len(written) {
			t.Fatalf("control: events.published_at is null on %d rows, want all %d: %v", unpublished, len(written), err)
		}
	}
	publishThrough(written[1].ID)
	requireUnsent(t, deps, "with two of three events published", map[string]int64{sendOwnerTopic: 1, sendSession: 1})
	requireOldestOwed(t, deps, "with two of three events published", &Owed{
		EventID: written[2].ID, Owner: "T-1", Since: written[2].CreatedAt,
		Destinations: []OwedDestination{{Kind: sendOwnerTopic, Key: model.OwedTopicFamily}, {Kind: sendSession, Key: contracts.LegacyAgentSubject("s1")}},
	})
	publishThrough(written[2].ID)
	requireUnsent(t, deps, "with every event published", map[string]int64{})
	requireOldestOwed(t, deps, "with every event published", nil)
}

func TestAnEventWithoutAStateRowIsOwedByItsOwnColumns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("session:s1"))
	written := messagesOn(t, database, "T-1", 4)
	published, pending, reached, seeded := written[0].ID, written[1].ID, written[2], written[3].ID
	for _, change := range []struct {
		sql  string
		args []any
	}{
		{`update events set published_at = now() where id = $1`, []any{published}},
		{`update events set payload = payload || '{"pending":true}' where id = $1`, []any{pending}},
		{`update events set published_destinations = $2 where id = $1`, []any{reached.ID,
			[]string{"notifications.dispatch.issue.T-1.message.created", contracts.DispatchIssueSubject("TT", "T-1", "message.created")}}},
	} {
		if _, err := database.Pool.Exec(t.Context(), change.sql, change.args...); err != nil {
			t.Fatalf("%s: %v", change.sql, err)
		}
	}
	leaveDeliveryRowsUnseeded(t, database, []int64{published, pending, reached.ID})
	var stored []int64
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(id order by id) from event_delivery_state`).Scan(&stored); err != nil || len(stored) != 1 || stored[0] != seeded {
		t.Fatalf("control: the events with a state row are %v, want %d alone: %v", stored, seeded, err)
	}
	deps := withHeldRoles(Deps{Store: database})
	requireUnsent(t, deps, "before the rollout reaches the first three events", map[string]int64{sendOwnerTopic: 1, sendSession: 2})
	requireOldestOwed(t, deps, "before the rollout reaches the first three events", &Owed{
		EventID: reached.ID, Owner: "T-1", Since: reached.CreatedAt,
		Destinations: []OwedDestination{{Kind: sendSession, Key: contracts.LegacyAgentSubject("s1")}},
	})
}

func TestAMappedDependencyWakeIsOwedByItsTargetAlone(t *testing.T) {
	t.Parallel()
	for _, mode := range deliveryWriteModes() {
		for _, visibility := range []string{model.ProjectPublic, model.ProjectPrivate} {
			t.Run(mode+" to a "+visibility+" project", func(t *testing.T) {
				t.Parallel()
				database, broker := storetest.Open(t), events.NewBroker()
				deliveryWriteActivate(t, database, mode)
				seedRecordProjects(t, database)
				if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = case key when 'AA' then 'private' else $1 end where key in ('AA', 'BB')`, visibility); err != nil {
					t.Fatal(err)
				}
				source := appendEvent(t, database, broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
					Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
				deps := Deps{Store: database, TaskPlanDependents: eachSource(func(context.Context, store.Queryer, string) ([]string, error) {
					return []string{"BB-1"}, nil
				})}
				topic := OwedDestination{Kind: sendOwnerTopic, Key: model.OwedTopicFamily}
				wake := OwedDestination{Kind: sendTaskDependency, Key: contracts.DispatchIssueSubject("BB", "BB-1", report.TaskDependencyChangedEvent)}
				owed := &Owed{EventID: source.ID, Owner: "AA-1", Since: source.CreatedAt, Destinations: []OwedDestination{topic, wake}}
				counts := map[string]int64{sendOwnerTopic: 1, sendTaskDependency: 1}
				requireUnsent(t, deps, "before the wake has a target", counts)
				requireOldestOwed(t, deps, "before the wake has a target", owed)

				var target model.Event
				if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					var err error
					target, err = appendTaskReconciliation(t.Context(), tx, broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				owed.Destinations = []OwedDestination{topic}
				requireUnsent(t, deps, "once the wake has a target", counts)
				requireOldestOwed(t, deps, "once the wake has a target", owed)

				if _, err := database.Pool.Exec(t.Context(), `update `+deliveryWriteRelation(mode)+` set published_at = now() where id = $1`, source.ID); err != nil {
					t.Fatal(err)
				}
				requireUnsent(t, deps, "with the source published", map[string]int64{sendTaskDependency: 1})
				requireOldestOwed(t, deps, "with the source published", &Owed{EventID: target.ID, Owner: "BB-1", Since: target.CreatedAt, Destinations: []OwedDestination{wake}})
			})
		}
	}
}

func TestTheOwedReadsLookUpTheirOwnEventsAsHistoryGrows(t *testing.T) {
	t.Parallel()
	const queued, mapped = 40, 10
	eventWalk := eventRowsSQL(`(
		select id, created_at, true as due, next_attempt_at, array[id] as candidates, 1 as window_size
		from events where published_at is null and (payload ->> 'pending') is distinct from 'true'
		order by created_at, id
	)`, "$1") + " order by r.created_at, r.id"
	for _, mode := range deliveryWriteModes() {
		for _, history := range []int{1000, 10000} {
			t.Run(fmt.Sprintf("%s after %d published events", mode, history), func(t *testing.T) {
				t.Parallel()
				database := seedOwedAmongHistory(t, mode, history, queued, mapped)
				for _, planMode := range explaintest.PlanCacheModes {
					explain := func(query string) json.RawMessage {
						return explaintest.ExplainBuffered(t, t.Context(), database.Pool,
							explaintest.Statement{SQL: query, Args: []any{model.RecordEventTypes}}, planMode, "json")
					}
					requireOwedLookups(t, explain(owedEventsSQL), "the read of the oldest under "+planMode, queued, mapped)
					requireOwedLookups(t, explain(owedCountSQL), "the count under "+planMode, queued, mapped)
					if mode != "state-only" {
						continue
					}
					read := 0.0
					plan := explain(eventWalk)
					for _, scan := range explaintest.ScanReads(t, plan) {
						if scan.Relation == "events" {
							read += scan.RowsRead
						}
					}
					if read < float64(history) {
						t.Errorf("control: under %s a read judged by events.published_at read %.0f events, want all %d of the history:\n%s", planMode, read, history, plan)
					}
				}
			})
		}
	}
}

func seedOwedAmongHistory(t *testing.T, mode string, history, queued, mapped int) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	deliveryWriteActivate(t, database, mode)
	seedIssue(t, database, "T-1", nil)
	seedSecondIssue(t, database, "T-2")
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`insert into events (issue_key, seq, type, actor, payload, notify, published_at)
			select 'T-1', n, 'workflow.task.changed', '{"kind":"system","id":"history"}', '{}', false, case when $2::boolean then now() end
			from generate_series(1, $1::int) n`, []any{history, mode != "state-only"}},
		{`update event_delivery_state set published_at = now() where published_at is null`, nil},
		{`insert into events (issue_key, seq, type, actor, payload, notify)
			select 'T-1', $1::int + n, 'issue.updated', '{"kind":"system","id":"queued"}', '{}', false
			from generate_series(1, $2::int) n`, []any{history, queued}},
		{`insert into events (issue_key, seq, type, actor, payload, notify)
			values ('T-1', $1::int + 1, 'message.created', '{"kind":"user","id":"alice"}', '{"pending":true}', false)`, []any{history + queued}},
		{`insert into events (issue_key, seq, type, actor, payload, notify)
			select 'T-2', n, 'workflow.task.dependency_changed', '{"kind":"system","id":"dispatch-outbox"}', '{"pending":true}', false
			from generate_series(1, $1::int) n`, []any{mapped}},
		{`insert into outbox_task_reconciliations (source_event_id, target_issue, target_event_id)
			select source.id, 'T-2', target.id
			from events target join events source on source.issue_key = 'T-1' and source.seq = target.seq
			where target.issue_key = 'T-2'`, nil},
		{`analyze events, event_delivery_state, event_delivery_queue, outbox_task_reconciliation_queue`, nil},
	} {
		if _, err := database.Pool.Exec(t.Context(), step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.sql, err)
		}
	}
	return database
}

func requireOwedLookups(t *testing.T, plan json.RawMessage, subject string, queued, mapped int) {
	t.Helper()
	keys := map[string]string{"events": "events_pkey", "event_delivery_state": "event_delivery_state_pkey"}
	read := map[string]float64{}
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Node.Loops == 0 {
			continue
		}
		read[scan.Relation] += scan.RowsRead
		key, keyed := keys[scan.Relation]
		if keyed && (scan.Node.Index != key || !explaintest.CondNamesFirstKey(scan.Node.IndexCond, "id")) {
			t.Errorf("%s: %s under `%s`, want each row looked up by its id through %s:\n%s", subject, scan, scan.Node.IndexCond, key, plan)
		}
	}
	for relation, rows := range map[string]int{
		"events": queued + mapped, "event_delivery_state": queued + mapped,
		"event_delivery_queue": queued, "outbox_task_reconciliation_queue": mapped,
	} {
		if read[relation] != float64(rows) {
			t.Errorf("%s reads %.0f rows of %s, want the %d it owes:\n%s", subject, read[relation], relation, rows, plan)
		}
	}
}
