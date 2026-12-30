package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A key of unlike words that PostgreSQL can't press into one index entry.
const longIssueKey = `(select string_agg(md5(n::text), '') from generate_series(1, 400) n)`

func TestAPullRequestIsFoundThroughTheSearchKeyIndexesByEachKeyThatItsRowNames(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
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
					tx, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(t.Context())
					if _, err := tx.Exec(t.Context(), "set local enable_seqscan = off"); err != nil {
						t.Fatal(err)
					}
					rows, err := tx.Query(t.Context(), fmt.Sprintf(search, asked)+" order by number")
					if err != nil {
						t.Fatal(err)
					}
					found, err := pgx.CollectRows(rows, pgx.RowTo[int32])
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(found, want) {
						t.Errorf("a search for %.20s finds %v through %s, want %v", asked, found, column, want)
					}
				}
			}
		})
	}
}

func numbersFrom(first, last int) []int32 {
	var numbers []int32
	for n := first; n <= last; n++ {
		numbers = append(numbers, int32(n))
	}
	return numbers
}
