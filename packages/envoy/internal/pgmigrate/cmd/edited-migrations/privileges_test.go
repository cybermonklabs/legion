package main

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// roleRow is one file that judgeAsOwnersRole runs on a run of base, with the refusal it must hold
// ("" where the file passes), the table whose sentinel rows an earlier file of its owner writes and
// the file must leave as they were ("" for none), and whether the file runs in a transaction.
type roleRow struct {
	name, sql, refusal string
	sentinels, owner   string
	transactional      bool
}

// judgeAsOwnersRole runs each row on a run of its own, as the check runs an added file, once over an
// empty sentinel table and once over the sentinel rows 41 and 42 that an earlier file of the table's
// owner writes, and reads the table after the check before the run ends. A file is non-transactional
// unless its row says otherwise, so a statement that ran before the refusal keeps what it wrote, and
// the sentinel rows show whether the refused write ran; a transactional file's rows show whether it
// committed.
func judgeAsOwnersRole(t *testing.T, base []string, records *tables.Set, rows []roleRow) {
	t.Helper()
	ctx := context.Background()
	template, err := scratch.template(ctx, loadTestMigrations(t, map[string]string{"0001_base.up.sql": strings.Join(base, "\n")}))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for _, sentinel := range []bool{false, true} {
				if sentinel && row.sentinels == "" {
					continue
				}
				name := "empty"
				if sentinel {
					name = "sentinels"
				}
				t.Run(name, func(t *testing.T) {
					run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
					if err != nil {
						t.Fatal(err)
					}
					defer func() {
						if err := run.close(); err != nil {
							t.Error(err)
						}
					}()
					if err := run.markBase(ctx, records, records); err != nil {
						t.Fatal(err)
					}
					if err := run.giveExecutionRoles(ctx, treeBaselines); err != nil {
						t.Fatal(err)
					}
					var want []int32
					if sentinel {
						owner := records.Records[row.sentinels].Owner
						if err := judgeNonTransactional(t, ctx, run, records, "20000000000000_sentinels.up.sql",
							"-- owner: "+owner+"\ninsert into public."+row.sentinels+" (id) values (41), (42);"); err != nil {
							t.Fatalf("earlier %s file: %v", owner, err)
						}
						want = []int32{41, 42}
					}
					owner := row.owner
					if owner == "" {
						owner = "issues"
					}
					text := "-- owner: " + owner + "\n" + row.sql
					if row.transactional {
						err = judgeOnRun(t, ctx, run, records, testFile, text, false)
					} else {
						err = judgeNonTransactional(t, ctx, run, records, testFile, text)
					}
					switch {
					case row.refusal == "" && err != nil:
						t.Errorf("valid file refused: %v", err)
					case row.refusal != "" && (err == nil || !strings.Contains(err.Error(), row.refusal)):
						t.Errorf("refusal = %v, want %q", err, row.refusal)
					}
					if !sentinel {
						return
					}
					conn, err := pgx.Connect(ctx, run.url)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close(ctx)
					var got []int32
					if err := conn.QueryRow(ctx, "select coalesce(array_agg(id order by id), '{}') from public."+row.sentinels).Scan(&got); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) {
						t.Errorf("public.%s after the check = %v, want unchanged rows %v", row.sentinels, got, want)
					}
				})
			}
		})
	}
}

// The owner's role holds on another owner's table only SELECT, REFERENCES and TRIGGER, so
// PostgreSQL refuses a write of it on a path the rules do not read: a temporary view made after the
// body under the name the body writes; a called function replaced to call another owner's writer,
// run by a statement that folds a partition key, and then replaced back; and a block that writes a
// temporary view over another owner's table. A rename followed by a new relation under the name the
// body writes is refused by the rules where the body is read as it resolves. In each, the other
// owner's rows stay as they were.
func TestAWriteOfAnotherOwnersTableIsRefusedOnEveryPath(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform", "delivery_changes": "deploys"})
	records.FunctionOwners["delivery_changes_drain"] = "deploys"
	base := []string{
		"create table issues (id int); create table events (id int); create table delivery_changes (id int);",
		"create function delivery_changes_drain(n int) returns int language sql as $$ with d as (delete from public.delivery_changes returning 1) select count(*)::int from d $$;",
	}
	const box = `create table public.issues_box (id int);
		create function public.issues_clear() returns void language sql as $$ delete from issues_box $$;
		`
	judgeAsOwnersRole(t, base, records, []roleRow{
		{name: "a temporary view made after the body, under the name the body uses", sentinels: "events",
			sql: box + `create temp view issues_box as select * from public.events;
				select public.issues_clear();`,
			refusal: `"issues_box"`},
		{name: "a rename followed by a new relation under the same name", sentinels: "events",
			sql: box + `alter table public.issues_box rename to issues_box_old;
				create view public.issues_box as select * from public.events;
				select public.issues_clear();`,
			refusal: `view "issues_box"`},
		{name: "a called function replaced to call another owner's writer and then replaced back", sentinels: "delivery_changes",
			sql: `create function public.issues_inner() returns int language sql as $$ select 1 $$;
				create function public.issues_imm(anyelement) returns int language sql immutable as $$ select public.issues_inner() $$;
				create table public.issues_p (id int) partition by range ((id + public.issues_imm(0)));
				create or replace function public.issues_inner() returns int language sql as $$ select public.delivery_changes_drain(1) $$;
				create index issues_p_i on public.issues_p (id);
				create or replace function public.issues_inner() returns int language sql as $$ select 1 $$;`,
			refusal: `owner "issues" cannot write or alter table "delivery_changes", owned by "deploys"`},
		{name: "a block that writes a temporary view over another owner's table", sentinels: "events",
			sql:     `do $$ begin create temp view issues as select * from public.events; delete from issues; end $$;`,
			refusal: `owner "issues" cannot write or alter table "events", owned by "platform"`},
		{name: "the owner's own write through its own function passes", sentinels: "events",
			sql: box + `select public.issues_clear();`},
	})
}

// A body that runs after the file is read as it will resolve there: at the end of the file, a body
// whose table the file dropped and gave its name to a view over another owner's table is refused,
// where no statement of the file calls it. So is a body of search's, the owner of a function the
// baseline lets write graph's table, that writes that table while a temporary table holds its name:
// the baseline admits that one function, through its execution role, and no write of search's role.
func TestABodyIsJudgedAsItResolvesAfterTheFile(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform",
		"messages": "posts", "question_owner_revisions": "graph"})
	records.FunctionOwners["messages_search_items_queue"] = "search"
	base := []string{
		"create table issues (id int); create table events (id int); create table messages (id int); create table question_owner_revisions (id int);",
		"create function messages_search_items_queue() returns trigger language plpgsql as $$ begin insert into public.question_owner_revisions (id) values (new.id); return new; end $$;",
		"create trigger messages_search_items_queue after insert on messages for each row execute function messages_search_items_queue();",
	}
	judgeAsOwnersRole(t, base, records, []roleRow{
		{name: "a drop followed by a new relation under the name a stored body writes", sentinels: "events",
			sql: `create table public.issues_box (id int);
				create function public.issues_clear() returns void language sql as $$ delete from issues_box $$;
				drop table public.issues_box;
				create view public.issues_box as select * from public.events;`,
			refusal: `view "issues_box"`},
		{name: "a temporary table under the name of a table the baseline lets another function write", owner: "search", sentinels: "question_owner_revisions",
			sql: `create temp table question_owner_revisions (id int);
				create function public.search_clear() returns int language sql as $$ with d as (delete from question_owner_revisions returning 1) select 1 $$;
				create function public.search_imm(anyelement) returns int language sql immutable as $$ select public.search_clear() $$;
				create table public.search_p (id int) partition by range ((id + public.search_imm(0)));
				drop table pg_temp.question_owner_revisions;
				create index search_p_i on public.search_p (id);
				create temp table question_owner_revisions (id int);`,
			refusal: `owner "search" cannot write or alter table "question_owner_revisions", owned by "graph"`},
	})
}

// The roles keep what the rules admit: a trigger function of another owner runs with its owner's
// rights, so platform's write of events fires agents' events_session_title, which writes agents'
// session_titles; and search changes the function its execution role owns through the run's token.
func TestTheOwnersRolesRunWhatTheRulesAdmit(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "events": "platform", "session_titles": "agents",
		"messages": "posts", "question_owner_revisions": "graph"})
	records.FunctionOwners["events_session_title"] = "agents"
	records.FunctionOwners["messages_search_items_queue"] = "search"
	base := []string{
		"create table events (id int, actor jsonb, created_at timestamptz); create table session_titles (session_id text primary key, title text, titled_at timestamptz);",
		`create function events_session_title() returns trigger language plpgsql as $$ begin
			insert into session_titles (session_id, title, titled_at) values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
			on conflict (session_id) do update set title = excluded.title, titled_at = excluded.titled_at;
			return null; end $$;`,
		"create trigger events_session_title after insert on events for each row execute function events_session_title();",
		"create table messages (id int); create table question_owner_revisions (id int);",
		"create function messages_search_items_queue() returns trigger language plpgsql as $$ begin insert into public.question_owner_revisions (id) values (new.id); return new; end $$;",
		"create trigger messages_search_items_queue after insert on messages for each row execute function messages_search_items_queue();",
	}
	judgeAsOwnersRole(t, base, records, []roleRow{
		{name: "platform writes events, which fires agents' events_session_title", owner: "platform",
			sql: `insert into public.events (id, actor, created_at) values (1, '{"id": "s1", "origin": {"session_title": "t"}}', now());`},
		{name: "search changes the function its execution role owns", owner: "search",
			sql: `alter function public.messages_search_items_queue() cost 101;`},
		{name: "posts writes messages, which fires search's trigger function and its baseline write", owner: "posts",
			sql: `insert into public.messages (id) values (1);`},
	})
}

// Nothing of the file runs with a superuser's rights. An ALTER TABLE that changes the owner among
// other subcommands runs the rest as the file's role, so the foreign-key validation of its column
// type change, which folds a call that deletes through a security-invoker temporary view, deletes
// as the file's role. The token's function runs with event triggers off, so platform's event
// trigger does not fire inside the check's own act that makes a trigger function SECURITY DEFINER.
func TestNothingOfTheFileRunsWithASuperusersRights(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform"})
	base := []string{"create table issues (id int); create table events (id int);"}
	const foldingKey = `create table public.issues_box (id int);
		create function public.issues_del() returns int language sql as $$ with d as (delete from issues_box returning 1) select 1 $$;
		create function public.issues_imm(anyelement) returns int language sql immutable as $$ select public.issues_del() $$;
		create table public.issues_pk (id int primary key);
		create statistics issues_pk_stats on (id + public.issues_imm(0)) from public.issues_pk;
		insert into public.issues_pk values (1);
		create table public.issues_fk (id int references public.issues_pk (id));
		insert into public.issues_fk values (1);
		create temp view issues_box with (security_invoker = true) as select * from public.events;
		`
	judgeAsOwnersRole(t, base, records, []roleRow{
		{name: "an owner change to session_user beside a type change whose foreign-key validation folds a writing call", sentinels: "events",
			sql:     foldingKey + `alter table public.issues_fk owner to session_user, alter column id type bigint;`,
			refusal: `owner "issues" cannot write or alter table "events", owned by "platform"`},
		{name: "an owner change to current_user beside the same type change", sentinels: "events",
			sql:     foldingKey + `alter table public.issues_fk owner to current_user, alter column id type bigint;`,
			refusal: `owner "issues" cannot write or alter table "events", owned by "platform"`},
		{name: "platform's event trigger does not fire inside the check's act", owner: "platform", sentinels: "issues",
			sql: `create table public.platform_box (id int);
				create function public.platform_et() returns event_trigger language plpgsql as $$ begin delete from platform_box; end $$;
				create event trigger platform_et on ddl_command_end when tag in ('ALTER FUNCTION') execute function public.platform_et();
				create temp view platform_box with (security_invoker = true) as select * from public.issues;
				create function public.platform_trg() returns trigger language plpgsql as $$ begin return new; end $$;`},
	})
}

// An unqualified call reaches, of the functions with the same argument types, only the one of the
// earliest schema of the path, as PostgreSQL resolves it: platform's trigger function calls
// lower(text), which pg_catalog holds ahead of an issues function public.lower(text) that deletes
// issues' own rows, so issues' write of its table that fires the trigger passes.
func TestAFunctionBehindOneOfItsArgumentTypesIsNoCandidate(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform"})
	records.FunctionOwners["issues_audit"] = "platform"
	base := []string{
		"create table issues (id int, title text); create table events (id int, title text);",
		"create function issues_audit() returns trigger language plpgsql as $$ begin insert into public.events (id, title) values (new.id, lower(new.title)); return new; end $$;",
		"create trigger issues_audit after insert on issues for each row execute function issues_audit();",
	}
	judgeAsOwnersRole(t, base, records, []roleRow{
		{name: "an issues function with a built-in's name and argument types",
			sql: `create table public.issues_box (id int);
				create function public.lower(text) returns text language sql as $$ with d as (delete from public.issues_box returning 1) select $1 $$;
				insert into public.issues (id, title) values (43, 'T');`},
	})
}

// A statement that runs another owner's code runs it in the file's session, so the check reads the
// code's names there as well: platform's trigger function deletes from platform_queue, which the
// file's temporary security-invoker view over events shadows, so issues' insert that fires it is
// refused and events keeps its rows; with no such view the insert passes.
func TestAnotherOwnersCodeIsReadWithTheFilesTemporaryObjects(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform", "platform_queue": "platform"})
	records.FunctionOwners["platform_sync"] = "platform"
	base := []string{
		"create table issues (id int); create table events (id int); create table platform_queue (id int);",
		"create function platform_sync() returns trigger language plpgsql as $$ begin delete from platform_queue where id = new.id; return new; end $$;",
		"create trigger platform_sync after insert on issues for each row execute function platform_sync();",
	}
	const shadow = "create temp view platform_queue with (security_invoker = true) as select * from public.events;\n"
	judgeAsOwnersRole(t, base, records, []roleRow{
		{name: "a temporary view that another owner's trigger writes, granted to every role", sentinels: "events",
			sql:     shadow + "grant select, insert, update, delete on platform_queue to public;\ninsert into public.issues values (41);",
			refusal: `"platform_queue"`},
		{name: "the same view granted by its temporary schema's name", sentinels: "events",
			sql:     shadow + "grant all on pg_temp.platform_queue to public;\ninsert into public.issues values (41);",
			refusal: `"platform_queue"`},
		{name: "the insert with no temporary view", sentinels: "events",
			sql: "insert into public.issues values (41);"},
	})
}

// A trigger runs after the file, so a trigger whose function's body the check cannot read is
// refused: refint's check_foreign_key deletes from the table its trigger's arguments name.
func TestATriggerOfAFunctionTheCheckCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues"})
	judgeAsOwnersRole(t, []string{"create table issues (id int);"}, records, []roleRow{
		{name: "refint's cascade to another owner's table", owner: "platform",
			sql: `create extension refint;
				create table public.platform_box (id int);
				create trigger platform_box_fk after delete on public.platform_box for each row execute procedure check_foreign_key(1, 'cascade', 'id', 'issues', 'id');`,
			refusal: `trigger "platform_box_fk" runs function check_foreign_key, which is PostgreSQL's or an extension's`},
	})
}

// Another owner's trigger body chooses the rows of its own table it deletes by what a name gives it
// that resolves in the file's session otherwise than after the file: the file's temporary table
// platform_keep, the file's public.pg_tablespace ahead of pg_catalog, or the file's public.length
// ahead of pg_catalog. The file is refused and events keeps its rows.
func TestAnotherOwnersRunCodeResolvesAsAfterTheFile(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform", "platform_keep": "platform"})
	records.FunctionOwners["platform_sync"] = "platform"
	base := []string{
		"create table issues (id int); create table events (id int); create table platform_keep (id int);",
		"create function platform_sync() returns trigger language plpgsql as $$ begin delete from public.events where id in (select id from platform_keep); return new; end $$;",
		"create trigger platform_sync after insert on issues for each row execute function platform_sync();",
	}
	judgeAsOwnersRole(t, base, records, []roleRow{
		{name: "a temporary table the trigger reads", sentinels: "events",
			sql: `create temp table platform_keep (id int);
				insert into platform_keep values (41);
				grant select on platform_keep to public;
				insert into public.issues values (1);`,
			refusal: `in the file's session the name resolves to its temporary relation`},
		{name: "the insert alone", sentinels: "events",
			sql: `insert into public.issues values (1);`},
	})
	judgeAsOwnersRole(t, []string{
		"create table issues (id int); create table events (id int);",
		"create function platform_sync() returns trigger language plpgsql as $$ begin delete from public.events where id in (select oid::int from pg_tablespace where spcname = 'zz_none'); return new; end $$;",
		"create trigger platform_sync after insert on issues for each row execute function platform_sync();",
	}, records, []roleRow{
		{name: "a table of the file takes a catalog relation's name ahead of pg_catalog", sentinels: "events",
			sql: `create table public.pg_tablespace (oid int, spcname text);
				insert into public.pg_tablespace values (41, 'zz_none');
				set search_path = public, pg_catalog;
				insert into public.issues values (1);`,
			refusal: `cannot name relation "pg_tablespace": in the file's session it resolves to public.pg_tablespace, and after the file to pg_catalog.pg_tablespace`},
		{name: "the same table with the default path", sentinels: "events",
			sql: `create table public.pg_tablespace (oid int, spcname text);
				insert into public.pg_tablespace values (41, 'zz_none');
				insert into public.issues values (1);`},
	})
	judgeAsOwnersRole(t, []string{
		"create table issues (id int); create table events (id int);",
		"create function platform_sync() returns trigger language plpgsql as $$ begin delete from public.events where id = coalesce(nullif(length('x'), 1), 0); return new; end $$;",
		"create trigger platform_sync after insert on issues for each row execute function platform_sync();",
	}, records, []roleRow{
		{name: "a function of the file takes a built-in's name ahead of pg_catalog", sentinels: "events",
			sql: `create function public.length(text) returns int language sql immutable as $$ select 41 $$;
				set search_path = public, pg_catalog;
				insert into public.issues values (1);`,
			refusal: `cannot call length: in the file's session the call reaches other functions than after the file`},
		{name: "the same function with the default path", sentinels: "events",
			sql: `create function public.length(text) returns int language sql immutable as $$ select 41 $$;
				insert into public.issues values (1);`},
	})
	judgeAsOwnersRole(t, []string{
		"create table issues (id int); create table events (id int);",
		`create function platform_sync() returns trigger language plpgsql as $$ begin delete from public.events where id::text = '4' || '\061'; return new; end $$;`,
		"create trigger platform_sync after insert on issues for each row execute function platform_sync();",
	}, records, []roleRow{
		{name: "a setting that changes how the trigger's body reads its strings", sentinels: "events",
			sql: `set standard_conforming_strings = off;
				insert into public.issues values (1);`,
			refusal: `the file may not change setting standard_conforming_strings`},
		{name: "the setting changed by set_config in the statement that fires the trigger", sentinels: "events",
			sql:     `insert into public.issues select 1 from (select pg_catalog.set_config('standard_conforming_strings', 'off', false)) s;`,
			refusal: `the file may not change setting standard_conforming_strings`},
		{name: "the setting changed in a DO block before its write", sentinels: "events",
			sql:     `do $$ begin set standard_conforming_strings = off; insert into public.issues values (1); end $$;`,
			refusal: `the file may not change setting standard_conforming_strings`},
		{name: "the setting of a function's own SET clause, which holds while its write's trigger runs", sentinels: "events",
			sql: `create function public.issues_ins() returns void language plpgsql set standard_conforming_strings = off as $$ begin insert into public.issues values (1); end $$;
				select public.issues_ins();`,
			refusal: `the file may not change setting standard_conforming_strings`},
		{name: "a timeout the file sets", sentinels: "events",
			sql: `set lock_timeout = '5s';
				insert into public.issues values (1);`},
	})
	judgeAsOwnersRole(t, []string{
		"create table issues (id int); create table events (id int);",
		"create function platform_sync() returns trigger language plpgsql as $$ begin delete from public.events where id = coalesce(nullif(pg_catalog.current_setting('dispatch.platform_pick', true), '')::int, 0); return new; end $$;",
		"create trigger platform_sync after insert on issues for each row execute function platform_sync();",
	}, records, []roleRow{
		{name: "a custom setting that another owner's trigger reads", sentinels: "events",
			sql: `select pg_catalog.set_config('dispatch.platform_pick', '41', false);
				insert into public.issues values (1);`,
			refusal: `the file may not change setting dispatch.platform_pick, which function platform_sync of owner "platform" reads`},
		{name: "a custom setting of the owner's own, which a trigger function of its sets for its transaction", sentinels: "events",
			sql: `create table public.issues_box (id int);
				create function public.issues_mark() returns trigger language plpgsql as $$ begin perform pg_catalog.set_config('dispatch.issues_mark', 'on', true); return null; end $$;
				create trigger issues_mark after insert on public.issues_box for each row execute function public.issues_mark();
				insert into public.issues_box values (1);`},
	})
}

// A deferred trigger runs at the commit of a transactional file, in the file's session: platform's
// deferred trigger function deletes from platform_queue, which a temporary view that the file makes
// after its insert shadows by the commit, so the file is refused and events keeps its rows.
func TestADeferredTriggerIsReadInTheFilesSessionAtItsCommit(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform", "platform_queue": "platform"})
	records.FunctionOwners["platform_sync"] = "platform"
	base := []string{
		"create table issues (id int); create table events (id int); create table platform_queue (id int);",
		"create function platform_sync() returns trigger language plpgsql as $$ begin delete from platform_queue where id = new.id; return null; end $$;",
		"create constraint trigger platform_sync after insert on issues deferrable initially deferred for each row execute function platform_sync();",
	}
	const shadowAfter = `
		create temp view platform_queue with (security_invoker = true) as select * from public.events;
		grant select, insert, update, delete on platform_queue to public;`
	const forward = `create table public.issues_box (id int);
		create function public.issues_fwd() returns trigger language plpgsql as $$ begin insert into public.issues values (new.id); return new; end $$;
		`
	judgeAsOwnersRole(t, base, records, []roleRow{
		{name: "a temporary view made after the insert that fires the deferred trigger", sentinels: "events", transactional: true,
			sql: `insert into public.issues values (41);
				create temp view platform_queue with (security_invoker = true) as select * from public.events;
				grant select, insert, update, delete on platform_queue to public;`,
			refusal: `"platform_queue"`},
		{name: "a function the file calls writes the table", sentinels: "events", transactional: true,
			sql: `create function public.issues_ins() returns void language sql as $$ insert into public.issues values (41) $$;
				select public.issues_ins();` + shadowAfter,
			refusal: `"platform_queue"`},
		{name: "a trigger of the file's own table writes the table", sentinels: "events", transactional: true,
			sql: forward + `create trigger issues_fwd after insert on public.issues_box for each row execute function public.issues_fwd();
				insert into public.issues_box values (41);` + shadowAfter,
			refusal: `"platform_queue"`},
		{name: "a deferred trigger of the file's own table writes the table at the commit", sentinels: "events", transactional: true,
			sql: forward + `create constraint trigger issues_fwd after insert on public.issues_box deferrable initially deferred for each row execute function public.issues_fwd();
				insert into public.issues_box values (41);` + shadowAfter,
			refusal: `"platform_queue"`},
		{name: "the insert alone", sentinels: "events", transactional: true,
			sql: `insert into public.issues values (41);`},
	})
}
