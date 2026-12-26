package pgmigrate

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestStatementLocksKeepsIndependentTriggerEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id integer primary key,note text);
		create table moving(id integer,note text) partition by range(id);
		create table moving_left partition of moving for values from (0) to (10);
		create table moving_right partition of moving for values from (10) to (20);
		create table moving_update(id integer,note text) partition by range(id);
		create table moving_update_left partition of moving_update for values from (0) to (10);
		create table moving_update_right partition of moving_update for values from (10) to (20);
		create table moving_delete(id integer,note text) partition by range(id);
		create table moving_delete_left partition of moving_delete for values from (0) to (10);
		create table moving_delete_right partition of moving_delete for values from (10) to (20);
		create table sink(note text);
		create function event_effect() returns trigger language plpgsql as $$ begin insert into sink values('effect'); return new; end $$;
		create trigger mixed after insert or update of note on source for each row execute function event_effect();
		create trigger movement after insert or update of note on moving for each row execute function event_effect();
		create trigger movement_update after update of note on moving_update for each row execute function event_effect();
		create trigger movement_delete after delete or update of note on moving_delete for each row execute function event_effect();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		sink      bool
	}{
		{"catalog_insert_alternative", `insert into source(id,note) select id,note from source on conflict(id) do update set id=2`, true},
		{"catalog_update_only", `update source set id=2`, false},
		{"local_insert_alternative", `drop trigger mixed on source; create trigger mixed after insert or update of note on source for each row execute function event_effect(); insert into source(id,note) select id,note from source on conflict(id) do update set id=2`, true},
		{"local_update_only", `drop trigger mixed on source; create trigger mixed after update of note on source for each row execute function event_effect(); insert into source(id,note) select id,note from source on conflict(id) do update set id=2`, false},
		{"partition_insert_alternative", `update moving set id=11`, true},
		{"partition_delete_alternative", `update moving_delete set id=11`, true},
		{"partition_update_only", `update moving_update set id=11`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := repairStatement(t, conn, tc.sql)
			if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v, want sink=%t", last.RowEffects, last.Reasons, tc.sink)
			}
		})
	}
}

func TestStatementLocksMapsViewForeignKeyColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table parent(id integer primary key); create table source(id integer references parent(id),note text); create view renamed as select id,note as body from source`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		parent    bool
	}{
		{"direct_nonkey", `update source set note='x'`, false},
		{"mapped_nonkey", `update renamed set body='x'`, false},
		{"mapped_key", `update renamed set id=2`, true},
		{"local_nonkey_after_ddl", `create view local_view as select id,note as body from source; update local_view set body='x'`, true},
		{"local_key", `create view local_view as select id,note as body from source; update local_view set id=2`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := repairStatement(t, conn, tc.sql)
			if !slices.Equal(last.RowEffects.Writes, []string{"source"}) || slices.Contains(last.RowEffects.RowLocks, "parent") != tc.parent || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v, want source write and parent lock=%t", last.RowEffects, last.Reasons, tc.parent)
			}
			if !slices.ContainsFunc(last.Requests, func(request RelationLockRequest) bool { return request.Relation == "parent" }) {
				t.Error("foreign key dependency was lost")
			}
		})
	}
}

func TestStatementLocksUsesEffectiveColumnDefaults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table sink(note text); insert into sink values('before');
		create function default_effect() returns integer language plpgsql as $$ begin update sink set note='effect'; return 1; end $$;
		create table source(skip integer,value integer default default_effect());
		create table generated_source(id integer,note text,n integer generated always as(length(note)) stored);
		create function generated_effect() returns trigger language plpgsql as $$ begin update sink set note='effect'; return new; end $$;
		create trigger generated_effect after update of n on generated_source for each row execute function generated_effect();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		sink      bool
	}{
		{"shifted_supplied", `alter table source drop column skip; insert into source values(1)`, false},
		{"shifted_omitted", `alter table source drop column skip; insert into source default values`, true},
		{"dropped_default_column", `alter table source drop column value; insert into source(skip) values(1)`, false},
		{"dropped_default", `alter table source alter column value drop default; insert into source(skip) values(1)`, false},
		{"drop_readd_column", `alter table source drop column value; alter table source add column value integer; insert into source(skip) values(1)`, false},
		{"drop_readd_default", `alter table source drop column value; alter table source add column value integer default default_effect(); insert into source(skip) values(1)`, true},
		{"renamed_default", `alter table source rename value to renamed; insert into source(skip,renamed) values(1,2)`, false},
		{"renamed_omitted", `alter table source rename value to renamed; insert into source(skip) values(1)`, true},
		{"rollback_column_drop", `savepoint s; alter table source drop column value; rollback to s; insert into source(skip) values(1)`, true},
		{"rollback_shift", `savepoint s; alter table source drop column skip; rollback to s; insert into source values(1)`, true},
		{"rollback_default_drop", `savepoint s; alter table source alter column value drop default; rollback to s; insert into source(skip) values(1)`, true},
		{"repeated_rollback", `savepoint s; alter table source drop column value; rollback to s; alter table source alter column value drop default; rollback to s; insert into source(skip) values(1)`, true},
		{"local_view_star", `alter table source drop column skip; create view local_view as select * from source; insert into local_view values(1)`, false},
		{"frozen_view_star", `create view local_view as select * from source; alter table source add column appended integer default default_effect(); insert into local_view values(1,2)`, true},
		{"generated_dropped", `alter table generated_source drop column n cascade; update generated_source set note='x'`, false},
		{"generated_replaced", `alter table generated_source drop column n cascade; alter table generated_source add column n integer; update generated_source set note='x'`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := repairStatement(t, conn, tc.sql)
			if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
				t.Fatalf("effects=%+v reasons=%v, want sink=%t", last.RowEffects, last.Reasons, tc.sink)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, tc.sql); err != nil {
				t.Fatal(err)
			}
			var note string
			if err := tx.QueryRow(ctx, `select note from sink`).Scan(&note); err != nil {
				t.Fatal(err)
			}
			if (note == "effect") != tc.sink {
				t.Errorf("PostgreSQL sink=%q, want effect=%t", note, tc.sink)
			}
		})
	}
}

func TestStatementLocksIsolatesRoutineParametersFromTriggerRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, textWrites := range []bool{true, false} {
		name := "text_writes"
		if !textWrites {
			name = "integer_writes"
		}
		t.Run(name, func(t *testing.T) {
			conn := lockReaderCatalog(t)
			pure := `language sql as $$ select 'safe'::text $$;`
			effect := `language plpgsql as $$ begin update sink set note='effect'; return 'effect'; end $$;`
			integerBody, textBody := pure, effect
			if !textWrites {
				integerBody, textBody = effect, pure
			}
			if _, err := conn.Exec(ctx, `create table source(id integer,note text); create table sink(note text); insert into sink values('before');
				create function picked(integer) returns text `+integerBody+`create function picked(text) returns text `+textBody+`
				create function stamp(id text) returns text language sql as $$ select picked(id) $$;
				create function apply_stamp() returns trigger language plpgsql as $$ begin new.note:=stamp(new.note); return new; end $$;
				create trigger stamped before update on source for each row execute function apply_stamp();`); err != nil {
				t.Fatal(err)
			}
			last := repairStatement(t, conn, `update source set note='x'`)
			if slices.Contains(last.RowEffects.Writes, "sink") != textWrites || len(last.Reasons) != 0 {
				t.Errorf("empty-source effects=%+v reasons=%v, want sink=%t", last.RowEffects, last.Reasons, textWrites)
			}
			if _, err := conn.Exec(ctx, `insert into source values(1,'before'); update source set note='x'`); err != nil {
				t.Fatal(err)
			}
			var note string
			if err := conn.QueryRow(ctx, `select note from sink`).Scan(&note); err != nil {
				t.Fatal(err)
			}
			if (note == "effect") != textWrites {
				t.Errorf("PostgreSQL sink=%q, want effect=%t", note, textWrites)
			}
		})
	}
}

func TestStatementLocksRemembersEffectiveRewriteRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer,note text); create table sink(note text); create table safe(note text);
		create rule existing as on update to source do also update sink set note='effect'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		writes    []string
	}{
		{"definition_only", `create rule local_rule as on insert to source do also update safe set note='effect'`, nil},
		{"local_execution", `create rule local_rule as on insert to source do also update sink set note='effect'; insert into source values(1,'x')`, []string{"sink", "source"}},
		{"local_other_event", `create rule local_rule as on insert to source do also update sink set note='effect'; delete from source`, []string{"source"}},
		{"drop_catalog_rule", `drop rule existing on source; update source set note='x'`, []string{"source"}},
		{"replace_catalog_rule", `create or replace rule existing as on update to source do also update safe set note='effect'; update source set note='x'`, []string{"safe", "source"}},
		{"drop_local_rule", `create rule local_rule as on insert to source do also update sink set note='effect'; drop rule local_rule on source; insert into source values(1,'x')`, []string{"source"}},
		{"disable_local_rule", `create rule local_rule as on insert to source do also update sink set note='effect'; alter table source disable rule local_rule; insert into source values(1,'x')`, []string{"source"}},
		{"enable_local_rule", `create rule local_rule as on insert to source do also update sink set note='effect'; alter table source disable rule local_rule; alter table source enable rule local_rule; insert into source values(1,'x')`, []string{"sink", "source"}},
		{"disable_catalog_rule", `alter table source disable rule existing; update source set note='x'`, []string{"source"}},
		{"replica_disabled", `set local session_replication_role=replica; update source set note='x'`, []string{"source"}},
		{"replica_enabled", `alter table source enable always rule existing; set local session_replication_role=replica; update source set note='x'`, []string{"sink", "source"}},
		{"rollback_local_rule", `savepoint s; create rule local_rule as on insert to source do also update sink set note='effect'; rollback to s; insert into source values(1,'x')`, []string{"source"}},
		{"rollback_drop_rule", `savepoint s; drop rule existing on source; rollback to s; update source set note='x'`, []string{"sink", "source"}},
		{"rollback_replacement", `savepoint s; create or replace rule existing as on update to source do also update safe set note='effect'; rollback to s; update source set note='x'`, []string{"sink", "source"}},
		{"instead_nothing", `create or replace rule existing as on update to source do instead nothing; update source set note='x'`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := repairStatement(t, conn, tc.sql)
			if !slices.Equal(last.RowEffects.Writes, tc.writes) || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v, want writes=%v", last.RowEffects, last.Reasons, tc.writes)
			}
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.writes {
				if !slices.Contains(reading.Relations, name) {
					t.Errorf("reading=%+v omits %s", reading, name)
				}
			}
		})
	}
}

func TestStatementLocksSeparatesArbiterPoliciesFromForeignKeyChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	role := pgx.Identifier{conn.Config().Database + "_policy"}.Sanitize()
	if _, err := conn.Exec(ctx, `create role `+role+` nologin nosuperuser nobypassrls; grant `+role+` to current_user`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(ctx, `reset role; drop owned by `+role+`; drop role `+role); err != nil {
			t.Error(err)
		}
	})
	if _, err := conn.Exec(ctx, `
		create table sink(note text); insert into sink values('before');
		create function policy_effect() returns boolean language plpgsql as $$ begin update sink set note='effect'; return true; end $$;
		create table target(id integer primary key,note text);
		alter table target enable row level security; alter table target force row level security;
		create policy sel on target for select using(policy_effect()); create policy ins on target for insert with check(true);
		create table parent(id integer primary key); insert into parent values(1);
		create table child(parent_id integer references parent(id));
		alter table parent enable row level security; alter table parent force row level security;
		create policy parent_sel on parent for select using(true); create policy parent_upd on parent for update using(policy_effect());
		grant all on all tables in schema public to `+role); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		sink      bool
	}{
		{"arbiter_index", `insert into target values(1,'x') on conflict(id) do nothing`, true},
		{"arbiter_constraint", `insert into target values(1,'x') on conflict on constraint target_pkey do nothing`, true},
		{"no_arbiter", `insert into target values(1,'x') on conflict do nothing`, false},
		{"foreign_key_check", `insert into child values(1)`, false},
		{"direct_row_lock", `select * from parent for update`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `set local role `+role); err != nil {
				t.Fatal(err)
			}
			statements, err := StatementLocks(ctx, tx, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v, want sink=%t", last.RowEffects, last.Reasons, tc.sink)
			}
			if _, err := tx.Exec(ctx, tc.sql); err != nil {
				t.Fatal(err)
			}
			var note string
			if err := tx.QueryRow(ctx, `select note from sink`).Scan(&note); err != nil {
				t.Fatal(err)
			}
			if (note == "effect") != tc.sink {
				t.Errorf("PostgreSQL sink=%q, want effect=%t", note, tc.sink)
			}
		})
	}
}

func TestRelationsReadResolvesSystemAttributesWithoutStarColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id integer); insert into source values(1);
		create table sink(note text);
		create function unrelated_equal(point,point) returns boolean language plpgsql as $$ begin insert into sink values('effect'); return true; end $$;
		create operator public.= (leftarg=point,rightarg=point,function=unrelated_equal);
		create function picked(integer) returns boolean language sql as $$ select true $$;
		create function picked(tid) returns boolean language plpgsql as $$ begin insert into sink values('effect'); return true; end $$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		sink      bool
	}{
		{"qualified_ctid", `select i.ctid=j.ctid from source i cross join source j`, false},
		{"unqualified_ctid", `select ctid=ctid from source`, false},
		{"other_system_attributes", `select tableoid=tableoid,xmin=xmin,xmax=xmax,cmin=cmin,cmax=cmax from source`, false},
		{"cte_array_subscript", `with matched as(select i.ctid as address from source i) select i.ctid=m.addresses[place.n] from(select array_agg(address) as addresses from matched)m cross join generate_subscripts(m.addresses,1) as place(n) join source i on i.ctid=m.addresses[place.n]`, false},
		{"star_keeps_user_columns", `insert into source select * from source`, false},
		{"star_projection_keeps_user_columns", `select picked(d.id) from(select * from source)d`, false},
		{"system_attribute_selects_routine", `select picked(ctid) from source`, true},
		{"positional_insert", `insert into source values(1)`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"source"}
			if tc.sink {
				want = []string{"sink", "source"}
			}
			if !slices.Equal(reading.Relations, want) || len(reading.Reasons) != 0 {
				t.Errorf("reading=%+v, want relations=%v without fallback", reading, want)
			}
		})
	}
}

func TestRelationsReadUsesTrustedCatalogsUnderCallerSearchPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create schema masking;
		create table public.trigger_source(id text,note text);
		create table masking.source(id integer,note text);
		create table public.sink(note text);
		create function public.picked(integer) returns text language sql as $$ select 'safe'::text $$;
		create function masking.picked(integer) returns text language plpgsql as $$ begin insert into public.sink values('effect'); return 'effect'; end $$;
		create function masking.picked(text) returns text language sql as $$ select 'safe'::text $$;
		create function public.stamped() returns trigger language plpgsql as $$ begin insert into public.sink values('trigger'); return new; end $$;
		create trigger stamped after update on public.trigger_source for each row execute function public.stamped();
		create view masking.pg_class as select * from pg_catalog.pg_class where false;
		create view masking.pg_attribute as select attrelid,attname,atttypid,attgenerated,attnum,attisdropped from pg_catalog.pg_attribute where false;
		create view masking.pg_attrdef as select * from pg_catalog.pg_attrdef where false;
		create view masking.pg_proc as select * from pg_catalog.pg_proc where false;
		create view masking.pg_type as select * from pg_catalog.pg_type where false;
		create view masking.pg_operator as select * from pg_catalog.pg_operator where false;
		create view masking.pg_trigger as select * from pg_catalog.pg_trigger where false;
		create view masking.pg_constraint as select * from pg_catalog.pg_constraint where false;
		create view masking.pg_rewrite as select * from pg_catalog.pg_rewrite where false;
		create view masking.pg_namespace as select * from pg_catalog.pg_namespace where false;
		create view masking.pg_language as select * from pg_catalog.pg_language where false;
		create view masking.pg_cast as select * from pg_catalog.pg_cast where false;
		create view masking.pg_inherits as select * from pg_catalog.pg_inherits where false;
		create view masking.pg_event_trigger as select * from pg_catalog.pg_event_trigger where false;
		create view masking.pg_policy as select * from pg_catalog.pg_policy where false;
		create view masking.pg_roles as select * from pg_catalog.pg_roles where false;
	`); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local search_path=masking,public,pg_catalog`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		relations []string
	}{
		{"caller_table", `select id=1,ctid=ctid from source`, []string{"masking.source"}},
		{"caller_routine", `select picked(id) from source`, []string{"masking.source", "sink"}},
		{"qualified_safe_routine", `select public.picked(id) from source`, []string{"masking.source"}},
		{"qualified_trigger", `update public.trigger_source set note='x'`, []string{"sink", "trigger_source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reading, err := RelationsRead(ctx, tx, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.relations) || len(reading.Reasons) != 0 {
				t.Errorf("reading=%+v, want relations=%v", reading, tc.relations)
			}
		})
	}
	var path string
	if err := tx.QueryRow(ctx, `select pg_catalog.current_setting('search_path')`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if path != "masking, public, pg_catalog" {
		t.Errorf("reader changed caller search_path to %q", path)
	}
}

func TestStatementLocksAndRelationsReadLeaveSQLUnexecuted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer,note text); create table sink(note text); insert into sink values('before');
		create function reader_effect() returns integer language plpgsql as $$ begin update sink set note='effect'; return 1; end $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		relations []string
	}{
		{"local_schema_and_default", `alter table source add column n integer default reader_effect(); insert into source(id,note) values(1,'x')`, []string{"sink", "source"}},
		{"local_rule", `create rule pending_rule as on update to source do also update sink set note='rule'; update source set note='x'`, []string{"sink", "source"}},
		{"safe_parameterized_capture", `select note=$1::text,ctid=ctid from source`, []string{"source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.relations) || len(reading.Reasons) != 0 {
				t.Errorf("reading=%+v, want relations=%v", reading, tc.relations)
			}
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			if len(statements[len(statements)-1].Reasons) != 0 {
				t.Errorf("statement reasons=%v", statements[len(statements)-1].Reasons)
			}
			var note string
			var rows, columns, rules int
			if err := conn.QueryRow(ctx, `select (select note from sink),(select count(*) from source),
				(select count(*) from pg_catalog.pg_attribute where attrelid='source'::regclass and attname='n' and not attisdropped),
				(select count(*) from pg_catalog.pg_rewrite where ev_class='source'::regclass and rulename='pending_rule')`).Scan(&note, &rows, &columns, &rules); err != nil {
				t.Fatal(err)
			}
			if note != "before" || rows != 0 || columns != 0 || rules != 0 {
				t.Errorf("reader executed SQL: note=%q rows=%d columns=%d rules=%d", note, rows, columns, rules)
			}
		})
	}
}
