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
		(102, 'HIDDEN-1', 1, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false)`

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
				values (103, 'HIDDEN-1', 2, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false)`,
			read:           `select count(*)::text from event_delivery_state s join event_delivery_queue q using (id) where id = 103`,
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
			control:   "2",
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
				execScript(t, ctx, database, "make the writer", checkScopeWriter)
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

func TestTheTriggerOwnersMigrationsTakeTheThreeLooks(t *testing.T) {
	t.Parallel()
	named := regexp.MustCompile(`p\.proname in \([^)]*\)`)
	looks := func(t *testing.T, file string) string {
		t.Helper()
		_, rest, begins := strings.Cut(readMigrationText(t, file), "do $bindings$")
		block, _, ends := strings.Cut(rest, "$bindings$;")
		if !begins || !ends || len(named.FindAllString(block, -1)) != 1 {
			t.Fatalf("%s holds no block of looks that names its functions once", file)
		}
		return named.ReplaceAllString(block, "")
	}
	const (
		searchUpkeepOwnersUp      = "20261230112931_search_upkeep_function_owners.up.sql"
		workflowStepOwnersUp      = "20270101200000_workflow_step_owner_functions.up.sql"
		workflowStepOwnersVersion = 20270101200000
	)
	for _, migration := range []struct {
		up              string
		version, before int
		closedBefore    bool
	}{
		{up: deliveryTriggerOwnersUp, version: deliveryTriggerOwnersVersion, before: deliveryTriggersClosedVersion},
		{up: workflowStepOwnersUp, version: workflowStepOwnersVersion, before: workflowStepOwnersVersion, closedBefore: true},
	} {
		t.Run(migration.up, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if looks(t, migration.up) != looks(t, searchUpkeepOwnersUp) {
				t.Errorf("%s takes other looks than %s", migration.up, searchUpkeepOwnersUp)
			}

			text := readMigrationText(t, migration.up)
			var raised []string
			for _, function := range regexp.MustCompile(`(?m)^alter function (public\.\w+\(\)) security definer`).FindAllStringSubmatch(text, -1) {
				raised = append(raised, function[1])
			}
			if len(raised) == 0 {
				t.Fatalf("%s gives no function to its owner", migration.up)
			}
			database := openMigratedTestStore(t, migrationBefore(t, migration.before))
			functions := strings.Join(raised, ", ")
			if migration.closedBefore {
				execFixture(t, ctx, database, "open the functions to PUBLIC", "grant execute on function "+functions+" to public")
			}
			err := runScript(ctx, database, text)
			if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
				t.Fatalf("the migration beside functions that are open to PUBLIC answers %v, want it refused", err)
			}
			for _, function := range raised {
				if !strings.Contains(err.Error(), "PUBLIC may execute "+function) {
					t.Errorf("the refusal does not name %s, which is still open to PUBLIC: %v", function, err)
				}
			}
			if migration.closedBefore {
				execFixture(t, ctx, database, "close the functions to PUBLIC", "revoke execute on function "+functions+" from public")
			}
			if err := database.MigrateThrough(ctx, migration.version); err != nil {
				t.Errorf("the migration once the functions are closed: %v", err)
			}
		})
	}
}
