package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestNoOwnerRunFunctionIsOpenToTheReadLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	rows, err := system.Pool.Query(ctx, `select p.proname::text, has_function_privilege('public'::name, p.oid, 'EXECUTE'), coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false) from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace and p.prosecdef and not exists (select from pg_catalog.pg_depend d where d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var public, pinned bool
		if err := rows.Scan(&name, &public, &pinned); err != nil {
			t.Fatal(err)
		}
		if public || !pinned {
			t.Errorf("owner function %s public=%t pinned=%t", name, public, pinned)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, function := range []struct {
		signature string
		request   bool
	}{
		{"public.priority_members_recompute(text[],text,boolean)", true},
		{"public.issue_resolved_recompute(text[],boolean)", true},
		{"public.dispatch_issue_inheritance(text[],timestamptz)", false},
		{"public.dispatch_issue_inherited_values(text[],timestamptz)", true},
		{"public.dispatch_issue_search_keys(tsquery,text,bigint)", true},
		{"public.dispatch_privacy_active()", true},
		{"public.dispatch_viewer_projects()", true},
		{"public.dispatch_event_actor(bigint)", true},
		{"public.dispatch_conversation_first(text,uuid)", true},
		{"public.dispatch_session_of_another(text,text)", true},
		{"public.dispatch_session_hidden(text,jsonb)", true},
		{"public.embedding_windows_enqueue(text,text,jsonb)", true},
		{"public.embedding_windows_dequeue(text,text,text[])", true},
		{"public.search_upkeep_touch_slots(integer[])", true},
		{"public.search_upkeep_slot(text,text)", true},
		{"public.search_upkeep_issue_classes(text[])", true},
		{"public.search_upkeep_kept_triggers_stand()", true},
		{"public.document_version_words_may_wait()", true},
		{"public.events_session_title()", false},
	} {
		var public, reader, request bool
		if err := system.Pool.QueryRow(ctx, `select has_function_privilege('public'::name, $1::regprocedure, 'EXECUTE'), has_function_privilege($2::name, $1::regprocedure, 'EXECUTE'), has_function_privilege($3::name, $1::regprocedure, 'EXECUTE')`, function.signature, LimitedReaderRole, RequestRole).Scan(&public, &reader, &request); err != nil {
			t.Fatal(err)
		}
		if public || reader || request != function.request {
			t.Fatalf("%s execute public=%t reader=%t request=%t, want request=%t", function.signature, public, reader, request, function.request)
		}
	}
	for _, statement := range []string{
		`select public.priority_members_recompute(array['NONE-1'], null, false)`,
		`select public.issue_resolved_recompute(array['NONE-1'], false)`,
		`select * from public.dispatch_issue_inheritance(array['NONE-1'])`,
		`select * from public.dispatch_issue_inherited_values(array['NONE-1'])`,
		`select * from public.dispatch_issue_search_keys('none'::tsquery)`,
		`select public.dispatch_viewer_projects()`,
	} {
		tx, err := system.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		login := "rls_reader_" + randomDatabaseSuffix(t)
		for _, step := range []string{
			`create role ` + login + ` nologin nosuperuser nobypassrls`,
			`grant ` + LimitedReaderRole + ` to ` + login,
			`grant usage on schema public to ` + login,
			`grant ` + login + ` to current_user with set true, inherit false`,
			`set local role ` + login,
		} {
			if _, err := tx.Exec(ctx, step); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatal(err)
			}
		}
		_, denied := tx.Exec(ctx, statement)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if !refusedByPolicy(denied) {
			t.Fatalf("read login ran %s: %v", statement, denied)
		}
	}
}

func TestEveryViewReadsAsItsCaller(t *testing.T) {
	t.Parallel()
	system := openTestStore(t)
	rows, err := system.Pool.Query(context.Background(), `select c.oid::regclass::text, coalesce(c.reloptions && array['security_invoker=on', 'security_invoker=true'], false) from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace where n.nspname <> 'information_schema' and n.nspname !~ '^pg_' and c.relkind = 'v' and not exists (select from pg_catalog.pg_depend d where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var name string
		var invoker bool
		if err := rows.Scan(&name, &invoker); err != nil {
			t.Fatal(err)
		}
		count++
		if !invoker {
			t.Errorf("view %s bypasses its caller's policies", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("no view was checked")
	}
}

func TestTheReadRoleReadsEveryIssueAndEveryViewBesideThePolicy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	tx := readerTx(t, system)
	role := readerProbeRole(t, tx)
	rows, err := tx.Query(ctx, `
		select c.relname::text, string_agg(quote_ident(a.attname), ', ' order by a.attnum) filter (where has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT'))
		from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'v'
		  and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
		group by c.relname order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	type view struct {
		Name    string
		Columns *string
	}
	views, err := pgx.CollectRows(rows, pgx.RowToStructByPos[view])
	if err != nil {
		t.Fatal(err)
	}
	if len(views) == 0 {
		t.Fatal("no view was read")
	}
	unread := []string{"workflow_launch_task_texts", "workflow_run_report_acceptances", "workflow_run_report_refusals"}
	var left []string
	for _, read := range views {
		if read.Columns == nil {
			if slices.Contains(unread, read.Name) {
				left = append(left, read.Name)
				continue
			}
			t.Errorf("the read role reads no column of the view %s", read.Name)
			continue
		}
		if err := readAs(t, tx, role, "select "+*read.Columns+" from public."+pgx.Identifier{read.Name}.Sanitize()); err != nil {
			t.Errorf("read the view %s as a member of the read role: %v", read.Name, err)
		}
	}
	if !slices.Equal(left, unread) {
		t.Errorf("the read role reads no column of the views %v, want %v alone, each over a column that this role may not read", left, unread)
	}
	readerSQL(t, tx, "set local role "+role)
	policyIssueKeys(t, ctx, tx, []string{"PRIV-1", "PUB-1"})
}

func TestTheRolesHoldWhatTheMigrationGives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	if _, err := system.Pool.Exec(ctx, `create table later_probe (id bigserial primary key)`); err != nil {
		t.Fatal(err)
	}
	mismatches := func() []string {
		t.Helper()
		var mismatched []string
		if err := system.Pool.QueryRow(ctx, `
			select coalesce(array_agg(name order by name), '{}') from (
				select c.relname::text || '/' || p.privilege as name
				from pg_catalog.pg_class c
				cross join unnest(array['SELECT', 'INSERT', 'UPDATE', 'DELETE']) p(privilege)
				where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v')
					and not exists (select from pg_catalog.pg_depend d
						where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
					and has_table_privilege($1, c.oid, p.privilege) = `+closedToRequests+`
				union all
				select c.relname::text || '/USAGE'
				from pg_catalog.pg_class c
				where c.relnamespace = 'public'::regnamespace and c.relkind = 'S'
					and not exists (select from pg_catalog.pg_depend d
						where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
					and case when c.relkind = 'S' then not has_sequence_privilege($1, c.oid, 'USAGE') else false end
			) grants`, RequestRole).Scan(&mismatched); err != nil {
			t.Fatal(err)
		}
		return mismatched
	}
	if got := mismatches(); len(got) > 0 {
		t.Errorf("%s privileges differ from the producers' contract: %q", RequestRole, got)
	}
	if _, err := system.Pool.Exec(ctx, `revoke insert on later_probe from dispatch_app;
		grant select on document_scope_questions to dispatch_app;
		grant select on key_fill_control to dispatch_app;
		grant insert on question_document_removals to dispatch_app;
		grant select on session_history_complete to dispatch_app;
		grant select on session_tuple_marks to dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if got, want := mismatches(), []string{"document_scope_questions/SELECT", "key_fill_control/SELECT", "later_probe/INSERT", "question_document_removals/INSERT", "session_history_complete/SELECT", "session_tuple_marks/SELECT"}; !slices.Equal(got, want) {
		t.Errorf("missing and excessive privilege controls = %q, want %q", got, want)
	}
	var creates bool
	if err := system.Pool.QueryRow(ctx, `select has_schema_privilege($1, 'public', 'CREATE') or has_schema_privilege($2, 'public', 'CREATE')`,
		RequestRole, LimitedReaderRole).Scan(&creates); err != nil {
		t.Fatal(err)
	}
	if creates {
		t.Error("a request role may create an object in schema public, where an owner-run function would find it")
	}
	var held int
	if err := system.Pool.QueryRow(ctx, `
		select count(*) from pg_catalog.pg_shdepend d join pg_catalog.pg_roles r on r.oid = d.refobjid
		where r.rolname = $1 and d.refclassid = 'pg_catalog.pg_authid'::regclass and d.deptype in ('a', 'o')`, LimitedReaderRole).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Errorf("%s holds %d privileges or objects, and the read-only login inherits each", LimitedReaderRole, held)
	}
}

func TestTheRequestRolesApplyAsALoginThatMakesNoRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openEmptyTestStore(t)
	text, err := migrationFiles.ReadFile("migrations/20261225163000_request_roles.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	execScript(t, ctx, system, "bootstrap roles", string(text))
	conn, err := pgx.ConnectConfig(ctx, system.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	login := "rls_no_createrole_" + randomDatabaseSuffix(t)
	for _, statement := range []string{`create role ` + login + ` nologin nocreaterole`, `grant dispatch_app to ` + login + ` with set true, inherit false`, `grant ` + login + ` to current_user with set true, inherit true`, `alter database ` + pgx.Identifier{conn.Config().Database}.Sanitize() + ` owner to ` + login, `set local role ` + login} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			if ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				testdb.SkipOutsideCI(t, "cannot create test login: %v", err)
			}
			t.Fatal(err)
		}
	}
	control, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := control.Exec(ctx, `create role `+login+`_made`); err == nil {
		t.Error("control login can create roles")
	}
	if err := control.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, strings.TrimSpace(string(text))); err != nil {
		t.Fatal(err)
	}
}

func TestTheViewerFunctionsReadTheViewerAndFailClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	turnRowSecurityOnForTest(t, system)
	request, err := openRequestPool(ctx, system.Pool, asRequestRole, 1)
	if err != nil {
		t.Fatal(err)
	}
	const read = `select to_jsonb(r)::text from (select dispatch_viewer_projects() as projects, dispatch_viewer_open() as open, dispatch_viewer_person() as person, dispatch_viewer_session() as session, dispatch_viewer_project() as project, dispatch_viewer_parties() as parties, dispatch_request_role() as request) r`
	const closed = `{"open": false, "person": null, "parties": [], "project": null, "request": true, "session": null, "projects": []}`
	for i := range 2 {
		var got string
		if err := request.pool.QueryRow(ctx, read).Scan(&got); err != nil || got != closed {
			t.Fatalf("unset settings=%s: %v", got, err)
		}
		if i == 0 {
			viewed := WithViewer(ctx, Viewer{Sees: []string{"A", "B"}, Person: "person@example.com", Session: "s", HeldTo: "B", Open: true})
			const want = `{"open": true, "person": "person@example.com", "parties": ["person:person@example.com", "conversation:session:s", "conversation:project:A", "conversation:project:B"], "project": "B", "request": true, "session": "s", "projects": ["A", "B"]}`
			if err := request.QueryRow(viewed, read).Scan(&got); err != nil || got != want {
				t.Fatalf("viewer settings=%s: %v", got, err)
			}
		}
	}
}
