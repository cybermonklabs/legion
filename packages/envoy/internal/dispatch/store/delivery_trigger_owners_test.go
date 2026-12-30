package store

import (
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const (
	deliveryTriggersClosedVersion = 20261230085000
	deliveryTriggerOwnersVersion  = 20261230085001
	deliveryTriggerOwnersUp       = "20261230085001_delivery_trigger_owners.up.sql"
)

const deliveryTriggerSeed = checkScopeSeed + `;
	insert into events (id, issue_key, seq, type, actor, payload, notify) values
		(101, 'SEEN-1', 1, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false),
		(102, 'HIDDEN-1', 1, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false),
		(103, 'HIDDEN-1', 2, 'workflow.task.dependency_changed', '{"kind":"system","id":"test"}', '{"pending":true}', false)`

const hideEventsOfTheHiddenProject = `
	alter table events enable row level security;
	create policy writer_writes on events to dispatch_reader using (true);
	create policy writer_sees_one_project on events as restrictive to dispatch_reader using (issue_key like 'SEEN-%') with check (true)`

// Each delivery row is then seen by whoever sees its event.
const hideDeliveriesOfHiddenEvents = `
	alter table event_delivery_state enable row level security;
	create policy writer_writes on event_delivery_state to dispatch_reader using (true);
	create policy writer_sees_its_events on event_delivery_state as restrictive to dispatch_reader
		using (exists (select from events e where e.id = event_delivery_state.id));
	alter table event_delivery_queue enable row level security;
	create policy writer_writes on event_delivery_queue to dispatch_reader using (true);
	create policy writer_sees_its_events on event_delivery_queue as restrictive to dispatch_reader
		using (exists (select from events e where e.id = event_delivery_queue.id))`

func TestAWriteKeepsTheDeliveryStateOfAnEventItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		function, seed, statement, read string
		want, control                   string
		controlRefused                  bool
	}{
		{
			function: "event_delivery_from_legacy",
			seed:     hideDeliveriesOfHiddenEvents,
			statement: `insert into events (id, issue_key, seq, type, actor, payload, notify)
				values (104, 'HIDDEN-1', 3, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false)`,
			read:           `select count(*)::text from event_delivery_state s join event_delivery_queue q using (id) where id = 104`,
			want:           "1",
			control:        "0",
			controlRefused: true,
		},
		{
			function:  "event_delivery_changed",
			statement: `update event_delivery_state set published_at = now() where id = 102`,
			read:      `select count(*)::text from event_delivery_queue where id = 102`,
			want:      "0",
			control:   "1",
		},
		{
			function:  "outbox_task_reconciliation_scheduled",
			statement: `insert into outbox_task_reconciliations (source_event_id, target_issue, target_event_id) values (101, 'HIDDEN-1', 103)`,
			read:      `select count(*)::text from outbox_task_reconciliation_queue where id = 103`,
			want:      "1",
			control:   "0",
		},
		{
			function:  "event_delivery_removed",
			seed:      hideDeliveriesOfHiddenEvents,
			statement: `delete from events where id = 101`,
			read:      `select ((select count(*) from event_delivery_state where id = 101) + (select count(*) from event_delivery_queue where id = 101))::text`,
			want:      "0",
			control:   "2",
		},
		{
			function:  "event_delivery_truncated",
			seed:      hideDeliveriesOfHiddenEvents + `; grant truncate on all tables in schema public to dispatch_reader`,
			statement: `truncate events cascade`,
			read:      `select count(*)::text from event_delivery_state`,
			want:      "0",
			control:   "3",
		},
	} {
		for _, rights := range []struct {
			name, change string
			owner        bool
		}{
			{"as released", `select`, true},
			{"control: with its caller's rights", `alter function public.` + write.function + `() security invoker`, false},
		} {
			t.Run(write.function+", "+rights.name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				database := openTestStore(t)
				execFixture(t, ctx, database, "seed", deliveryTriggerSeed)
				execFixture(t, ctx, database, "make the writer", checkScopeWriter)
				execFixture(t, ctx, database, "hide the events", hideEventsOfTheHiddenProject)
				if write.seed != "" {
					execFixture(t, ctx, database, "seed the case", write.seed)
				}
				execFixture(t, ctx, database, "give the function its rights", rights.change)
				err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `set local role dispatch_reader`); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, write.statement)
					return err
				})
				refused, want := false, write.want
				if !rights.owner {
					refused, want = write.controlRefused, write.control
				}
				if refused != ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) || !refused && err != nil {
					t.Fatalf("the write answers %v, want it refused = %t", err, refused)
				}
				if got := readText(t, database, write.read); got != want {
					t.Errorf("after the write %s answers %s, want %s", write.read, got, want)
				}
			})
		}
	}
}

func TestTheDeliveryTriggerOwnersMigrationTakesTheThreeLooks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	named := regexp.MustCompile(`p\.proname in \([^)]*\)`)
	looks := func(file string) string {
		_, rest, begins := strings.Cut(readMigrationText(t, file), "do $bindings$")
		block, _, ends := strings.Cut(rest, "$bindings$;")
		if !begins || !ends || len(named.FindAllString(block, -1)) != 1 {
			t.Fatalf("%s holds no block of looks that names its functions once", file)
		}
		return named.ReplaceAllString(block, "")
	}
	if looks(deliveryTriggerOwnersUp) != looks(checkScopeOwnersUp) {
		t.Errorf("%s takes other looks than %s, whose looks the tests of that file hold", deliveryTriggerOwnersUp, checkScopeOwnersUp)
	}

	text := readMigrationText(t, deliveryTriggerOwnersUp)
	raised := regexp.MustCompile(`(?m)^alter function (public\.\w+\(\)) security definer`).FindAllStringSubmatch(text, -1)
	if len(raised) == 0 {
		t.Fatalf("%s gives no function to its owner", deliveryTriggerOwnersUp)
	}
	database := openMigratedTestStore(t, migrationBefore(t, deliveryTriggersClosedVersion))
	_, err := database.Pool.Exec(ctx, text)
	if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Fatalf("the migration beside functions that are open to PUBLIC answers %v, want it refused", err)
	}
	for _, function := range raised {
		if !strings.Contains(err.Error(), "PUBLIC may execute "+function[1]) {
			t.Errorf("the refusal does not name %s, which is still open to PUBLIC: %v", function[1], err)
		}
	}
	if err := database.MigrateThrough(ctx, deliveryTriggerOwnersVersion); err != nil {
		t.Errorf("the migration once the functions are closed: %v", err)
	}
}
