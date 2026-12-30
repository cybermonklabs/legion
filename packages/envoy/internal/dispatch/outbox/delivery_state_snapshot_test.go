package outbox

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

func TestDeliveryStateTaskResolutionUsesOnlyItsReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRecordProjects(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = case key when 'AA' then 'private' else 'public' end;
		insert into issues (key, project_key, number, title, created_by, rank) values
		('AA-2', 'AA', 2, 'Same project', '{"kind":"user","id":"alice"}', 'V'),
		('BB-2', 'BB', 2, 'Eligible foreign target', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	source := appendEvent(t, database, broker, model.Event{IssueKey: new("AA-1"), Project: "AA", Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	if _, err := database.Pool.Exec(t.Context(), `insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject)
		values ($1, 'BB-1', $2)`, source.ID, contracts.DispatchIssueSubject("BB", "BB-1", report.TaskDependencyChangedEvent)); err != nil {
		t.Fatal(err)
	}
	activateStateOnly(t, database)
	fingerprint := func() string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(poolguard.ForConcurrentWorker(t.Context()), `select jsonb_build_array(
			(select jsonb_agg(to_jsonb(e) || jsonb_build_object('xmin', e.xmin::text, 'ctid', e.ctid::text) order by id) from events e),
			(select jsonb_agg(to_jsonb(s) || jsonb_build_object('xmin', s.xmin::text) order by id) from event_delivery_state s),
			(select jsonb_agg(to_jsonb(q) || jsonb_build_object('xmin', q.xmin::text) order by id) from event_delivery_queue q),
			(select jsonb_agg(to_jsonb(r) || jsonb_build_object('xmin', r.xmin::text) order by source_event_id, target_issue) from outbox_task_reconciliations r),
			(select jsonb_agg(to_jsonb(q) || jsonb_build_object('xmin', q.xmin::text) order by id) from outbox_task_reconciliation_queue q),
			(select jsonb_agg(jsonb_build_array(key, last_seq) order by key) from issues),
			(select jsonb_build_array(last_value, is_called) from events_id_seq))::text`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := fingerprint()
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	resolve := func(tx pgx.Tx) []string {
		t.Helper()
		var visibility string
		if err := tx.QueryRow(t.Context(), `select visibility from projects where key = 'AA'`).Scan(&visibility); err != nil {
			t.Fatal(err)
		}
		item := &batchEvent{pendingEvent: pendingEvent{event: source, owner: "AA-1", visibility: visibility, marked: true}}
		deps := Deps{snapshot: tx, TaskPlanDependents: eachSource(func(context.Context, store.Queryer, string) ([]string, error) {
			return []string{"BB-2", "AA-2", "BB-2"}, nil
		})}
		if err := resolveDestinations(t.Context(), deps, []*batchEvent{item}); err != nil {
			t.Fatal(err)
		}
		if visibility == model.ProjectPrivate && !errors.Is(item.resolveErr, errLegacyTaskReconciliationUnknown) ||
			visibility == model.ProjectPublic && item.resolveErr != nil {
			t.Fatalf("snapshot visibility %q resolved with %v", visibility, item.resolveErr)
		}
		var subjects []string
		for _, dest := range item.destinationsOf {
			if slices.Contains([]string{"AA-2", "BB-1", "BB-2"}, dest.id) {
				subjects = append(subjects, dest.subject)
			}
		}
		slices.Sort(subjects)
		return subjects
	}
	first := begin()
	want := []string{
		contracts.DispatchIssueSubject("BB", "BB-2", report.TaskDependencyChangedEvent),
		contracts.PrivateSubject("AA", contracts.DispatchIssueSubject("AA", "AA-2", report.TaskDependencyChangedEvent)),
	}
	slices.Sort(want)
	if got := resolve(first); !slices.Equal(got, want) {
		t.Fatalf("hidden source owes %v, want eligible foreign and same-project targets %v", got, want)
	}
	if fingerprint() != before {
		t.Fatal("read-only resolution changed delivery rows, pair identity, target sequence or the event id sequence")
	}
	writer := poolguard.ForConcurrentWorker(t.Context())
	if _, err := database.Pool.Exec(writer, `update event_delivery_state set published_destinations = array[$2::text] where id = $1`, source.ID, want[0]); err != nil {
		t.Fatal(err)
	}
	afterWrite := fingerprint()
	if got := resolve(first); !slices.Equal(got, want) {
		t.Fatalf("one snapshot mixed later completion into %v, want %v", got, want)
	}
	if fingerprint() != afterWrite {
		t.Fatal("snapshot resolution changed history after the completion write")
	}
	if err := first.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := begin()
	want = want[1:]
	if got := resolve(second); !slices.Equal(got, want) {
		t.Fatalf("next snapshot owes %v, want completed foreign pair removed from %v", got, want)
	}
	if _, err := database.Pool.Exec(writer, `update projects set visibility = 'public' where key = 'AA'`); err != nil {
		t.Fatal(err)
	}
	afterWrite = fingerprint()
	if got := resolve(second); !slices.Equal(got, want) {
		t.Fatalf("one snapshot mixed later visibility into %v, want %v", got, want)
	}
	if err := second.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	third := begin()
	want = []string{
		contracts.DispatchIssueSubject("AA", "AA-2", report.TaskDependencyChangedEvent),
		contracts.DispatchIssueSubject("BB", "BB-1", report.TaskDependencyChangedEvent),
		contracts.DispatchIssueSubject("BB", "BB-2", report.TaskDependencyChangedEvent),
	}
	if got := resolve(third); !slices.Equal(got, want) {
		t.Fatalf("next snapshot owes %v, want current public pair modes %v", got, want)
	}
	if err := third.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fingerprint() != afterWrite {
		t.Fatal("snapshot resolution wrote outside its read-only transaction")
	}
}
