package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func shippedMigrationNamed(t *testing.T, name string) pgmigrate.Migration {
	t.Helper()
	for _, migration := range shippedMigrations(t) {
		if _, file, _ := strings.Cut(migration.Name, "_"); file == name+".up.sql" {
			return migration
		}
	}
	t.Fatalf("the embedded set holds no migration named %s", name)
	return pgmigrate.Migration{}
}

func buildHolderMigration(t *testing.T) pgmigrate.Migration {
	t.Helper()
	return shippedMigrationNamed(t, "duty_holds_build_holder")
}

func messageIDValuesMigration(t *testing.T) pgmigrate.Migration {
	t.Helper()
	return shippedMigrationNamed(t, "message_id_values")
}

func TestTheMessageIDMigrationsKeepLegacyRowsUnnamedWithoutRewritingEvents(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, buildHolderMigration(t).Version-1)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	var id int64
	var tuple, transaction string
	var heap uint32
	if err := database.Pool.QueryRow(ctx, `insert into events (seq, type, actor, payload, notify)
		values (0, 'message-id.legacy', '{"kind":"system","id":"test"}', '{}', false)
		returning id, ctid::text, xmin::text, pg_relation_filenode('events')`).Scan(&id, &tuple, &transaction, &heap); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, expires_at)
		values ('legacy', gen_random_uuid(), now())`); err != nil {
		t.Fatal(err)
	}
	if err := database.migrate(ctx, migrationsThrough(t, messageIDValuesMigration(t).Version)); err != nil {
		t.Fatalf("apply the message ID migrations: %v", err)
	}
	var hasCompanion bool
	var afterTuple, afterTransaction string
	var afterHeap uint32
	if err := database.Pool.QueryRow(ctx, `select exists (select from event_message_ids where event_id = e.id),
		e.ctid::text, e.xmin::text, pg_relation_filenode('events') from events e where e.id = $1`, id).
		Scan(&hasCompanion, &afterTuple, &afterTransaction, &afterHeap); err != nil {
		t.Fatal(err)
	}
	if hasCompanion {
		t.Error("the legacy event received a companion")
	}
	if afterTuple != tuple || afterTransaction != transaction || afterHeap != heap {
		t.Errorf("event storage changed from heap %d tuple %s xmin %s to heap %d tuple %s xmin %s", heap, tuple, transaction, afterHeap, afterTuple, afterTransaction)
	}
	if err := database.Pool.QueryRow(ctx, `insert into events (seq, type, actor, payload, notify)
		values (0, 'message-id.legacy-after', '{"kind":"system","id":"test"}', '{}', false)
		returning id`).Scan(&id); err != nil {
		t.Fatalf("an earlier build's insert after migration: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select exists (select from event_message_ids where event_id = $1)`, id).Scan(&hasCompanion); err != nil || hasCompanion {
		t.Errorf("an earlier build's new row received a companion = %t, error %v; want none", hasCompanion, err)
	}
	var build *string
	if err := database.Pool.QueryRow(ctx, `select build_holder::text from duty_holds where name = 'legacy'`).Scan(&build); err != nil || build != nil {
		t.Fatalf("legacy hold build = %v, %v; want null", build, err)
	}
	if err := database.Pool.QueryRow(ctx, `insert into duty_holds (name, holder, expires_at)
		values ('legacy-after', gen_random_uuid(), now()) returning build_holder::text`).Scan(&build); err != nil || build != nil {
		t.Fatalf("an earlier build's new hold build = %v, %v; want null", build, err)
	}
	var eventColumns int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pg_attribute
		where attrelid = 'events'::regclass and attname in ('message_id_value', 'message_id_form')
			and not attisdropped`).Scan(&eventColumns); err != nil || eventColumns != 0 {
		t.Errorf("private metadata columns on events = %d, error %v; want none", eventColumns, err)
	}
	var checks, validated int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where convalidated)
		from pg_constraint where conrelid = 'event_message_ids'::regclass and contype = 'c'`).
		Scan(&checks, &validated); err != nil {
		t.Fatal(err)
	}
	if checks != 1 || validated != 1 {
		t.Errorf("companion CHECK constraints = %d, validated = %d; want one validated check on the new table", checks, validated)
	}
}

func TestTheMessageIDSchemaRefusesUnknownFormsAndNewFormsWithoutAValue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const value = "11111111-1111-4111-8111-111111111111"
	for _, row := range []struct {
		name  string
		form  *int16
		value *string
		state string
	}{
		{name: "unset with a value", value: new(value)},
		{name: "today with a value", form: new(int16(1)), value: new(value)},
		{name: "new with a value", form: new(int16(2)), value: new(value)},
		{name: "unset without a value", state: "23502"},
		{name: "today without a value", form: new(int16(1)), state: "23502"},
		{name: "new without a value", form: new(int16(2)), state: "23502"},
		{name: "form zero", form: new(int16(0)), value: new(value), state: "23514"},
		{name: "unknown form", form: new(int16(3)), value: new(value), state: "23514"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := database.Pool.Exec(t.Context(), `
				with appended as (
					insert into events (seq, type, actor, payload, notify)
					values (0, 'message-id.check', '{"kind":"system","id":"test"}', '{}', false)
					returning id
				)
				insert into event_message_ids (event_id, message_id_form, message_id_value)
				select id, $1, $2 from appended
			`, row.form, row.value)
			if row.state == "" {
				if err != nil {
					t.Fatalf("valid metadata refused: %v", err)
				}
			} else if !ReadSQLState(err).Is(row.state) {
				t.Fatalf("invalid metadata error = %v, want SQLSTATE %s", err, row.state)
			}
		})
	}
	var nullable, defaultValue *string
	if err := database.Pool.QueryRow(t.Context(), `select is_nullable, column_default
		from information_schema.columns where table_schema = 'public'
			and table_name = 'event_message_ids' and column_name = 'message_id_value'`).
		Scan(&nullable, &defaultValue); err != nil || nullable == nil || *nullable != "NO" || defaultValue != nil {
		t.Fatalf("companion value nullable = %v, default = %v, error %v; want NOT NULL without a default", nullable, defaultValue, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		with appended as (
			insert into events (seq, type, actor, payload, notify)
			values (0, 'message-id.no-default', '{"kind":"system","id":"test"}', '{}', false)
			returning id
		)
		insert into event_message_ids (event_id) select id from appended
	`); !ReadSQLState(err).Is("23502") {
		t.Fatalf("omitting the private value error = %v, want NOT NULL violation 23502", err)
	}
}

func TestTheMessageIDCompanionKeepsItsParentIdentityAndCascadesDeletion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	var id int64
	if err := database.Pool.QueryRow(ctx, `
		with appended as (
			insert into events (seq, type, actor, payload, notify)
			values (0, 'message-id.cascade', '{"kind":"system","id":"test"}', '{}', false)
			returning id
		), companion as (
			insert into event_message_ids (event_id, message_id_value)
			select id, '11111111-1111-4111-8111-111111111111' from appended
		)
		select id from appended
	`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into event_message_ids (event_id, message_id_value)
		values ($1, '22222222-2222-4222-8222-222222222222')`, id); !ReadSQLState(err).Is("23505") {
		t.Errorf("a second companion for one event error = %v, want primary key violation 23505", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into event_message_ids (event_id, message_id_value)
		values (-1, '22222222-2222-4222-8222-222222222222')`); !ReadSQLState(err).Is("23503") {
		t.Errorf("a companion without a parent error = %v, want foreign key violation 23503", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from events where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	var companions int
	if err := database.Pool.QueryRow(ctx, `select count(*) from event_message_ids where event_id = $1`, id).Scan(&companions); err != nil || companions != 0 {
		t.Errorf("companions after deleting their event = %d, error %v; want none", companions, err)
	}
}

func TestTheMessageIDMigrationsGrantOnlyTheirAllowedReaderColumns(t *testing.T) {
	t.Parallel()
	buildHolder, messageIDs := buildHolderMigration(t), messageIDValuesMigration(t)
	database := openMigratedTestStore(t, buildHolder.Version-1)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `
		do $$ begin
			if to_regrole('dispatch_reader') is null then create role dispatch_reader nologin; end if;
		exception when duplicate_object or unique_violation then null; end $$;
		alter default privileges revoke all on tables from dispatch_reader;
		alter default privileges revoke all on tables from public;
	`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range []pgmigrate.Migration{buildHolder, messageIDs} {
		if _, err := tx.Exec(ctx, migration.SQL); err != nil {
			t.Fatalf("apply %s with an existing reader role: %v", migration.Name, err)
		}
	}
	for _, column := range []struct{ table, name string }{
		{"event_message_ids", "event_id"},
		{"event_message_ids", "message_id_form"},
		{"duty_holds", "build_holder"},
		{"outbox_message_id_state", "id"},
		{"outbox_message_id_state", "event_cutoff"},
		{"outbox_message_id_state", "cutoff_at"},
		{"server_process_message_id_forms", "instance"},
	} {
		var readable bool
		if err := tx.QueryRow(ctx, `select has_column_privilege('dispatch_reader', $1, $2, 'SELECT')`,
			"public."+column.table, column.name).Scan(&readable); err != nil || !readable {
			t.Errorf("reader access to %s.%s = %t, error %v; want readable", column.table, column.name, readable, err)
		}
	}
	var private, wide bool
	var defaults int
	if err := tx.QueryRow(ctx, `select
		has_column_privilege('dispatch_reader', 'public.event_message_ids', 'message_id_value', 'SELECT'),
		has_table_privilege('dispatch_reader', 'public.event_message_ids', 'SELECT'),
		(select count(*) from pg_default_acl d cross join lateral aclexplode(d.defaclacl) a
			where d.defaclobjtype = 'r' and a.privilege_type = 'SELECT'
				and a.grantee in (0, 'dispatch_reader'::regrole))`).
		Scan(&private, &wide, &defaults); err != nil {
		t.Fatal(err)
	}
	if private || wide || defaults != 0 {
		t.Errorf("reader private access = %t, table SELECT = %t, unsafe defaults = %d; want false, false, zero", private, wide, defaults)
	}
	var columns int
	if err := tx.QueryRow(ctx, `select count(*) from pg_attribute
		where attrelid = 'public.event_message_ids'::regclass and attnum > 0 and not attisdropped`).
		Scan(&columns); err != nil || columns != 3 {
		t.Errorf("companion columns = %d, error %v; want all three", columns, err)
	}
}

func TestTheMessageIDDownsPreserveRowsAndAllowReapply(t *testing.T) {
	t.Parallel()
	buildHolder, messageIDs := buildHolderMigration(t), messageIDValuesMigration(t)
	database := openMigratedTestStore(t, messageIDs.Version)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	var id int64
	if err := database.Pool.QueryRow(ctx, `
		with appended as (
			insert into events (seq, type, actor, payload, notify)
			values (0, 'message-id.down', '{"kind":"system","id":"test"}', '{}', false)
			returning id
		), companion as (
			insert into event_message_ids (event_id, message_id_value, message_id_form)
			select id, '11111111-1111-4111-8111-111111111111', 2 from appended
		)
		select id from appended
	`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, expires_at, build_holder)
		select 'down', named.holder, now(), named.holder from gen_random_uuid() as named(holder)`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range []pgmigrate.Migration{messageIDs, buildHolder} {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, migration.Down)
			return err
		}); err != nil {
			t.Fatalf("run %s in one transaction: %v", migration.DownName, err)
		}
	}
	var eventPresent, holdPresent, companionPresent, columnPresent bool
	var versions int
	if err := database.Pool.QueryRow(ctx, `select
		exists (select from events where id = $1),
		exists (select from duty_holds where name = 'down'),
		to_regclass('public.event_message_ids') is not null,
		exists (select from pg_attribute where attrelid = 'public.duty_holds'::regclass
			and attname = 'build_holder' and not attisdropped),
		(select count(*) from schema_migrations where version = any($2))`,
		id, []int{buildHolder.Version, messageIDs.Version}).
		Scan(&eventPresent, &holdPresent, &companionPresent, &columnPresent, &versions); err != nil {
		t.Fatal(err)
	}
	if !eventPresent || !holdPresent || companionPresent || columnPresent || versions != 0 {
		t.Fatalf("after both downs: event = %t, hold = %t, companion relation = %t, build_holder = %t, migration records = %d; want true, true, false, false, none",
			eventPresent, holdPresent, companionPresent, columnPresent, versions)
	}
	if err := database.migrate(ctx, migrationsThrough(t, messageIDs.Version)); err != nil {
		t.Fatalf("reapply the message ID migrations: %v", err)
	}
	var build *string
	if err := database.Pool.QueryRow(ctx, `select exists (select from event_message_ids where event_id = $1),
		(select build_holder::text from duty_holds where name = 'down')`, id).
		Scan(&companionPresent, &build); err != nil {
		t.Fatal(err)
	}
	if companionPresent || build != nil {
		t.Errorf("after the reapply, the retained event's companion = %t and the retained hold's build = %v; want neither", companionPresent, build)
	}
}

func TestTheMessageIDCutoffStartsUnsetAndAdmitsOnlyOneCompleteState(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	var rows int
	var cutoff *int64
	var at *time.Time
	if err := database.Pool.QueryRow(ctx, `select count(*) from outbox_message_id_state`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("cutoff state has %d rows, want one seeded row", rows)
	}
	if err := database.Pool.QueryRow(ctx, `select event_cutoff, cutoff_at from outbox_message_id_state where id`).Scan(&cutoff, &at); err != nil || cutoff != nil || at != nil {
		t.Fatalf("initial cutoff = (%v, %v), error %v; want (null, null)", cutoff, at, err)
	}
	for _, row := range []struct{ name, statement, state string }{
		{"another true row", `insert into outbox_message_id_state default values`, "23505"},
		{"false row", `insert into outbox_message_id_state (id) values (false)`, "23514"},
		{"cutoff without time", `update outbox_message_id_state set event_cutoff = 0`, "23514"},
		{"time without cutoff", `update outbox_message_id_state set cutoff_at = now()`, "23514"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(ctx, row.statement); !ReadSQLState(err).Is(row.state) {
				t.Fatalf("error = %v, want SQLSTATE %s", err, row.state)
			}
		})
	}
	if _, err := database.Pool.Exec(ctx, `update outbox_message_id_state set event_cutoff = 0, cutoff_at = now()`); err != nil {
		t.Fatalf("record an empty-log cutoff: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update outbox_message_id_state set event_cutoff = null, cutoff_at = null`); err != nil {
		t.Fatalf("clear the cutoff: %v", err)
	}
}
