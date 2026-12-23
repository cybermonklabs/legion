package store

import (
	"context"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"
)

func messageIDValuesVersion(t *testing.T) int {
	t.Helper()
	files, err := fs.Glob(migrationFiles, "migrations/*_message_id_values.up.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("find the message ID values migration: files %v, error %v; want one", files, err)
	}
	prefix, _, _ := strings.Cut(path.Base(files[0]), "_")
	version, err := strconv.Atoi(prefix)
	if err != nil {
		t.Fatal(err)
	}
	return version
}

func TestTheMessageIDMigrationKeepsLegacyEventsValuelessWithoutRewritingThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version := messageIDValuesVersion(t)
	database := openMigratedTestStore(t, version-1)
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
	if err := database.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("apply the message ID values migration: %v", err)
	}
	var value *string
	var form *int16
	var afterTuple, afterTransaction string
	var afterHeap uint32
	if err := database.Pool.QueryRow(ctx, `select message_id_value::text, message_id_form,
		ctid::text, xmin::text, pg_relation_filenode('events') from events where id = $1`, id).
		Scan(&value, &form, &afterTuple, &afterTransaction, &afterHeap); err != nil {
		t.Fatal(err)
	}
	if value != nil || form != nil {
		t.Errorf("legacy event metadata = (%v, %v), want null value and form", value, form)
	}
	if afterTuple != tuple || afterTransaction != transaction || afterHeap != heap {
		t.Errorf("event storage changed from heap %d tuple %s xmin %s to heap %d tuple %s xmin %s", heap, tuple, transaction, afterHeap, afterTuple, afterTransaction)
	}
	if err := database.Pool.QueryRow(ctx, `insert into events (seq, type, actor, payload, notify)
		values (0, 'message-id.legacy-after', '{"kind":"system","id":"test"}', '{}', false)
		returning message_id_value::text, message_id_form`).Scan(&value, &form); err != nil {
		t.Fatalf("an earlier build's insert after migration: %v", err)
	}
	if value != nil || form != nil {
		t.Errorf("an earlier build's new row received metadata = (%v, %v), want null value and form", value, form)
	}
	var build *string
	if err := database.Pool.QueryRow(ctx, `select build_holder::text from duty_holds where name = 'legacy'`).Scan(&build); err != nil || build != nil {
		t.Fatalf("legacy hold build = %v, %v; want null", build, err)
	}
	if err := database.Pool.QueryRow(ctx, `insert into duty_holds (name, holder, expires_at)
		values ('legacy-after', gen_random_uuid(), now()) returning build_holder::text`).Scan(&build); err != nil || build != nil {
		t.Fatalf("an earlier build's new hold build = %v, %v; want null", build, err)
	}
	var checks, validated int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where c.convalidated)
		from pg_constraint c
		where c.conrelid = 'events'::regclass and c.contype = 'c'
			and exists (
				select from unnest(c.conkey) k(attnum)
				join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.attnum
				where a.attname in ('message_id_value', 'message_id_form'))`).Scan(&checks, &validated); err != nil {
		t.Fatal(err)
	}
	if checks != 2 || validated != 0 {
		t.Errorf("message ID constraints = %d, validated = %d; want two NOT VALID checks", checks, validated)
	}
}

func TestTheMessageIDSchemaRefusesUnknownFormsAndNewFormsWithoutAValue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, row := range []struct {
		name  string
		form  *int16
		value *string
		valid bool
	}{
		{name: "unset", valid: true},
		{name: "today without a value", form: new(int16(1)), valid: true},
		{name: "new with a value", form: new(int16(2)), value: new("11111111-1111-4111-8111-111111111111"), valid: true},
		{name: "new without a value", form: new(int16(2))},
		{name: "form zero", form: new(int16(0))},
		{name: "unknown form", form: new(int16(3)), value: new("11111111-1111-4111-8111-111111111111")},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := database.Pool.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify, message_id_form, message_id_value)
				values (0, 'message-id.check', '{"kind":"system","id":"test"}', '{}', false, $1, $2)`, row.form, row.value)
			if row.valid {
				if err != nil {
					t.Fatalf("valid metadata refused: %v", err)
				}
			} else if !ReadSQLState(err).Is("23514") {
				t.Fatalf("invalid metadata error = %v, want check violation 23514", err)
			}
		})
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
