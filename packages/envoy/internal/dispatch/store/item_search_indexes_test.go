package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A key of unlike words that PostgreSQL can't press into one index entry.
const longIssueKey = `(select string_agg(md5(n::text), '') from generate_series(1, 400) n)`

func TestAPullRequestIsFoundThroughTheSearchKeyIndexesByEachKeyThatItsRowNames(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.RuntimeParams["enable_seqscan"] = "off" })
	const (
		index    = "delivery_pull_requests_search_keys"
		required = "title, url, author, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys"
		values   = "'', '', '', '{}', '{}', '{}', '{}'"
	)
	keys := []string{
		"item_claim_issue_keys", "attribution_title_keys", "attribution_branch_keys", "attribution_commit_keys",
		"attribution_body_trailer_keys", "attribution_commit_trailer_keys", "attribution_title_only_keys",
	}
	changeRow(t, database, fmt.Sprintf(`insert into delivery_pull_requests (repo, number, %s) values ('acme/widgets', 1, %s)`, required, values))
	search := fmt.Sprintf(`select number from public.delivery_pull_requests where public.item_search_hashes(%s) && public.item_search_hashes(array[%%s])`,
		strings.Join(keys, " || "))
	if plan := explainWithoutSeqScan(t, database, fmt.Sprintf(search, "'CORE-1'")); !strings.Contains(plan, index) {
		t.Errorf("the search does not read %s:\n%s", index, plan)
	}
	for at, column := range keys {
		key := fmt.Sprintf("'CORE-%d'", at+1)
		changeRow(t, database, fmt.Sprintf(`insert into delivery_pull_requests (repo, number, %s) values ('acme/widgets', %d, %s)`,
			required, at+2, values))
		changeRow(t, database, fmt.Sprintf(`update delivery_pull_requests set %s = array[%s, %s] where number = %d`, column, key, longIssueKey, at+2))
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
}

func numbersFrom(first, last int) []int32 {
	var numbers []int32
	for n := first; n <= last; n++ {
		numbers = append(numbers, int32(n))
	}
	return numbers
}
