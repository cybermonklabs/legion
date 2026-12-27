package store

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func TestLiveSchemaProducersGrantOnlyNamedReaderColumns(t *testing.T) {
	t.Parallel()
	database := openContentReaderGrantStore(t)
	var readerPresent bool
	if err := database.Pool.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&readerPresent); err != nil || readerPresent {
		t.Fatalf("private-cluster reader present before prerequisites = %t, error %v; want false", readerPresent, err)
	}
	stages, err := RowSecurityLiveMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var producers []string
	for _, stage := range stages {
		producers = append(producers, stage.Name+".up.sql")
	}
	producers = append(producers, "20261225233021_live_undelivered_marks_owed.up.sql")
	if err := migrateSubset(t, t.Context(), database, migrationFiles, func(version int) bool {
		return version >= 20261225163050 && version < 20261225224901
	}); err != nil {
		t.Fatal(err)
	}
	alterTable := regexp.MustCompile(`(?m)^alter table (?:"public"\."([a-z_][a-z_0-9]*)"|public\.([a-z_][a-z_0-9]*)) ([^;\n]+);`)
	addColumn := regexp.MustCompile(`add column if not exists "?([a-z_][a-z_0-9]*)"? `)
	for _, present := range []bool{false, true} {
		t.Run(fmt.Sprintf("reader present %t", present), func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			var initiallyPresent bool
			if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&initiallyPresent); err != nil || initiallyPresent {
				t.Fatalf("private-cluster reader initially present = %t, error %v; want false", initiallyPresent, err)
			}
			if present {
				contentReaderGrantSQL(t, tx, `create role dispatch_reader nologin nosuperuser nobypassrls;
					grant usage on schema public to dispatch_reader;
					grant select (id) on public.messages to dispatch_reader`)
			}
			initial := contentReaderGrantColumns(t, tx)
			required := map[string]bool{"messages.id": true}
			for _, producer := range producers {
				sql, err := migrationFiles.ReadFile("migrations/" + producer)
				if err != nil {
					t.Fatal(err)
				}
				for _, table := range alterTable.FindAllStringSubmatch(string(sql), -1) {
					name := table[1] + table[2]
					for _, column := range addColumn.FindAllStringSubmatch(table[3], -1) {
						required[name+"."+column[1]] = true
					}
				}
				contentReaderGrantSQL(t, tx, string(sql))
				var gotPresent bool
				if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&gotPresent); err != nil || gotPresent != present {
					t.Fatalf("%s: reader present = %t, error %v; want %t without role creation", producer, gotPresent, err, present)
				}
			}
			columns := contentReaderGrantColumns(t, tx)
			var added []string
			for column := range columns {
				if _, exists := initial[column]; !exists {
					added = append(added, column)
					required[column] = true
				}
			}
			slices.Sort(added)
			for _, column := range []string{
				"messages.undelivered_role", "messages.undelivered_event_ids",
				"live_undelivered_marks_owed.id", "live_undelivered_marks_owed.message_id",
				"live_undelivered_marks_owed.next_attempt_at",
			} {
				if !slices.Contains(added, column) {
					t.Errorf("actual live producers did not add %s", column)
				}
			}
			for _, column := range []string{"messages.project_key", "events.subject_project"} {
				if _, exists := initial[column]; !exists || !required[column] {
					t.Errorf("actual live producer must redeclare existing protection column %s", column)
				}
			}
			if !present {
				return
			}
			probe := "live_reader_" + randomDatabaseSuffix(t)
			contentReaderGrantSQL(t, tx, "create role "+probe+" nologin nosuperuser nobypassrls; grant dispatch_reader to "+probe+"; grant "+probe+" to current_user with set true, inherit false")
			contentReaderGrantSQL(t, tx, "set local role "+probe)
			var superuser, bypass, owns, member bool
			if err := tx.QueryRow(t.Context(), `select bool_or(r.rolsuper), bool_or(r.rolbypassrls),
				exists (select from pg_class c where c.relnamespace = 'public'::regnamespace
				  and pg_has_role(current_user, c.relowner, 'USAGE')),
				pg_has_role(current_user, 'dispatch_reader', 'USAGE')
				from pg_roles r where r.rolname in (current_user, 'dispatch_reader')`).Scan(&superuser, &bypass, &owns, &member); err != nil || superuser || bypass || owns || !member {
				t.Fatalf("reader probe superuser=%t bypass=%t owns=%t member=%t (%v); want false, false, false, true", superuser, bypass, owns, member, err)
			}
			contentReaderGrantSQL(t, tx, "reset role")
			readable := slices.Sorted(maps.Keys(required))
			for _, column := range readable {
				if !columns[column] {
					t.Errorf("live producer omitted the named grant for %s", column)
				}
				table, name, _ := strings.Cut(column, ".")
				query := "select " + pgx.Identifier{name}.Sanitize() + " from " + pgx.Identifier{"public", table}.Sanitize() + " limit 0"
				if err := contentReaderGrantRead(t, tx, probe, query); err != nil {
					t.Errorf("actual reader SELECT of live column %s: %v", column, err)
				}
			}
			for _, query := range []string{
				`select token_hash from public.agent_tokens`,
				`select token_hash from public.agent_read_tokens`,
				`select endpoint from public.push_subscriptions`,
				`select p256dh from public.push_subscriptions`,
				`select auth from public.push_subscriptions`,
			} {
				if err := contentReaderGrantRead(t, tx, probe, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Errorf("withheld SELECT %s: %v; want SQLSTATE 42501", query, err)
				}
			}
			var limited, wide, defaults, unnamed int
			if err := tx.QueryRow(t.Context(), `select
				(select count(*) from pg_shdepend d join pg_roles r on r.oid = d.refobjid
				 where r.rolname = 'dispatch_row_limited' and d.refclassid = 'pg_authid'::regclass and d.deptype in ('a', 'o')),
				(select count(*) from pg_class c cross join lateral aclexplode(c.relacl) a
				 where c.relnamespace = 'public'::regnamespace and a.grantee = 'dispatch_reader'::regrole),
				(select count(*) from pg_default_acl d cross join lateral aclexplode(d.defaclacl) a
				 where a.grantee = 'dispatch_reader'::regrole),
				(select count(*) from pg_class c join pg_attribute a on a.attrelid = c.oid
				 where c.relnamespace = 'public'::regnamespace and c.relname || '.' || a.attname = any($1::text[])
				 and not exists (select from aclexplode(a.attacl) g
				   where g.grantee = 'dispatch_reader'::regrole and g.privilege_type = 'SELECT'))`, readable).Scan(&limited, &wide, &defaults, &unnamed); err != nil || limited != 0 || wide != 0 || defaults != 0 || unnamed != 0 {
				t.Errorf("limited-role privileges/objects=%d reader relation grants=%d default grants=%d required columns without named SELECT=%d (%v); want 0, 0, 0, 0", limited, wide, defaults, unnamed, err)
			}
			control, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			contentReaderGrantSQL(t, control, `revoke select (undelivered_role) on public.messages from dispatch_reader`)
			if contentReaderGrantColumns(t, control)["messages.undelivered_role"] {
				t.Error("missing-grant control did not remove messages.undelivered_role from the readable census")
			}
			if err := contentReaderGrantRead(t, control, probe, `select undelivered_role from public.messages`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("missing live grant control SELECT: %v; want SQLSTATE 42501", err)
			}
			if err := control.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			contentReaderGrantSQL(t, tx, `alter table public.messages add column reader_future_probe text`)
			if err := contentReaderGrantRead(t, tx, probe, `select reader_future_probe from public.messages`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("ungranted later live column SELECT: %v; want SQLSTATE 42501", err)
			}
			var queuedID int64
			if err := tx.QueryRow(t.Context(), `insert into public.live_undelivered_marks_owed (message_id, next_attempt_at)
				values ('11111111-2222-4333-8444-555555555555', '2000-01-01 00:00:00+00') returning id`).Scan(&queuedID); err != nil {
				t.Fatal(err)
			}
			contentReaderGrantSQL(t, tx, "set local role "+probe)
			var gotID int64
			var message string
			var due bool
			if err := tx.QueryRow(t.Context(), `select id, message_id::text, next_attempt_at = timestamptz '2000-01-01 00:00:00+00'
				from public.live_undelivered_marks_owed where id = $1`, queuedID).Scan(&gotID, &message, &due); err != nil || gotID != queuedID || message != "11111111-2222-4333-8444-555555555555" || !due {
				t.Fatalf("seeded live queue read id=%d message=%q due=%t (%v); want %d, the seeded message, true", gotID, message, due, err, queuedID)
			}
			contentReaderGrantSQL(t, tx, "reset role")
		})
	}
}
