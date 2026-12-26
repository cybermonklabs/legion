package pgmigrate

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func finding783Effects(t *testing.T, conn *pgx.Conn, sql string, writes []string, sinkRows int) []StatementLock {
	t.Helper()
	ctx := context.Background()
	statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	last := statements[len(statements)-1]
	if !slices.Equal(last.RowEffects.Writes, writes) || len(last.Reasons) != 0 {
		t.Errorf("writes=%v reasons=%v; want writes=%v without fallback", last.RowEffects.Writes, last.Reasons, writes)
	}
	var before int
	if err := conn.QueryRow(ctx, `select count(*) from sink`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != 0 {
		t.Fatalf("reader executed fixture effects: sink rows=%d", before)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatalf("PostgreSQL rejected fixture: %v", err)
	}
	var actual int
	if err := tx.QueryRow(ctx, `select count(*) from sink`).Scan(&actual); err != nil {
		t.Fatal(err)
	}
	if actual != sinkRows {
		t.Errorf("PostgreSQL sink rows=%d, want %d", actual, sinkRows)
	}
	return statements
}

func TestReaderFindings783RoutineVisibility(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `
		create schema other;
		create table source(n integer,note text); insert into source values(1,'before');
		create table sink(note text);
		create function other.pick(integer) returns text language sql as $$select 'safe'::text$$;
		create function public.pick(integer) returns text language plpgsql as $$begin insert into sink values('catalog');return 'effect';end$$;
		create function other.hiding(integer) returns text language sql as $$select 'safe'::text$$;
		create function public.hidden(integer) returns text language plpgsql as $$begin insert into sink values('catalog');return 'effect';end$$;
		set search_path=other,public,pg_catalog;
	`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, sql string
		effect    bool
	}{
		{"catalog_hides_new_function", `create function public.hiding(integer) returns text language plpgsql as $$begin insert into sink values('new');return 'effect';end$$;update source set note=hiding(n)`, false},
		{"qualified_new_function", `create function public.hiding(integer) returns text language plpgsql as $$begin insert into sink values('new');return 'effect';end$$;update source set note=public.hiding(n)`, true},
		{"new_function_hides_catalog", `create function other.hidden(integer) returns text language sql as $$select 'safe'::text$$;update source set note=hidden(n)`, false},
		{"drop_without_arguments", `drop function other.pick;update source set note=pick(n)`, true},
		{"catalog_hides_local", `create or replace function public.pick(integer) returns text language plpgsql as $$begin insert into sink values('local');return 'effect';end$$;update source set note=pick(n)`, false},
		{"qualified_local", `create or replace function public.pick(integer) returns text language plpgsql as $$begin insert into sink values('local');return 'effect';end$$;update source set note=public.pick(n)`, true},
		{"local_hides_catalog", `create or replace function other.pick(integer) returns text language sql as $$select 'safe'::text$$;update source set note=pick(n)`, false},
		{"qualified_catalog", `create or replace function other.pick(integer) returns text language sql as $$select 'safe'::text$$;update source set note=public.pick(n)`, true},
		{"drop_reveals_catalog", `drop function other.pick(integer);update source set note=pick(n)`, true},
		{"drop_local_reveals_catalog", `create or replace function other.pick(integer) returns text language sql as $$select 'safe'::text$$;drop function other.pick(integer);update source set note=pick(n)`, true},
		{"recreate_shadows_again", `drop function other.pick(integer);create function other.pick(integer) returns text language sql as $$select 'safe'::text$$;update source set note=pick(n)`, false},
		{"rollback_drop", `savepoint s;drop function other.pick(integer);rollback to s;update source set note=pick(n)`, false},
		{"different_signature", `create function other.pick(text) returns text language plpgsql as $$begin insert into sink values('text');return 'effect';end$$;update source set note=pick(n)`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			writes, actual := []string{"source"}, 0
			if row.effect {
				writes, actual = []string{"sink", "source"}, 1
			}
			finding783Effects(t, conn, row.sql, writes, actual)
		})
	}
}

func TestReaderFindings783DefaultCoercions(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `
		create table sink(note text);
		create type token as enum('x');
		create function to_token(integer) returns token language plpgsql as $$begin insert into sink values('cast');return 'x'::token;end$$;
		create cast(integer as token) with function to_token(integer) as assignment;
		create function token_check(token) returns boolean language plpgsql as $$begin insert into sink values('domain');return true;end$$;
		create domain checked_token as token check(token_check(value));
		create table source(id token,n integer);insert into source values('x',1);
		create table domain_source(id checked_token,n integer);insert into domain_source values('x',1);
		delete from sink;
	`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, sql, target string
		rows              int
	}{
		{"update_default", `alter table source alter column id set default 1;update source set id=default`, "source", 1},
		{"insert_omitted", `alter table source alter column id set default 1;insert into source(n) values(2)`, "source", 1},
		{"insert_default", `alter table source alter column id set default 1;insert into source(id,n) values(default,2)`, "source", 1},
		{"merge_update", `alter table source alter column id set default 1;merge into source using(values(1)) v(n) on source.n=v.n when matched then update set id=default`, "source", 1},
		{"merge_insert", `alter table source alter column id set default 1;merge into source using(values(2)) v(n) on source.n=v.n when not matched then insert(n) values(v.n)`, "source", 1},
		{"typed_safe", `alter table source alter column id set default 'x'::token;update source set id=default`, "source", 0},
		{"unused_default", `alter table source alter column id set default 1;update source set n=2`, "source", 0},
		{"supplied_insert", `alter table source alter column id set default 1;insert into source values('x'::token,2)`, "source", 0},
		{"domain_and_cast", `alter table domain_source alter column id set default 1;update domain_source set id=default`, "domain_source", 2},
		{"domain_typed_base", `alter table domain_source alter column id set default 'x'::token;update domain_source set id=default`, "domain_source", 1},
		{"unused_domain_default", `alter table domain_source alter column id set default 1;update domain_source set n=2`, "domain_source", 0},
		{"domain_null_default", `insert into domain_source(n) values(2)`, "domain_source", 1},
		{"added_assignment", `alter table source add column extra token default 1;select 1`, "", 1},
		{"added_domain", `alter table source add column extra checked_token default 1;select 1`, "", 2},
		{"added_safe", `alter table source add column extra token default 'x'::token;select 1`, "", 0},
		{"added_if_absent_opposite", `alter table source add column if not exists id token default 1;select 1`, "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var writes []string
			if row.target != "" {
				writes = append(writes, row.target)
				if row.rows > 0 {
					writes = append(writes, "sink")
					slices.Sort(writes)
				}
			}
			statements := finding783Effects(t, conn, row.sql, writes, row.rows)
			if row.target == "" {
				var effects []string
				for _, statement := range statements {
					effects = append(effects, statement.RowEffects.Writes...)
				}
				if slices.Contains(effects, "sink") != (row.rows > 0) {
					t.Errorf("added-column effects=%v, want sink=%t", effects, row.rows > 0)
				}
			}
		})
	}
}

func TestReaderFindings783JoinOutputs(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(context.Background(), `
		create table l(a text,k integer);create table r(k bigint,b text);create table third(k bigint,c text);
		insert into l values('a',1);insert into r values(1,'b');insert into third values(1,'c');
		create table dst(n integer);insert into dst values(0);create table sink(note text);
		create function f(integer) returns integer language sql as $$select 1$$;
		create function f(bigint) returns integer language plpgsql as $$begin insert into sink values('bigint');return 2;end$$;
		create function f(text) returns integer language plpgsql as $$begin insert into sink values('text');return 3;end$$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, expression, from string
		effect                 bool
	}{
		{"using", "f(k)", "l join r using(k)", true},
		{"natural", "f(k)", "l natural join r", true},
		{"left_qualified", "f(l.k)", "l join r using(k)", false},
		{"right_qualified", "f(r.k)", "l join r using(k)", true},
		{"reversed", "f(k)", "r join l using(k)", true},
		{"left_outer", "f(k)", "l left join r using(k)", true},
		{"right_outer", "f(k)", "l right join r using(k)", true},
		{"full_outer", "f(k)", "l full join r using(k)", true},
		{"nested", "f(k)", "l join r using(k) join third using(k)", true},
		{"star_alias_merged_first", "f(d.first)", "(select * from l join r using(k)) d(first,second,third)", true},
		{"star_alias_left_remaining", "f(d.second)", "(select * from l join r using(k)) d(first,second,third)", true},
		{"qualified_star_left", "f(d.second)", "(select l.* from l join r using(k)) d(first,second)", false},
		{"join_alias", "f(d.first)", "(l join r using(k)) d(first,second,third)", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			writes, actual := []string{"dst"}, 0
			if row.effect {
				writes, actual = []string{"dst", "sink"}, 1
			}
			finding783Effects(t, conn, "update dst set n="+row.expression+" from "+row.from, writes, actual)
		})
	}
}

func TestReaderFindings783RelationIncarnations(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(context.Background(), `
		create table ordinary(id integer,note text);insert into ordinary values(1,'before');
		create table sink(note text);
		create function stamp() returns trigger language plpgsql as $$begin insert into sink values('trigger');return new;end$$;
		create trigger stamped after update of note on ordinary for each row execute function stamp();
	`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, sql, relation string
		created, effect     bool
	}{
		{"original", `update ordinary set note='x'`, "ordinary", false, true},
		{"replacement", `drop table ordinary;create table ordinary(id integer,note text);insert into ordinary values(1,'new')`, "ordinary", true, false},
		{"replacement_of_renamed", `alter table ordinary rename to retired;create table ordinary(id integer,note text);insert into ordinary values(2,'new');update ordinary set note='x'`, "ordinary", true, false},
		{"renamed_beside_replacement", `alter table ordinary rename to retired;create table ordinary(id integer,note text);update retired set note='x'`, "ordinary", false, true},
		{"rename", `alter table ordinary rename to renamed;update renamed set note='x'`, "ordinary", false, true},
		{"rename_twice", `alter table ordinary rename to renamed;alter table renamed rename to final_name;update final_name set note='x'`, "ordinary", false, true},
		{"rollback_rename", `savepoint s;alter table ordinary rename to renamed;rollback to s;update ordinary set note='x'`, "ordinary", false, true},
		{"rollback_replacement", `savepoint s;drop table ordinary;create table ordinary(id integer,note text);rollback to s;update ordinary set note='x'`, "ordinary", false, true},
		{"new_table", `create table fresh(id integer);insert into fresh values(1)`, "fresh", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			writes := []string{row.relation}
			actual := 0
			if row.effect {
				writes, actual = []string{"ordinary", "sink"}, 1
			}
			statements := finding783Effects(t, conn, row.sql, writes, actual)
			last := statements[len(statements)-1]
			_, request, found := matchStatementLock([]StatementLock{last}, row.relation, "RowExclusiveLock")
			if !found || request.Created != row.created {
				t.Errorf("last request=%+v found=%t, want Created=%t", request, found, row.created)
			}
			if row.name == "replacement" {
				_, original, found := matchStatementLock(statements[:1], "ordinary", "AccessExclusiveLock")
				if !found || original.Created {
					t.Errorf("original DROP request=%+v found=%t", original, found)
				}
			}
		})
	}
}

func TestReaderFindings783RelationOnly(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(context.Background(), `create table source(id integer)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		sql, mode string
		only      bool
	}{
		{`lock table source in row share mode`, "RowShareLock", true},
		{`lock table source in row exclusive mode`, "RowExclusiveLock", true},
		{`select * from source for share`, "RowShareLock", false},
		{`update source set id=1`, "RowExclusiveLock", false},
	} {
		last := repairStatement(t, conn, row.sql)
		_, request, found := matchStatementLock([]StatementLock{last}, "source", row.mode)
		if !found || request.RelationOnly != row.only {
			t.Errorf("%s: request=%+v found=%t, want RelationOnly=%t", row.sql, request, found, row.only)
		}
	}
	for _, requests := range [][]RelationLockRequest{
		{{Relation: "source", Mode: "RowShareLock", RelationOnly: true}, {Relation: "source", Mode: "RowShareLock"}},
		{{Relation: "source", Mode: "RowShareLock"}, {Relation: "source", Mode: "RowShareLock", RelationOnly: true}},
	} {
		entry := StatementLock{Requests: requests}
		normalizeStatementLock(&entry)
		if len(entry.Requests) != 1 || entry.Requests[0].RelationOnly {
			t.Errorf("mixed request origins normalized to %+v", entry.Requests)
		}
	}
}

func TestReaderFindings783CanonicalRelationName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		schema, relation, want string
	}{
		{"public", "source", "source"},
		{"other", "source", "other.source"},
		{"pg_catalog", "pg_database", "pg_catalog.pg_database"},
		{"public", "a.b", `"a.b"`},
		{"odd.schema", `a"b`, `"odd.schema"."a""b"`},
		{"public", "select", `"select"`},
	} {
		if got := CanonicalRelationName(row.schema, row.relation); got != row.want {
			t.Errorf("(%q,%q)=%q, want %q", row.schema, row.relation, got, row.want)
		}
	}
}

func TestReaderFindings783StoredRelationIncarnations(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	role := pgx.Identifier{conn.Config().Database + "_stored_relations"}.Sanitize()
	if _, err := conn.Exec(ctx, `create role `+role+` nologin nosuperuser nobypassrls;grant `+role+` to current_user`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(ctx, `reset role;drop owned by `+role+`;drop role `+role); err != nil {
			t.Error(err)
		}
	})
	if _, err := conn.Exec(ctx, `
		create schema earlier;
		create table a(id integer,note text);insert into a values(1,'old');
		create table sink(note text);
		create function original_stamp() returns trigger language plpgsql as $$
			begin insert into public.sink values('original');return new;end$$;
		create trigger original_stamp after update of note on a for each row execute function original_stamp();
		create view original_view as select id,note from a;
		create table rule_source(id integer);insert into rule_source values(1);
		create rule original_rule as on update to rule_source do also update a set note='rule';
		create function stored_policy(text) returns boolean language plpgsql as $$
			begin insert into public.sink values('policy');return true;end$$;
		create function stored_policy(integer) returns boolean language sql as $$select true$$;
		create table policy_source(id integer);insert into policy_source values(1);
		alter table policy_source enable row level security;
		alter table policy_source force row level security;
		create policy original_policy on policy_source for select using(
			exists(select 1 from a where stored_policy(a.note)));
		create function atomic_write() returns void language sql begin atomic update a set note='function';end;
		create function text_write() returns void language sql as $$update a set note=4$$;
		grant usage,create on schema public to `+role+`;
		grant usage,create on schema earlier to `+role+`;
		grant all on all tables in schema public to `+role+`;
		alter table a owner to `+role+`;
		alter table rule_source owner to `+role+`;
		alter table policy_source owner to `+role+`;
		alter view original_view owner to `+role+`;
		alter function atomic_write() owner to `+role+`;
		set role `+role); err != nil {
		t.Fatal(err)
	}
	const replace = `alter table a rename to retired;create table a(id integer,note integer);insert into a values(2,2);`
	for _, row := range []struct {
		name, sql string
		writes    []string
		sinkRows  int
		created   bool
		mode      string
	}{
		{"catalog_view_lazy", replace + `update original_view set note='x'`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
		{"catalog_view_preloaded", `select * from original_view;` + replace + `update original_view set note='x'`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
		{"modeled_view_before_rename", `create view modeled_view as select id,note from a;` + replace + `update modeled_view set note='x'`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
		{"modeled_view_after_rename", `alter table a rename to retired;create view modeled_view as select id,note from retired;create table a(id integer,note integer);insert into a values(2,2);update modeled_view set note='x'`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
		{"cloned_attribute_binding", `create view modeled_view as select id,note from a;alter table a rename column note to body;` + replace + `update modeled_view set note='x'`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
		{"catalog_rewrite_action", replace + `update rule_source set id=2`, []string{"a", "rule_source", "sink"}, 1, false, "RowExclusiveLock"},
		{"modeled_rewrite_action", `drop rule original_rule on rule_source;create rule original_rule as on update to rule_source do also update a set note='rule';` + replace + `update rule_source set id=2`, []string{"a", "rule_source", "sink"}, 1, false, "RowExclusiveLock"},
		{"catalog_policy_subquery", replace + `select * from policy_source`, []string{"sink"}, 1, false, "AccessShareLock"},
		{"direct_replacement", replace + `update a set note=3`, []string{"a"}, 0, true, "RowExclusiveLock"},
		{"modeled_replacement_view", replace + `create view replacement_view as select id,note from a;update replacement_view set note=3`, []string{"a"}, 0, true, "RowExclusiveLock"},
		{"rollback_loaded_binding", `savepoint s;` + replace + `select * from original_view;rollback to s;update original_view set note='x'`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
		{"catalog_atomic_function", replace + `select atomic_write()`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
		{"modeled_atomic_function", `create function modeled_write() returns void language sql begin atomic update a set note='function';end;` + replace + `select modeled_write()`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
		{"text_function_resolves_when_run", replace + `select text_write()`, []string{"a"}, 0, true, "RowExclusiveLock"},
		{"temporary_table_shadow", `create temporary table a(id integer,note integer);update original_view set note='x'`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
		{"earlier_schema_shadow", `create table earlier.a(id integer,note integer);update public.original_view set note='x'`, []string{"a", "sink"}, 1, false, "RowExclusiveLock"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.name == "earlier_schema_shadow" {
				if _, err := conn.Exec(ctx, "set search_path=earlier,public"); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if _, err := conn.Exec(ctx, "set search_path=public"); err != nil {
						t.Error(err)
					}
				}()
			}
			statements := finding783Effects(t, conn, row.sql, row.writes, row.sinkRows)
			last := statements[len(statements)-1]
			found := false
			for _, request := range last.Requests {
				if request.Relation != "a" {
					continue
				}
				if request.Created != row.created {
					t.Errorf("relation a request=%+v, want Created=%t", request, row.created)
				}
				found = found || request.Mode == row.mode
			}
			if !found {
				t.Errorf("requests=%+v, want a %s request with Created=%t", last.Requests, row.mode, row.created)
			}
		})
	}
}
