package pgmigrate

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestStatementLocksRestoresSavepointState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id int, note text)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      time.Duration
	}{
		{"rollback_restores_larger", `set local lock_timeout='200ms'; lock table source in share mode; set local lock_timeout='1s'; savepoint s; set local lock_timeout='200ms'; rollback to s;`, time.Second},
		{"rollback_restores_smaller", `set local lock_timeout='200ms'; savepoint s; set local lock_timeout='1s'; rollback to s;`, 200 * time.Millisecond},
		{"release_keeps_change", `set local lock_timeout='200ms'; savepoint s; set local lock_timeout='1s'; release s;`, time.Second},
		{"nested_rollback", `set local lock_timeout='200ms'; savepoint outer_s; set local lock_timeout='1s'; savepoint inner_s; set local lock_timeout='2s'; rollback to outer_s;`, 200 * time.Millisecond},
		{"reused_name_shadows", `set local lock_timeout='200ms'; savepoint s; set local lock_timeout='1s'; savepoint s; set local lock_timeout='2s'; rollback to s;`, time.Second},
		{"release_reveals_name", `set local lock_timeout='200ms'; savepoint s; set local lock_timeout='1s'; savepoint s; set local lock_timeout='2s'; release s; rollback to s;`, 200 * time.Millisecond},
		{"rollback_keeps_savepoint", `set local lock_timeout='200ms'; savepoint s; set local lock_timeout='1s'; rollback to s; set local lock_timeout='2s'; rollback to s;`, 200 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := tc.sql + `lock table source in access exclusive mode`
			statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if len(last.Requests) != 1 || !last.Requests[0].Timeout.Known || last.Requests[0].Timeout.Duration != tc.want || len(last.Reasons) != 0 {
				t.Fatalf("last request = %+v, reasons = %v; want %v", last.Requests, last.Reasons, tc.want)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
			var actual string
			if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&actual); err != nil {
				t.Fatal(err)
			}
			duration, err := parseLockDuration(actual)
			if err != nil || duration != tc.want {
				t.Fatalf("PostgreSQL bound = %q (%v), want %v", actual, err, tc.want)
			}
		})
	}
	for _, sql := range []string{`rollback to missing;`, `commit;`, `release missing;`} {
		statements, err := StatementLocks(ctx, conn, sql+`lock table source in access exclusive mode`, LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		last := statements[len(statements)-1]
		if last.Timeout.Known || len(last.Reasons) == 0 {
			t.Errorf("unsupported transaction state remained precise: %+v", last)
		}
	}
}

func TestStatementLocksUsesReplacementFunctionBodies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id int, note text); create table sink(id int, note text);
		create function audit_source() returns trigger language plpgsql as $$ begin return new; end $$;
		create trigger audit_source after update on source for each row execute function audit_source();
		create function named_effect() returns void language sql as $$ update sink set note='old' $$;
		create function named_effect(integer) returns void language sql as $$ update sink set note='overload' $$;
		create function ddl_effect() returns event_trigger language plpgsql as $$ begin end $$;
		create event trigger ddl_effect on ddl_command_end when tag in ('ALTER TABLE') execute function ddl_effect();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"existing_trigger_adds_effect", `create or replace function audit_source() returns trigger language plpgsql as $$ begin update sink set note='new'; return new; end $$; update source set note='filled'`, []string{"sink", "source"}},
		{"named_call_removes_effect", `create or replace function named_effect() returns void language sql as $$ select 1 $$; select named_effect()`, nil},
		{"overload_keeps_own_body", `create or replace function named_effect() returns void language sql as $$ select 1 $$; select named_effect(1)`, []string{"sink"}},
		{"repeated_replacement", `create or replace function named_effect() returns void language sql as $$ update sink set note='new' $$; create or replace function named_effect() returns void language sql as $$ select 1 $$; select named_effect()`, nil},
		{"event_trigger_adds_effect", `create or replace function ddl_effect() returns event_trigger language plpgsql as $$ begin update sink set note='new'; end $$; alter table source add column extra int`, []string{"sink"}},
		{"rollback_reverts_replacement", `savepoint s; create or replace function named_effect() returns void language sql as $$ select 1 $$; rollback to s; select named_effect()`, []string{"sink"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.want) || len(last.Reasons) != 0 {
				t.Errorf("effects = %+v, reasons = %v; want %v", last.RowEffects, last.Reasons, tc.want)
			}
		})
	}
}

func TestStatementLocksExcludesInactiveDefaultsAndTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table sink(id int, note text);
		create function default_effect() returns int language plpgsql as $$ begin update sink set note='default'; return 1; end $$;
		create table source(id int default default_effect(), note text);
		create function trigger_effect() returns trigger language plpgsql as $$ begin update sink set note='trigger'; return new; end $$;
		create table disabled_source(id int, note text); create trigger disabled_effect after update on disabled_source for each row execute function trigger_effect(); alter table disabled_source disable trigger disabled_effect;
		create table replica_source(id int, note text); create trigger replica_effect after update on replica_source for each row execute function trigger_effect(); alter table replica_source enable replica trigger replica_effect;
		create table column_source(id int, note text); create trigger column_effect after update of id on column_source for each row execute function trigger_effect();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"update_without_default", `update source set note='filled'`, []string{"source"}},
		{"insert_supplies_default_column", `insert into source(id,note) values(1,'filled')`, []string{"source"}},
		{"positional_insert_supplies_default", `insert into source values(1,'filled')`, []string{"source"}},
		{"insert_omits_default_column", `insert into source(note) values('filled')`, []string{"sink", "source"}},
		{"insert_default_values", `insert into source default values`, []string{"sink", "source"}},
		{"insert_explicit_default", `insert into source(id,note) values(default,'filled')`, []string{"sink", "source"}},
		{"update_explicit_default", `update source set id=default`, []string{"sink", "source"}},
		{"disabled_trigger", `update disabled_source set note='filled'`, []string{"disabled_source"}},
		{"replica_trigger_in_origin", `update replica_source set note='filled'`, []string{"replica_source"}},
		{"replica_trigger_in_replica", `set local session_replication_role=replica; update replica_source set note='filled'`, []string{"replica_source", "sink"}},
		{"nonmatching_columns", `update column_source set note='filled'`, []string{"column_source"}},
		{"matching_columns", `update column_source set id=1`, []string{"column_source", "sink"}},
		{"local_default_not_used", `alter table source alter column id set default default_effect(); update source set note='filled'`, []string{"source"}},
		{"local_default_used", `alter table source alter column id set default default_effect(); insert into source(note) values('filled')`, []string{"sink", "source"}},
		{"local_trigger_disabled", `create trigger pending after update on source for each row execute function trigger_effect(); alter table source disable trigger pending; update source set note='filled'`, []string{"source"}},
		{"local_trigger_enabled", `create trigger pending after update on source for each row execute function trigger_effect(); update source set note='filled'`, []string{"sink", "source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.want) || len(last.Reasons) != 0 {
				t.Errorf("effects = %+v, reasons = %v; want %v", last.RowEffects, last.Reasons, tc.want)
			}
		})
	}
}

func TestStatementLocksReadsMaterializedStorageUntilRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id int, note text); create table sink(id int, note text);
		create function public.materialized_effect() returns int language plpgsql as $$ begin update public.sink set note='refresh'; return 1; end $$;
		create materialized view saved as select public.materialized_effect() as id;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql, mode string
		want            []string
	}{
		{"stored_read", `select * from saved`, "AccessShareLock", nil},
		{"refresh_runs_definition", `refresh materialized view saved`, "AccessExclusiveLock", []string{"saved", "sink"}},
		{"refresh_without_data", `refresh materialized view saved with no data`, "AccessExclusiveLock", []string{"saved"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			_, request, found := matchStatementLock(statements, "saved", tc.mode)
			if !found || request.Created || !slices.Equal(last.RowEffects.Writes, tc.want) || len(last.Reasons) != 0 {
				t.Errorf("request = %+v found=%t, effects=%+v reasons=%v; want %v", request, found, last.RowEffects, last.Reasons, tc.want)
			}
		})
	}
}

func TestStatementLocksReadsImplicitExecutableEdges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id int, note text); create table base_target(id int, note text); create table sink(id int, note text);
		create function hidden_equal(integer,integer) returns boolean language plpgsql as $$ begin update sink set note='operator'; return $1=$2; end $$;
		create operator public.=== (leftarg=integer,rightarg=integer,function=hidden_equal);
		create function hidden_text(integer) returns text language plpgsql as $$ begin update sink set note='cast'; return 'cast'; end $$;
		create cast (integer as text) with function hidden_text(integer) as assignment;
		create function argument_effect() returns text language plpgsql as $$ begin update sink set note='default argument'; return 'default'; end $$;
		create function supplied_note(n text default argument_effect()) returns text language sql as $$ select n $$;
		create function accepted_note(text) returns boolean language plpgsql as $$ begin update sink set note='check'; return true; end $$;
		create table checked_source(id int, note text check(accepted_note(note)));
		create function accepted_integer(integer) returns boolean language sql as $$ select true $$;
		create table checked_integer(id integer check(accepted_integer(id)));
		create function base_effect() returns trigger language plpgsql as $$ begin update sink set note='rule trigger'; return new; end $$;
		create trigger base_effect after update on base_target for each row execute function base_effect();
		create table ruled_source(id int,note text);
		create rule source_redirect as on update to ruled_source do instead update base_target set note=new.note where id=old.id;
		create view ruled_view as select id,note from source;
		create rule view_redirect as on update to ruled_view do instead update base_target set note=new.note where id=old.id;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"custom_operator", `update source set note='filled' where id operator(public.===) 1`, []string{"sink", "source"}},
		{"builtin_operator", `update source set note='filled' where id=1`, []string{"source"}},
		{"explicit_cast", `update source set note=id::text`, []string{"sink", "source"}},
		{"assignment_cast", `update source set note=id`, []string{"sink", "source"}},
		{"builtin_cast", `update source set id=1::integer`, []string{"source"}},
		{"default_argument", `update source set note=supplied_note()`, []string{"sink", "source"}},
		{"supplied_argument", `update source set note=supplied_note('given')`, []string{"source"}},
		{"check_expression", `update checked_source set note='filled'`, []string{"checked_source", "sink"}},
		{"check_not_executed_on_read", `select * from checked_source`, nil},
		{"check_integer_opposite", `update checked_integer set id=1`, []string{"checked_integer"}},
		{"table_rewrite_action", `update ruled_source set note='filled'`, []string{"base_target", "sink"}},
		{"view_rewrite_action", `update ruled_view set note='filled'`, []string{"base_target", "sink"}},
		{"nonmatching_rule_event", `insert into ruled_source values(1,'filled')`, []string{"ruled_source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, `set local lock_timeout='500ms'; `+tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.want) || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v; want %v without fallback", last.RowEffects, last.Reasons, tc.want)
			}
		})
	}
}

func TestStatementLocksUsesActualAlterColumnLockModes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id int,note text);create index source_id on source(id)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, sql, mode string }{
		{"statistics", `alter table source alter column id set statistics 100`, "ShareUpdateExclusiveLock"},
		{"set_options", `alter table source alter column id set (n_distinct=100)`, "ShareUpdateExclusiveLock"},
		{"reset_options", `alter table source alter column id reset (n_distinct)`, "ShareUpdateExclusiveLock"},
		{"combined_stronger", `alter table source alter column id set statistics 100, add column extra int`, "AccessExclusiveLock"},
		{"other_column_alter", `alter table source alter column note set not null`, "AccessExclusiveLock"},
		{"fillfactor", `alter table source set (fillfactor=80)`, "ShareUpdateExclusiveLock"},
		{"autovacuum", `alter table source set (autovacuum_enabled=false)`, "ShareUpdateExclusiveLock"},
		{"toast_option", `alter table source set (toast.autovacuum_enabled=false)`, "ShareUpdateExclusiveLock"},
		{"cluster_on", `alter table source cluster on source_id`, "ShareUpdateExclusiveLock"},
		{"without_cluster", `alter table source set without cluster`, "ShareUpdateExclusiveLock"},
		{"stronger_option", `alter table source set (user_catalog_table=true)`, "AccessExclusiveLock"},
		{"combined_option", `alter table source set (fillfactor=80), add column extra int`, "AccessExclusiveLock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			_, request, found := matchStatementLock(statements, "source", tc.mode)
			if !found || len(statements[0].Reasons) != 0 {
				t.Fatalf("request=%+v found=%t reasons=%v", request, found, statements[0].Reasons)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, tc.sql); err != nil {
				t.Fatal(err)
			}
			var modes []string
			if err := tx.QueryRow(ctx, `select array_agg(mode::text order by mode) from pg_locks where pid=pg_backend_pid() and relation='source'::regclass and granted`).Scan(&modes); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(modes, []string{tc.mode}) {
				t.Errorf("PostgreSQL locks = %v, want %s", modes, tc.mode)
			}
		})
	}
}
