package outbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestDeliveryStateMappedTargetsHaveExactlyTheirUnpublishedQueue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	seedSecondIssue(t, database, "T-2")
	var sources []model.Event
	for range 4 {
		sources = append(sources, appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: report.TaskChangedEvent,
			Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"},
		}))
	}
	activateStateOnly(t, database)
	before := map[int64][3]string{}
	for _, source := range sources {
		before[source.ID] = committedEvent(t, database, source.ID)
	}
	start := make(chan struct{})
	type association struct {
		source int64
		err    error
	}
	finished := make(chan association, len(sources)+1)
	for _, source := range append(slices.Clone(sources), sources[0]) {
		go func() {
			ctx := poolguard.ForConcurrentWorker(t.Context())
			<-start
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := appendTaskReconciliation(ctx, tx, broker, source.ID, taskDependentIssue{project: "TT", issue: "T-2"})
				return err
			})
			finished <- association{source: source.ID, err: err}
		}()
	}
	close(start)
	var busy []int64
	for range len(sources) + 1 {
		result := testwait.Receive(t, "concurrent target mapping inserts", finished)
		switch {
		case errors.Is(result.err, errTaskWakePairBusy), errors.Is(result.err, errTaskWakeSourceBusy):
			busy = append(busy, result.source)
		case result.err != nil:
			t.Fatal(result.err)
		}
	}
	for _, source := range busy {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, err := appendTaskReconciliation(t.Context(), tx, broker, source, taskDependentIssue{project: "TT", issue: "T-2"})
			return err
		}); err != nil {
			t.Fatalf("retry association after contention ended: %v", err)
		}
	}
	assertTaskQueueInvariant(t, database)
	rows, err := database.Pool.Query(t.Context(), `select target_event_id from outbox_task_reconciliations order by target_event_id`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) != len(sources) {
		t.Fatalf("mapped targets=%v: %v", ids, err)
	}
	for _, id := range ids {
		before[id] = committedEvent(t, database, id)
	}
	unmapped := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-2"), Type: report.TaskDependencyChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "unmapped"}, Payload: model.WorkflowTaskDependencyChangedEventPayload{Pending: true},
	})
	box := holding(t, Deps{Store: database})
	for _, source := range sources {
		if _, err := recordBatch(t.Context(), box.deps, []outcome{{id: source.ID, state: published}}, box.instance, graphWrite{}); err != nil {
			t.Fatal(err)
		}
	}
	pending, stopped, _, err := readBatch(t.Context(), box.deps, box.instance)
	if err != nil || stopped || !slices.Equal(pendingIDs(pending), ids) {
		t.Fatalf("mapped claim=%v stopped=%t: %v", pendingIDs(pending), stopped, err)
	}
	for _, item := range pending {
		if item.event.ID == unmapped.ID {
			t.Fatal("an unmapped pending target was claimed")
		}
	}
	box.deps.lanes = newLanes(func() {})
	delay := time.Hour
	if _, err := recordBatch(t.Context(), box.deps, []outcome{{id: ids[0], state: backedOff, attempts: 1, delay: &delay, failure: "denied"}}, box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	assertTaskQueueInvariant(t, database)
	if delay, waiting := box.nextRetry(t.Context(), false, false); !waiting || delay < 50*time.Minute || delay > time.Hour {
		t.Fatalf("mapped retry=%v waiting=%t", delay, waiting)
	}
	var version string
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text from outbox_task_reconciliation_queue where id = $1`, ids[1]).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err := recordBatch(t.Context(), box.deps, []outcome{{id: ids[1], state: released}}, box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	var unchanged string
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text from outbox_task_reconciliation_queue where id = $1`, ids[1]).Scan(&unchanged); err != nil || unchanged != version {
		t.Fatalf("unchanged target rewrote queue: %s -> %s: %v", version, unchanged, err)
	}
	if _, err := recordBatch(t.Context(), box.deps, []outcome{{id: ids[0], state: published}, {id: ids[1], state: published}}, box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	assertTaskQueueInvariant(t, database)
	pending, stopped, _, err = readBatch(t.Context(), box.deps, box.instance)
	if err != nil || stopped || !slices.Equal(pendingIDs(pending), ids[2:]) {
		t.Fatalf("completed targets were claimed again: %v stopped=%t: %v", pendingIDs(pending), stopped, err)
	}
	for id, original := range before {
		if committedEvent(t, database, id) != original {
			t.Fatalf("association or settlement changed committed event %d", id)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from events where id = $1`, ids[2]); err != nil {
		t.Fatal(err)
	}
	assertTaskQueueInvariant(t, database)
	if _, err := database.Pool.Exec(t.Context(), `delete from outbox_task_reconciliations where target_event_id = $1`, ids[3]); err != nil {
		t.Fatal(err)
	}
	assertTaskQueueInvariant(t, database)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := appendTaskReconciliation(t.Context(), tx, broker, sources[3].ID, taskDependentIssue{project: "TT", issue: "T-2"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertTaskQueueInvariant(t, database)
	if _, err := database.Pool.Exec(t.Context(), `truncate events cascade`); err != nil {
		t.Fatal(err)
	}
	assertTaskQueueInvariant(t, database)
	var remaining int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from outbox_task_reconciliation_queue`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("truncate kept %d target queue rows: %v", remaining, err)
	}
}

func assertTaskQueueInvariant(t *testing.T, database *store.Store) {
	t.Helper()
	var targets, queued, different int
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local enable_nestloop = off; set local enable_mergejoin = off`); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `with expected as (
			select e.id, e.issue_key as owner, e.created_at, s.next_attempt_at
			from outbox_task_reconciliations r join events e on e.id = r.target_event_id and e.issue_key = r.target_issue
			join event_delivery_state s on s.id = e.id
			where e.type = 'workflow.task.dependency_changed' and e.payload->>'pending' = 'true' and s.published_at is null
		)
		select count(e.id), count(q.id), count(*) filter (where e.id is null or q.id is null or
			(e.owner, e.created_at, e.next_attempt_at) is distinct from (q.owner, q.created_at, q.next_attempt_at))
		from expected e full join outbox_task_reconciliation_queue q using (id)`).Scan(&targets, &queued, &different)
	}); err != nil || different != 0 {
		t.Fatalf("mapped unpublished targets and their queue differ over the whole table: %d targets, %d queued, %d of them differ: %v", targets, queued, different, err)
	}
}

func TestDeliveryStateAssociationReadsAuthoritativeSourceCompletion(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"legacy", "fallback", "state-only"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			seedSecondIssue(t, database, "T-2")
			source := appendEvent(t, database, broker, model.Event{IssueKey: new("T-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
			const subject = "notifications.dispatch.issue.TT.T-2.workflow.task.dependency_changed"
			if mode == "state-only" {
				activateStateOnly(t, database)
				if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set published_destinations = array[$2::text] where id = $1`, source.ID, subject); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := database.Pool.Exec(t.Context(), `update events set published_destinations = array[$2::text] where id = $1`, source.ID, subject); err != nil {
					t.Fatal(err)
				}
				if mode == "fallback" {
					leaveDeliveryRowsUnseeded(t, database, []int64{source.ID})
				}
			}
			before := committedEvent(t, database, source.ID)
			err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				pair, err := readTaskWakePair(t.Context(), tx, source.ID, "T-2")
				if err != nil {
					return err
				}
				if !slices.Equal(pair.published, []string{subject}) {
					return fmt.Errorf("source completion reached=%v", pair.published)
				}
				written, err := appendTaskReconciliation(t.Context(), tx, broker, source.ID, taskDependentIssue{project: "TT", issue: "T-2"})
				if err == nil && written.ID != 0 {
					return fmt.Errorf("completed legacy pair minted target %d", written.ID)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if committedEvent(t, database, source.ID) != before {
				t.Fatal("reading source completion changed the source event")
			}
			assertTaskQueueInvariant(t, database)
		})
	}
}

func TestDeliveryStateStateOnlyAssociationDoesNotLockTheSourceEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	seedSecondIssue(t, database, "T-2")
	source := appendEvent(t, database, broker, model.Event{IssueKey: new("T-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	activateStateOnly(t, database)
	held, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(context.Background())
	if _, err := held.Exec(t.Context(), `select from events where id = $1 for no key update`, source.ID); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		ctx := poolguard.ForConcurrentWorker(t.Context())
		finished <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, err := appendTaskReconciliation(ctx, tx, broker, source.ID, taskDependentIssue{project: "TT", issue: "T-2"})
			return err
		})
	}()
	if err := testwait.Receive(t, "state-only association while the source event is locked", finished); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryStateTaskRollbackRefusesOwedTargetsAndOpenSources(t *testing.T) {
	t.Parallel()
	for _, mapped := range []bool{true, false} {
		t.Run(fmt.Sprintf("pair with a target event %t", mapped), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			seedSecondIssue(t, database, "T-2")
			source := appendEvent(t, database, broker, model.Event{IssueKey: new("T-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
			activateStateOnly(t, database)
			script := func(direction string) error {
				body, err := fs.ReadFile(store.Migrations(), "migrations/20261229093646_outbox_task_reconciliations."+direction+".sql")
				if err != nil {
					t.Fatal(err)
				}
				return pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), string(body))
					return err
				})
			}
			refused := func(why string) {
				t.Helper()
				if err := script("down"); !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
					t.Fatalf("rollback with %s returned %v, want SQLSTATE 55000", why, err)
				}
				assertTaskQueueInvariant(t, database)
			}
			publish := func(id int64) {
				t.Helper()
				if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = now() where id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			kept := []int64{source.ID}
			if mapped {
				var target model.Event
				if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					var err error
					target, err = appendTaskReconciliation(t.Context(), tx, broker, source.ID, taskDependentIssue{project: "TT", issue: "T-2"})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				kept = append(kept, target.ID)
				refused("an owed target")
				publish(target.ID)
			} else if _, err := database.Pool.Exec(t.Context(), `insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject)
				values ($1, 'T-2', $2)`, source.ID, contracts.DispatchIssueSubject("TT", "T-2", report.TaskDependencyChangedEvent)); err != nil {
				t.Fatal(err)
			}
			refused("an open source")
			before := make([][3]string, len(kept))
			for i, id := range kept {
				before[i] = committedEvent(t, database, id)
			}
			publish(source.ID)
			if err := script("down"); err != nil {
				t.Fatal(err)
			}
			var removed bool
			if err := database.Pool.QueryRow(t.Context(), `select
				to_regclass('public.outbox_task_reconciliation_queue') is null
				and to_regclass('public.outbox_task_reconciliations') is null
				and not exists (select from schema_migrations where version = 20261229093646)`).Scan(&removed); err != nil || !removed {
				t.Fatalf("rollback retained task schema or its version: removed=%t %v", removed, err)
			}
			for i, id := range kept {
				if committedEvent(t, database, id) != before[i] {
					t.Fatalf("rollback changed the committed event %d", id)
				}
			}

			if err := script("up"); err != nil {
				t.Fatalf("apply the task tables again: %v", err)
			}
			publisher := &refusingPublisher{attempts: map[string]int{}}
			holding(t, Deps{Store: database, Publisher: publisher, Broker: broker,
				TaskPlanDependents: eachSource(func(context.Context, store.Queryer, string) ([]string, error) { return []string{"T-2"}, nil }),
			}).scan(t.Context(), unfenced{})
			if attempts, _ := publisher.snapshot(); len(attempts) != 0 {
				t.Fatalf("the publisher sent %v after the schema came back, want nothing sent again", attempts)
			}
			assertTaskQueueInvariant(t, database)
		})
	}
}
