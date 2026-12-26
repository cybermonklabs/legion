package pgmigrate

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func repairStatement(t *testing.T, conn *pgx.Conn, sql string) StatementLock {
	t.Helper()
	statements, err := StatementLocks(context.Background(), conn, sql, LockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	return statements[len(statements)-1]
}

func TestStatementLocksRetainsEveryTimeoutChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer); create function changes_bound() returns void language plpgsql as $$ begin set local lock_timeout='20s'; set local lock_timeout='500ms'; end $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql    string
		changes      []time.Duration
		unknown      int
		requestKnown bool
	}{
		{"set_reset", `set lock_timeout='20s'; reset lock_timeout; set local lock_timeout='500ms'; select * from source`, []time.Duration{20 * time.Second, 500 * time.Millisecond}, 1, true},
		{"literal_set_config_reset", `select pg_catalog.set_config('lock_timeout','20s',true); set local lock_timeout='500ms'; create table made(id int)`, []time.Duration{20 * time.Second, 500 * time.Millisecond}, 0, true},
		{"cast_set_config_reset", `select pg_catalog.set_config('lock_timeout','20s'::text,true); set local lock_timeout='500ms'; create table made(id int)`, []time.Duration{20 * time.Second, 500 * time.Millisecond}, 0, true},
		{"cast_setting_and_value", `select pg_catalog.set_config('lock_timeout'::pg_catalog.text,('20s'::text)::text,true); set local lock_timeout='500ms'; select * from source`, []time.Duration{20 * time.Second, 500 * time.Millisecond}, 0, true},
		{"cast_safe_value", `select pg_catalog.set_config('lock_timeout','500ms'::text,true); set local lock_timeout='500ms'; select * from source`, []time.Duration{500 * time.Millisecond, 500 * time.Millisecond}, 0, true},
		{"cast_unrelated_setting", `select pg_catalog.set_config('statement_timeout'::text,'20s'::text,true); set local lock_timeout='500ms'; select * from source`, []time.Duration{500 * time.Millisecond}, 0, true},
		{"varchar_setting_and_value", `select pg_catalog.set_config('lock_timeout'::varchar,'20s'::varchar,true); set local lock_timeout='500ms'; select * from source`, []time.Duration{20 * time.Second, 500 * time.Millisecond}, 0, true},
		{"set_config_unknown_request", `select set_config('lock_timeout','500ms',true); select * from source`, []time.Duration{500 * time.Millisecond}, 0, false},
		{"unknown_value", `select set_config('lock_timeout',current_setting('statement_timeout'),true); select * from source`, nil, 1, false},
		{"unknown_name", `select set_config(current_setting('application_name'),'20s',true); set local lock_timeout='500ms'; select * from source`, []time.Duration{500 * time.Millisecond}, 1, false},
		{"unrelated_setting", `select set_config('statement_timeout','20s',true); set local lock_timeout='500ms'; select * from source`, []time.Duration{500 * time.Millisecond}, 0, true},
		{"called_changes", `select changes_bound(); set local lock_timeout='500ms'; select * from source`, []time.Duration{20 * time.Second, 500 * time.Millisecond, 500 * time.Millisecond}, 0, true},
		{"no_relation", `select set_config('lock_timeout','20s',true); reset lock_timeout`, []time.Duration{20 * time.Second}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			var changes []time.Duration
			unknown := 0
			for _, statement := range statements {
				for _, change := range statement.TimeoutChanges {
					if change.Known {
						changes = append(changes, change.Duration)
					} else {
						unknown++
						if change.Reason == "" {
							t.Errorf("unknown change has no source: %+v", statement)
						}
					}
				}
			}
			if !slices.Equal(changes, tc.changes) || unknown != tc.unknown {
				t.Errorf("changes=%v unknown=%d; want %v unknown=%d", changes, unknown, tc.changes, tc.unknown)
			}
			last := statements[len(statements)-1]
			if last.Timeout.Known != tc.requestKnown {
				t.Errorf("last timeout=%+v, want known=%t", last.Timeout, tc.requestKnown)
			}
		})
	}
}

func TestStatementLocksMapsViewStorageEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id integer primary key, note text);
		create table sink(id integer, note text);
		create table allowed(id integer);
		create function audit_fn() returns trigger language plpgsql as $$ begin update sink set note='trigger'; return new; end $$;
		create function touch_sink() returns integer language plpgsql as $$ begin update sink set note='default'; return 1; end $$;
		create trigger tr after update of note on source for each row execute function audit_fn();
		alter table source alter column id set default touch_sink();
		create view renamed as select id,note as body from source;
		create view projected as select note from source;
		create view filtered as select id,note from source where id in (select id from allowed);
		create view triggered as select id,note from source;
		create trigger instead_update instead of update on triggered for each row execute function audit_fn();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql                string
		writes, locks, relations []string
	}{
		{"renamed_update", `update renamed set body='x'`, []string{"sink", "source"}, nil, []string{"renamed", "sink", "source"}},
		{"renamed_nonmatching", `update renamed set id=2`, []string{"source"}, nil, []string{"renamed", "source"}},
		{"projected_default", `insert into projected select note from source`, []string{"sink", "source"}, nil, []string{"projected", "sink", "source"}},
		{"supplied_default", `insert into renamed select id,note from source`, []string{"source"}, nil, []string{"renamed", "source"}},
		{"instead_of", `update triggered set note='x'`, []string{"sink"}, nil, []string{"sink", "source", "triggered"}},
		{"filtered_update", `update filtered set id=2`, []string{"source"}, nil, []string{"allowed", "filtered", "source"}},
		{"filtered_lock", `select * from filtered for update`, nil, []string{"source"}, []string{"allowed", "filtered", "source"}},
		{"plain_read", `select * from filtered`, nil, nil, []string{"allowed", "filtered", "source"}},
		{"local_view", `create view local_v(body) as select note from source; update local_v set body='x'`, []string{"sink", "source"}, nil, []string{"local_v", "sink", "source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := repairStatement(t, conn, tc.sql)
			if !slices.Equal(last.RowEffects.Writes, tc.writes) || !slices.Equal(last.RowEffects.RowLocks, tc.locks) || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v; want writes=%v locks=%v", last.RowEffects, last.Reasons, tc.writes, tc.locks)
			}
			var relations []string
			for _, request := range last.Requests {
				relations = append(relations, request.Relation)
			}
			slices.Sort(relations)
			if !slices.Equal(slices.Compact(relations), tc.relations) {
				t.Errorf("relations=%v want %v", relations, tc.relations)
			}
		})
	}
}

func TestStatementLocksTracksTriggerAndColumnChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id integer primary key,note text);
		create table generated_source(id integer primary key,note text,n integer generated always as(length(note)) stored);
		create table sink(id integer,note text);
		create function audit_fn() returns trigger language plpgsql as $$ begin update sink set note='trigger'; return new; end $$;
		create function touch_sink() returns integer language plpgsql as $$ begin update sink set note='default'; return 1; end $$;
		create trigger a after update of note on source for each row execute function audit_fn();
		create trigger generated_a after update of n on generated_source for each row execute function audit_fn();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		sink      bool
	}{
		{"generated_dependency", `update generated_source set note='x'`, true},
		{"generated_unrelated", `update generated_source set id=2`, false},
		{"local_generated_dependency", `alter table source disable trigger a; alter table source add column n integer generated always as(length(note)) stored; create trigger local_n after update of n on source for each row execute function audit_fn(); update source set note='x'`, true},
		{"local_generated_unrelated", `alter table source disable trigger a; alter table source add column n integer generated always as(length(note)) stored; create trigger local_n after update of n on source for each row execute function audit_fn(); update source set id=2`, false},
		{"drop_trigger", `drop trigger a on source; update source set note='x'`, false},
		{"drop_then_enable_all", `drop trigger a on source; alter table source enable trigger all; update source set note='x'`, false},
		{"drop_rollback", `savepoint s; drop trigger a on source; rollback to s; update source set note='x'`, true},
		{"disable_existing", `alter table source disable trigger user; update source set note='x'`, false},
		{"future_trigger", `alter table source disable trigger user; create trigger b after update on source for each row execute function audit_fn(); update source set id=2`, true},
		{"unknown_update_columns", `update source set (id,note)=(1,'x')`, true},
		{"future_trigger_all", `alter table source disable trigger all; create trigger b after update on source for each row execute function audit_fn(); update source set id=2`, true},
		{"recreated_trigger", `drop trigger a on source; create trigger a after update on source for each row execute function audit_fn(); update source set id=2`, true},
		{"appended_default", `alter table source add column m integer; alter table source alter column m set default touch_sink(); insert into source select id,note from source`, true},
		{"appended_default_supplied", `alter table source add column m integer; alter table source alter column m set default touch_sink(); insert into source(id,note,m) select id,note,1 from source`, false},
		{"added_default", `alter table source add column m integer default touch_sink(); insert into source(id,note) select id,note from source`, true},
		{"added_default_rollback", `savepoint s; alter table source add column m integer default touch_sink(); rollback to s; insert into source(id,note) select id,note from source`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := repairStatement(t, conn, tc.sql)
			source := "source"
			if strings.HasPrefix(tc.name, "generated_") {
				source = "generated_source"
			}
			want := []string{source}
			if tc.sink {
				want = []string{source, "sink"}
				slices.Sort(want)
			}
			if !slices.Equal(last.RowEffects.Writes, want) || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v; want %v", last.RowEffects, last.Reasons, want)
			}
		})
	}
}

func TestStatementLocksUsesOnlyPresentDMLActions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id integer primary key,note text);
		create table insert_sink(id integer); create table update_sink(id integer); create table delete_sink(id integer);
		create function ai() returns trigger language plpgsql as $$ begin insert into insert_sink values(1); return new; end $$;
		create function au() returns trigger language plpgsql as $$ begin insert into update_sink values(1); return new; end $$;
		create function ad() returns trigger language plpgsql as $$ begin insert into delete_sink values(1); return old; end $$;
		create trigger ai after insert on source for each row execute function ai();
		create trigger au after update of id on source for each row execute function au();
		create trigger ad after delete on source for each row execute function ad();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"upsert_nonkey", `insert into source values(1,'x') on conflict(id) do update set note='x'`, []string{"insert_sink", "source"}},
		{"upsert_key", `insert into source values(1,'x') on conflict(id) do update set id=2`, []string{"insert_sink", "source", "update_sink"}},
		{"merge_update", `merge into source t using(values(1))s(id) on t.id=s.id when matched then update set note='x'`, []string{"source"}},
		{"merge_update_key", `merge into source t using(values(1))s(id) on t.id=s.id when matched then update set id=2`, []string{"source", "update_sink"}},
		{"merge_delete", `merge into source t using(values(1))s(id) on t.id=s.id when matched then delete`, []string{"delete_sink", "source"}},
		{"merge_insert", `merge into source t using(values(1))s(id) on t.id=s.id when not matched then insert values(s.id,'x')`, []string{"insert_sink", "source"}},
		{"merge_nothing", `merge into source t using(values(1))s(id) on t.id=s.id when matched then do nothing`, nil},
		{"merge_mixed", `merge into source t using(values(1))s(id) on t.id=s.id when matched then delete when not matched then insert values(s.id,'x')`, []string{"delete_sink", "insert_sink", "source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := repairStatement(t, conn, tc.sql)
			if !slices.Equal(last.RowEffects.Writes, tc.want) || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v; want %v", last.RowEffects, last.Reasons, tc.want)
			}
		})
	}
}

func TestStatementLocksExcludesInactiveForeignKeyTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table parent(id integer primary key);create table child(id integer references parent on update cascade,note text)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, prefix, sql string
		want              []string
	}{
		{"origin", "", `update child set id=1`, []string{"child", "parent"}},
		{"replica", `set local session_replication_role=replica;`, `update child set id=1`, []string{"child"}},
		{"disable_all", `alter table child disable trigger all;`, `update child set id=1`, []string{"child"}},
		{"disable_user", `alter table child disable trigger user;`, `update child set id=1`, []string{"child", "parent"}},
		{"reenable", `alter table child disable trigger all;alter table child enable trigger all;`, `update child set id=1`, []string{"child", "parent"}},
		{"replica_cascade", `set local session_replication_role=replica;`, `update parent set id=2`, []string{"parent"}},
		{"disabled_cascade", `alter table parent disable trigger all;`, `update parent set id=2`, []string{"parent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.prefix+tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			rows := slices.Concat(last.RowEffects.Writes, last.RowEffects.RowLocks)
			slices.Sort(rows)
			if !slices.Equal(slices.Compact(rows), tc.want) || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v; want %v", last.RowEffects, last.Reasons, tc.want)
			}
			if _, _, found := MatchStatementLock(statements, "parent", "RowShareLock"); tc.sql == `update child set id=1` && !found {
				t.Error("inactive FK lost conservative parent dependency")
			}
		})
	}
}

func TestStatementLocksDefinesRulesWithoutExecutingActions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id int,note text);create table sink1(id int,note text);create table sink2(id int,note text);create function rule_value() returns text language plpgsql as $$ begin update sink2 set note='called';return 'x';end $$`); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`create rule rr as on update to source do also (update sink1 set note='x';update sink2 set note='x')`,
		`create rule rr as on update to source do also update sink1 set note=rule_value()`,
	} {
		last := repairStatement(t, conn, sql)
		if len(last.RowEffects.Writes) != 0 || len(last.RowEffects.RowLocks) != 0 || len(last.Reasons) != 0 {
			t.Errorf("definition effects=%+v reasons=%v", last.RowEffects, last.Reasons)
		}
		reading, err := RelationsRead(ctx, conn, sql)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(reading.Relations, "source") || !slices.Contains(reading.Relations, "sink1") {
			t.Errorf("rule dependencies=%v", reading.Relations)
		}
	}
	if _, err := conn.Exec(ctx, `create rule rr as on update to source do also (update sink1 set note='x';update sink2 set note='x')`); err != nil {
		t.Fatal(err)
	}
	last := repairStatement(t, conn, `update source set note='x'`)
	if !slices.Equal(last.RowEffects.Writes, []string{"sink1", "sink2", "source"}) {
		t.Errorf("executed rule effects=%+v", last.RowEffects)
	}
}

func TestRelationsReadFindsTableXMLReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer);create view source_view as select id from source`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql     string
		unknown bool
	}{
		{`select pg_catalog.table_to_xml('public.source'::regclass,false,false,'')`, false},
		{`select table_to_xmlschema('source'::regclass,false,false,'')`, false},
		{`select table_to_xml_and_xmlschema('source_view'::regclass,false,false,'')`, false},
		{`select table_to_xml(current_setting('application_name')::regclass,false,false,'')`, true},
		{`select schema_to_xml('public',false,false,'')`, true},
		{`select database_to_xml(false,false,'')`, true},
	} {
		reading, err := RelationsRead(ctx, conn, tc.sql)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(reading.Relations, "source") || (len(reading.Reasons) != 0) != tc.unknown {
			t.Errorf("%s: relations=%v reasons=%v", tc.sql, reading.Relations, reading.Reasons)
		}
	}
	reading, err := RelationsRead(ctx, conn, `select xmlelement(name item,1)`)
	if err != nil {
		t.Fatal(err)
	}
	if len(reading.Relations) != 0 || len(reading.Reasons) != 0 {
		t.Errorf("non-reading XML expression=%+v", reading)
	}
}

func TestStatementLocksReadsMixedPoliciesUnderEffectiveRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	role := pgx.Identifier{conn.Config().Database + "_rls"}.Sanitize()
	if _, err := conn.Exec(ctx, `create role `+role+` nologin nosuperuser nobypassrls;grant `+role+` to current_user`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(ctx, `reset role;drop owned by `+role+`;drop role `+role); err != nil {
			t.Error(err)
		}
	})
	if _, err := conn.Exec(ctx, `
		create table source(id integer,note text);create table select_sink(id integer);create table update_sink(id integer);
		create function select_policy() returns boolean language plpgsql as $$ begin insert into select_sink values(1);return true;end $$;
		create function update_policy() returns boolean language plpgsql as $$ begin insert into update_sink values(1);return true;end $$;
		alter table source enable row level security;alter table source force row level security;
		create policy sel on source for select using(select_policy());create policy upd on source for update using(update_policy()) with check(true);
		grant all on all tables in schema public to `+role); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"update_reads", `update source set note='x' where id=1`, []string{"select_sink", "source", "update_sink"}},
		{"update_constant", `update source set note='x'`, []string{"source", "update_sink"}},
		{"select_for_update", `select * from source for update`, []string{"select_sink", "update_sink"}},
		{"select_only", `select * from source`, []string{"select_sink"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, `set role `+role); err != nil {
				t.Fatal(err)
			}
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if _, resetErr := conn.Exec(ctx, `reset role`); resetErr != nil {
				t.Fatal(resetErr)
			}
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.want) || len(last.Reasons) != 0 {
				t.Errorf("effects=%+v reasons=%v;want %v", last.RowEffects, last.Reasons, tc.want)
			}
		})
	}
	var superuser bool
	if err := conn.QueryRow(ctx, `select rolsuper from pg_roles where rolname=current_user`).Scan(&superuser); err != nil {
		t.Fatal(err)
	}
	if superuser {
		last := repairStatement(t, conn, `update source set note='x' where id=1`)
		if !slices.Equal(last.RowEffects.Writes, []string{"source"}) {
			t.Errorf("superuser policies=%+v", last.RowEffects)
		}
	}
}

func TestStatementLocksRejectsInvalidSQLInStateReader(t *testing.T) {
	t.Parallel()
	_, err := StatementLocks(context.Background(), nil, `alter table`, LockTimeout)
	if err == nil || !strings.Contains(err.Error(), "cannot parse") {
		t.Errorf("invalid SQL error=%v", err)
	}
}
