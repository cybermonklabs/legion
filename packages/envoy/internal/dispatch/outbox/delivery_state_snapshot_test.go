package outbox

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestDeliveryStateTaskResolutionUsesOnlyItsReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	seedSecondIssue(t, database, "T-2")
	if _, err := database.Pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-3', 'TT', 3, 'Blocked issue', '{"kind":"user","id":"alice"}', 'W')`); err != nil {
		t.Fatal(err)
	}
	source := appendEvent(t, database, events.NewBroker(), model.Event{IssueKey: new("T-1"), Project: "TT", Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	activateStateOnly(t, database)
	fingerprint := func() string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(poolguard.ForConcurrentWorker(t.Context()), `select jsonb_build_array(
			(select jsonb_agg(to_jsonb(e) || jsonb_build_object('xmin', e.xmin::text, 'ctid', e.ctid::text) order by id) from events e),
			(select jsonb_agg(to_jsonb(s) || jsonb_build_object('xmin', s.xmin::text) order by id) from event_delivery_state s),
			(select jsonb_agg(to_jsonb(q) || jsonb_build_object('xmin', q.xmin::text) order by id) from event_delivery_queue q),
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
		item := &batchEvent{pendingEvent: pendingEvent{event: source, owner: "T-1", marked: true}}
		deps := Deps{snapshot: tx, TaskPlanDependents: func(_ context.Context, _ store.Queryer, sources []string) (map[string][]string, error) {
			dependents := map[string][]string{}
			for _, source := range sources {
				dependents[source] = []string{"T-2", "T-1", "T-2"}
			}
			return dependents, nil
		}}
		if err := resolveDestinations(t.Context(), deps, []*batchEvent{item}); err != nil {
			t.Fatal(err)
		}
		if item.resolveErr != nil {
			t.Fatalf("the snapshot resolved with %v", item.resolveErr)
		}
		var owed []string
		for _, dest := range item.destinationsOf {
			if plainSendKind(dest.subject) == sendTaskDependency && item.owes(dest, nil, nil) {
				owed = append(owed, dest.subject)
			}
		}
		return owed
	}
	first := begin()
	planned := contracts.DispatchIssueSubject("TT", "T-2", report.TaskDependencyChangedEvent)
	blocked := contracts.DispatchIssueSubject("TT", "T-3", report.TaskDependencyChangedEvent)
	want := []string{planned}
	if got := resolve(first); !slices.Equal(got, want) {
		t.Fatalf("the source owes the wakes %v, want %v", got, want)
	}
	if _, err := database.Pool.Exec(poolguard.ForConcurrentWorker(t.Context()),
		`insert into issue_links (issue_key, kind, target_key) values ('T-3', 'blocked_by', 'T-1')`); err != nil {
		t.Fatal(err)
	}
	if got := resolve(first); !slices.Equal(got, want) {
		t.Fatalf("one snapshot mixed a later link into %v, want %v", got, want)
	}
	if err := first.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := begin()
	want = []string{planned, blocked}
	if got := resolve(second); !slices.Equal(got, want) {
		t.Fatalf("the next snapshot owes the wakes %v, want %v", got, want)
	}
	if err := second.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fingerprint() != before {
		t.Fatal("read-only resolution changed delivery rows, an issue's sequence or the event id sequence")
	}
}
