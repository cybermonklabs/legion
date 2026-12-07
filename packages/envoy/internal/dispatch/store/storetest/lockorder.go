package storetest

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// A test binary that imports this fixture records each advisory-lock take that its traced
// connections are granted when DISPATCH_LOCK_ORDER_RECORD names a directory, as CI's
// dispatch-lock-order job sets it (.github/scripts/dispatch-lock-order.sh). The variable is the
// fixture's, as DISPATCH_TEST_DATABASE_URL is: the server reads its environment only through its
// settings table, so the registry is handed the directory rather than reading it.
func init() {
	advisorystore.RecordTo(os.Getenv(advisorystore.RecordEnv))
}

// RankTrySQL is the registered equal-path statement: the issue-rank row's tried take.
func RankTrySQL() string {
	for _, statement := range advisorystore.IssueRank.Statements {
		if statement.Mode == advisorystore.Tried {
			return statement.SQL()
		}
	}
	return ""
}

// sqlCall matches each function call of a statement and captures the function's name.
var sqlCall = regexp.MustCompile(`\b([a-z_][a-z0-9_]*)\s*\(`)

// rankTryFunction is the one advisory builtin the registered equal-path statement calls, as the
// registry's own classifier names it (advisorystore.HasAdvisoryBuiltin), so the plan check reads
// the try call by the name the registry wrote rather than by a name spelled here.
func rankTryFunction(t testing.TB) string {
	t.Helper()
	var names []string
	for _, call := range sqlCall.FindAllStringSubmatch(RankTrySQL(), -1) {
		if advisorystore.HasAdvisoryBuiltin(call[1]) && !slices.Contains(names, call[1]) {
			names = append(names, call[1])
		}
	}
	if len(names) != 1 {
		t.Fatalf("the registered equal-path statement calls the advisory builtins %q, want exactly one: %s", names, RankTrySQL())
	}
	return names[0]
}

// RequireRankTryKeyOrder inspects PostgreSQL's plan of the registered equal-path statement.
// The volatile try call must consume numeric keys after sorting and deduplication.
func RequireRankTryKeyOrder(t testing.TB, ctx context.Context, q advisorystore.RowQuerier, projects []string) {
	t.Helper()
	if !CheckRankTryKeyOrder(t, ctx, q, RankTrySQL(), projects) {
		t.FailNow()
	}
}

// CheckRankTryKeyOrder is RequireRankTryKeyOrder's check of sql, a statement of the registered
// one's shape, over projects. It answers whether the plan's volatile try call consumes numeric
// keys after sorting and deduplication, and reports a plan whose call does not through Errorf,
// which is what a control reads (explaintest.RequireControlFails).
func CheckRankTryKeyOrder(t testing.TB, ctx context.Context, q advisorystore.RowQuerier, sql string, projects []string) bool {
	t.Helper()
	try := rankTryFunction(t)
	var raw json.RawMessage
	if err := q.QueryRow(ctx, "explain (verbose, format json) "+sql, projects).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	type node struct {
		Type     string   `json:"Node Type"`
		Strategy string   `json:"Strategy"`
		Output   []string `json:"Output"`
		SortKey  []string `json:"Sort Key"`
		GroupKey []string `json:"Group Key"`
		Plans    []node   `json:"Plans"`
	}
	var plans []struct{ Plan node }
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatal(err)
	}
	valid := false
	if len(plans) == 1 && len(plans[0].Plan.Plans) == 1 {
		root := plans[0].Plan
		keys := root.Plans[0]
		numeric := func(terms []string) bool {
			return len(terms) == 1 && strings.Contains(terms[0], "hashtext(") &&
				strings.Contains(terms[0], advisorystore.IssueRank.Key.First.Text) && strings.Contains(terms[0], "::bigint")
		}
		if strings.Count(strings.Join(root.Output, " "), try) == 1 && len(keys.Plans) == 1 {
			child := keys.Plans[0]
			// PostgreSQL can group already sorted keys, or sort the result of hash grouping.
			valid = keys.Type == "Aggregate" && keys.Strategy == "Sorted" && numeric(keys.GroupKey) &&
				child.Type == "Sort" && slices.Equal(keys.GroupKey, child.SortKey) ||
				keys.Type == "Sort" && numeric(keys.SortKey) && child.Type == "Aggregate" && slices.Equal(keys.SortKey, child.GroupKey)
			valid = valid && !strings.Contains(strings.Join(keys.Output, " ")+strings.Join(child.Output, " "), try)
		}
	}
	if !valid {
		t.Errorf("try-lock call must consume sorted distinct bigint keys: %s", raw)
		return false
	}
	t.Logf("PostgreSQL equal-path try-lock plan: %s", raw)
	return true
}
