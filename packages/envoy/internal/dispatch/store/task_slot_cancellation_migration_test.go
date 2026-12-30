package store

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const taskSlotCancellationVersion = 20261229185330

// TestTheTaskSlotCancellationMigrationBindsOnlyOneToOneRecords holds migration 20261229185330 on
// slots cancelled before it: a slot holds the pair of a recorded cancellation only where that record
// and that slot name each other alone, by issue, task id and reason. Every other cancelled slot holds
// none and is named in a warning. Its down file removes the columns, the check, the trigger and its
// function, and the migration then runs again.
func TestTheTaskSlotCancellationMigrationBindsOnlyOneToOneRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var migration pgmigrate.Migration
	for _, shipped := range shippedMigrations(t) {
		if shipped.Version == taskSlotCancellationVersion {
			migration = shipped
		}
	}
	if migration.Down == "" {
		t.Fatalf("migration %d needs its down file", taskSlotCancellationVersion)
	}
	database := openMigratedTestStore(t, migrationBefore(t, taskSlotCancellationVersion))
	const (
		unique  = "11111111-1111-4111-8111-111111111111"
		twiceA  = "22222222-2222-4222-8222-222222222222"
		twiceB  = "33333333-3333-4333-8333-333333333333"
		shared  = "44444444-4444-4444-8444-444444444444"
		another = "55555555-5555-4555-8555-555555555555"
	)
	execFixture(t, ctx, database, "seed slots cancelled before the migration", `
		insert into projects (key, name, default_assignee) values ('CXL', 'Cancellations', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'CXL-' || n, 'CXL', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'C' || n from generate_series(1, 2) n;
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'plan', plan.id, 'plan', 'project', 'live', jsonb_build_object('issue', plan.issue), now(), '{"kind":"system","id":"seed"}', 0
		from (values ('`+unique+`', 'CXL-1'), ('`+twiceA+`', 'CXL-1'), ('`+twiceB+`', 'CXL-1'), ('`+shared+`', 'CXL-1'),
			('`+another+`', 'CXL-2')) plan(id, issue);
		insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id) values
			('`+unique+`', 2, '{"cancellations":[{"task":"unique","reason":"Only once."}]}', '{}', 0),
			('`+twiceA+`', 3, '{"cancellations":[{"task":"twice","reason":"The same reason."}]}', '{}', 0),
			('`+twiceB+`', 0, '{"cancellations":[{"task":"twice","reason":"The same reason."}]}', '{}', 0),
			('`+shared+`', 1, '{"cancellations":[{"task":"shared","reason":"One record."}]}', '{}', 0),
			('`+another+`', 5, '{"cancellations":[{"task":"unique","reason":"Only once."}]}', '{}', 0),
			('`+another+`', 6, '{"transfers":[{"task":"moved","binding":"moved-2"}]}', '{}', 0);
		insert into workflow_task_slots (issue_key, task_key, task_id, cancelled, cancel_reason) values
			('CXL-1', 'block-unique', 'unique', true, 'Only once.'),
			('CXL-1', 'block-twice', 'twice', true, 'The same reason.'),
			('CXL-1', 'block-shared-1', 'shared', true, 'One record.'),
			('CXL-1', 'block-shared-2', 'shared', true, 'One record.'),
			('CXL-1', 'block-orphan', 'orphan', true, 'No record names this.'),
			('CXL-1', 'block-silent', 'silent', true, null),
			('CXL-1', 'block-active', 'active', false, null),
			('CXL-2', 'block-unique', 'unique', true, 'Only once.');`)

	var mu sync.Mutex
	var warnings []string
	recording := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			if notice.SeverityUnlocalized == "WARNING" {
				mu.Lock()
				defer mu.Unlock()
				warnings = append(warnings, notice.Message)
			}
		}
	})
	up := func(when string) {
		t.Helper()
		if err := recording.migrate(ctx, migrationsThrough(t, taskSlotCancellationVersion)); err != nil {
			t.Fatalf("%s: apply migration %d: %v", when, taskSlotCancellationVersion, err)
		}
	}
	type pair struct {
		plan    *string
		version *int64
	}
	read := func() map[string]pair {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select issue_key || ' ' || task_key, cancellation_plan_id::text, cancellation_plan_version
			from workflow_task_slots where issue_key like 'CXL-%'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		held := map[string]pair{}
		for rows.Next() {
			var slot string
			var stored pair
			if err := rows.Scan(&slot, &stored.plan, &stored.version); err != nil {
				t.Fatal(err)
			}
			held[slot] = stored
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return held
	}
	check := func(when string) {
		t.Helper()
		held := read()
		if len(held) != 8 {
			t.Fatalf("%s: read %d slots, want the 8 seeded", when, len(held))
		}
		bound := map[string]struct {
			plan    string
			version int64
		}{"CXL-1 block-unique": {unique, 2}, "CXL-2 block-unique": {another, 5}}
		for slot, stored := range held {
			want, binds := bound[slot]
			switch {
			case binds && (stored.plan == nil || *stored.plan != want.plan || stored.version == nil || *stored.version != want.version):
				t.Errorf("%s: slot %s holds plan %v version %v, want its one recorded cancellation %s version %d",
					when, slot, heldOrNone(stored.plan), heldOrNone(stored.version), want.plan, want.version)
			case !binds && (stored.plan != nil || stored.version != nil):
				t.Errorf("%s: slot %s holds plan %v version %v, want none: no single recorded cancellation names it",
					when, slot, heldOrNone(stored.plan), heldOrNone(stored.version))
			}
		}
		mu.Lock()
		got := slices.Clone(warnings)
		warnings = nil
		mu.Unlock()
		want := []string{
			"the cancelled task slot block-orphan of CXL-1 holds no cancellation: no recorded cancellation names its task orphan with its reason",
			"the cancelled task slot block-shared-1 of CXL-1 holds no cancellation: the one recorded cancellation of its task shared with its reason matches 2 cancelled slots",
			"the cancelled task slot block-shared-2 of CXL-1 holds no cancellation: the one recorded cancellation of its task shared with its reason matches 2 cancelled slots",
			"the cancelled task slot block-twice of CXL-1 holds no cancellation: 2 recorded cancellations name its task twice with its reason",
			"1 cancelled task slots hold no cancellation: each was cancelled without a reason, so no recorded cancellation names the write that cancelled it",
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the migration warned\n  %s\nwant\n  %s", when, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
	columns := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select 'column ' || column_name from information_schema.columns
			where table_schema = 'public' and table_name = 'workflow_task_slots' and column_name like 'cancellation_plan_%'
			union all select 'constraint ' || conname from pg_constraint where conname = 'workflow_task_slots_cancellation_pair'
			union all select 'trigger ' || tgname from pg_trigger where tgname = 'workflow_task_slot_cancellation_clear'
			union all select 'function ' || proname from pg_proc where proname = 'workflow_task_slot_cancellation_clear'
			order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
		return names
	}
	shape := []string{"column cancellation_plan_id", "column cancellation_plan_version", "constraint workflow_task_slots_cancellation_pair",
		"function workflow_task_slot_cancellation_clear", "trigger workflow_task_slot_cancellation_clear"}

	if got := columns(); len(got) != 0 {
		t.Fatalf("before the migration the schema holds %v, want none of its objects", got)
	}
	up("the first run")
	if got := columns(); !slices.Equal(got, shape) {
		t.Errorf("after the migration the schema holds %v, want %v", got, shape)
	}
	check("after the first run")

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range pgmigrate.Statements(migration.Down) {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("run the down file of %d: %v", taskSlotCancellationVersion, err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from schema_migrations where version = $1`, taskSlotCancellationVersion); err != nil {
		t.Fatalf("remove the recorded version: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the down file: %v", err)
	}
	if got := columns(); len(got) != 0 {
		t.Errorf("after the down file the schema holds %v, want none of the migration's objects", got)
	}
	up("the run after the down file")
	if got := columns(); !slices.Equal(got, shape) {
		t.Errorf("after the migration runs again the schema holds %v, want %v", got, shape)
	}
	check("after the run after the down file")
}

// heldOrNone prints a nullable cancellation column, naming an absent one.
func heldOrNone[T any](value *T) any {
	if value == nil {
		return "(none)"
	}
	return *value
}
