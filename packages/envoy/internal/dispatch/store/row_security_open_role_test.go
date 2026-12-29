package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// closedByAnotherIssue names the relations whose class declares no request and on which requests still hold rights, by
// the issue that takes the rights away.
var closedByAnotherIssue = map[string][]string{
	"INFRA-10022": {
		"check_run_post_attempts", "check_run_verdicts", "ci_event_parked", "ci_receipt_uncovered", "delivery_owed_envelopes",
		"merge_bot_runner_events", "merge_bot_runner_events_parked", "merge_group_cancel_calls",
		"merge_group_cancel_events", "merge_group_cancel_runs", "merge_window_base_moves_owed", "merge_window_decision_inputs",
		"merge_window_decisions", "merge_window_event_gaps", "merge_window_event_positions", "merge_window_file_failures",
		"merge_window_mergeable_attempts", "merge_window_post_attempts", "merge_window_readiness_check_runs",
		"merge_window_readiness_policy_fences", "merge_window_reconcile_attempts", "merge_window_repairs",
		"merge_window_verdicts", "pull_request_closes", "refs_one_source_seed_cursor",
	},
}

// openServerTables gives, for each table of the server's own work that is still open to every request, what a request does
// there and what it asks first. Without an entry, a table has to be closed.
var openServerTables = map[string]string{
	"agent_tokens":                    "a statement names the caller's own tokens, or one token by its hash. INFRA-10019 closes it",
	"ci_lane_head_holds":              "no request uses it as itself: lanesOf reads it as the owner, and the CI intake writes it",
	"ci_reconcile_passes":             "GET /ci-reconcile-passes answers counts and no repository, and is closed to outsiders once a project is private",
	"delivery_rank_issue_revisions":   "a read of an issue takes its count of changes. INFRA-10022 closes it",
	"delivery_rank_project_revisions": "a read of a project takes its count of changes. INFRA-10022 closes it",
	"delivery_reconcile_progress":     "no request uses it as itself: a save of the delivery settings empties it as the owner, and the reconcile reads it",
	"github_read_attempts":            "no request uses it: the server's loops write it and copy it",
	"github_read_claims":              snippetAuthority,
	"github_reader_proofs":            snippetAuthority,
	"github_repository_generations":   snippetAuthority,
	"github_repository_visibility":    snippetAuthority,
	"github_snippet_files":            snippetAuthority,
	"github_snippet_refs":             snippetAuthority,
	"issue_facts_computed":            "no request uses it: the worker of the Legion facts reads and writes it",
	"merge_window_dispatch_changes":   "no request uses it as itself: triggers write it as their owner, and the merge window reads it",
	"new_issue_settings":              "it is one row, the label and the session of new issues. INFRA-10022 closes it",
	"pull_request_moves_owed":         "no request uses it as itself: a trigger writes it as its owner, and the reconcile reads it",
	"task_progress_owed":              "no request uses it as itself: triggers write it as their owner, and the worker of task progress reads it",
}

const snippetAuthority = "the snippet route answers a file's lines only where GitHub has said that the caller may read the repository. INFRA-10022 closes it"

// openRoleRules are the policies that reach dispatch_open, by name or as a member of another role.
const openRoleRules = withClosedRelations + `, reached as (
	select c.oid, c.relname::text as name, rule.polname::text as rule, rule.polpermissive as permissive,
		pg_get_expr(rule.polqual, rule.polrelid) as using_rule, pg_get_expr(rule.polwithcheck, rule.polrelid) as check_rule,
		to_regrole('dispatch_open')::oid = any(rule.polroles) as by_name,
		rule.polpermissive and rule.polcmd = '*' and rule.polroles = array[to_regrole('dispatch_open')::oid]
			and pg_get_expr(rule.polqual, rule.polrelid) = 'true' and pg_get_expr(rule.polwithcheck, rule.polrelid) = 'true' as opens
	from pg_catalog.pg_class c join pg_catalog.pg_policy rule on rule.polrelid = c.oid
	where c.relnamespace = 'public'::regnamespace and exists (select from unnest(rule.polroles) held
		where case held when 0 then true else pg_has_role('dispatch_open', held, 'USAGE') end)
)`

const openRoleFaultsSQL = openRoleRules + `
	select c.relname::text || ' lacks the policy that opens it' from pg_catalog.pg_class c
	where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relrowsecurity
		and ` + servesRequests + `
		and has_any_column_privilege('dispatch_app', c.oid, 'SELECT, INSERT, UPDATE') and not exists (select from reached where reached.oid = c.oid and opens)
	union all
	select name || ' is closed, and ' || rule || ' names dispatch_open' from reached join closed using (oid) where by_name
	union all
	select name || ' keeps rows from dispatch_open by ' || rule from reached
	where not permissive and (coalesce(using_rule, 'true') <> 'true' or coalesce(check_rule, 'true') <> 'true')
	union all` + roleDifferencesSQL

// openRoleFaults lists where the catalog lets dispatch_open do more than a request may, or hides a row from it.
func openRoleFaults(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	faults := readNames(t, tx, openRoleFaultsSQL)

	held := readNames(t, tx, withClosedRelations+`
		select c.relname::text from pg_catalog.pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v')
			and (has_any_column_privilege('dispatch_app', c.oid, 'SELECT, INSERT, UPDATE') or has_table_privilege('dispatch_app', c.oid, 'DELETE')
				or has_any_column_privilege('dispatch_open', c.oid, 'SELECT, INSERT, UPDATE') or has_table_privilege('dispatch_open', c.oid, 'DELETE'))`)
	closed := closedRelations(t, tx)
	named := slices.Concat(slices.Collect(maps.Values(closedByAnotherIssue))...)
	for _, name := range held {
		class := RowSecurityClasses[name]
		switch {
		case class.Class != RowSecurityServer || slices.Contains(named, name):
		case !class.Requests:
			faults = append(faults, name+" keeps a right that its class does not declare")
		case openServerTables[name] == "":
			faults = append(faults, name+" is open to every request, and openServerTables gives no reason")
		}
	}
	for name := range openServerTables {
		if !slices.Contains(held, name) || slices.Contains(closed, name) {
			faults = append(faults, name+" is closed by now, and openServerTables still names it")
		}
	}
	for _, name := range named {
		if !slices.Contains(held, name) || slices.Contains(closed, name) {
			faults = append(faults, name+" is closed by now, and closedByAnotherIssue still names it")
		}
	}

	shown, err := tx.Query(t.Context(), openRoleRules+`
		select using_rule, array_agg(name || ' shows its rows to dispatch_open by ' || rule) from reached join closed using (oid)
		where permissive and using_rule <> 'false' group by using_rule`)
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string][]string{}
	var rule string
	var names []string
	if _, err := pgx.ForEachRow(shown, []any{&rule, &names}, func() error {
		rules[rule] = slices.Clone(names)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for rule, names := range rules {
		var passes bool
		if err := pgx.BeginFunc(t.Context(), tx, func(asked pgx.Tx) error {
			if _, err := asked.Exec(t.Context(), `set local role dispatch_open`); err != nil {
				return err
			}
			if err := asked.QueryRow(t.Context(), `select coalesce((`+rule+`), false)`).Scan(&passes); err != nil {
				return err
			}
			return errRolledBack
		}); !errors.Is(err, errRolledBack) {
			t.Fatalf("ask %s as dispatch_open: %v", rule, err)
		}
		if passes {
			faults = append(faults, names...)
		}
	}
	slices.Sort(faults)
	return faults
}

var errRolledBack = errors.New("rolled back")

// TestTheOpenRoleReachesWhatARequestMayAndNoMore reads the catalog for the role in which a request works while nothing is
// hidden from anybody: each table that requests use shows it every row, each closed one none, and it has the rights of
// dispatch_app without being its member.
func TestTheOpenRoleReachesWhatARequestMayAndNoMore(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	inRollback := func(t *testing.T, change string) []string {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if change != "" {
			if _, err := tx.Exec(t.Context(), change); err != nil {
				t.Fatal(err)
			}
		}
		return openRoleFaults(t, tx)
	}
	if faults := inRollback(t, ""); len(faults) != 0 {
		t.Fatalf("the catalog holds %d faults of dispatch_open:\n%s", len(faults), strings.Join(faults, "\n"))
	}
	for _, control := range []struct {
		name, change string
		want         []string
	}{
		{"a table without the open policy", `drop policy dispatch_open_role on public.comments`,
			[]string{"comments lacks the policy that opens it"}},
		{"an open policy with a condition", `alter policy dispatch_open_role on public.issues using (project_key is not null)`,
			[]string{"issues lacks the policy that opens it"}},
		{"a closed table with the open policy", `create policy dispatch_open_role on public.key_fills to dispatch_open using (true) with check (true)`,
			[]string{"key_fills is closed, and dispatch_open_role names dispatch_open", "key_fills shows its rows to dispatch_open by dispatch_open_role"}},
		{"a closed table that knows dispatch_app alone", `alter policy dispatch_other_roles on public.key_fills using (not (select public.dispatch_request_role()))`,
			[]string{"key_fills shows its rows to dispatch_open by dispatch_other_roles"}},
		{"a restrictive policy", `create policy narrow on public.going_events as restrictive for select to dispatch_open using (not (select public.dispatch_request_role()) or name <> 'item')`,
			[]string{"going_events keeps rows from dispatch_open by narrow"}},
		{"a right left on a closed table", `grant select on public.session_tuple_marks to dispatch_app, dispatch_open`,
			[]string{"session_tuple_marks keeps a right that its class does not declare"}},
		{"a right that stays on a closed table once the roles are equal", `grant select on public.session_tuple_marks to dispatch_app; select public.dispatch_equal_request_roles()`,
			[]string{"session_tuple_marks keeps a right that its class does not declare", "the roles differ on session_tuple_marks/SELECT"}},
		{"a server's table that no migration closes", `alter table public.dpop_proofs disable row level security; drop policy dispatch_row_security on public.dpop_proofs;
			drop policy dispatch_other_roles on public.dpop_proofs; grant select, insert, update, delete on public.dpop_proofs to dispatch_app, dispatch_open`,
			[]string{"dpop_proofs keeps a right that its class does not declare"}},
		{"a table that its issue has closed by now", `revoke all on public.merge_window_verdicts from dispatch_app, dispatch_open`,
			[]string{"merge_window_verdicts is closed by now, and closedByAnotherIssue still names it"}},
		{"a queue that a new right opens again", `grant select on public.refs_forms_owed to dispatch_app, dispatch_open`,
			[]string{"refs_forms_owed is open to every request, and openServerTables gives no reason"}},
		{"a table with a reason that is closed by now", `revoke all on public.task_progress_owed from dispatch_app, dispatch_open`,
			[]string{"task_progress_owed is closed by now, and openServerTables still names it"}},
		{"a right that dispatch_open alone has", `grant select on public.session_tuple_marks to dispatch_open`,
			[]string{"session_tuple_marks keeps a right that its class does not declare", "the roles differ on session_tuple_marks/SELECT"}},
		{"one column of a closed table", `grant select (session_id) on public.session_tuple_marks to dispatch_open`,
			[]string{"session_tuple_marks keeps a right that its class does not declare", "the roles differ on session_tuple_marks.session_id/SELECT"}},
		{"every column but the last in place of a table", `revoke select on public.comments from dispatch_open;
			do $$ begin execute (select format('grant select (%s) on public.comments to dispatch_open', string_agg(quote_ident(attname), ', '))
				from pg_attribute a where attrelid = 'public.comments'::regclass and attnum > 0 and not attisdropped
					and attnum < (select max(attnum) from pg_attribute last where last.attrelid = a.attrelid and not last.attisdropped)); end $$`,
			[]string{"the roles differ on comments/SELECT"}},
		{"a default right that dispatch_app alone has", `alter default privileges in schema public revoke insert on tables from dispatch_open`,
			[]string{"the default rights differ on tables"}},
		{"a member of dispatch_app", `grant dispatch_app to dispatch_open with inherit true, set false`,
			[]string{"dispatch_open is a member of dispatch_app"}},
		{"a function that dispatch_open alone may run", `grant execute on function public.dispatch_issue_inheritance(text[], timestamptz) to dispatch_open`,
			[]string{"the roles differ on dispatch_issue_inheritance(text[],timestamp with time zone)/EXECUTE"}},
	} {
		t.Run(control.name, func(t *testing.T) {
			if got := inRollback(t, control.change); !slices.Equal(got, control.want) {
				t.Errorf("the catalog read finds %q, want %q", got, control.want)
			}
		})
	}
}

// TestTheEvidenceOfARunKeepsItsIndexForTheOpenRole: the conditions of a run's evidence stand in policies that PostgreSQL
// can drop for dispatch_open. main has no index on lower(name), so the test adds one.
func TestTheEvidenceOfARunKeepsItsIndexForTheOpenRole(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `set session_replication_role = replica;
		insert into going_events (request_id, sequence, name, data) select gen_random_uuid(), n, 'name' || n, '{}' from generate_series(1, 5000) n;
		create index going_events_lower_name on going_events (lower(name)); analyze going_events; reset session_replication_role`)
	plan := func(role, change string) string {
		t.Helper()
		var lines []string
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), change+`; set local role `+role); err != nil {
				return err
			}
			if err := SetViewer(t.Context(), tx, Viewer{Person: "carol", Open: true}); err != nil {
				return err
			}
			lines = readNames(t, tx, `explain (costs off) select from going_events where lower(name) = 'name7'`)
			return errRolledBack
		}); !errors.Is(err, errRolledBack) {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}
	const search = "Index Cond: (lower(name) = 'name7'::text)"
	if got := plan(OpenRole, `select`); !strings.Contains(got, search) || strings.Contains(got, "Filter") {
		t.Errorf("dispatch_open plans\n%s\nwant a search of the index with no condition beside it", got)
	}
	for name, got := range map[string]string{
		"dispatch_app": plan(RequestRole, `select`),
		"dispatch_open under a restrictive policy": plan(OpenRole, `create policy narrow on going_events as restrictive for select to dispatch_open
			using (not (select public.dispatch_request_role()) or name <> 'item')`),
	} {
		if strings.Contains(got, search) {
			t.Errorf("control: %s searches the index too, so the plan above shows nothing about the policies:\n%s", name, got)
		}
	}
}

// TestTheReleaseStopsWhereItsLoginMayNotReadyTheOpenRole: the first file of the release makes the role, ends a membership
// in dispatch_app that an administrator gave it, and lets the login take it. Where the login may not do one of them, the
// file changes nothing and names an administrator's statements, and it runs through once they have run.
func TestTheReleaseStopsWhereItsLoginMayNotReadyTheOpenRole(t *testing.T) {
	t.Parallel()
	const first = "20261225163006_open_role.up.sql"
	ahead := openMigratedTestStore(t, migrationBefore(t, openRoleMigration))
	if narrowed := readNames(t, ahead.Pool, `select polrelid::regclass::text || ' has a policy' from pg_catalog.pg_policy
		union all
		select c.relname || ' is closed to ' || privilege from pg_catalog.pg_class c cross join unnest(array['SELECT', 'INSERT', 'UPDATE', 'DELETE']) privilege
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not has_table_privilege('dispatch_app', c.oid, privilege)`); len(narrowed) != 0 {
		t.Errorf("before %s can stop the release, %s", first, strings.Join(narrowed, "; "))
	}

	ctx := context.Background()
	database := openTestStore(t)
	type statement struct{ as, sql string }
	for _, login := range []struct {
		name, right string
		stands      []statement
		steps       int
	}{
		{"a login that may make a role", "createrole", nil, 0},
		{"a login that may make no role", "nocreaterole", nil, 2},
		{"a role that the login may neither take nor grant to itself", "nocreaterole", []statement{
			{"none", `create role OPEN nologin noinherit`}}, 1},
		{"a membership that the login may end", "createrole", []statement{
			{"none", `grant dispatch_app to LOGIN with admin true, set true, inherit false`},
			{"LOGIN", `create role OPEN nologin`},
			{"LOGIN", `grant dispatch_app to OPEN with inherit true, set false`}}, 0},
		{"a membership that the login may not end", "nocreaterole", []statement{
			{"none", `create role OPEN nologin`},
			{"none", `grant dispatch_app to OPEN with inherit true, set false`},
			{"none", `grant OPEN to LOGIN with set true, inherit false`}}, 2},
	} {
		t.Run(login.name, func(t *testing.T) {
			conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			service, open := "open_role_login_"+randomDatabaseSuffix(t), "open_role_"+randomDatabaseSuffix(t)
			named := strings.NewReplacer("LOGIN", service, "OPEN", open)
			readies, _, found := strings.Cut(heldMigration(t, "migrations/"+first), "\nalter default privileges ")
			if !found {
				t.Fatalf("%s gives no default rights behind the step that readies the role", first)
			}
			release := strings.ReplaceAll(readies, OpenRole, open)
			run := func(as, sql string) error {
				return pgx.BeginFunc(ctx, tx, func(step pgx.Tx) error {
					_, err := step.Exec(ctx, `set local role `+named.Replace(as)+`; `+named.Replace(sql)+`; set local role none`)
					return err
				})
			}
			for _, made := range slices.Concat([]statement{
				{"none", `create role LOGIN nologin ` + login.right},
				{"none", `grant dispatch_app to LOGIN with set true, inherit false`},
				{"none", `grant LOGIN to current_user with set true, inherit false`},
			}, login.stands) {
				if err := run(made.as, made.sql); ReadSQLState(err).Is("42501") {
					testdb.SkipOutsideCI(t, "the test's login may not make a login: %v", err)
				} else if err != nil {
					t.Fatalf("%s: %v", made.sql, err)
				}
			}
			roles := `select rolname || ' ' || (select count(*) from pg_catalog.pg_auth_members where member = r.oid) from pg_catalog.pg_roles r where rolname = '` + open + `'`
			before := readNames(t, tx, roles)

			err = run(service, release)
			if login.steps != 0 {
				if !ReadSQLState(err).Is("42501") || !strings.Contains(err.Error(), "stopped before it changed anything") {
					t.Fatalf("the release returned %v, want it to stop with SQLSTATE 42501", err)
				}
				if after := readNames(t, tx, roles); !slices.Equal(after, before) {
					t.Errorf("the release stopped and left the role as %q, want %q", after, before)
				}
				steps := regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(err.Error(), -1)
				if len(steps) != login.steps {
					t.Fatalf("the refusal names %d statements, want %d: %v", len(steps), login.steps, err)
				}
				for _, step := range steps {
					if err := run("none", step[1]); err != nil {
						t.Fatalf("the administrator's %s: %v", step[1], err)
					}
				}
				err = run(service, release)
			}
			if err != nil {
				t.Fatalf("the release returned %v", err)
			}
			var rights string
			if err := tx.QueryRow(ctx, `select format('%s %s %s', pg_has_role($1, $2, 'SET'), pg_has_role($1, $2, 'USAGE'),
				pg_has_role($2, 'dispatch_app', 'MEMBER'))`, service, open).Scan(&rights); err != nil || rights != "t f f" {
				t.Errorf("the login may take the role, inherits it, and the role is a member of dispatch_app: %s (%v), want t f f", rights, err)
			}
		})
	}
}

// TestTheSwitchKeepsItsRow: a missing row makes every request work under the policies, so no statement but a restore's
// takes it away.
func TestTheSwitchKeepsItsRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	contentWant(t, database, `select format('%s row, on at %s, seen at %s', count(*), min(turned_on_at), min(seen_at)) from row_security_switch`, "1 row, on at , seen at ")
	for _, refused := range []struct{ statement, says string }{
		{`delete from row_security_switch`, "keeps its row"},
		{`truncate row_security_switch`, "keeps its row"},
		{`insert into row_security_switch default values`, "row_security_switch_pkey"},
		{`insert into row_security_switch (singleton) values (false)`, "row_security_switch_singleton_check"},
		{`update row_security_switch set seen_at = now()`, "row_security_switch_check"},
	} {
		if _, err := database.Pool.Exec(t.Context(), refused.statement); err == nil || !strings.Contains(fmt.Sprint(err), refused.says) {
			t.Errorf("%s returned %v, want a refusal that names %q", refused.statement, err, refused.says)
		}
	}
	changeRow(t, database, `update row_security_switch set turned_on_at = now(), seen_at = now()`)
	changeRow(t, database, `update row_security_switch set turned_on_at = null, seen_at = null`)
	contentWant(t, database, `select count(*)::text from row_security_switch`, "1")
}
