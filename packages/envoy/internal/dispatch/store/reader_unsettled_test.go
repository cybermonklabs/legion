package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// aboutPullRequest gives, by name, what the columns of a row hold that is about pull request %d: its number, its head
// commit, a run of it, or an id of the row's own.
var aboutPullRequest = []struct{ column, value string }{
	{"number", "%d"},
	{"pr_number", "%d"},
	{"pull_request", "%d"},
	{"ref", "'%d'"},
	{"commit_sha", "repeat('%d', 40)"},
	{"head_sha", "repeat('%d', 40)"},
	{"run_id", "%d"},
	{"job_id", "%d"},
	{"check_run_id", "%d"},
	{"check_suite_id", "%d"},
	{"repo", "'acme/widgets'"},
}

// TestTheReadLoginReadsNoRowOfAnUnsettledPullRequest has one row of each table whose rows take keys from a pull request, for
// each of two pull requests, which a public issue has linked. The link of one of them then moves to a private issue.
func TestTheReadLoginReadsNoRowOfAnUnsettledPullRequest(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReaderRows(t, database)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('GAMMA', 'gamma control', 'carol')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('KEYCASE-1', 'SEEDA', 1001, 'of a public project', '1001', '{"kind":"user","id":"carol"}'),
		('KEYCASE-2', 'SEEDB', 1002, 'of a private project', '1002', '{"kind":"user","id":"carol"}'),
		('KEYCASE-3', 'GAMMA', 1003, 'of another public project', '1003', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)

	keyed := RowSecurityClasses.claimKeyed()
	readable := readerStrings(t, database.Pool, `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r'
		and has_any_column_privilege('`+readRole+`', oid, 'select') order by 1`)
	names := slices.DeleteFunc(slices.Clone(keyed), func(name string) bool {
		return RowSecurityClasses[name].Class == RowSecurityServer || !slices.Contains(readable, name)
	})
	t.Logf("the login may read %d of the %d tables whose rows take keys from a pull request: %s; not: %s",
		len(names), len(keyed), strings.Join(names, " "), strings.Join(without(keyed, names), " "))

	for _, name := range []string{"pull_request_heads", "delivery_pull_requests", "pull_request_window_checks", "ci_check_runs"} {
		if !slices.Contains(names, name) {
			t.Errorf("%s takes keys from a pull request, and the login's rule does not ask whether they are settled", name)
		}
	}

	// The rows come to be about the two pull requests one table at a time, so none may need the row that it was seeded with.
	changeRow(t, database, `do $drop$ declare held record; begin
		for held in select conrelid::regclass as name, conname from pg_constraint where contype = 'f' and conrelid <> confrelid and confrelid::regclass::text in ('`+strings.Join(names, "', '")+`') loop
			execute format('alter table %s drop constraint %I', held.name, held.conname);
		end loop; end $drop$`)
	changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state)
		select 'acme/widgets', number, repeat(number::text, 40), 'work', 'open' from unnest(array[7, 8]) number`)
	changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author, attribution_head_repo, attribution_title_keys, attribution_cited_issues,
			attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys)
		select 'acme/widgets', number, 'Work', 'https://github.com/acme/widgets/pull/' || number, 'carol', 'acme/widgets', '{}', '{}', '{}', '{}', '{}', '{}', '{}' from unnest(array[7, 8]) number`)
	for _, number := range []int{7, 8} {
		linkItem(t, database, "KEYCASE-1", number)
	}
	find := map[string]string{}
	var policies strings.Builder
	for _, name := range names {
		relation := pgx.Identifier{"public", name}.Sanitize()
		held := map[string]string{}
		for _, column := range readerStrings(t, database.Pool, `select attname || ' ' || format_type(atttypid, null) from pg_attribute where attrelid = '`+relation+`'::regclass and attnum > 0 and not attisdropped`) {
			column, kind, _ := strings.Cut(column, " ")
			held[column] = kind
		}
		var values []string
		for _, about := range aboutPullRequest {
			if held[about.column] == "" {
				continue
			}
			if find[name] == "" {
				find[name] = "repo = 'acme/widgets' and " + about.column + " = " + about.value
			}
			values = append(values, "'"+about.column+"', "+about.value)
		}
		for _, key := range rowSecurityStoredColumns(RowSecurityClasses, name) {
			values = append(values, "'"+key.Name+"', null")
		}
		switch held["id"] {
		case "bigint":
			values = append(values, "'id', %d")
		case "uuid":
			values = append(values, "'id', gen_random_uuid()")
		}
		if name == "deploys" {
			values = append(values, "'source', 'delivery_run'", "'generation', null")
		}
		if name != "delivery_changes" && !slices.Contains(pullRequestClaimRoots, name) {
			for _, number := range []int{7, 8} {
				changeRow(t, database, `insert into `+relation+` overriding system value select (jsonb_populate_record(seeded, jsonb_build_object(`+
					strings.ReplaceAll(strings.Join(values, ", "), "%d", fmt.Sprint(number))+`))).* from `+relation+` seeded limit 1`)
			}
		}
		fmt.Fprintf(&policies, "alter table %[1]s enable row level security;\ncreate policy every_row on %[1]s using (true);\n"+
			"create policy %[2]s on %[1]s as restrictive for select to %[3]s using (%[4]s);\n",
			relation, readLoginPolicy, readRole, unsettledRule(t, name, true))
	}
	settleEveryItem(t, database)
	changeRow(t, database, RowSecurityClasses.unsettledSQL())
	changeRow(t, database, policies.String())

	// reads answers the tables in which the login reads a row about the pull request, with or without the condition.
	reads := func(number int, condition bool) []string {
		t.Helper()
		tx := readerTx(t, database)
		login := readerLogin(t, tx)
		if !condition {
			for _, name := range names {
				readerExec(t, tx, `alter policy `+readLoginPolicy+` on `+pgx.Identifier{"public", name}.Sanitize()+` using (`+unsettledRule(t, name, false)+`)`)
			}
		}
		readerExec(t, tx, `set local role `+login)
		var shown []string
		for _, name := range names {
			var found bool
			if err := tx.QueryRow(t.Context(), `select exists (select from `+pgx.Identifier{"public", name}.Sanitize()+` where `+
				strings.ReplaceAll(find[name], "%d", fmt.Sprint(number))+`)`).Scan(&found); err != nil {
				t.Fatalf("read %s as the login: %v", name, err)
			}
			if found {
				shown = append(shown, name)
			}
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		return shown
	}
	require := func(when string, number int, condition bool, want []string) {
		t.Helper()
		if shown := reads(number, condition); !slices.Equal(shown, want) {
			t.Errorf("%s: the login reads pull request %d in %q and not in %q; it should not be in %q", when, number, shown, without(want, shown), without(shown, want))
		}
	}

	moveLink := func(number int, issue string) {
		t.Helper()
		changeRow(t, database, `update issue_external_links set issue_key = $1 where url = 'https://github.com/acme/widgets/pull/' || $2::int`, issue, number)
	}
	require("linked by a public issue", 7, true, names)
	require("linked by a public issue", 8, true, names)

	moveLink(7, "KEYCASE-2")
	require("just linked by a private issue", 7, true, nil)
	require("beside a pull request that a private issue has just linked", 8, true, names)
	require("control: just linked by a private issue, without the condition", 7, false, names)
	if asked := readerStrings(t, database.Pool, `select number || ' ' || public.dispatch_unsettled(jsonb_populate_record(h, '{"repo": "Acme/Widgets.git"}')) from pull_request_heads h where repo = 'acme/widgets' order by 1`); !slices.Equal(asked, []string{"7 true", "8 false"}) {
		t.Errorf("asked by another spelling of the repository, the unsettled pull requests are %q", asked)
	}
	settleEveryItem(t, database)
	require("settled for a private issue", 7, true, nil)
	require("settled for a private issue, by its keys alone", 7, false, nil)

	moveLink(8, "KEYCASE-3")
	require("just linked by another public issue", 8, true, nil)
	settleEveryItem(t, database)
	require("settled for another public issue", 8, true, names)

	for _, name := range pullRequestClaimRoots {
		changeRow(t, database, `alter table `+name+` disable trigger user; update `+name+` set item_claims_unread = null; alter table `+name+` enable trigger user`)
	}
	require("with claims that nobody has worked out", 8, true, without(names, pullRequestClaimRoots))
	require("control: with claims that nobody has worked out, without the condition", 8, false, names)

	if wrong := readerStrings(t, database.Pool, `select p.oid::regprocedure::text from pg_proc p where p.pronamespace = 'public'::regnamespace
		and p.proname in ('dispatch_unsettled', 'dispatch_claims_settled')
		and (p.prorettype <> 'boolean'::regtype or p.proretset or has_function_privilege('public'::name, p.oid, 'execute') or has_function_privilege('dispatch_app', p.oid, 'execute')
			or not has_function_privilege('`+readRole+`', p.oid, 'execute'))`); len(wrong) != 0 {
		t.Errorf("%q answer more than yes or no, or are open to others than the login", wrong)
	}
}

// settleEveryItem goes on until no mark stands, as the server's worker does: to settle a pull request writes it, and that
// write can leave a mark again.
func settleEveryItem(t *testing.T, database *Store) {
	t.Helper()
	for range 5 {
		settleItems(t, database)
		if len(readerStrings(t, database.Pool, `select repo from pull_request_item_claim_marks`)) == 0 {
			return
		}
	}
	t.Fatal("marks on pull requests stand after five passes")
}

// unsettledRule is the login's rule for the table by its targets, with or without the condition on unsettled claims.
func unsettledRule(t *testing.T, name string, condition bool) string {
	t.Helper()
	rule, err := RowSecurityTargetPredicate(RowSecurityClasses, name, "", RowSecurityViewer{
		Projects: "array(select home.key from public.projects home where home.visibility = 'public')", Open: "false", Parties: "array[]::text[]", Anonymous: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if condition {
		rule += RowSecurityClasses.readerSettledPredicate(name, name, func(column string) string { return pgx.Identifier{name, column}.Sanitize() })
	}
	return rule
}
