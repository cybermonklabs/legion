package store

import (
	"context"
	"regexp"
	"slices"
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
	for name := range classes {
		if !classes.policied(name) {
			t.Fatalf("the fixture table %s has no policies in a migrated database", name)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		readerExec(t, tx, "alter table "+relation+" enable row level security; create policy dispatch_other_roles on "+relation+" using (true)")
	}
	return tx, classes
}

// TestTheReadLoginsRuleChangesNoTableForRequests: row security without a policy for requests hides every row of a table
// from them, without an error. So the rule narrows the policies that stand, and takes the login's right to the rest.
func TestTheReadLoginsRuleChangesNoTableForRequests(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	readerExec(t, tx, `do $role$ begin
		if to_regrole('dispatch_reader') is null then create role dispatch_reader nologin nobypassrls; end if;
	exception when duplicate_object or unique_violation then null; end $role$;
	grant select on all tables in schema public to dispatch_reader`)
	var ruled []string
	for name, table := range RowSecurityClasses {
		if !table.View && !table.Unkeyed {
			ruled = append(ruled, name)
		}
	}
	slices.Sort(ruled)
	const forRequests = `select c.relname || ' ' || c.relrowsecurity || ' ' || has_table_privilege('dispatch_app', c.oid, 'select') || ' ' ||
		(select count(*) from pg_policy p where p.polrelid = c.oid and p.polname <> 'dispatch_read_public')
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') order by 1`
	before := readerStrings(t, tx, forRequests)
	rule, err := ReadLoginSQL(ruled)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, rule)
	if after := readerStrings(t, tx, forRequests); !slices.Equal(after, before) {
		for index := range after {
			if index < len(before) && after[index] != before[index] {
				t.Errorf("the rule changes a table for requests: %q becomes %q", before[index], after[index])
			}
		}
	}
	mask, err := readerMaskDefinition(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, mask)
	// The login's user can set dispatch.viewer_open, so a rule that asks for it would open every row to them.
	const askForViewer = `select polrelid::regclass::text from pg_policy where polname = 'dispatch_read_public'
			and pg_get_expr(polqual, polrelid) ~ 'dispatch_(viewer|privacy)_'
		union all select 'events_reader' where pg_get_viewdef('public.events_reader'::regclass) ~ 'dispatch_(viewer|privacy)_'`
	readerWantStrings(t, tx, askForViewer, nil)
	readerExec(t, tx, `alter policy dispatch_read_public on public.comments using ((select public.dispatch_viewer_open()))`)
	readerWantStrings(t, tx, askForViewer, []string{"comments"})
	var open []string
	for _, name := range readerStrings(t, tx, `select c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
		and has_table_privilege('dispatch_reader', c.oid, 'select')
		and not exists (select from pg_policy p where p.polrelid = c.oid and p.polname = 'dispatch_read_public' and not p.polpermissive)`) {
		if slices.Contains(ruled, name) && RowSecurityClasses[name].Class != RowSecurityNone {
			open = append(open, name)
		}
	}
	if len(open) > 0 {
		t.Errorf("the login reads %q without a rule", open)
	}
}

// The deployment's grants Job finds the policies that hold the limited role by the role's name in their own text, so
// a table whose policy asks for the role inside a function would pass that search as one that shows every row.
func TestNoPolicyAsksForTheLimitedRoleThroughAFunction(t *testing.T) {
	t.Parallel()
	const throughAFunction = `with recursive functions as materialized (
			select oid, proname, coalesce(pg_catalog.pg_get_function_sqlbody(oid), prosrc) as body
			from pg_catalog.pg_proc where pronamespace = 'public'::regnamespace
		), asking as (
			select oid, proname from functions where body ~ 'dispatch_row_limited'
			union
			select caller.oid, caller.proname from asking join functions caller on caller.body ~ ('\m' || asking.proname || '\M')
		)
		select policy.polrelid::regclass::text || ' ' || policy.polname || ' ' || asking.proname
		from pg_catalog.pg_policy policy
		join pg_catalog.pg_depend named on named.classid = 'pg_catalog.pg_policy'::regclass and named.objid = policy.oid
			and named.refclassid = 'pg_catalog.pg_proc'::regclass
		join asking on asking.oid = named.refobjid
		order by 1`
	tx, err := openTestStore(t).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	readerWantStrings(t, tx, throughAFunction, nil)
	readerExec(t, tx, `create function public.limited_inner() returns boolean language sql stable
			as $$ select pg_catalog.pg_has_role(current_user, 'dispatch_row_limited', 'USAGE') $$;
		create function public.limited_outer() returns boolean language sql stable as $$ select public.limited_inner() $$;
		create policy limited_control on public.projects as restrictive for select using ((select not public.limited_outer()))`)
	readerWantStrings(t, tx, throughAFunction, []string{"projects limited_control limited_outer"})
}

func TestTheReadLoginAsksForEveryNodeThatARowNames(t *testing.T) {
	t.Parallel()
	named := regexp.MustCompile(`^p\.kind = case t\.(\w+) when 'lens_block' then 'block' else t\.\w+ end and p\.id = t\.(\w+)`)
	tables := 0
	for name, table := range RowSecurityClasses {
		if commandBarTable(name) {
			continue
		}
		for _, edge := range table.edges() {
			if edge.Table != "graph_nodes" {
				continue
			}
			columns := named.FindStringSubmatch(edge.On)
			if columns == nil {
				continue
			}
			tables++
			if !slices.Contains(readerNamedNodes[name], [2]string{columns[1], columns[2]}) {
				t.Errorf("%s names a node by %s and %s, and the read login's rule does not ask for that node", name, columns[1], columns[2])
			}
		}
	}
	if tables == 0 {
		t.Fatal("no class names a node by kind and id: the expression no longer fits the classes")
	}
}
