package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func rankRevisionReaderFixture(t *testing.T) (*Store, *Pool) {
	t.Helper()
	database := openTestStore(t)
	seedIssuePolicy(t, database)
	execFixture(t, t.Context(), database, "seed scalar revisions", `
		insert into projects (key, name, default_assignee) values ('ZERO', 'No revision', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-2', 'PUB', 2, 'No revision', '{"kind":"user","id":"alice"}', 'b');
		insert into delivery_rank_issue_revisions (issue_key, revision) values ('PUB-1', 41), ('PRIV-1', 97), ('GONE-1', 89);
		insert into delivery_rank_project_revisions (project_key, revision) values ('PUB', 43), ('PRIV', 99), ('GONE', 91)`)
	for _, table := range []string{"delivery_rank_issue_revisions", "delivery_rank_project_revisions"} {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		for _, policy := range metadata.Policies {
			execFixture(t, t.Context(), database, "replace revision policy", "drop policy if exists "+pgx.Identifier{policy.Name}.Sanitize()+" on public."+table)
		}
		sql, err := rowSecurityPoliciesSQL(pgx.Identifier{"public", table}, metadata.Policies)
		if err != nil {
			t.Fatal(err)
		}
		execFixture(t, t.Context(), database, "install canonical Server revision denial", "alter table public."+table+" enable row level security;"+sql)
	}
	request, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return database, request
}

func TestRankRevisionReadersRequireAnExistingAuthorizedSubject(t *testing.T) {
	t.Parallel()
	database, request := rankRevisionReaderFixture(t)
	ctx := WithViewer(t.Context(), Viewer{Person: "alice", Sees: []string{"PUB", "ZERO"}, Open: true})
	for _, test := range []struct {
		name, key, expression string
		want                  int64
		null                  bool
	}{
		{"visible issue", "PUB-1", IssueRankRevisionOf("$1"), 41, false},
		{"unrevised issue", "PUB-2", IssueRankRevisionOf("$1"), 0, false},
		{"hidden issue", "PRIV-1", IssueRankRevisionOf("$1"), 0, true},
		{"missing issue", "NONE-1", IssueRankRevisionOf("$1"), 0, true},
		{"orphan issue revision", "GONE-1", IssueRankRevisionOf("$1"), 0, true},
		{"visible project", "PUB", ProjectRankRevisionOf("$1"), 43, false},
		{"unrevised project", "ZERO", ProjectRankRevisionOf("$1"), 0, false},
		{"hidden project", "PRIV", ProjectRankRevisionOf("$1"), 0, true},
		{"missing project", "NONE", ProjectRankRevisionOf("$1"), 0, true},
		{"orphan project revision", "GONE", ProjectRankRevisionOf("$1"), 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got *int64
			if err := request.QueryRow(ctx, "select "+test.expression, test.key).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if test.null {
				if got != nil {
					t.Fatalf("%s returned revision %d for an unreadable subject", test.name, *got)
				}
			} else if got == nil || *got != test.want {
				t.Fatalf("%s revision=%v, want %d", test.name, got, test.want)
			}
		})
	}
	var listed []string
	if err := request.QueryRow(ctx, `select array_agg(p.key || ':' || (`+ProjectRankRevisionColumn+`)::text order by p.key)
		from projects p`+ProjectRankRevisionJoin).Scan(&listed); err != nil || len(listed) != 2 || listed[0] != "PUB:43" || listed[1] != "ZERO:0" {
		t.Fatalf("project list revisions=%v: %v, want PUB:43 ZERO:0", listed, err)
	}
	for _, viewer := range []Viewer{{}, {Open: true}, {HeldTo: "PRIV", Open: true}} {
		var issue, project *int64
		if err := request.QueryRow(WithViewer(t.Context(), viewer), "select "+IssueRankRevisionOf("'PRIV-1'")+", "+ProjectRankRevisionOf("'PRIV'")).Scan(&issue, &project); err != nil || issue != nil || project != nil {
			t.Fatalf("viewer %+v read issue=%v project=%v: %v", viewer, issue, project, err)
		}
	}
	var role string
	var raw int
	if err := request.QueryRow(ctx, `select current_user::text, (select count(*) from delivery_rank_issue_revisions) +
		(select count(*) from delivery_rank_project_revisions)`).Scan(&role, &raw); err != nil || role != RequestRole || raw != 0 {
		t.Fatalf("scalar read left role=%q raw rows=%d: %v", role, raw, err)
	}
	policyIssueKeys(t, ctx, request, []string{"PUB-1", "PUB-2"})
	var ownerIssue, ownerProject int64
	if err := database.Pool.QueryRow(t.Context(), "select "+IssueRankRevisionOf("'PRIV-1'")+", "+ProjectRankRevisionOf("'PRIV'")).Scan(&ownerIssue, &ownerProject); err != nil || ownerIssue != 97 || ownerProject != 99 {
		t.Fatalf("owner revisions=%d,%d: %v", ownerIssue, ownerProject, err)
	}
	if err := request.QueryRow(WithSystemWork(t.Context()), "select "+IssueRankRevisionOf("'PRIV-1'")+", "+ProjectRankRevisionOf("'PRIV'")).Scan(&ownerIssue, &ownerProject); err != nil || ownerIssue != 97 || ownerProject != 99 {
		t.Fatalf("system-work revisions=%d,%d: %v", ownerIssue, ownerProject, err)
	}
}

// TestRankRevisionListReadersAnswerOneRowForEachReadableSubject asks for hidden, orphan and missing subjects beside the
// readable ones, and compares the owner, who reads the hidden ones.
func TestRankRevisionListReadersAnswerOneRowForEachReadableSubject(t *testing.T) {
	t.Parallel()
	database, request := rankRevisionReaderFixture(t)
	const (
		issues = `select coalesce(string_agg(issue_key || ':' || revision, ' ' order by issue_key collate "C"), '')
			from public.dispatch_issue_rank_revisions(array['PUB-1', 'PUB-2', 'PRIV-1', 'GONE-1', 'NONE-1'])`
		projects = `select coalesce(string_agg(project_key || ':' || revision, ' ' order by project_key collate "C"), '')
			from public.dispatch_project_rank_revisions(array['PUB', 'ZERO', 'PRIV', 'GONE', 'NONE'])`
	)
	for _, reader := range []struct {
		name             string
		pool             *Pool
		ctx              context.Context
		issues, projects string
	}{
		{"a member off the private project", request, WithViewer(t.Context(), Viewer{Person: "alice", Sees: []string{"PUB", "ZERO"}, Open: true}), "PUB-1:41 PUB-2:0", "PUB:43 ZERO:0"},
		{"a limited member of one project", request, WithViewer(t.Context(), Viewer{Person: "bob", Sees: []string{"PUB"}}), "PUB-1:41 PUB-2:0", "PUB:43"},
		{"a member of the private project", request, WithViewer(t.Context(), Viewer{Person: "carol", Sees: []string{"PRIV", "PUB"}, Open: true}), "PRIV-1:97 PUB-1:41 PUB-2:0", "PRIV:99 PUB:43"},
		{"a reader of no project", request, WithViewer(t.Context(), Viewer{}), "", ""},
		{"the owner", database.Pool, t.Context(), "PRIV-1:97 PUB-1:41 PUB-2:0", "PRIV:99 PUB:43 ZERO:0"},
	} {
		var gotIssues, gotProjects string
		if err := reader.pool.QueryRow(reader.ctx, issues).Scan(&gotIssues); err != nil {
			t.Fatalf("%s: read the issues' revisions: %v", reader.name, err)
		}
		if err := reader.pool.QueryRow(reader.ctx, projects).Scan(&gotProjects); err != nil {
			t.Fatalf("%s: read the projects' revisions: %v", reader.name, err)
		}
		if gotIssues != reader.issues || gotProjects != reader.projects {
			t.Errorf("%s reads %q and %q, want %q and %q", reader.name, gotIssues, gotProjects, reader.issues, reader.projects)
		}
	}
}

func TestRankRevisionReaderKeepsTheStatementsSnapshot(t *testing.T) {
	t.Parallel()
	database, request := rankRevisionReaderFixture(t)
	ctx := WithViewer(t.Context(), Viewer{Sees: []string{"PUB"}})
	tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	query := "select " + IssueRankRevisionOf("'PUB-1'") + ", " + ProjectRankRevisionOf("'PUB'")
	var issue, project int64
	if err := tx.QueryRow(ctx, query).Scan(&issue, &project); err != nil || issue != 41 || project != 43 {
		t.Fatalf("initial snapshot revisions=%d,%d: %v", issue, project, err)
	}
	execFixture(t, t.Context(), database, "advance later revisions", `update delivery_rank_issue_revisions set revision = 42 where issue_key = 'PUB-1';
		update delivery_rank_project_revisions set revision = 44 where project_key = 'PUB'`)
	if err := tx.QueryRow(ctx, query).Scan(&issue, &project); err != nil || issue != 41 || project != 43 {
		t.Fatalf("held snapshot revisions=%d,%d: %v", issue, project, err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := request.QueryRow(ctx, query).Scan(&issue, &project); err != nil || issue != 42 || project != 44 {
		t.Fatalf("fresh snapshot revisions=%d,%d: %v", issue, project, err)
	}
}

func TestRankRevisionReaderPreservesHistoricalShadowAndPresentProtection(t *testing.T) {
	t.Parallel()
	database, request := rankRevisionReaderFixture(t)
	execFixture(t, t.Context(), database, "seed rank revision history", `insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
		('PUB-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"rank_revision":7}', false, '2026-12-25 10:00:00+00'),
		('PUB-1', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"rank_revision":11}', false, '2026-12-25 12:00:00+00'),
		('PUB-2', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false, '2026-12-25 10:00:00+00'),
		('PRIV-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"rank_revision":83}', false, '2026-12-25 10:00:00+00')`)
	cut := asof.CutAt(time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC))
	viewer := WithViewer(t.Context(), Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true})
	query := "select " + IssueRankRevisionOf("$1")
	for _, test := range []struct {
		key  string
		want int64
	}{
		{"PUB-1", 7}, {"PUB-2", 0}, {"PRIV-1", 0}, {"GONE-1", 0}, {"NONE-1", 0},
	} {
		var got int64
		if err := request.QueryRow(asof.WithCut(viewer, cut), query, test.key).Scan(&got); err != nil || got != test.want {
			t.Fatalf("historical %s revision=%d, want %d: %v", test.key, got, test.want, err)
		}
	}
	var current, historical, project int64
	if err := request.QueryRow(viewer, query, "PUB-1").Scan(&current); err != nil || current != 41 {
		t.Fatalf("removed-cut control revision=%d: %v, want 41", current, err)
	}
	if err := database.Pool.QueryRow(asof.WithCut(t.Context(), cut), query, "PUB-1").Scan(&historical); err != nil || historical != 7 || historical == current {
		t.Fatalf("owner historical revision=%d current=%d: %v", historical, current, err)
	}
	if err := request.QueryRow(asof.WithCut(viewer, cut), "select "+ProjectRankRevisionOf("'PUB'")).Scan(&project); err != nil || project != 43 {
		t.Fatalf("project revision at cut=%d: %v, want its unchanged current contract 43", project, err)
	}
	bound, err := asof.Bind(query, cut)
	if err != nil {
		t.Fatal(err)
	}
	unbound := strings.ReplaceAll(bound, cut.Literal()+" is not null", "null::timestamptz is not null")
	if unbound == bound {
		t.Fatal("removed-cut-binding control did not remove the scalar cut")
	}
	if err := request.QueryRow(viewer, unbound, "PUB-1").Scan(&current); err != nil || current != 41 {
		t.Fatalf("removed scalar cut binding revision=%d: %v, want present revision 41", current, err)
	}
	execFixture(t, t.Context(), database, "restrict the historical events to a hidden project", `update events set copied_project_keys = array['PRIV'] where issue_key = 'PUB-1'`)
	var protected int64
	if err := request.QueryRow(asof.WithCut(viewer, cut), query, "PUB-1").Scan(&protected); err != nil || protected != 0 {
		t.Fatalf("historical event of a hidden project revision=%d: %v", protected, err)
	}
	execFixture(t, t.Context(), database, "take the hidden project off the historical events", `update events set copied_project_keys = '{}'::text[] where issue_key = 'PUB-1'`)
	beforeCreation := asof.CutAt(cut.Time().Add(-2 * time.Hour))
	var absent int64
	if err := request.QueryRow(asof.WithCut(viewer, beforeCreation), query, "PUB-1").Scan(&absent); err != nil || absent != 0 {
		t.Fatalf("before creation revision=%d: %v", absent, err)
	}
	keylesstest.DropConstraints(t, database.Pool)
	execFixture(t, t.Context(), database, "turn the key-prefix guard off, since the issue moves project under its old key", `alter table issues disable trigger issues_key_has_project_prefix`)
	execFixture(t, t.Context(), database, "move historical subject out of the viewer", `update issues set project_key = 'PRIV', number = 99 where key = 'PUB-1'`)
	if err := request.QueryRow(asof.WithCut(viewer, cut), query, "PUB-1").Scan(&absent); err != nil || absent != 0 {
		t.Fatalf("past cut restored revoked subject revision=%d: %v", absent, err)
	}
}

func TestRankRevisionReadersKeepDefinerPrivilegesNarrow(t *testing.T) {
	t.Parallel()
	database, request := rankRevisionReaderFixture(t)
	viewer := WithViewer(t.Context(), Viewer{Sees: []string{"PUB"}})
	for _, function := range []struct {
		signature, invocation, expression string
		listed                            bool
	}{
		{"public.dispatch_read_issue_rank_revision(text)", "public.dispatch_read_issue_rank_revision('PUB-1')", IssueRankRevisionOf("'PUB-1'"), false},
		{"public.dispatch_read_project_rank_revision(text)", "public.dispatch_read_project_rank_revision('PUB')", ProjectRankRevisionOf("'PUB'"), false},
		{"public.dispatch_read_issue_rank_revisions(text[])", "public.dispatch_read_issue_rank_revisions(array['PUB-1'])", "revision from public.dispatch_issue_rank_revisions(array['PUB-1'])", true},
		{"public.dispatch_read_project_rank_revisions(text[])", "public.dispatch_read_project_rank_revisions(array['PUB'])", "revision from public.dispatch_project_rank_revisions(array['PUB'])", true},
	} {
		var public, limited, reader, app, definer, pinned, scalar, stable bool
		if err := database.Pool.QueryRow(t.Context(), `select
			exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a where a.grantee = 0 and a.privilege_type = 'EXECUTE'),
			has_function_privilege('dispatch_row_limited'::name, p.oid, 'EXECUTE'),
			coalesce((select has_function_privilege(r.oid, p.oid, 'EXECUTE') from pg_catalog.pg_roles r where r.rolname = 'dispatch_reader'), false),
			has_function_privilege('dispatch_app'::name, p.oid, 'EXECUTE'), p.prosecdef,
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
			p.prorettype = 'bigint'::regtype and not p.proretset, p.provolatile = 's'
			from pg_catalog.pg_proc p where p.oid = $1::regprocedure`, function.signature).
			Scan(&public, &limited, &reader, &app, &definer, &pinned, &scalar, &stable); err != nil {
			t.Fatal(err)
		}
		if public || limited || reader || !app || !definer || !pinned || scalar == function.listed || !stable {
			t.Fatalf("%s PUBLIC=%t limited=%t reader=%t app=%t definer=%t pinned=%t scalar=%t stable=%t", function.signature, public, limited, reader, app, definer, pinned, scalar, stable)
		}
		var before, control, restored int64
		if err := request.QueryRow(viewer, "select "+function.expression).Scan(&before); err != nil || before == 0 {
			t.Fatalf("owner scalar before control=%d: %v", before, err)
		}
		execFixture(t, t.Context(), database, "remove scalar ownership", "alter function "+function.signature+" security invoker")
		err := request.QueryRow(viewer, "select "+function.expression).Scan(&control)
		execFixture(t, t.Context(), database, "restore scalar ownership", "alter function "+function.signature+" security definer")
		if err != nil || control != 0 {
			t.Fatalf("invoker control=%d: %v, want zero while raw revisions stay denied", control, err)
		}
		if err := request.QueryRow(viewer, "select "+function.expression).Scan(&restored); err != nil || restored != before {
			t.Fatalf("restored scalar=%d, want %d: %v", restored, before, err)
		}
		err = pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local role dispatch_row_limited`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), "select "+function.invocation)
			return err
		})
		if !refusedByPolicy(err) {
			t.Fatalf("limited reader executing %s: %v, want SQLSTATE 42501", function.signature, err)
		}
	}
}

func TestRankRevisionScalarsKeepIndependentNonrequestReaders(t *testing.T) {
	t.Parallel()
	database, _ := rankRevisionReaderFixture(t)
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		role := "rank_scalar_reader_" + randomDatabaseSuffix(t)
		for _, statement := range []string{
			"create role " + role + " nologin nosuperuser nobypassrls",
			"grant usage on schema public to " + role,
			"grant select on public.delivery_rank_issue_revisions, public.delivery_rank_project_revisions to " + role,
			"grant " + role + " to current_user with set true, inherit false",
			"set local role " + role,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		var executes bool
		if err := tx.QueryRow(t.Context(), `select has_function_privilege(current_user,
			'public.dispatch_read_issue_rank_revision(text)'::regprocedure, 'EXECUTE') or has_function_privilege(current_user,
			'public.dispatch_read_project_rank_revision(text)'::regprocedure, 'EXECUTE')`).Scan(&executes); err != nil {
			return err
		}
		if executes {
			t.Fatal("independent reader can execute an owner scalar")
		}
		var issue, project int64
		if err := tx.QueryRow(t.Context(), "select "+IssueRankRevisionOf("'PRIV-1'")+", "+ProjectRankRevisionOf("'PRIV'")).Scan(&issue, &project); err != nil || issue != 97 || project != 99 {
			t.Fatalf("independent reader revisions=%d,%d: %v", issue, project, err)
		}
		var subjectPrivilege bool
		if err := tx.QueryRow(t.Context(), `select has_table_privilege(current_user, 'public.issues', 'SELECT')
			or has_table_privilege(current_user, 'public.projects', 'SELECT')`).Scan(&subjectPrivilege); err != nil || subjectPrivilege {
			t.Fatalf("independent reader subject privileges=%t: %v, want none", subjectPrivilege, err)
		}
		var issueDispatch, projectDispatch *int64
		if err := tx.QueryRow(t.Context(), `select public.dispatch_issue_rank_revision('PRIV-1'), public.dispatch_project_rank_revision('PRIV')`).
			Scan(&issueDispatch, &projectDispatch); err != nil || issueDispatch != nil || projectDispatch != nil {
			t.Fatalf("nonrequest invoker dispatch read issue=%v project=%v: %v, want no privileged scalar", issueDispatch, projectDispatch, err)
		}
		denied, err := tx.Begin(t.Context())
		if err != nil {
			return err
		}
		_, deniedErr := denied.Exec(t.Context(), `select public.dispatch_read_issue_rank_revision('PRIV-1')`)
		if err := denied.Rollback(t.Context()); err != nil {
			return err
		}
		if !refusedByPolicy(deniedErr) {
			t.Fatalf("independent reader invoked owner scalar: %v", deniedErr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var lazy bool
	if err := database.Pool.QueryRow(t.Context(), `select bool_and(not p.prosecdef and p.provolatile = 's' and p.prorettype = 'bigint'::regtype)
		from pg_catalog.pg_proc p where p.oid = any(array[
			'public.dispatch_issue_rank_revision(text)'::regprocedure,
			'public.dispatch_project_rank_revision(text)'::regprocedure]::oid[])`).Scan(&lazy); err != nil || !lazy {
		t.Fatalf("public dispatch functions remain invoker scalar only=%t: %v", lazy, err)
	}
}

// TestRankRevisionDispatchFollowsTheRightToCallItsReader holds the two scalars to the caller's right to call their
// readers: a request reads the numbers of what it may see, a role that no policy judges reads what the plain statement
// reads, and a read login without the right reads null and no error. The control asks for the request role instead, and
// then the role that no policy judges reads no number.
func TestRankRevisionDispatchFollowsTheRightToCallItsReader(t *testing.T) {
	t.Parallel()
	database, _ := rankRevisionReaderFixture(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	suffix := randomDatabaseSuffix(t)
	unjudged, login := "rank_unjudged_"+suffix, "rank_login_"+suffix
	contentReaderGrantSQL(t, tx, "create role "+unjudged+" nologin nosuperuser nobypassrls; "+
		"create role "+login+" nologin nosuperuser nobypassrls; "+
		"grant usage on schema public to "+unjudged+", "+login+"; "+
		"grant select on public.delivery_rank_issue_revisions, public.delivery_rank_project_revisions to "+unjudged+"; "+
		"grant execute on function public.dispatch_read_issue_rank_revision(text), public.dispatch_read_project_rank_revision(text), "+
		"public.dispatch_read_issue_rank_revisions(text[]), public.dispatch_read_project_rank_revisions(text[]) to "+unjudged+"; "+
		"grant "+unjudged+", "+login+" to current_user with set true, inherit false")
	const (
		dispatched = `select concat_ws(' ', coalesce(public.dispatch_issue_rank_revision('PUB-1')::text, 'null'),
			coalesce(public.dispatch_issue_rank_revision('PRIV-1')::text, 'null'),
			coalesce(public.dispatch_project_rank_revision('PUB')::text, 'null'),
			coalesce(public.dispatch_project_rank_revision('PRIV')::text, 'null'))`
		listed = `select concat_ws(' ',
			coalesce((select revision::text from public.dispatch_issue_rank_revisions(array['PUB-1', 'PRIV-1']) where issue_key = 'PUB-1'), 'null'),
			coalesce((select revision::text from public.dispatch_issue_rank_revisions(array['PUB-1', 'PRIV-1']) where issue_key = 'PRIV-1'), 'null'),
			coalesce((select revision::text from public.dispatch_project_rank_revisions(array['PUB', 'PRIV']) where project_key = 'PUB'), 'null'),
			coalesce((select revision::text from public.dispatch_project_rank_revisions(array['PUB', 'PRIV']) where project_key = 'PRIV'), 'null'))`
		plain = `select concat_ws(' ', (select revision from delivery_rank_issue_revisions where issue_key = 'PUB-1'),
			(select revision from delivery_rank_issue_revisions where issue_key = 'PRIV-1'),
			(select revision from delivery_rank_project_revisions where project_key = 'PUB'),
			(select revision from delivery_rank_project_revisions where project_key = 'PRIV'))`
		everyNumber, noNumber = "41 97 43 99", "null null null null"
	)
	readAs := func(tx pgx.Tx, role, query string) string {
		t.Helper()
		child, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer child.Rollback(context.WithoutCancel(ctx))
		if err := SetViewer(ctx, child, Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true}); err != nil {
			t.Fatal(err)
		}
		contentReaderGrantSQL(t, child, "set local role "+role)
		var read string
		if err := child.QueryRow(ctx, query).Scan(&read); err != nil {
			t.Fatalf("read the revisions as %s: %v", role, err)
		}
		return read
	}
	for _, caller := range []struct{ name, role, want string }{
		{"a request", RequestRole, "41 null 43 null"},
		{"a role that no policy judges", unjudged, everyNumber},
		{"a read login", login, noNumber},
	} {
		if got := readAs(tx, caller.role, dispatched); got != caller.want {
			t.Errorf("%s reads %q, want %q", caller.name, got, caller.want)
		}
		if got := readAs(tx, caller.role, listed); got != caller.want {
			t.Errorf("%s reads %q from the lists, want %q", caller.name, got, caller.want)
		}
	}
	if got := readAs(tx, unjudged, plain); got != everyNumber {
		t.Errorf("the plain statement reads %q as a role that no policy judges, want %q", got, everyNumber)
	}
	control, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Rollback(context.WithoutCancel(ctx))
	for _, subject := range []string{"issue", "project"} {
		contentReaderGrantSQL(t, control, `create or replace function public.dispatch_`+subject+`_rank_revision(subject text) returns bigint
			language plpgsql stable parallel safe security invoker
			set search_path = pg_catalog, public, pg_temp
			as $$
			begin
			  if public.dispatch_request_role() then
			    return public.dispatch_read_`+subject+`_rank_revision(subject);
			  end if;
			  return null;
			end
			$$`)
	}
	if got := readAs(control, unjudged, dispatched); got != noNumber {
		t.Errorf("asked for the request role, a role that no policy judges reads %q, want %q: the control finds nothing", got, noNumber)
	}
}

func TestRankRevisionMigrationHandlesOptionalReaderRole(t *testing.T) {
	t.Parallel()
	database := openContentReaderGrantStore(t)
	migration, err := migrationFiles.ReadFile("migrations/20261226100200_rank_revision_readers.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, present := range []bool{false, true} {
		t.Run(fmt.Sprintf("reader present %t", present), func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			var exists bool
			if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&exists); err != nil || exists {
				t.Fatalf("initial reader exists=%t: %v, want false", exists, err)
			}
			if present {
				contentReaderGrantSQL(t, tx, `create role dispatch_reader nologin nosuperuser nobypassrls;
					alter default privileges grant execute on functions to dispatch_reader`)
			}
			contentReaderGrantSQL(t, tx, string(migration))
			contentReaderGrantSQL(t, tx, `insert into projects (key, name, default_assignee) values ('RANK', 'Rank', 'alice');
				insert into issues (key, project_key, number, title, rank, created_by) values ('RANK-1', 'RANK', 1, 'rank scalar', 'a', '{"kind":"user","id":"alice"}');
				insert into delivery_rank_issue_revisions (issue_key, revision) values ('RANK-1', 17);
				insert into delivery_rank_project_revisions (project_key, revision) values ('RANK', 19);
				set local role dispatch_app`)
			if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"RANK"}}); err != nil {
				t.Fatal(err)
			}
			var issue, project int64
			if err := tx.QueryRow(t.Context(), `select public.dispatch_issue_rank_revision('RANK-1'), public.dispatch_project_rank_revision('RANK')`).
				Scan(&issue, &project); err != nil || issue != 17 || project != 19 {
				t.Fatalf("reader-present=%t scalar issue=%d project=%d: %v", present, issue, project, err)
			}
			contentReaderGrantSQL(t, tx, `reset role`)
			if err := tx.QueryRow(t.Context(), `select to_regrole('dispatch_reader') is not null`).Scan(&exists); err != nil || exists != present {
				t.Fatalf("reader exists=%t: %v, want %t", exists, err, present)
			}
			for _, function := range []string{
				"public.dispatch_read_issue_rank_revision(text)", "public.dispatch_read_project_rank_revision(text)",
				"public.dispatch_read_issue_rank_revisions(text[])", "public.dispatch_read_project_rank_revisions(text[])",
			} {
				var public, limited, reader, app bool
				if err := tx.QueryRow(t.Context(), `select
					exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a where a.grantee = 0 and a.privilege_type = 'EXECUTE'),
					has_function_privilege('dispatch_row_limited'::name, p.oid, 'EXECUTE'),
					coalesce((select has_function_privilege(r.oid, p.oid, 'EXECUTE') from pg_roles r where r.rolname = 'dispatch_reader'), false),
					has_function_privilege('dispatch_app'::name, p.oid, 'EXECUTE')
					from pg_proc p where p.oid = $1::regprocedure`, function).Scan(&public, &limited, &reader, &app); err != nil || public || limited || reader || !app {
					t.Fatalf("%s PUBLIC=%t limited=%t reader=%t app=%t: %v", function, public, limited, reader, app, err)
				}
			}
			if present {
				login := "rank_read_login_" + randomDatabaseSuffix(t)
				contentReaderGrantSQL(t, tx, "create role "+login+" nologin nosuperuser nobypassrls; "+
					"grant usage on schema public to "+login+"; "+
					"grant dispatch_reader, dispatch_row_limited to "+login+"; "+
					"grant "+login+" to current_user with set true, inherit false")
				for _, call := range []string{
					`select public.dispatch_read_issue_rank_revision('RANK-1')`,
					`select public.dispatch_read_project_rank_revision('RANK')`,
					`select public.dispatch_read_issue_rank_revisions(array['RANK-1'])`,
					`select public.dispatch_read_project_rank_revisions(array['RANK'])`,
				} {
					if err := contentReaderGrantRead(t, tx, login, call); !refusedByPolicy(err) {
						t.Fatalf("effective read login invoking %s: %v, want SQLSTATE 42501", call, err)
					}
				}
				child, err := tx.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				contentReaderGrantSQL(t, child, "set local role "+login)
				var issueNull, projectNull *int64
				if err := child.QueryRow(t.Context(), `select public.dispatch_issue_rank_revision('RANK-1'), public.dispatch_project_rank_revision('RANK')`).
					Scan(&issueNull, &projectNull); err != nil || issueNull != nil || projectNull != nil {
					_ = child.Rollback(t.Context())
					t.Fatalf("effective read login invoker dispatch issue=%v project=%v: %v, want null", issueNull, projectNull, err)
				}
				var rows int
				if err := child.QueryRow(t.Context(), `select (select count(*) from public.dispatch_issue_rank_revisions(array['RANK-1'])) +
					(select count(*) from public.dispatch_project_rank_revisions(array['RANK']))`).Scan(&rows); err != nil || rows != 0 {
					_ = child.Rollback(t.Context())
					t.Fatalf("effective read login lists %d revisions: %v, want none", rows, err)
				}
				if err := child.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
