package pgmigrate

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestStatementLocksUsesEffectiveRLSPrincipal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	var superuser bool
	if err := conn.QueryRow(ctx, `select rolsuper from pg_catalog.pg_roles where rolname=current_user`).Scan(&superuser); err != nil {
		t.Fatal(err)
	}
	if !superuser {
		t.Skip("invoker/definer bypass comparison needs the isolated server's superuser")
	}
	role := pgx.Identifier{conn.Config().Database + "_definer"}.Sanitize()
	if _, err := conn.Exec(ctx, `create role `+role+` nologin nosuperuser nobypassrls;grant `+role+` to current_user`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(ctx, `reset role;drop owned by `+role+`;drop role `+role); err != nil {
			t.Error(err)
		}
	})
	if _, err := conn.Exec(ctx, `create table source(id integer);create table sink(note text);
		create function policy_effect() returns boolean language plpgsql as $$ begin update public.sink set note='effect';return true;end $$;
		alter table source enable row level security;alter table source force row level security;
		create policy read_source on source for select using(policy_effect());
		grant all on all tables in schema public to `+role+`;
		create function as_definer() returns integer language sql security definer as $$ select id from public.source limit 1 $$;
		alter function as_definer() owner to `+role+`;
		create function as_invoker() returns integer language sql security invoker as $$ select id from public.source limit 1 $$;
		create view owner_view as select * from public.source;alter view owner_view owner to `+role+`;
		create view invoker_view with(security_invoker=true) as select * from public.source`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		sink bool
	}{
		{`select as_definer()`, true}, {`select as_invoker()`, false},
		{`select * from owner_view`, true}, {`select * from invoker_view`, false},
	} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v want sink=%t", tc.sql, last.RowEffects, last.Reasons, tc.sink)
		}
	}
}

func TestStatementLocksIsolatesInactiveDependencySettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer primary key,note text);create table child(id integer references source on update cascade);create table sink(note text);
		create function child_effect() returns trigger language plpgsql as $$ begin perform set_config('lock_timeout','20s',true);update sink set note='effect';return new;end $$;
		create trigger child_effect after update on child for each row execute function child_effect()`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql    string
		active bool
	}{
		{`set local lock_timeout='10s';update source set note='safe'`, false},
		{`set local lock_timeout='10s';update source set id=2`, true},
	} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.active {
			t.Errorf("%s: effects=%+v want active=%t", tc.sql, last.RowEffects, tc.active)
		}
		if !tc.active && (!last.Timeout.Known || len(last.TimeoutChanges) != 0) {
			t.Errorf("inactive dependency changed executable settings: %+v", last)
		}
		if !slices.ContainsFunc(last.Requests, func(request RelationLockRequest) bool { return request.Relation == "child" }) {
			t.Error("inactive foreign key inventory was lost")
		}
	}
}

func TestStatementLocksMergesActiveRequestsWithoutInactiveBounds(t *testing.T) {
	t.Parallel()
	for _, requests := range [][]RelationLockRequest{
		{{Relation: "source", Mode: "RowExclusiveLock", Inactive: true, Timeout: EffectiveLockTimeout{Reason: "inactive"}}, {Relation: "source", Mode: "RowExclusiveLock", Timeout: EffectiveLockTimeout{Known: true, Duration: LockTimeout}}},
		{{Relation: "source", Mode: "RowExclusiveLock", Timeout: EffectiveLockTimeout{Known: true, Duration: LockTimeout}}, {Relation: "source", Mode: "RowExclusiveLock", Inactive: true, Timeout: EffectiveLockTimeout{Reason: "inactive"}}},
	} {
		statement := StatementLock{Requests: requests}
		normalizeStatementLock(&statement)
		if len(statement.Requests) != 1 || statement.Requests[0].Inactive || !statement.Requests[0].Timeout.Known || statement.Requests[0].Timeout.Duration != LockTimeout {
			t.Errorf("merged requests=%+v", statement.Requests)
		}
	}
}
