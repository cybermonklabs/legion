package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func testPostgres(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("PGBIN")
	if bin == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("the test requires the declared postgresql_server tool")
		}
		t.Skip("set PGBIN to PostgreSQL 18's bin directory")
	}
	return filepath.Join(bin, "postgres")
}

const ownerSchema = `
create table a_table(id bigserial primary key,n int default 0);
create table a_log(id bigint);
create table b_table(id bigserial primary key,n int default 0);
create table b_log(id bigint);
create index b_idx on b_table(n);
create sequence b_free;
create function b_purge() returns int language plpgsql as $$ begin delete from b_table; return 1; end $$;
create function b_touch() returns trigger language plpgsql as $$ begin insert into b_log values(new.id); return new; end $$;
create trigger b_on_a after insert on a_table for each row execute function b_touch();
create function a_touch() returns trigger language plpgsql as $$ begin insert into a_log values(new.id); return new; end $$;
create trigger a_on_b after insert on b_table for each row execute function a_touch();
create trigger b_on_b after update on b_table for each row execute function b_touch();
create function a_locks() returns int language plpgsql as $$ begin perform 1 from b_table for key share; delete from a_log; return 1; end $$;
create function a_listed() returns int language plpgsql as $$ begin delete from b_log; return 1; end $$;
create function a_guard() returns trigger language plpgsql as $$ begin if new.n < 0 then raise exception 'negative'; end if; return new; end $$;
create trigger a_guard_on_b before insert on b_table for each row execute function a_guard();
create function b_quiet() returns trigger language plpgsql as $$ begin return new; end $$;
create trigger b_quiet_on_b before update on b_table for each row execute function b_quiet();
create function b_fixed() returns int language plpgsql immutable as $$ begin delete from b_table; return 1; end $$;
`

func fixtureOwnership() *ownership {
	return &ownership{
		owners:    map[string]tables.Owner{"alpha": {Owner: "alpha"}, "beta": {Owner: "beta"}},
		tables:    map[string]string{"a_table": "alpha", "a_log": "alpha", "b_table": "beta", "b_log": "beta", "new_table": "alpha"},
		functions: map[string]string{"a_touch": "alpha", "b_touch": "beta", "b_purge": "beta", "later": "alpha", "helper": "alpha", "a_locks": "alpha", "a_listed": "alpha", "a_guard": "alpha", "b_quiet": "beta", "b_fixed": "beta"},
		views:     map[string]string{"alpha_view": "alpha"}, sequences: map[string]string{"b_free": "beta"}, types: map[string]string{"a_domain": "alpha"}, listed: map[string][]string{"a_listed": {"b_log"}},
	}
}

func TestRuntimeOwnership(t *testing.T) {
	ctx := t.Context()
	server, err := startServer(ctx, testPostgres(t), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer server.close()
	cases := []struct{ name, sql, want string }{
		{"delete another table", "delete from b_table", "table b_table belongs to owner beta"},
		{"alter another table", "alter table b_table add column extra int", "table b_table belongs to owner beta"},
		{"drop another index", "drop index b_idx", "index b_idx belongs to owner beta"},
		{"replace another function", `create or replace function b_purge() returns int language sql as $$ select 1 $$`, "function b_purge belongs to owner beta"},
		{"empty loop", `do $$ declare r record; begin for r in select * from a_table loop delete from b_table; end loop; end $$`, "writes table b_table of owner beta, not alpha"},
		{"execute constant", `do $$ begin execute 'delete from b_table'; end $$`, "writes table b_table of owner beta, not alpha"},
		{"untaken constant alter", `do $$ begin if exists(select from a_table) then alter table b_table add column extra int; end if; end $$`, "writes table b_table of owner beta, not alpha"},
		{"untaken dynamic table", `do $$ begin if exists(select from a_table) then execute format('delete from %I', 'b_table'); end if; end $$`, "takes its table from a placeholder"},
		{"new function writes another table", `create function later() returns int language plpgsql as $$ begin delete from b_table; return 1; end $$`, "writes table b_table of owner beta, not alpha"},
		{"new function calls writer", `create function later() returns int language sql as $$ select b_purge() $$`, "function b_purge: writes table b_table of owner beta, not alpha"},
		{"transient helper", `create function helper() returns int language sql as $$ delete from b_table returning 1 $$; select helper(); drop function helper()`, "writes table b_table of owner beta, not alpha"},
		{"drop cascade", "drop table a_table cascade", "a drop with cascade is not allowed"},
		{"cascade untaken alter", `do $$ begin if false then alter table a_table drop column n cascade; end if; end $$`, "a drop with cascade is not allowed"},
		{"cascade constant execute", `do $$ begin if false then execute 'alter table a_table drop column n cascade'; end if; end $$`, "a drop with cascade is not allowed"},
		{"cascade format execute", `do $$ begin if false then execute format('alter table a_table drop column n cascade, add column extra int default %s', 1); end if; end $$`, "a drop with cascade is not allowed"},
		{"cascade created function", `create function later() returns int language plpgsql as $$ begin if false then alter table a_table drop column n cascade; end if; return 1; end $$`, "a drop with cascade is not allowed"},
		{"cascade function execute", `create function later() returns int language plpgsql as $$ begin if false then execute 'alter table a_table drop column n cascade'; end if; return 1; end $$`, "a drop with cascade is not allowed"},
		{"grant another table", "grant insert on b_table to owner_alpha", "no privileges were granted for \"b_table\""},
		{"drop another trigger", "drop trigger b_on_b on b_table", "table b_table belongs to owner beta"},
		{"disable all another table", "alter table b_table disable trigger all", "table b_table belongs to owner beta"},
		{"disable user another table", "alter table b_table disable trigger user", "table b_table belongs to owner beta"},
		{"wrong new owner", "create table new_table(id int)", "new table new_table belongs to owner beta, not alpha"},
		{"missing new record", "create table no_record(id int)", "table no_record has no record: write tables/records/no_record.yaml with its owner"},
		{"foreign default", "alter table a_table add column extra int default b_purge()", "function b_purge belongs to owner beta"},
		{"foreign sequence default", "alter table a_table add column extra bigint default nextval('b_free')", "default value for column extra of table a_table uses sequence b_free of owner beta"},
		{"foreign check", "alter table a_table add constraint check_extra check(b_purge()>0) not valid", "constraint check_extra on table a_table: function b_purge: writes table b_table of owner beta, not alpha"},
		{"foreign view", "create view alpha_view as select b_purge() as n", "rule _RETURN on view alpha_view: function b_purge: writes table b_table of owner beta, not alpha"},
		{"foreign trigger when", "create trigger a_when before insert on a_table for each row when(b_purge()>0) execute function a_touch()", "trigger a_when on table a_table: function b_purge: writes table b_table of owner beta, not alpha"},
		{"foreign generated expression", "alter table a_table add column extra int generated always as (b_fixed()) stored", "function b_fixed belongs to owner beta"},
		{"foreign argument default", "create function later(n int default b_purge()) returns int language plpgsql as $$ begin return n; end $$", "function later(integer): function b_purge: writes table b_table of owner beta, not alpha"},
		{"foreign domain check", "create domain a_domain as int check (b_purge() > value)", "constraint a_domain_check: function b_purge: writes table b_table of owner beta, not alpha"},
		{"new procedure", "create procedure later() language sql as $$ insert into a_log values(1) $$", "create procedure is not allowed"},
		{"new aggregate", "create aggregate later(int) (sfunc = int4pl, stype = int)", "create aggregate is not allowed"},
		{"new trigger assigns to another table's row", "create function later() returns trigger language plpgsql as $$ begin new.n := 1; return new; end $$; create trigger a_row before insert on b_table for each row execute function later()", "function later of owner alpha changes the row that table b_table of owner beta stores"},
		{"own function assigns to another table's row", "create or replace function a_guard() returns trigger language plpgsql as $$ begin select 1 into new.n; return new; end $$", "function a_guard of owner alpha changes the row that table b_table of owner beta stores"},
		{"own trigger only reads another table's row", "create function later() returns trigger language plpgsql as $$ begin if new.n > 9 then raise exception 'large'; end if; return coalesce(new, old); end $$; create trigger a_row before insert or delete on b_table for each row execute function later()", ""},
		{"own trigger assigns to its own table's row", "create function later() returns trigger language plpgsql as $$ begin new.n := 1; return new; end $$; create trigger a_row before insert on a_table for each row execute function later()", ""},
		{"create rule", "create rule cross_rule as on insert to a_table do also insert into b_table(n) values(1)", "create rule is not allowed"},
		{"own insert fires other trigger", "insert into a_table(n) values(1)", ""},
		{"old and new trigger when", "create trigger a_when before update on a_table for each row when(old.n is distinct from new.n) execute function a_touch()", ""},
		{"own foreign key", "create table new_table(id bigint references b_table(id))", ""},
		{"own cascading foreign key", "create table new_table(id bigint references b_table(id) on delete cascade on update cascade)", ""},
		{"own deferred cascading foreign key", `do $$ begin alter table a_table add constraint a_reference foreign key(id) references b_table(id) on delete cascade; end $$`, ""},
		{"own untaken alter drop", `do $$ begin if false then alter table a_table drop column n; end if; end $$`, ""},
		{"own constant execute drop", `do $$ begin execute 'alter table a_table drop column n restrict'; end $$`, ""},
		{"own format execute drop", `do $$ begin execute format('alter table a_table drop column n restrict, add column extra int default %s', 1); end $$`, ""},
		{"own deferred function drop", `create function later() returns int language plpgsql as $$ begin if false then alter table a_table drop column n restrict; end if; return 1; end $$; select later()`, ""},
		{"own trigger on other table", "create trigger a_other after update on b_table for each row execute function a_touch()", ""},
		{"format with fixed table", `do $$ begin execute format('update a_table set n=%s', 1); end $$`, ""},
		{"format alter fixed table", `do $$ begin execute format('alter table a_table add constraint ceiling check(n<%s) not valid', 4); end $$`, ""},
		{"replace another trigger", "create or replace trigger b_on_b after update on b_table for each row execute function a_touch()", "trigger b_on_b on table b_table belongs to owner beta, whose function b_touch it calls"},
		{"switch off another trigger", "create or replace trigger b_quiet_on_b before update on b_table for each row when (false) execute function b_quiet()", "trigger b_quiet_on_b on table b_table belongs to owner beta, whose function b_quiet it calls"},
		{"replace own trigger on other table", "create or replace trigger a_on_b after update on b_table for each row execute function a_touch()", ""},
		{"changed search path", "set search_path = pg_catalog; alter table public.a_table add column extra int", ""},
		{"default privileges", "alter default privileges grant insert on tables to public", "acts on every object of the login that runs it"},
		{"setting of the login", "do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$", ""},
		{"every object of the login", "drop owned by current_user", "acts on every object of the login that runs it"},
		{"drop own trigger on other table", "drop trigger a_on_b on b_table", ""},
		{"enable own trigger on other table", "alter table b_table enable always trigger a_on_b", ""},
		{"replace then another owner inserts", `create or replace function a_touch() returns trigger language plpgsql as $$ begin insert into a_log values(new.id); return new; end $$`, ""},
		{"new own function", `create function later() returns int language sql as $$ insert into a_log values(1) returning 1 $$`, ""},
		{"transient own helper", `create function helper() returns int language sql as $$ insert into a_log values(1) returning 1 $$; select helper(); drop function helper()`, ""},
		{"call own function that locks another table", "select a_locks()", ""},
		{"replace own function that locks another table", `create or replace function a_locks() returns int language plpgsql as $$ begin perform 1 from b_table for key share; return 1; end $$; select a_locks()`, ""},
		{"call listed function", "select a_listed()", ""},
		{"replace listed function", `create or replace function a_listed() returns int language plpgsql as $$ begin delete from b_log; return 2; end $$; select a_listed()`, ""},
		{"listed write outside its function", "delete from b_log", "table b_log belongs to owner beta"},
		{"listed function writes a table that the list does not name", `create or replace function a_listed() returns int language plpgsql as $$ begin delete from b_table; return 2; end $$`, "writes table b_table of owner beta, not alpha"},
		{"own concurrent index", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists a_idx on a_table(n)", ""},
		{"concurrent index on another table", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists b_idx2 on b_table(n)", "table b_table belongs to owner beta"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			database := fmt.Sprintf("owner_case_%d", i)
			if _, err := server.super.Exec(ctx, "create database "+database); err != nil {
				t.Fatal(err)
			}
			config := server.config.Copy()
			config.Database = database
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				conn.Close(context.Background())
				_, _ = server.super.Exec(context.Background(), "drop database "+database+" with (force)")
			})
			fixture := &scratchServer{super: conn, config: config, log: io.Discard, bodies: bodyCache{}}
			if _, err := conn.Exec(ctx, ownerSchema); err != nil {
				t.Fatal(err)
			}
			if err := fixture.prepare(ctx, nil); err != nil {
				t.Fatal(err)
			}
			o := fixtureOwnership()
			if tc.name == "wrong new owner" {
				o.tables["new_table"] = "beta"
			}
			m := pgmigrate.Migration{Name: "0002_candidate.up.sql", Version: 2, SQL: tc.sql, NonTransactional: strings.HasPrefix(tc.sql, "-- pgmigrate:non-transactional")}
			_, err = fixture.runFile(ctx, o, m, "alpha")
			if tc.want != "" {
				if err == nil {
					t.Fatalf("passed; want a refusal naming %s", tc.want)
				}
				refusal, _, _ := strings.Cut(err.Error(), "\nstatement:")
				if !strings.HasPrefix(refusal, m.Name+": owner alpha: ") || !strings.Contains(refusal, tc.want) {
					t.Fatalf("got %s; want refusal naming %s, alpha and %s", refusal, m.Name, tc.want)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.name == "replace then another owner inserts" {
				betaConfig := config.Copy()
				betaConfig.User = "owner_beta"
				beta, err := pgx.ConnectConfig(ctx, betaConfig)
				if err != nil {
					t.Fatal(err)
				}
				defer beta.Close(ctx)
				if _, err = beta.Exec(ctx, "insert into b_table(n) values(1)"); err != nil {
					t.Fatalf("the replaced trigger function: %v", err)
				}
			}
		})
	}
}

func TestRefusedShapeDropBehavior(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		refused   bool
	}{
		{"drop table cascade", "drop table a_table cascade", true},
		{"alter table cascade", "alter table a_table drop column n cascade", true},
		{"alter domain cascade", "alter domain a_domain drop constraint positive cascade", true},
		{"drop subscription cascade", "drop subscription a_subscription cascade", true},
		{"revoke privilege cascade", "revoke select on a_table from owner_alpha cascade", true},
		{"revoke role cascade", "revoke owner_beta from owner_alpha cascade", true},
		{"truncate cascade", "truncate a_table cascade", true},
		{"drop table restrict", "drop table a_table restrict", false},
		{"alter table restrict", "alter table a_table drop column n restrict", false},
		{"alter domain restrict", "alter domain a_domain drop constraint positive restrict", false},
		{"drop subscription restrict", "drop subscription a_subscription restrict", false},
		{"revoke privilege restrict", "revoke select on a_table from owner_alpha restrict", false},
		{"revoke role restrict", "revoke owner_beta from owner_alpha restrict", false},
		{"truncate restrict", "truncate a_table restrict", false},
		{"default restrict", "alter domain a_domain drop constraint positive", false},
		{"foreign key actions", "create table new_table(id bigint references b_table(id) on delete cascade on update cascade)", false},
		{"alter foreign key action", "alter table a_table add constraint a_reference foreign key(id) references b_table(id) on delete cascade", false},
		{"cascade literal", "select 'drop table a_table cascade'", false},
		{"cascade identifier", `alter table a_table add column "cascade" int`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parts, err := statements(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if len(parts) != 1 {
				t.Fatalf("parsed %d statements, want one", len(parts))
			}
			err = refusedShape(parts[0].node)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "cascade") {
					t.Fatalf("got %v; want cascade refusal for %s", err, tc.sql)
				}
			} else if err != nil {
				t.Fatalf("got %v for %s", err, tc.sql)
			}
		})
	}
}

func TestContractionsWithNoAddedFileStartsNoDatabase(t *testing.T) {
	_, state := repository(t, storeFiles())
	var out, errout bytes.Buffer
	status := run([]string{"--base-state", state, "--contractions", "--postgres", "/not-a-program"}, &out, &errout)
	if status != 0 {
		t.Fatalf("exit %d: %s", status, &errout)
	}
	var report contractstore.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Migrations == nil || len(report.Migrations) != 0 {
		t.Fatalf("migrations=%v", report.Migrations)
	}
}

func TestHistoryMissingRevisionReportsCounts(t *testing.T) {
	var out, errout bytes.Buffer
	status := checkHistory("missing-owner-history-revision", "/not-a-program", &out, &errout)
	if status != 1 || !strings.Contains(errout.String(), "list the migrations added after missing-owner-history-revision") {
		t.Fatalf("exit %d, stderr %s", status, &errout)
	}
	if !strings.Contains(out.String(), "0 migrations checked, 0 passed, 0 refused") {
		t.Fatalf("missing history counts: %s", &out)
	}
}

func TestHistoryInfersCreatedTriggerOwner(t *testing.T) {
	parts, err := statements(`create trigger a_other after update on b_table for each row execute function a_touch();
		alter table b_table enable always trigger a_other;`)
	if err != nil {
		t.Fatal(err)
	}
	owners := fixtureOwnership().changedOwners(&schemaState{}, parts)
	if len(owners) != 1 || owners[0] != "alpha" {
		t.Fatalf("changed owners %v, want alpha alone for its trigger on beta's table", owners)
	}
}
