package outbox

import (
	"context"
	"fmt"
	"reflect"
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
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'BB';
		insert into issues (key, project_key, number, title, created_by, rank) values
		('AA-2', 'AA', 2, 'Same project', '{"kind":"user","id":"alice"}', 'V'),
		('BB-2', 'BB', 2, 'Unrecorded foreign target', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	source := appendEvent(t, database, broker, model.Event{IssueKey: new("AA-1"), Project: "AA", Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA'`); err != nil {
		t.Fatal(err)
	}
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
	type owedWake struct {
		subject    string
		unappended bool
	}
	resolve := func(tx pgx.Tx) []owedWake {
		t.Helper()
		item := &batchEvent{pendingEvent: pendingEvent{event: source, owner: "AA-1", marked: true}}
		deps := Deps{snapshot: tx, TaskPlanDependents: eachSource(func(context.Context, store.Queryer, string) ([]string, error) {
			return []string{"BB-2", "AA-2", "BB-2"}, nil
		})}
		if err := resolveDestinations(t.Context(), deps, []*batchEvent{item}); err != nil {
			t.Fatal(err)
		}
		if item.resolveErr != nil {
			t.Fatalf("the snapshot resolved with %v", item.resolveErr)
		}
		var owed []owedWake
		for _, dest := range item.destinationsOf {
			if plainSendKind(dest.subject) == sendTaskDependency && item.owes(dest, nil, nil) {
				owed = append(owed, owedWake{dest.subject, dest.unappended})
			}
		}
		return owed
	}
	first := begin()
	local := contracts.DispatchIssueSubject("AA", "AA-2", report.TaskDependencyChangedEvent)
	foreign := contracts.DispatchIssueSubject("BB", "BB-2", report.TaskDependencyChangedEvent)
	want := []owedWake{{local, false}, {inlineBB1Wake, true}, {foreign, true}}
	if got := resolve(first); !slices.Equal(got, want) {
		t.Fatalf("hidden source owes %v, want its same-project wake and both wakes still to append %v", got, want)
	}
	if fingerprint() != before {
		t.Fatal("read-only resolution changed delivery rows, pair identity, target sequence or the event id sequence")
	}
	writer := poolguard.ForConcurrentWorker(t.Context())
	if _, err := database.Pool.Exec(writer, `update projects set visibility = 'public' where key = 'AA'`); err != nil {
		t.Fatal(err)
	}
	if got := resolve(first); !slices.Equal(got, want) {
		t.Fatalf("one snapshot mixed later visibility into %v, want %v", got, want)
	}
	if err := first.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := begin()
	want = []owedWake{{local, false}, {inlineBB1Wake, false}, {foreign, false}}
	if got := resolve(second); !slices.Equal(got, want) {
		t.Fatalf("next snapshot owes %v, want every wake of a public source %v", got, want)
	}
	if err := pgx.BeginFunc(writer, database.Pool, func(tx pgx.Tx) error {
		_, err := appendTaskReconciliation(writer, tx, broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	afterWrite := fingerprint()
	if got := resolve(second); !slices.Equal(got, want) {
		t.Fatalf("one snapshot mixed a later mapping into %v, want %v", got, want)
	}
	if err := second.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	third := begin()
	want = slices.Delete(want, 1, 2)
	if got := resolve(third); !slices.Equal(got, want) {
		t.Fatalf("next snapshot owes %v, want the mapped pair removed from %v", got, want)
	}
	if err := third.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fingerprint() != afterWrite {
		t.Fatal("snapshot resolution wrote outside its read-only transaction")
	}
}

func TestAnOwedWakeCountsOnceBeforeAndAfterTheSendResolvesIt(t *testing.T) {
	t.Parallel()
	database, broker := storetest.Open(t), events.NewBroker()
	seedRecordProjects(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'BB'`); err != nil {
		t.Fatal(err)
	}
	target := taskDependentIssue{project: "BB", issue: "BB-1"}
	sourceless, err := taskDependentDestination(contracts.Envelope{}, 0, target)
	if err != nil {
		t.Fatal(err)
	}
	sourceless.unappended = true
	type owedWakes struct{ bySource, byTarget int }
	for _, row := range []struct {
		visibility string
		stateOnly  bool
	}{
		{model.ProjectPrivate, false},
		{model.ProjectPublic, false},
		{model.ProjectPublic, true},
		{model.ProjectPrivate, true},
	} {
		deliveryTable := "events"
		if row.stateOnly {
			activateStateOnly(t, database)
			deliveryTable = "event_delivery_state"
		}
		source := fmt.Sprintf("%s source, state only %t", row.visibility, row.stateOnly)
		targetEvent := row.stateOnly && row.visibility == model.ProjectPrivate
		for _, pair := range []struct {
			name, published, refused string
			inline, mapped           bool
		}{
			{name: "no recorded pair"},
			{name: "published wake with no recorded pair", published: inlineBB1Wake},
			{name: "inline pair with no answer", inline: true},
			{name: "inline pair refused for good", inline: true, refused: inlineBB1Wake},
			{name: "inline pair published", inline: true, published: inlineBB1Wake},
			{name: "mapped pair", mapped: true},
		} {
			written := appendEvent(t, database, broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
			if pair.inline {
				recordInlineBB1Wake(t, database, written.ID)
			}
			if pair.mapped {
				if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					_, err := appendTaskReconciliation(t.Context(), tx, broker, written.ID, target)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			delivered := recordedSet{}
			if pair.published != "" {
				delivered = recordedSetOf([]string{pair.published})
			}
			if pair.refused != "" {
				delivered.add(pair.refused)
			}
			if _, err := database.Pool.Exec(t.Context(), `update `+deliveryTable+` set
				published_destinations = case when $2 = '' then '{}'::text[] else array[$2::text] end,
				refused_destinations = case when $3 = '' then '{}'::jsonb else jsonb_build_object($3::text, 'refused') end where id = $1`,
				written.ID, pair.published, pair.refused); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = $1 where key = 'AA'`, row.visibility); err != nil {
				t.Fatal(err)
			}
			item, _, err := Envelope(written, "")
			if err != nil {
				t.Fatal(err)
			}
			event := &batchEvent{pendingEvent: pendingEvent{event: written}, item: item, delivered: delivered}
			count := func(destinations []destination, err error) owedWakes {
				t.Helper()
				if err != nil {
					t.Fatalf("%s of a %s: %v", pair.name, source, err)
				}
				var owed owedWakes
				for _, dest := range destinations {
					if dest.unappended != targetEvent || targetEvent && !reflect.DeepEqual(dest, sourceless) {
						t.Fatalf("%s of a %s resolved to %+v with envelope %+v", pair.name, source, dest, dest.envelope)
					}
					if event.owes(dest, nil, nil) {
						owed.bySource++
					}
				}
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from outbox_task_reconciliation_queue q
					join outbox_task_reconciliations r on r.target_event_id = q.id where r.source_event_id = $1`, written.ID).Scan(&owed.byTarget); err != nil {
					t.Fatal(err)
				}
				return owed
			}
			before := count(readTaskWakeDestinations(t.Context(), database.Pool, event, []taskDependentIssue{target}))
			sent := count(taskWakeDestinations(t.Context(), Deps{Store: database, Broker: broker}, event, []taskDependentIssue{target}))
			after := count(readTaskWakeDestinations(t.Context(), database.Pool, event, []taskDependentIssue{target}))
			want := owedWakes{bySource: 1}
			switch {
			case pair.mapped:
				want = owedWakes{byTarget: 1}
			case pair.published != "", pair.refused != "" && !targetEvent:
				want = owedWakes{}
			}
			resolved := want
			if targetEvent && want.bySource == 1 {
				resolved = owedWakes{byTarget: 1}
			}
			if before != want || sent != resolved || after != resolved {
				t.Errorf("%s of a %s: the wake counts %+v before the send, %+v by the send and %+v after it, want %+v, then %+v twice",
					pair.name, source, before, sent, after, want, resolved)
			}
		}
	}
}
