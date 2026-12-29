package outbox

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//nolint:paralleltest // WAL covers the exclusive PostgreSQL server.
func TestDeliveryStateMappedWriteCostAtCurrentHistory(t *testing.T) {
	deliveryMappedCostAt(t, 1000)
}

//nolint:paralleltest // WAL covers the exclusive PostgreSQL server.
func TestDeliveryStateMappedWriteCostAtTenTimesHistory(t *testing.T) {
	deliveryMappedCostAt(t, 10000)
}

func deliveryMappedCostAt(t *testing.T, history int) {
	t.Helper()
	for _, mode := range deliveryWriteModes() {
		t.Run(mode, func(t *testing.T) {
			var statements []deliveryWriteStatement
			var live []model.Event
			t.Run("physical", func(t *testing.T) {
				trace := &deliveryWriteTracer{}
				database := deliveryWriteOpen(t, trace)
				deliveryWriteRequireAlone(t, database)
				var sources []int64
				deliveryWriteMeasure(t, database, mode, history, "mapped_source_and_completed_history_setup", func() {
					sources = deliveryMappedSetup(t, database, mode, history)
				})
				deliveryWriteAnalyze(t, database)
				var box *Outbox
				trace.during("holder_setup", func() { box = holding(t, Deps{Store: database}) })
				originalSources := make([]model.Event, len(sources))
				for index, id := range sources {
					originalSources[index] = model.Event{ID: id}
				}
				sourceRows := deliveryWriteEvents(t, database, originalSources)
				deliveryWriteMeasure(t, database, mode, history, "mapped_target_append_and_association", func() {
					trace.during("mapped_append_and_pair", func() {
						for _, source := range sources {
							if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
								target, err := appendTaskReconciliation(t.Context(), tx, events.NewBroker(), source, taskDependentIssue{project: "TT", issue: "T-2"})
								if err == nil && target.ID == 0 {
									return fmt.Errorf("source %d produced no mapped target", source)
								}
								if err == nil {
									live = append(live, target)
								}
								return err
							}); err != nil {
								t.Fatal(err)
							}
						}
					})
				})
				assertTaskQueueInvariant(t, database)
				original := deliveryWriteEvents(t, database, live)
				trace.during("mapped_claim_fresh_and_owner_window", func() {
					pending, stopped, excluded, err := readBatch(t.Context(), box.deps, box.instance)
					if err != nil || stopped || excluded || len(pending) != 10 {
						t.Fatalf("mapped claim got %d events stopped=%t excluded=%t: %v", len(pending), stopped, excluded, err)
					}
				})
				var completed []outcome
				for _, event := range live {
					completed = append(completed, outcome{id: event.ID, state: published})
				}
				deliveryWriteMeasure(t, database, mode, history, "settlement_mapped_target_completion", func() {
					trace.during("settlement_mapped_complete", func() {
						if held, err := recordBatch(t.Context(), box.deps, completed, box.instance, graphWrite{}); err != nil || !held {
							t.Fatalf("mapped completion held=%t: %v", held, err)
						}
					})
				})
				assertTaskQueueInvariant(t, database)
				deliveryMappedComplete(t, database)
				deliveryWriteAssertEvents(t, database, mode, original, live)
				deliveryWriteAssertEvents(t, database, mode, sourceRows, originalSources)
				statements = trace.take()
			})
			if t.Failed() {
				return
			}
			for _, planMode := range []string{"force_custom_plan", "force_generic_plan"} {
				t.Run(planMode, func(t *testing.T) {
					database := deliveryWriteOpen(t, &deliveryWriteTracer{})
					deliveryMappedSetup(t, database, mode, history)
					deliveryWriteAnalyze(t, database)
					deliveryWriteReplay(t, database, mode, history, planMode, statements, live)
					deliveryMappedComplete(t, database)
					assertTaskQueueInvariant(t, database)
				})
			}
		})
	}
}

func deliveryMappedSetup(t *testing.T, database *store.Store, mode string, history int) []int64 {
	t.Helper()
	deliveryWriteActivate(t, database, mode)
	if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select 'T-1', n, 'workflow.task.changed', '{"kind":"system","id":"source"}', '{}', false, now()
		from generate_series(1, $1::int + 10) n`, history); err != nil {
		t.Fatal(err)
	}
	for owner := range history / 1000 {
		issue := fmt.Sprintf("T-%d", 21+owner)
		if _, err := database.Pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'TT', $2, 'Completed mapping history', '{"kind":"user","id":"alice"}', 'V')`, issue, 21+owner); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `with target as (
			insert into events (issue_key, seq, type, actor, payload, notify, published_at)
			select $1::text, n, 'workflow.task.dependency_changed', '{"kind":"system","id":"source"}', '{"pending":true}', false, now()
			from generate_series(1, 1000) n returning id, seq
		)
		insert into outbox_task_reconciliations (source_event_id, target_issue, target_event_id)
		select s.id, $1, t.id from target t join events s on s.issue_key = 'T-1' and s.seq = t.seq + $2::int`, issue, owner*1000); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into outbox_task_wake_sources (event_id)
		select id from events where issue_key = 'T-1' and seq > $1`, history); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(t.Context(), `select id from events where issue_key = 'T-1' and seq > $1 order by seq`, history)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) != 10 {
		t.Fatalf("mapped setup has %d live sources: %v", len(ids), err)
	}
	assertTaskQueueInvariant(t, database)
	return ids
}

func deliveryMappedComplete(t *testing.T, database *store.Store) {
	t.Helper()
	var queued, unpublished int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from outbox_task_reconciliation_queue),
		(select count(*) from event_delivery_state where published_at is null)`).Scan(&queued, &unpublished); err != nil || queued != 0 || unpublished != 0 {
		t.Fatalf("mapped completion left queue=%d unpublished=%d: %v", queued, unpublished, err)
	}
}
