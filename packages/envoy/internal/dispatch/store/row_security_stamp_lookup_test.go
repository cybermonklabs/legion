package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// writtenRowValue is a value in an index condition that comes from the written row: one of its columns, a subquery on
// it, or a column of a list that the row holds.
var writtenRowValue = regexp.MustCompile(`(?:\(\$1\)|\b[a-z_][a-z0-9_]*)\."?([a-z_]+)"?|\(InitPlan \d+\)`)

// searchesEachRepository is whether plan searches the key of delivery_runs by the run alone. The key starts with the
// repository, which a stamp compares in lower case, so PostgreSQL skips from one repository to the next. The search is as
// long as the list of repositories that have runs, and a deployment has few.
func searchesEachRepository(t *testing.T, plan json.RawMessage) bool {
	t.Helper()
	return slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool {
		return scan.Index == "delivery_runs_pkey" && strings.HasPrefix(scan.Cond, "(run_id = ")
	})
}

// unsearchedStampReads plans each read of a source by the stamp of child, as the stamp reads it, and describes those
// that no index serves with a value of the written row. A repository alone names one row of repo_projects, and one of
// projects, whose key a change of the delivery log holds in the same column. It names most rows of any other table.
func unsearchedStampReads(t *testing.T, planner propagationPlanner, classes RowSecurityList, child string) (planned int, problems []string) {
	t.Helper()
	sources, err := classes.stampSourcePlan(child)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		plan := explaintest.GenericPlan(t, t.Context(), planner.session, "stamp_lookup",
			"select p.* from (select ($1).*) t, public."+source.Table+" p where "+source.Join,
			[]string{"public." + child}, []string{"null"}, "set local enable_seqscan = off")
		if source.Table == "delivery_runs" && slices.Contains([]string{"delivery_changes", "deploys"}, child) && searchesEachRepository(t, plan) {
			continue
		}
		broad := []string{"repo"}
		if source.Table == "repo_projects" || source.Table == "projects" {
			broad = nil
		}
		for _, problem := range planner.unsearched(t, plan, "p", writtenRowValue, broad...) {
			problems = append(problems, fmt.Sprintf("%s reads %s on %s: %s", child, source.Table, source.Join, problem))
		}
	}
	return len(sources), problems
}

// plantRepositoryRows gives the planner a reason to prefer an index on a number, a run or a commit to one on the
// repository alone, or on the repository that a head is read through: on an empty table, both cost the same. The commits
// of the items lie in many repositories, because with one PostgreSQL skips over the repository and searches one index
// where the stamp has two.
func plantRepositoryRows(t *testing.T, database *Store) {
	t.Helper()
	for _, planted := range []struct{ table, rows string }{
		{"pull_request_heads", `(repo, number, head_sha, state, read_via) select 'acme/planted', n, md5(n::text), 'open', 'acme/fork'`},
		{"pull_request_former_heads", `(repo, number, head_sha) select 'acme/planted', n, md5('former ' || n)`},
		{"pull_request_items", `(repo, number) select 'acme/planted', n`},
		{"pull_request_item_heads", `(repo, number, head_sha, head_ref, read_via) select 'acme/planted-' || n % 200, n, md5(n::text), 'work', 'acme/fork'`},
		{"merge_bot_stagings", `(repo, id, group_id, base_sha, members, commits, ended_at)
			select 'acme/planted', md5(n::text)::uuid, md5(n::text)::uuid, '', '[]', '[]', now()`},
		{"delivery_pull_requests", `(repo, number, title, url, author) select 'acme/planted', n, '', '', ''`},
		{"delivery_runs", `(repo, run_id, kind, head_sha, head_commit_at, started_at, url)
			select 'acme/planted', n, 'deploy', md5(n::text), now(), now(), ''`},
	} {
		changeRow(t, database, fmt.Sprintf(`alter table %[1]s disable trigger user;
			insert into %[1]s %[2]s from generate_series(1, 2000) n;
			alter table %[1]s enable trigger user;
			analyze %[1]s`, planted.table, planted.rows))
	}
}

// The edges of a table that no migration has given its keys yet are judged too, so that the migration which does so
// finds them ready.
func TestEveryStampFindsItsSourcesByAnIndex(t *testing.T) {
	t.Parallel()
	classes := maps.Clone(RowSecurityClasses)
	for name, table := range classes {
		table.Unkeyed = false
		classes[name] = table
	}
	database := openTestStore(t)
	plantRepositoryRows(t, database)
	planner := newPropagationPlanner(t, database)
	planned := 0
	for _, child := range slices.Sorted(maps.Keys(classes)) {
		if table := classes[child]; table.View || table.PartitionOf != "" {
			continue
		}
		reads, problems := unsearchedStampReads(t, planner, classes, child)
		planned += reads
		for _, problem := range problems {
			t.Error(problem)
		}
	}
	if planned == 0 {
		t.Fatal("no stamp reads a source")
	}
	t.Logf("planned %d reads", planned)
}

// The primary key of comment_deliveries starts with the comment, so a search by its second column reads all of it. The
// index on a pull request's head starts with the repository, so a search by that alone reads the whole repository.
func TestAStampReadThatNoIndexServesIsFound(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plantRepositoryRows(t, database)
	planner := newPropagationPlanner(t, database)
	for _, read := range []struct{ child, source, on string }{
		{"events", "artifact_versions", "p.artifact_id::text = t.payload ->> 'artifact_id' and p.number::text = t.payload ->> 'version'"},
		{"events", "comment_deliveries", "p.comment_id::text = t.payload ->> 'comment_id' and p.target = t.payload ->> 'target'"},
		{"delivery_changes", "delivery_runs", "lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref"},
		{"delivery_changes", "delivery_pull_requests", "lower(p.repo) = lower(t.repo) and p.number::text = t.ref"},
		{"ci_check_runs", "pull_request_heads", `lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
			or exists (select 1 from public.pull_request_former_heads former where former.number = p.number and former.head_sha = t.head_sha))`},
	} {
		classes := RowSecurityList{
			read.child:  {Class: RowSecurityLink, Parents: from{rowOf(read.source, read.on)}},
			read.source: {Class: RowSecurityProject},
		}
		if reads, problems := unsearchedStampReads(t, planner, classes, read.child); reads != 1 || len(problems) != 1 {
			t.Errorf("%d of %d reads of %s by %s have no index, want the one read: %v", len(problems), reads, read.source, read.child, problems)
		}
	}
}

// TestARunIsSearchedInEachRepositoryHoweverManyRunsItHas holds the bound of searchesEachRepository: two searches of the
// index for each repository, one for the run and one for the repository after it.
func TestARunIsSearchedInEachRepositoryHoweverManyRunsItHas(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const repositories = 20
	planted := 0
	for _, runs := range []int{500, 2000} {
		changeRow(t, database, fmt.Sprintf(`alter table delivery_runs disable trigger user;
			insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url)
				select 'acme/planted-' || repository, run, 'deploy', md5(repository || ' ' || run), now(), now(), ''
				from generate_series(1, %d) repository, generate_series(%d, %d) run;
			alter table delivery_runs enable trigger user;
			analyze delivery_runs`, repositories, planted+1, runs))
		planted = runs
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), "set local enable_seqscan = off"); err != nil {
			t.Fatal(err)
		}
		plan := readNames(t, tx, `explain (analyze, costs off, timing off) select p.* from delivery_runs p
			where lower(p.repo) = lower('acme/planted-7') and p.run_id = 250`)
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		searches := 0
		for _, line := range plan {
			if count, found := strings.CutPrefix(strings.TrimSpace(line), "Index Searches: "); found {
				if searches, err = strconv.Atoi(count); err != nil {
					t.Fatal(err)
				}
			}
		}
		if searches == 0 || searches > 2*repositories+2 {
			t.Errorf("with %d runs in each of %d repositories a run is found by %d searches of the index, want at most %d:\n%s",
				runs, repositories, searches, 2*repositories+2, strings.Join(plan, "\n"))
		}
	}
}

func TestATypedComparisonFindsWhatItsTextFindsAndRefusesNoWord(t *testing.T) {
	t.Parallel()
	const id = "0a1b2c3d-0000-4000-8000-00000000abcd"
	database := openTestStore(t)
	words := []string{id, "0A1B2C3D-0000-4000-8000-00000000ABCD", "{" + id + "}", "0a1b2c3d00004000800000000000abcd", id + " ", id + "\n", "0a1b2c3d",
		"0", "-0", "+1", "01", "1", " 1", "1\n", "-1", "1.0", "1e0", "2147483647", "-2147483648", "2147483648", "99999999999999999999", "", "null", `{"a":1}`}
	for _, column := range []struct {
		name, held, on string
		found          int
	}{
		{"uuid", "(values ('" + id + "'::uuid)) p(v)", uuidNamed("v", "t.word"), 1},
		{"integer", "(values (0), (1), (-1), (2147483647), (-2147483648)) p(v)", numberNamed("v", "t.word"), 5},
	} {
		var byText, byBoth int
		if err := database.Pool.QueryRow(t.Context(), "select count(*) filter (where p.v::text = t.word), count(*) filter (where "+column.on+
			") from "+column.held+", unnest($1::text[]) t(word)", words).Scan(&byText, &byBoth); err != nil {
			t.Fatalf("compare a %s with each word: %v", column.name, err)
		}
		if byText != column.found || byBoth != column.found {
			t.Errorf("a %s is found by %d words as text and by %d with its type, want %d", column.name, byText, byBoth, column.found)
		}
	}
}
