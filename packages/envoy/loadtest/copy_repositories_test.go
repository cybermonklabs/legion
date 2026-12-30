package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func writeRepoRuleSource(t *testing.T, ctx context.Context, database *store.Store) []string {
	t.Helper()
	const actor = `{"kind":"user","id":"alice"}`
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('RPUB', 'Public', 'alice', 'public'), ('RPRIV', 'Private', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('RPUB-1', 'RPUB', 1, 'Public', 'todo', '` + actor + `'::jsonb, 'a'),
			('RPRIV-1', 'RPRIV', 1, 'Private', 'todo', '` + actor + `'::jsonb, 'a'),
			('RPRIV-2', 'RPRIV', 2, 'Private', 'todo', '` + actor + `'::jsonb, 'b')`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('RPRIV-1', 'RPRIV', 'spec', 'spec.md', 'doc', '` + actor + `'::jsonb)`,
		`insert into repo_projects (repo, project, created_by) values ('rpriv-org/mapped', 'RPRIV', '` + actor + `'::jsonb)`,
		`insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, results)
			values ('rpriv-org/checks', 1, 1, 'RPRIV', '.github/workflows/check.yaml', 'pull_request', repeat('a', 40), 'recorded', 0)`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return []string{"RPRIV"}
}

// TestEachRepositoryColumnOfAPrivateRowMakesItsRepositoryPrivate writes, in a private row of each
// kept table whose rule names the row's project or issue (repoOwnerRow), a repository of its own
// into each of its repository columns (RepoCols), read from copyRules, the test adding a private row
// where the table holds none: after the repository rule no table holds any of them, so each column
// makes the repository it names private on its own.
func TestEachRepositoryColumnOfAPrivateRowMakesItsRepositoryPrivate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	private := writeRepoRuleSource(t, ctx, database)
	s := readOwnedSchema(t, ctx, database)

	type planted struct{ table, column, repo string }
	var plants []planted
	tables := slices.Sorted(maps.Keys(copyRules))
	slices.SortStableFunc(tables, func(a, b string) int {
		first := func(name string) bool { return name == "issues" || name == "projects" }
		switch {
		case first(a) && !first(b):
			return -1
		case first(b) && !first(a):
			return 1
		}
		return 0
	})
	for n, table := range tables {
		rule := copyRules[table]
		if (rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal) || len(rule.RepoCols) == 0 {
			continue
		}
		_, where := repoOwnerRow(rule)
		if where == "" {
			continue
		}
		var held int
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf("select count(*) from %s t where %s", quoteIdent(table), where), private).Scan(&held); err != nil {
			t.Fatalf("count the private rows of %s: %v", table, err)
		}
		if held == 0 {
			if err := insertPrivateParents(ctx, database, s, table, private, "planted", "planted-org/planted", n); err != nil {
				t.Fatalf("add the private parents of a row of %s: %v", table, err)
			}
			if err := insertPrivateRow(ctx, database, s, table, holdsNoProjectText(rule), private, "RPRIV-1", "planted", "planted-org/planted", n); err != nil {
				t.Fatalf("add a private row to %s: %v", table, err)
			}
		}
		for _, col := range rule.RepoCols {
			repo := strings.ToLower(fmt.Sprintf("own%d-org/%s-%s", n, table, col))
			if _, err := database.Pool.Exec(ctx, fmt.Sprintf("update %s t set %s = $2 where %s", quoteIdent(table), quoteIdent(col), where), private, repo); err != nil {
				t.Fatalf("name %s in %s.%s: %v", repo, table, col, err)
			}
			plants = append(plants, planted{table, col, repo})
		}
	}
	if len(plants) == 0 {
		t.Fatal("no kept table's rule names its rows' owner and a repository column, so the test plants nothing")
	}
	for _, p := range plants {
		var held bool
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf("select exists (select 1 from %s where %s = $1)", quoteIdent(p.table), quoteIdent(p.column)), p.repo).Scan(&held); err != nil || !held {
			t.Fatalf("UNKNOWN: %s.%s does not hold %s after the test wrote it (%v), so the test proves nothing of it", p.table, p.column, p.repo, err)
		}
	}

	if _, err := scrubPrivateRepositories(ctx, database, private, 7, nil); err != nil {
		t.Fatalf("scrubPrivateRepositories: %v", err)
	}
	dump := strings.ToLower(dumpDataAsCopy(t, ctx, database))
	for _, p := range plants {
		if strings.Contains(dump, p.repo) {
			t.Errorf("%s.%s: a private row names %s, and the copy still holds it", p.table, p.column, p.repo)
		}
	}
}

// TestARowOfNoOwnerIsNoPublicOwnerOfARepository names one repository in a private issue and in a
// pull request of no issue, and another in a private and a public issue: the first is private,
// since a row that names no project or issue shows production no owner, and the copy holds it
// nowhere; the second stays wherever it stands, since a public owner names it.
func TestARowOfNoOwnerIsNoPublicOwnerOfARepository(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	private := writeRepoRuleSource(t, ctx, database)
	for _, stmt := range []string{
		`update issues set repo = 'orphan-org/secret' where key = 'RPRIV-1'`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url)
			values ('orphan-org/secret', 3, 'deadbeef', 'feat', 'main', 'open', 'A pull request of no issue', 'https://github.com/orphan-org/secret/pull/3')`,
		`update issues set repo = 'shared-org/app' where key in ('RPRIV-2', 'RPUB-1')`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := scrubPrivateRepositories(ctx, database, private, 7, nil); err != nil {
		t.Fatalf("scrubPrivateRepositories: %v", err)
	}
	dump := strings.ToLower(dumpDataAsCopy(t, ctx, database))
	if strings.Contains(dump, "orphan-org/secret") {
		t.Error("orphan-org/secret, which a private issue and a pull request of no issue name, is still in the copy: the row of no owner counted as a public owner")
	}
	var shared int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where repo = 'shared-org/app'`).Scan(&shared); err != nil {
		t.Fatal(err)
	}
	if shared != 2 {
		t.Errorf("shared-org/app, which a public issue names, stands in %d issues after the rule, want the 2 that named it", shared)
	}
}

// TestEachPullRequestKeepsItsOneRowWhateverItsRepositorysCase writes two pull requests of a private
// repository, each in another spelling, and one of a public repository that shares a number with
// them. The server holds one row for a pull request whatever the case of its repository. The scrub
// gives both spellings one made-up name and leaves the public row, so no two rows meet.
func TestEachPullRequestKeepsItsOneRowWhateverItsRepositorysCase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	private := writeRepoRuleSource(t, ctx, database)
	if _, err := database.Pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, issue_key)
		select repo, number, 'deadbeef', 'feat', 'main', 'open', 'A pull request', 'https://github.com/' || repo || '/pull/' || number, issue
		from (values ('Priv-Org/Secret-App', 7, 'RPRIV-1'), ('priv-org/secret-app', 8, 'RPRIV-1'), ('Pub-Org/App', 7, 'RPUB-1')) held (repo, number, issue)`); err != nil {
		t.Fatal(err)
	}
	if _, err := scrubPrivateRepositories(ctx, database, private, 7, nil); err != nil {
		t.Fatalf("scrubPrivateRepositories: %v", err)
	}
	var got []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(repo || '#' || number order by number, repo like 'private-%' desc) from pull_request_heads`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	image := copyRepositoryImage(7, "priv-org/secret-app", 0)
	if want := []string{image + "#7", "Pub-Org/App#7", image + "#8"}; !slices.Equal(got, want) {
		t.Errorf("the copy holds the pull requests %v, want %v", got, want)
	}
	var unique int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pg_index where indrelid = 'pull_request_heads'::regclass and indisunique and indisvalid
		and pg_get_indexdef(indexrelid) like '%(lower(repo), number)'`).Scan(&unique); err != nil {
		t.Fatal(err)
	}
	if unique != 1 {
		t.Errorf("%d valid unique indexes hold one row for each pull request whatever its repository's case, want 1", unique)
	}
}

// TestTheRepositoryRuleRenamesEveryFormOfAPrivateRepository names a private issue's repository in
// public comments, in each form a text holds a repository in, and in names that only begin like
// it: each form is renamed, in a text column as in a JSON one and past 2,048 bytes, and each other
// name stays as it was.
func TestTheRepositoryRuleRenamesEveryFormOfAPrivateRepository(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	private := writeRepoRuleSource(t, ctx, database)
	if _, err := database.Pool.Exec(ctx, `update issues set repo = 'priv-org/secret-app' where key = 'RPRIV-1'`); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("filler words ", 200) + "then priv-org/secret-app#9"
	renamed := []string{
		"priv-org/secret-app",
		"see https://github.com/priv-org/secret-app/pull/7 first",
		"git@github.com:priv-org/secret-app.git",
		"fixed in priv-org/secret-app#42",
		"built at priv-org/secret-app@0123abc",
		"(see priv-org/secret-app.)",
		"PRIV-ORG/Secret-App, in capitals",
		long,
	}
	kept := []string{
		"priv-org/secret-apps",
		"xpriv-org/secret-app",
		"priv-org/secret-app-two",
	}
	ids := map[string]string{}
	for _, body := range append(slices.Clone(renamed), kept...) {
		var id string
		if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body, anchor)
			values ('RPUB-1', '{"kind":"user","id":"alice"}'::jsonb, $1, jsonb_build_object('quote', $1::text)) returning id::text`, body).Scan(&id); err != nil {
			t.Fatalf("write the public comment %.60q: %v", body, err)
		}
		ids[body] = id
	}
	if _, err := scrubPrivateRepositories(ctx, database, private, 7, nil); err != nil {
		t.Fatalf("scrubPrivateRepositories: %v", err)
	}
	read := func(before string) (body, quote string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select body, anchor->>'quote' from comments where id = $1::uuid`, ids[before]).Scan(&body, &quote); err != nil {
			t.Fatalf("read the comment written as %.60q: %v", before, err)
		}
		return body, quote
	}
	for _, before := range renamed {
		body, quote := read(before)
		for column, got := range map[string]string{"body": body, "anchor's quote": quote} {
			if strings.Contains(strings.ToLower(got), "priv-org/secret-app") {
				t.Errorf("the %s written as %.60q (%d bytes) still names the private repository: %.80q", column, before, len(before), got)
			}
		}
	}
	for _, before := range kept {
		if body, quote := read(before); body != before || quote != before {
			t.Errorf("the comment %q names no private repository, and the rule changed it to %q and its quote to %q", before, body, quote)
		}
	}
}

// TestTheRepositoryRuleReadsEachColumnByItsType adds to comments, a kept table, a column of each
// type that can hold a repository's name (varchar, text[], jsonb[], bytea) and one of an enum whose
// label is the private repository, and names that repository in each of a public comment: every
// column whose type holds text is renamed, and the enum, whose labels the schema fixes, is left.
func TestTheRepositoryRuleReadsEachColumnByItsType(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	private := writeRepoRuleSource(t, ctx, database)
	for _, stmt := range []string{
		`update issues set repo = 'priv-org/secret-app' where key = 'RPRIV-1'`,
		`create type planted_repo_label as enum ('priv-org/secret-app', 'other')`,
		`alter table comments add column planted_label planted_repo_label, add column planted_name varchar(200),
			add column planted_names text[], add column planted_notes jsonb[], add column planted_blob bytea`,
		`insert into comments (issue_key, author, body, planted_label, planted_name, planted_names, planted_notes, planted_blob)
			values ('RPUB-1', '{"kind":"user","id":"alice"}'::jsonb, 'typed', 'priv-org/secret-app', 'priv-org/secret-app',
				array['a', 'priv-org/secret-app#1'], array[jsonb_build_object('repo', 'priv-org/secret-app')],
				convert_to('in priv-org/secret-app', 'UTF8'))`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := scrubPrivateRepositories(ctx, database, private, 7, nil); err != nil {
		t.Fatalf("scrubPrivateRepositories: %v", err)
	}
	var label, name, names, notes, blob string
	if err := database.Pool.QueryRow(ctx, `select planted_label::text, planted_name, planted_names::text, planted_notes::text,
		convert_from(planted_blob, 'UTF8') from comments where body = 'typed'`).Scan(&label, &name, &names, &notes, &blob); err != nil {
		t.Fatal(err)
	}
	if label != "priv-org/secret-app" {
		t.Errorf("the enum column holds %q after the rule, want its label as it was", label)
	}
	for column, value := range map[string]string{"varchar": name, "text[]": names, "jsonb[]": notes, "bytea": blob} {
		if strings.Contains(value, "priv-org/secret-app") {
			t.Errorf("the %s column still names the private repository: %q", column, value)
		}
	}
}

// TestTheRepositoryRuleRefusesACompositeColumnByName adds to comments a column of a composite type
// that holds a repository: the rule cannot read its fields, so the copy stops naming the column
// rather than leave what it holds.
func TestTheRepositoryRuleRefusesACompositeColumnByName(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	private := writeRepoRuleSource(t, ctx, database)
	for _, stmt := range []string{
		`update issues set repo = 'priv-org/secret-app' where key = 'RPRIV-1'`,
		`create type planted_repo_pair as (repo text, number integer)`,
		`alter table comments add column planted_pair planted_repo_pair`,
		`insert into comments (issue_key, author, body, planted_pair)
			values ('RPUB-1', '{"kind":"user","id":"alice"}'::jsonb, 'paired', row('priv-org/secret-app', 4)::planted_repo_pair)`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_, err := scrubPrivateRepositories(ctx, database, private, 7, nil)
	if err == nil || !strings.Contains(err.Error(), "comments.planted_pair") {
		t.Fatalf("the repository rule over a composite column answered %v, want a refusal naming comments.planted_pair", err)
	}
}
