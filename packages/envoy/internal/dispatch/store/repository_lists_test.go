package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
)

// respelled gives each kind of link old spellings of its repository, and a link that is no GitHub address.
const respelled = `
	update pull_request_heads set repo = upper(repo) || '.git' where number % 3 = 0;
	update pull_request_closes set repo = upper(repo) || '.git' where number % 3 = 0;
	update delivery_pull_requests set repo = initcap(repo) where number % 3 = 1;
	update check_results set commit_repo = initcap(commit_repo) || '.git' where commit_repo is not null;
	update issues set repo = initcap(repo) || '.GIT' where repo is not null;
	insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ('HUSH', 'Acme/Respelled.git', 'main', 1, '{}');
	insert into issue_external_links (issue_key, url, kind) values
		('HUSH-1', ' HTTPS://me@www.GitHub.com:443/Acme/By-Port.git?tab=readme', 'url'),
		('HUSH-1', 'https://github.com/acme/of-a-page#a/b/c', 'url'),
		('HUSH-1', 'https://gitlab.com/acme/elsewhere', 'url'),
		('HUSH-1', 'see https://github.com/acme/in-words', 'url')`

func openNamedRepositories(t *testing.T) (*Store, *storedrowstest.World) {
	t.Helper()
	database := openTestStore(t)
	world, err := storedrowstest.Seed(t.Context(), database.Pool, storedrowstest.Shares...)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), "set local session_replication_role = replica;"+respelled)
		return err
	}); err != nil {
		t.Fatalf("respell the repositories: %v", err)
	}
	return database, world
}

// TestTheRepositoryListsAreTheNamesOfTheHiddenProjects compares the lists, which search indexes, with a plain read of
// every link.
func TestTheRepositoryListsAreTheNamesOfTheHiddenProjects(t *testing.T) {
	t.Parallel()
	database, world := openNamedRepositories(t)
	const bare = `regexp_replace(repository, '\.git$', '')`
	named := "select " + bare + " from naming where project <> all($1)"
	for _, reader := range []struct {
		name, sees string
		none       bool
	}{
		{"who sees every project", "select key from projects", true},
		{"who does not see HUSH", "select key from projects where key <> 'HUSH'", false},
		{"who does not see OPEN", "select key from projects where key <> 'OPEN'", false},
		{"who sees no project", "select key from projects where false", false},
	} {
		inRolledBack(t, database, func(tx pgx.Tx) {
			strs := func(query string, args ...any) []string {
				t.Helper()
				var found []string
				if err := tx.QueryRow(t.Context(), "select array("+query+")", args...).Scan(&found); err != nil {
					t.Fatalf("%s: %v", query, err)
				}
				return found
			}
			sees := strs(reader.sees)
			if err := SetViewer(t.Context(), tx, Viewer{Sees: sees, Open: true}); err != nil {
				t.Fatal(err)
			}
			want := map[string][]string{
				viewerHiddenNamedRepositories: strs("with "+RepositoryNamingSQL("")+" select distinct name from ("+named+") names (name) order by name", sees),
				viewerClosedRepositories: strs("with "+RepositoryNamingSQL("")+", "+RepositoryOpeningSQL("")+" select name from ("+named+
					" except select "+bare+" from opening where project = any($1)) names (name) order by name", sees),
			}
			given := map[string]string{
				viewerHiddenNamedRepositories: HiddenNamedRepositoriesSQL("$1::text[]", "true"),
				viewerClosedRepositories:      ClosedRepositoriesSQL("$1::text[]", "true"),
			}
			for _, name := range viewerRepositoryLists {
				if (len(want[name]) == 0) != reader.none {
					t.Errorf("for a reader %s a plain read finds %v for %s, which shows nothing", reader.name, want[name], name)
				}
				if got := strs("select unnest(public." + name + "()) order by 1"); !slices.Equal(got, want[name]) {
					t.Errorf("for a reader %s %s is %v, want %v", reader.name, name, got, want[name])
				}
				if got := strs("select unnest("+given[name]+") order by 1", sees); !slices.Equal(got, want[name]) {
					t.Errorf("for a receiver %s the text of %s gives %v, want %v", reader.name, name, got, want[name])
				}
				if reader.name != "who does not see HUSH" {
					continue
				}
				for repo, link := range world.NamedBy {
					if !slices.Contains(want[name], repo) {
						t.Errorf("a plain read leaves %s, which HUSH alone names by %s, out of %s: %v", repo, link, name, want[name])
					}
				}
			}
			asked := strs("with " + RepositoryNamingSQL("") + " select distinct " + bare + " from naming union select unnest(array['acme/elsewhere', 'acme/in-words']) order by 1")
			got := strs("select asked.repo from unnest($1::text[]) asked (repo) cross join (select array(select key from projects where key <> all($2)) as keys offset 0) hidden where "+
				RepositoryNamedByHiddenSQL("array[asked.repo, asked.repo || '.git']", "hidden.keys")+" order by 1", asked, sees)
			if !slices.Equal(got, want[viewerHiddenNamedRepositories]) {
				t.Errorf("for a reader %s hidden projects name %v of %v, want %v", reader.name, got, asked, want[viewerHiddenNamedRepositories])
			}
		})
	}
}

// TestTheKeyOfAnIssueNamesItsProject holds what issueProject rests on for each column that it reads.
func TestTheKeyOfAnIssueNamesItsProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var held bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_trigger
			where tgrelid = 'public.issues'::regclass and tgname = 'issues_key_has_project_prefix' and tgenabled = 'A')`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Error("no trigger holds the key of an issue to its project, so the repository lists may take an issue for another project's")
	}
	read := regexp.MustCompile(`split_part\(\w+\.(\w+), '-', 1\)`)
	var columns []string
	for _, link := range repositoryNamings {
		column := read.FindStringSubmatch(link.project)
		if column == nil {
			continue
		}
		table, _, _ := strings.Cut(link.rows, " ")
		columns = append(columns, table+"."+column[1])
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_constraint k join pg_attribute a on a.attrelid = k.conrelid and k.conkey = array[a.attnum]
				where k.contype = 'f' and k.convalidated and k.conrelid = $1::regclass and k.confrelid = 'public.issues'::regclass and a.attname = $2)`,
			table, column[1]).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if !held {
			t.Errorf("%s.%s is no foreign key of issues, so its text may name a project that no issue is in", table, column[1])
		}
	}
	if len(columns) < 5 {
		t.Errorf("the lists take a project from the keys in %v, fewer columns than this test is for", columns)
	}
}

// manyNamings gives each large table 3,000 rows in five repositories. HUSH holds the first of the 1,000 issues, and the
// projects OPENA to OPENY share the others. Among a handful of projects the planner expects hardly an issue outside HUSH,
// so it reads every issue of a repository to find one. The merge bot's empty tables are analysed too: the planner takes
// one that never was for hundreds of rows, and reading 1,000 issues whole is cheaper than so many searches.
const manyNamings = `
	set local session_replication_role = replica;
	insert into projects (key, name, default_assignee, visibility)
		select 'OPEN' || chr(65 + n), 'Open', 'alice', 'public' from generate_series(0, 24) n union all values ('HUSH', 'Hush', 'alice', 'private');
	insert into issues (key, project_key, number, title, created_by, rank, repo)
		select p.key || '-' || n, p.key, n, 'Issue', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0'), 'acme/repo-' || n %% 5
		from generate_series(1, 1000) n cross join lateral (select case when n <= %[1]d then 'HUSH' else 'OPEN' || chr(65 + n %% 25) end as key) p;
	create temp table numbered on commit drop as select key, row_number() over (order by md5(key)) as n from issues;
	insert into pull_request_heads (repo, number, head_sha, state, issue_key, read_via)
		select 'acme/repo-' || n %% 5, n, lpad(n::text, 40, '0'), 'merged', (select key from numbered k where k.n = 1 + i.n %% 1000), 'acme/fork-' || n %% 5 from generate_series(1, 3000) i(n);
	insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		select 'acme/repo-' || n %% 5, n, 't', 'u', 'a', (select key from numbered k where k.n = 1 + i.n %% 1000) from generate_series(1, 3000) i(n);
	insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, commit_repo)
		select k.key, k.key, gen_random_uuid(), 'b1', 1, 's', 'tester', lpad(i.n::text, 40, '0'), 'fail', '{"kind":"user","id":"alice"}', 'acme/repo-' || i.n %% 5
		from generate_series(1, 3000) i(n) join numbered k on k.n = 1 + i.n %% 1000;
	insert into issue_external_links (issue_key, url, kind)
		select k.key, 'https://github.com/acme/repo-' || i.n %% 5 || '/pull/' || i.n, 'url' from generate_series(1, 3000) i(n) join numbered k on k.n = 1 + i.n %% 1000;
	set local session_replication_role = origin;
	analyze projects, issues, pull_request_heads, delivery_pull_requests, check_results, issue_external_links,
		merge_window_stack_lending, merge_bot_staging_left, merge_bot_stagings`

// TestTheRepositoryListsSearchTheLargeTables counts the rows that each list reads. A policy asks for a list once in a
// statement, so a list that reads a table whole costs every statement of a reader outside a private project.
func TestTheRepositoryListsSearchTheLargeTables(t *testing.T) {
	t.Parallel()
	// Each of five repositories takes a search for the next one and a search for a project that names it.
	const mostRows = 40
	large := []string{"check_results", "delivery_pull_requests", "issue_external_links", "issues", "pull_request_heads"}
	whole := func(t *testing.T, tx pgx.Tx, name string, hushed int64) (tables []string) {
		t.Helper()
		counts := func() map[string]int64 {
			rows, err := tx.Query(t.Context(), `select held.relname::text, sum(pg_stat_get_xact_tuples_returned(counted.oid))::bigint
				from pg_class held cross join lateral (select held.oid union all select indexrelid from pg_index where indrelid = held.oid) counted
				where held.oid = any($1::text[]::regclass[]::oid[]) group by held.relname`, large)
			if err != nil {
				t.Fatal(err)
			}
			read := map[string]int64{}
			var table string
			var count int64
			if _, err := pgx.ForEachRow(rows, []any{&table, &count}, func() error { read[table] = count; return nil }); err != nil {
				t.Fatal(err)
			}
			return read
		}
		before := counts()
		var names int
		if err := tx.QueryRow(t.Context(), `select cardinality(public.`+name+`())`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		if name == viewerHiddenNamedRepositories && names != 10 {
			t.Errorf("%s holds %d names, want each of the ten repositories", name, names)
		}
		for table, count := range counts() {
			most := int64(mostRows)
			if table == "issues" && name == viewerClosedRepositories {
				// HUSH's issues of a repository stand before the first seen one in the index.
				most += hushed
			}
			if count-before[table] > most {
				tables = append(tables, table)
			}
		}
		slices.Sort(tables)
		return tables
	}
	var sees []string
	for letter := 'A'; letter <= 'Y'; letter++ {
		sees = append(sees, "OPEN"+string(letter))
	}
	for _, hushed := range []int64{50, 500} {
		// A store of its own for each: an index scan also counts the entries that a rolled-back transaction left.
		inRolledBack(t, openTestStore(t), func(tx pgx.Tx) {
			ownerExec(t, tx, fmt.Sprintf(manyNamings, hushed))
			if err := SetViewer(t.Context(), tx, Viewer{Sees: sees, Open: true}); err != nil {
				t.Fatal(err)
			}
			for _, name := range viewerRepositoryLists {
				if tables := whole(t, tx, name, hushed); len(tables) != 0 {
					t.Errorf("where HUSH holds %d of 1,000 issues %s reads more of %v than its searches find", hushed, name, tables)
				}
			}
			for _, control := range []struct{ index, table string }{
				{"pull_request_heads_repo_project", "pull_request_heads"},
				{"issues_repo_project", "issues"},
			} {
				ownerExec(t, tx, "drop index public."+control.index)
				if tables := whole(t, tx, viewerHiddenNamedRepositories, hushed); !slices.Contains(tables, control.table) {
					t.Errorf("without %s the count finds %v, want %s", control.index, tables, control.table)
				}
			}
		})
	}
}
