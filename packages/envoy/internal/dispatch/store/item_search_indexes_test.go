package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A key of unlike words that PostgreSQL can't press into one index entry.
const longIssueKey = `(select string_agg(md5(n::text), '') from generate_series(1, 400) n)`

func TestAPullRequestIsFoundThroughTheSearchKeyIndexesByEachKeyThatItsRowNames(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.RuntimeParams["enable_seqscan"] = "off" })
	for _, table := range []struct {
		name, index, required, values string
		keys                          []string
	}{
		{
			name: "pull_request_heads", index: "pull_request_heads_search_keys", required: "head_sha, state", values: "'abc', 'open'",
			keys: []string{"item_claim_issue_keys", "commit_keys", "commit_trailer_keys"},
		},
		{
			name: "delivery_pull_requests", index: "delivery_pull_requests_search_keys",
			required: "title, url, author, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys",
			values:   "'', '', '', '{}', '{}', '{}', '{}'",
			keys: []string{
				"item_claim_issue_keys", "attribution_title_keys", "attribution_branch_keys", "attribution_commit_keys",
				"attribution_body_trailer_keys", "attribution_commit_trailer_keys", "attribution_title_only_keys",
			},
		},
	} {
		t.Run(table.name, func(t *testing.T) {
			changeRow(t, database, fmt.Sprintf(`insert into %s (repo, number, %s) values ('acme/widgets', 1, %s)`, table.name, table.required, table.values))
			search := fmt.Sprintf(`select number from public.%s where public.item_search_hashes(%s) && public.item_search_hashes(array[%%s])`,
				table.name, strings.Join(table.keys, " || "))
			if plan := explainWithoutSeqScan(t, database, fmt.Sprintf(search, "'CORE-1'")); !strings.Contains(plan, table.index) {
				t.Errorf("the search does not read %s:\n%s", table.index, plan)
			}
			for at, column := range table.keys {
				key := fmt.Sprintf("'CORE-%d'", at+1)
				changeRow(t, database, fmt.Sprintf(`insert into %s (repo, number, %s) values ('acme/widgets', %d, %s)`,
					table.name, table.required, at+2, table.values))
				changeRow(t, database, fmt.Sprintf(`update %s set %s = array[%s, %s] where number = %d`, table.name, column, key, longIssueKey, at+2))
				for asked, want := range map[string][]int32{key: {int32(at + 2)}, longIssueKey: numbersFrom(2, at+2)} {
					rows, err := database.Pool.Query(t.Context(), fmt.Sprintf(search, asked))
					if err != nil {
						t.Fatal(err)
					}
					found, err := pgx.CollectRows(rows, pgx.RowTo[int32])
					if err != nil {
						t.Fatal(err)
					}
					slices.Sort(found)
					if !slices.Equal(found, want) {
						t.Errorf("a search for %.20s finds %v through %s, want %v", asked, found, column, want)
					}
				}
			}
		})
	}
}

func TestTheSearchKeyMigrationsPassOverTheirFunctionAndIndexWhereBothStand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(ctx, `create table public.pull_request_heads (item_claim_issue_keys text[], commit_keys text[], commit_trailer_keys text[])`); err != nil {
		t.Fatalf("create the table of the index: %v", err)
	}
	set := fstest.MapFS{}
	for _, name := range []string{"migrations/20261229080131_item_search_hashes.up.sql", "migrations/20261229080707_pull_request_heads_search_keys.up.sql"} {
		sql, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %s before the release: %v", name, err)
		}
		set[name] = &fstest.MapFile{Data: sql}
	}
	standing := func() string {
		var found string
		if err := database.Pool.QueryRow(ctx, `select format('function %s: %s; index %s, valid %s', p.oid, p.prosrc, i.indexrelid::oid, i.indisvalid)
			from pg_proc p, pg_index i where p.oid = 'public.item_search_hashes(text[])'::regprocedure
				and i.indexrelid = 'public.pull_request_heads_search_keys'::regclass`).Scan(&found); err != nil {
			t.Fatalf("read the function and the index: %v", err)
		}
		return found
	}
	before := standing()
	if err := database.MigrateSet(ctx, set); err != nil {
		t.Fatalf("run the release's migrations: %v", err)
	}
	if after := standing(); after != before || !strings.HasSuffix(after, "valid t") {
		t.Errorf("the release leaves %s, want what stood before it, valid: %s", after, before)
	}
	var recorded int
	if err := database.Pool.QueryRow(ctx, `select count(*) from schema_migrations where version in (20261229080131, 20261229080707)`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 2 {
		t.Errorf("the release records %d of its 2 migrations", recorded)
	}
}

func numbersFrom(first, last int) []int32 {
	var numbers []int32
	for n := first; n <= last; n++ {
		numbers = append(numbers, int32(n))
	}
	return numbers
}
