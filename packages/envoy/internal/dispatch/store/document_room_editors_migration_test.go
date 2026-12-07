package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// documentRoomEditorsVersion is the migration that creates document_room_editors and
// server_process_room_editors.
const documentRoomEditorsVersion = 20261204154738

// serverProcessesCatalog is one line for each column, constraint, index and trigger of
// server_processes, internal triggers included, and for each constraint of another table that
// references it, as the catalogs hold them.
const serverProcessesCatalog = `
	select 'column ' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod) ||
		case when a.attnotnull then ' not null' else '' end || coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
	from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
	where a.attrelid = 'server_processes'::regclass and a.attnum > 0 and not a.attisdropped
	union all
	select 'constraint ' || r.conrelid::regclass::text || ' ' || r.conname || ' ' || pg_get_constraintdef(r.oid)
	from pg_constraint r where 'server_processes'::regclass in (r.conrelid, r.confrelid)
	union all
	select 'index ' || pg_get_indexdef(i.indexrelid) from pg_index i where i.indrelid = 'server_processes'::regclass
	union all
	select 'trigger ' || pg_get_triggerdef(g.oid) from pg_trigger g where g.tgrelid = 'server_processes'::regclass`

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

// The editors migration (20261204154738) names no server_processes: moved forward over a store
// migrated through every migration before it, the registry's columns, constraints, indexes and
// triggers, internal ones included, read in the catalogs as they did before it, and no constraint
// of another table references the registry. The table it creates, where a process states that it
// reports its editors, holds the one column instance, as its primary key, and no other
// constraint, so no foreign key. On a store Migrate brought up to date, document_room_editors'
// statement triggers notify dispatch_document_editors once for each document an insert or a
// delete touched, and an update of seen_at notifies nothing.
func TestTheEditorsTriggersNotifyEachTouchedArtifactAndTheMigrationLeavesServerProcessesAsItWas(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	forward := openMigratedTestStore(t, documentRoomEditorsVersion-1)
	catalog := func(query, what string) []string {
		t.Helper()
		rows, err := forward.Pool.Query(ctx, query)
		if err != nil {
			t.Fatalf("read %s in the catalogs: %v", what, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s in the catalogs: %v", what, err)
		}
		slices.Sort(lines)
		return lines
	}
	before := catalog(serverProcessesCatalog, "server_processes before the migration")
	migrateAbove(t, forward, documentRoomEditorsVersion-1, documentRoomEditorsVersion)
	after := catalog(serverProcessesCatalog, "server_processes after the migration")
	for _, line := range after {
		if !slices.Contains(before, line) {
			t.Errorf("the migration adds to server_processes: %s", line)
		}
	}
	for _, line := range before {
		if !slices.Contains(after, line) {
			t.Errorf("the migration removes from server_processes: %s", line)
		}
	}
	registrations := catalog(registrationTableCatalog, "server_process_room_editors")
	if want := []string{"column instance uuid not null", "constraint server_process_room_editors_pkey PRIMARY KEY (instance)"}; !slices.Equal(registrations, want) {
		t.Errorf("server_process_room_editors holds %q, want only %q: no other column, and no foreign key", registrations, want)
	}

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
