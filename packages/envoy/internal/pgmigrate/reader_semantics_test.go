package pgmigrate

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestReadersKeepCatalogInspectionNonExecuting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create schema hijack; create table public.source(id integer,note text); create table public.side_effect(id integer);
		create function hijack.equal_oid(pg_catalog.oid,pg_catalog.regclass) returns boolean language plpgsql as $$ begin insert into public.side_effect values(1); return $1 OPERATOR(pg_catalog.=) $2::pg_catalog.oid; end $$;
		create operator hijack.= (leftarg=pg_catalog.oid,rightarg=pg_catalog.regclass,function=hijack.equal_oid);
		set search_path=hijack,public,pg_catalog`); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`update public.source set note='x'`, `select id from public.source`} {
		if _, err := StatementLocks(ctx, conn, sql, LockTimeout); err != nil {
			t.Fatal(err)
		}
		if _, err := RelationsRead(ctx, conn, sql); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := conn.QueryRow(ctx, `select count(*) from public.side_effect`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("catalog inspection executed a caller operator %d times", count)
	}
}

func TestReadersPreserveQualifiedRelationAndRoutineIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create schema other; create table public.source(v text,note text); create table other.source(v integer,note text); create table public.sink(note text);
		create function public.pick(text) returns text language plpgsql as $$ begin update public.sink set note='effect'; return 'x'; end $$;
		create function other.pick(text) returns text language sql as $$ select 'safe'::text $$;
		create function public.stamp() returns trigger language plpgsql as $$ begin update public.sink set note='effect'; return new; end $$;
		create trigger stamped after update on public.source for each row execute function public.stamp(); set search_path=other,public,pg_catalog; set quote_all_identifiers=on`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		want []string
	}{
		{`select pick(note)||public.pick(note) from public.source`, []string{"sink"}},
		{`update public.source set note='x'`, []string{"sink", "source"}},
		{`update other.source set note='x'`, []string{"other.source"}},
	} {
		last := repairStatement(t, conn, tc.sql)
		if !slices.Equal(last.RowEffects.Writes, tc.want) || len(last.Reasons) != 0 {
			t.Errorf("%s: writes=%v reasons=%v, want %v", tc.sql, last.RowEffects.Writes, last.Reasons, tc.want)
		}
	}
}

func TestStatementLocksBindsPhysicalTargetsOutsideCTEs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(v text,note text); create table sink(note text);
		create function pick(integer) returns text language sql as $$ select 'safe'::text $$;
		create function pick(text) returns text language plpgsql as $$ begin update sink set note='effect'; return 'x'; end $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		sink bool
	}{
		{`with source as (select 1::integer v) update source set note=pick(v)`, true},
		{`with source as (select 1::integer v) update public.source t set note=pick(source.v) from source`, false},
		{`with source as (select 1::integer v) update public.source t set note=pick(t.v) from source`, true},
	} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v, want sink=%t", tc.sql, last.RowEffects, last.Reasons, tc.sink)
		}
	}
}

func TestStatementLocksDistinguishesExplicitUnknownTimeoutChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sql      string
		explicit bool
	}{
		{`select set_config('lock_timeout','20'||'s',true); set local lock_timeout='500ms'`, true},
		{`reset lock_timeout; set local lock_timeout='500ms'`, false},
		{`set lock_timeout=default; set local lock_timeout='500ms'`, false},
		{`discard all; set local lock_timeout='500ms'`, false},
	} {
		conn := lockReaderCatalog(t)
		statements, err := StatementLocks(context.Background(), conn, tc.sql, LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		changes := statements[0].TimeoutChanges
		if len(changes) != 1 || changes[0].Known || changes[0].Explicit != tc.explicit {
			t.Errorf("%s: changes=%+v, want unknown explicit=%t", tc.sql, changes, tc.explicit)
		}
		last := statements[len(statements)-1]
		if !last.Timeout.Known || last.Timeout.Duration != 500*time.Millisecond {
			t.Errorf("later SET did not restore bound: %+v", last.Timeout)
		}
	}
}

func TestStatementLocksKeepsFiniteUpdateTriggerChains(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(a integer,b integer,note text); create table sink(note text);
		create function second_update() returns trigger language plpgsql as $$ begin update source set b=1; return new; end $$;
		create function sink_update() returns trigger language plpgsql as $$ begin update sink set note='effect'; return new; end $$;
		create trigger first after update of a on source for each row execute function second_update();
		create trigger second after update of b on source for each row execute function sink_update()`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		sink bool
	}{{`update source set a=1`, true}, {`update source set note='safe'`, false}} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v, want sink=%t", tc.sql, last.RowEffects, last.Reasons, tc.sink)
		}
	}
}

func TestStatementLocksKeepsEffectiveColumnsAndTemporaryIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer,note text); create table sink(note text);
		create function effect() returns integer language plpgsql as $$ begin update sink set note='effect'; return 1; end $$;
		alter table source alter column id set default effect();
		create function stamp() returns trigger language plpgsql as $$ begin update sink set note='effect'; return new; end $$;
		create trigger stamped after update of note on source for each row execute function stamp()`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		sink bool
	}{
		{`alter table source rename note to body; update source set body='x'`, true},
		{`savepoint s; alter table source rename note to body; rollback to s; update source set id=1`, false},
		{`create table if not exists source(id integer,note text); insert into source(note) values('x')`, true},
		{`alter table source add column if not exists id integer; insert into source(note) values('x')`, true},
		{`create temp table source(id integer,note text); update source set note='x'`, false},
		{`create temp table source(id integer,note text); update public.source set note='x'`, true},
	} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v want sink=%t", tc.sql, last.RowEffects, last.Reasons, tc.sink)
		}
	}
}

func TestStatementLocksFollowsSynthesizedJoinAndInComparisons(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create type token as enum('x'); create table source(v token,note text);create table values_table(v integer);create table sink(note text);
		create function eq_token_int(token,integer) returns boolean language plpgsql as $$ begin update sink set note='effect';return true;end $$;
		create operator public.= (leftarg=token,rightarg=integer,function=eq_token_int);
		create function eq_token_big(token,bigint) returns boolean language plpgsql as $$ begin return false; end $$;
		create operator public.= (leftarg=token,rightarg=bigint,function=eq_token_big)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		sink bool
	}{
		{`select * from source join values_table using(v)`, true},
		{`select * from source natural join values_table`, true},
		{`select * from source join values_table on true`, false},
		{`select * from source where v in(select v from values_table)`, true},
		{`select * from source where v in(1::bigint,2::integer)`, true},
		{`select * from source where v in(1::integer,2::integer)`, true},
		{`select * from source where v in(1::bigint,2::bigint)`, false},
	} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v want sink=%t", tc.sql, last.RowEffects, last.Reasons, tc.sink)
		}
	}
}

func TestStatementLocksKeepsArraySliceAndWholeCastTypes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(a integer[],note text);create table sink(note text);
		create function pick(integer) returns text language sql as $$ select 'safe'::text $$;
		create function pick(integer[]) returns text language plpgsql as $$ begin update sink set note='effect';return 'x';end $$;
		create type token as enum('x');
		create function array_cast(integer[]) returns token[] language plpgsql as $$ begin update sink set note='effect';return array['x'::token];end $$;
		create cast (integer[] as token[]) with function array_cast(integer[])`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		sink bool
	}{
		{`update source set note=pick(a[1:2])`, true}, {`update source set note=pick(a[1])`, false},
		{`select a::token[] from source`, true}, {`select a::integer[] from source`, false},
	} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v want sink=%t", tc.sql, last.RowEffects, last.Reasons, tc.sink)
		}
	}
}

func TestStatementLocksKeepsStoredCodeInactive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer,note text);create table sink(note text);
		create function effect() returns integer language plpgsql as $$ begin update sink set note='effect';perform set_config('lock_timeout','20s',true);return 1;end $$;
		create function stamp() returns trigger language plpgsql as $$ begin return new;end $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql    string
		active bool
	}{
		{`create view stored_view as select effect() id`, false},
		{`create trigger stored_trigger after update on source for each row when (effect()=1) execute function stamp()`, false},
		{`create table stored_table(id integer check(effect()=1))`, false},
		{`create materialized view stored_mat as select effect() id with no data`, false},
		{`explain update source set id=effect()`, false},
		{`explain analyze update source set id=effect()`, true},
		{`alter table source add constraint validated check(effect()=1)`, true},
	} {
		statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		last := statements[len(statements)-1]
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.active {
			t.Errorf("%s: effects=%+v want active=%t", tc.sql, last.RowEffects, tc.active)
		}
		if !tc.active && (len(last.TimeoutChanges) != 0 || !last.Timeout.Known) {
			t.Errorf("stored code changed executable timeout: %+v", last)
		}
	}
}

func TestStatementLocksUsesActionAndViewDomainDefaults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table sink(note text);
		create function effect() returns integer language plpgsql as $$ begin update sink set note='effect';return 1;end $$;
		create domain with_default as integer default effect();
		create table source(id integer default effect(),note text);create table domain_source(id with_default,note text);
		create view source_view as select * from source;alter view source_view alter column id set default 2`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		sink bool
	}{
		{`merge into source t using(values(1)) s(id) on t.id=s.id when matched then update set note='x'`, false},
		{`merge into source t using(values(1)) s(id) on t.id=s.id when matched then update set id=default`, true},
		{`merge into source t using(values(1)) s(id) on t.id=s.id when not matched then insert(id,note) values(s.id,'x')`, false},
		{`merge into source t using(values(1)) s(id) on t.id=s.id when not matched then insert(note) values('x')`, true},
		{`insert into source_view(note) values('x')`, false},
		{`insert into source(note) values('x')`, true},
		{`insert into domain_source(note) values('x')`, true},
		{`insert into domain_source(id,note) values(2,'x')`, false},
	} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v want sink=%t", tc.sql, last.RowEffects, last.Reasons, tc.sink)
		}
	}
}

func TestStatementLocksRetainsGeneratedUpdateEventSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer,a integer,note text,g integer generated always as(a*2) stored);create table ordinary_sink(note text);create table generated_sink(note text);
		create function noop() returns trigger language plpgsql as $$ begin return new;end $$;
		create function ordinary() returns trigger language plpgsql as $$ begin update ordinary_sink set note='effect';return new;end $$;
		create function generated_effect() returns trigger language plpgsql as $$ begin update generated_sink set note='effect';return new;end $$;
		create trigger ordinary after update of id on source for each row execute function ordinary();
		create trigger generated after update of g on source for each row execute function generated_effect()`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql                 string
		ordinary, generated bool
	}{
		{`update source set note='x'`, false, false},
		{`create trigger before_id before update of id on source for each row execute function noop();update source set note='x'`, false, true},
		{`create trigger before_all before update on source for each row execute function noop();update source set note='x'`, false, true},
		{`update source set a=2`, false, true},
		{`merge into source t using(values(1)) s(id) on t.id=s.id when matched then update set note='x' when not matched then insert values(s.id,1,'x',default)`, false, false},
	} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "ordinary_sink") != tc.ordinary || slices.Contains(last.RowEffects.Writes, "generated_sink") != tc.generated || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v", tc.sql, last.RowEffects, last.Reasons)
		}
	}
}

func TestStatementLocksPreservesProceduralLocalAndAssignmentTypes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create type token as enum('x');create table source(id integer,note text,v token);create table sink(note text);
		create function pick(integer) returns text language sql as $$ select 'safe'::text $$;
		create function pick(text) returns text language plpgsql as $$ begin update sink set note='effect';return 'x';end $$;
		create function to_token(integer) returns token language plpgsql as $$ begin update sink set note='effect';return 'x'::token;end $$;
		create cast (integer as token) with function to_token(integer) as assignment;
		create function local_effect() returns trigger language plpgsql as $$ declare id text := 'x';begin new.note:=pick(id);return new;end $$;
		create function record_assignment() returns trigger language plpgsql as $$ begin new.v:=new.id;return new;end $$;
		create function local_safe() returns trigger language plpgsql as $$ declare id integer := 1;begin new.note:=pick(id);return new;end $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		routine string
		sink    bool
	}{{"local_effect", true}, {"record_assignment", true}, {"local_safe", false}} {
		last := repairStatement(t, conn, `create trigger chosen before update on source for each row execute function `+tc.routine+`();update source set note='x'`)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v want sink=%t", tc.routine, last.RowEffects, last.Reasons, tc.sink)
		}
	}
}

func TestStatementLocksModelsExpressionDeclarationsAndSavepoints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create type token as enum('x');create table source(id integer,v token,note text);create table sink(note text);
		create function cast_effect(integer) returns token language plpgsql as $$ begin update sink set note='effect';return 'x'::token;end $$;
		create function operator_effect(token,integer) returns boolean language plpgsql as $$ begin update sink set note='effect';return true;end $$;
		create function configured() returns void language sql as $$ select 1 $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		sink bool
	}{
		{`create cast(integer as token) with function cast_effect(integer) as assignment;update source set v=id`, true},
		{`create cast(integer as token) with function cast_effect(integer) as assignment;drop cast(integer as token);update source set v='x'::token`, false},
		{`savepoint s;create cast(integer as token) with function cast_effect(integer) as assignment;rollback to s;update source set v='x'::token`, false},
		{`create operator public.=== (leftarg=token,rightarg=integer,function=operator_effect);update source set note='x' where v operator(public.===) id`, true},
		{`savepoint s;create operator public.=== (leftarg=token,rightarg=integer,function=operator_effect);rollback to s;update source set note='x' where id=1`, false},
	} {
		last := repairStatement(t, conn, tc.sql)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v want sink=%t", tc.sql, last.RowEffects, last.Reasons, tc.sink)
		}
	}
	for _, tc := range []struct {
		sql        string
		configured bool
	}{
		{`alter function configured() set lock_timeout='20s';select configured()`, true},
		{`savepoint s;alter function configured() set lock_timeout='20s';rollback to s;select configured()`, false},
		{`alter function configured() set lock_timeout='20s';alter function configured() reset lock_timeout;select configured()`, false},
	} {
		last := repairStatement(t, conn, tc.sql)
		found := false
		for _, change := range last.TimeoutChanges {
			found = found || change.Known && change.Duration == 20*time.Second && change.Explicit
		}
		if found != tc.configured {
			t.Errorf("%s: changes=%+v want configured=%t", tc.sql, last.TimeoutChanges, tc.configured)
		}
	}
}
