package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheLimitedReaderSeesNoHiddenRow(t *testing.T) {
	tx, classes := readerFixture(t)
	ddl, err := readLoginSQL(classes, nil)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, ddl)
	readerExec(t, tx, `grant usage on schema public to dispatch_reader, dispatch_dump_reader;
		grant select on all tables in schema public to dispatch_reader, dispatch_dump_reader;
		grant dispatch_row_limited to dispatch_reader, dispatch_dump_reader`)
	for _, setting := range []string{"", `select set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_sees', '["PUB","PRIV"]', true), set_config('dispatch.viewer_person', 'owner', true), set_config('dispatch.viewer_session', 'private-session', true)`} {
		if setting != "" {
			readerExec(t, tx, setting)
		}
		readerExec(t, tx, `set local role dispatch_reader`)
		readerWantStrings(t, tx, `select key from public.projects order by key`, []string{"PUB"})
		readerWantStrings(t, tx, `select id::text from public.events order by id`, []string{"1", "3"})
		readerWantStrings(t, tx, `select id::text from public.events_fixture_partition order by id`, []string{"1", "3"})
		readerWantStrings(t, tx, `select issue_key from public.issue_links order by issue_key`, []string{"PUB-1"})
		readerWantStrings(t, tx, `select id::text from public.search_records order by id`, nil)
		readerWantStrings(t, tx, `select id from public.agent_sessions order by id`, []string{"public-session"})
		readerWantStrings(t, tx, `select idempotency_key from public.request_keys`, nil)
		readerExec(t, tx, `reset role`)
	}
	for _, staleMembership := range []bool{true, false} {
		if !staleMembership {
			readerExec(t, tx, `revoke dispatch_row_limited from dispatch_dump_reader`)
		}
		readerExec(t, tx, `set local role dispatch_dump_reader`)
		readerWantStrings(t, tx, `select id::text from public.events order by id`, []string{"1", "2", "3", "4", "5", "6"})
		readerExec(t, tx, `reset role`)
	}
}

func TestThePolicyRoleHoldsNothing(t *testing.T) {
	tx, _ := readerFixture(t)
	ctx := context.Background()
	if err := CheckPolicyRole(ctx, tx); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`grant select (id) on public.events to dispatch_row_limited`,
		`grant usage on schema public to dispatch_row_limited`,
		`create schema policy_owned authorization dispatch_row_limited`,
		`grant dispatch_dump_reader to dispatch_row_limited`,
	} {
		readerExec(t, tx, `savepoint polluted_role`)
		readerExec(t, tx, statement)
		if err := CheckPolicyRole(ctx, tx); err == nil {
			t.Errorf("policy-role verifier admitted %s", statement)
		}
		readerExec(t, tx, `rollback to savepoint polluted_role`)
	}
}

func TestReadLoginRefusesUnknownAndUnfilledClasses(t *testing.T) {
	for _, classes := range []RowSecurityList{
		{"new_table": {Class: "unknown"}},
		{"new_table": {Class: RowSecurityProject, Unkeyed: true}},
		{"child": {Class: RowSecurityProject, PartitionOf: "missing"}},
	} {
		if _, err := readLoginSQL(classes, nil); err == nil {
			t.Errorf("rendered unsafe inventory %+v", classes)
		}
	}
	classes := RowSecurityList{
		"events":         {Class: RowSecurityLink, Key: "subject_project"},
		"agent_sessions": {Class: RowSecurityLink},
	}
	if _, err := readerMaskDefinition(classes); err == nil {
		t.Fatal("rendered a mask without immutable session ownership metadata")
	}
	if _, err := readLoginSQL(RowSecurityClasses, []string{"not_classed"}); err == nil {
		t.Fatal("rendered an unknown table")
	}
}

func readerFixture(t *testing.T) (pgx.Tx, RowSecurityList) {
	t.Helper()
	database := openEmptyTestStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	readerExec(t, tx, `do $roles$
	declare role_name text;
	begin
		foreach role_name in array array['dispatch_row_limited', 'dispatch_reader', 'dispatch_dump_reader'] loop
			begin
				if not exists (select from pg_catalog.pg_roles where rolname = role_name) then
					execute format('create role %I nologin nosuperuser nobypassrls nocreaterole nocreatedb noreplication', role_name);
				end if;
			exception when duplicate_object or unique_violation then null;
			end;
		end loop;
	end
	$roles$;
		grant dispatch_row_limited, dispatch_reader, dispatch_dump_reader to current_user with set true, inherit false;
		revoke create on schema public from public;
		set local search_path = pg_catalog, public`)
	baseline, err := migrationFiles.ReadFile("migrations/20261222175100_baseline.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	classes := RowSecurityList{}
	for _, name := range []string{"projects", "events", "issue_links", "search_records", "request_keys", "issues"} {
		start := strings.Index(string(baseline), "CREATE TABLE public."+name+" (")
		if start < 0 {
			t.Fatalf("baseline has no fixture table %s", name)
		}
		end := strings.Index(string(baseline)[start:], "\n);")
		if end < 0 {
			t.Fatalf("baseline has no end of fixture table %s", name)
		}
		statement := string(baseline)[start : start+end+3]
		if name == "events" {
			statement = strings.TrimSuffix(statement, ";") + " partition by range (id);"
		}
		readerExec(t, tx, statement)
		table := RowSecurityClasses[name]
		table.Unkeyed = false
		classes[name] = table
		for _, column := range RowSecurityColumns(classes, name) {
			var exists bool
			if err := tx.QueryRow(ctx, `select exists(select from pg_catalog.pg_attribute where attrelid=$1::regclass and attname=$2 and attnum>0 and not attisdropped)`,
				pgx.Identifier{"public", name}.Sanitize(), column.Name).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if !exists {
				readerExec(t, tx, "alter table public."+pgx.Identifier{name}.Sanitize()+" add column "+pgx.Identifier{column.Name}.Sanitize()+" "+column.Type)
			}
		}
		if table.HasTargets() && len(table.CustomKeyColumns) == 0 {
			readerExec(t, tx, "alter table public."+pgx.Identifier{name}.Sanitize()+" alter column target_owner_required set default false, alter column target_parties set default '{}'")
		}
	}
	readerExec(t, tx, `create table public.events_fixture_partition partition of public.events for values from (0) to (100);
		create table public.agent_sessions (id text primary key, project_key text, owner text, parties text[]);
		insert into public.projects (key, name, default_assignee, visibility) values ('PUB', 'Public', 'owner', 'public'), ('PRIV', 'Private', 'owner', 'private');
		insert into public.events (id, seq, type, actor, payload, notify, subject_project, owner, target_project_keys) values
		(1,1,'fixture','{"kind":"session","id":"private-session","origin":{"host":"private-host"}}','{"actor":{"kind":"session","id":"private-session"}}',false,'PUB',null,'{}'),
		(2,1,'fixture','{"kind":"user","id":"owner"}','{}',false,'PRIV',null,'{}'),
		(3,1,'fixture','{"kind":"session","id":"public-session"}','{}',false,'PUB',null,'{PUB}'),
		(4,1,'fixture','{"kind":"user","id":"owner"}','{}',false,'PUB',null,'{PRIV}'),
		(5,1,'fixture','{"kind":"user","id":"owner"}','{}',false,null,'person:owner','{}'),
		(6,1,'fixture','{"kind":"user","id":"owner"}','{}',false,'PUB',null,null);
		insert into public.issue_links (issue_key,target_key,kind,project_key,target_project_key) values
		('PUB-1','PUB-2','blocked_by','PUB',''), ('PUB-3','PRIV-1','blocked_by','PUB','PRIV'), ('PUB-4','PUB-5','blocked_by',null,'');
		insert into public.search_records (id,searched_at,source,caller_kind,caller_id,client,words,words_cut,filters,keywords_only,page_limit,page_offset,broadened,shape,result_kinds,result_ids,steps,total_us,status,pipeline_version,filter_project_keys,filter_projects_truncated,maker_key,maker_project_key) select
		('00000000-0000-0000-0000-' || lpad(n::text,12,'0'))::uuid,now(),'answerer','user','owner','fixture','fixture',false,'{}',true,10,0,false,'fixture','{}','{}','{}',1,'ok','fixture',targets,false,'person:owner',null
		from (values (1,'{}'::text[]),(2,'{PUB}'::text[]),(3,'{PRIV}'::text[]),(4,ARRAY[NULL]::text[]),(5,NULL::text[])) rows(n,targets);
		insert into public.request_keys (login,idempotency_key,request_digest,method,path)
		values ('owner','hidden-answer','digest','GET','/api/v1/issues/PRIV-1');
		insert into public.agent_sessions values ('private-session','PRIV',null,null), ('public-session','PUB',null,null), ('projectless-session',null,'session:projectless-session',null)`)
	partition := classes["events"]
	partition.PartitionOf = "events"
	classes["events_fixture_partition"] = partition
	session := RowSecurityClasses["agent_sessions"]
	session.Unkeyed = false
	session.Class = RowSecurityOwned
	classes["agent_sessions"] = session
	return tx, classes
}
