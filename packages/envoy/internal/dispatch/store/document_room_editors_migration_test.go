package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// registrationTableCatalog is server_process_room_editors' columns and its constraints, each a
// line, a not-null constraint aside, which PostgreSQL 18 and later record in pg_constraint too.
const registrationTableCatalog = `
	select 'column ' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod) ||
		case when a.attnotnull then ' not null' else '' end
	from pg_attribute a
	where a.attrelid = 'server_process_room_editors'::regclass and a.attnum > 0 and not a.attisdropped
	union all
	select 'constraint ' || r.conname || ' ' || pg_get_constraintdef(r.oid)
	from pg_constraint r where r.conrelid = 'server_process_room_editors'::regclass and r.contype <> 'n'`

// The editors migration (20261204154738) locks no server_processes, which every page reads and
// every process heartbeats into: server_processes is not among the tables its text touches
// (pgmigrate.TouchedTables), which TestTouchedTablesOfEveryMigrationAreTheTablesItLocks holds to
// the locks each migration takes. The table it creates, where a process states that it reports
// its editors, holds the one column instance, as its primary key, and no other constraint, so no
// foreign key, which would lock server_processes.
func TestTheEditorsMigrationTakesNoLockOnServerProcesses(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const file = "20261204154738_document_room_editors.up.sql"
	sql, err := migrationFiles.ReadFile("migrations/" + file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	if touched := pgmigrate.TouchedTables(string(sql)); slices.Contains(touched, "server_processes") {
		t.Errorf("%s touches %v, want no server_processes among them", file, touched)
	}

	database := openMigratedTestStore(t, latestVersion)
	rows, err := database.Pool.Query(ctx, registrationTableCatalog)
	if err != nil {
		t.Fatalf("read server_process_room_editors in the catalogs: %v", err)
	}
	registrations, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read server_process_room_editors in the catalogs: %v", err)
	}
	slices.Sort(registrations)
	if want := []string{"column instance uuid not null", "constraint server_process_room_editors_pkey PRIMARY KEY (instance)"}; !slices.Equal(registrations, want) {
		t.Errorf("server_process_room_editors holds %q, want only %q: no other column, and no foreign key", registrations, want)
	}
}

// On a store Migrate brought up to date, document_room_editors' statement triggers (migration
// 20261204154738) notify dispatch_document_editors once for each document an insert or a delete
// touched, and an update of seen_at notifies nothing.
func TestTheEditorsTriggersNotifyEachTouchedArtifact(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	database := openMigratedTestStore(t, latestVersion)
	const (
		first   = "10000000-0000-4000-8000-000000000001"
		second  = "10000000-0000-4000-8000-000000000002"
		process = "10000000-0000-4000-8000-000000000003"
		channel = "dispatch_document_editors"
		mark    = "end of test write"
	)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifacts (id, project_key, slug, name, kind, created_by) values
			($1, 'TEST', 'first', 'First', 'doc', '{"kind":"user","id":"alice"}'),
			($2, 'TEST', 'second', 'Second', 'doc', '{"kind":"user","id":"alice"}')`, first, second); err != nil {
		t.Fatalf("seed the two documents: %v", err)
	}
	listener := connectForTest(t, ctx, database)
	if _, err := listener.Exec(ctx, "listen "+channel); err != nil {
		t.Fatalf("listen on %s: %v", channel, err)
	}

	writeAndRead := func(what, sql string, want []string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		// The marker commits after the write, so it arrives after every notification from it.
		// An unexpected notification or an absent one fails without waiting on a timer.
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, $2)`, channel, mark); err != nil {
			t.Fatalf("%s: send notification marker: %v", what, err)
		}
		var got []string
		for {
			change, err := listener.WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("%s: wait for the notification marker: %v", what, err)
			}
			if change.Payload == mark {
				break
			}
			got = append(got, change.Payload)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: notification payloads = %q, want %q", what, got, want)
		}
	}

	artifacts := []string{first, second}
	writeAndRead("insert editors of two documents", `
		insert into document_room_editors (artifact_id, process, actor_kind, actor_id) values
			($1, $3, 'user', 'alice'), ($1, $3, 'user', 'bob'), ($2, $3, 'user', 'alice')`, artifacts, first, second, process)
	writeAndRead("refresh the editor rows' seen_at", `
		update document_room_editors set seen_at = now() where process = $1`, nil, process)
	writeAndRead("delete the editors of both documents", `
		delete from document_room_editors where process = $1`, artifacts, process)
}
