package storetest

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/explaintest"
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

// RequireRankTryKeyOrder inspects PostgreSQL's plan of the registered equal-path statement: the
// volatile try call must take the distinct numeric keys in ascending key order and stop at the
// first one it does not get (CheckRankTryKeyOrder).
func RequireRankTryKeyOrder(t testing.TB, ctx context.Context, q advisorystore.RowQuerier, projects []string) {
	t.Helper()
	if !CheckRankTryKeyOrder(t, ctx, q, RankTrySQL(), projects) {
		t.FailNow()
	}
}

// CheckRankTryKeyOrder is RequireRankTryKeyOrder's check of sql, a statement of the registered
// one's shape, over projects. It answers whether the plan calls the volatile try only in the two
// terms of one recursive union: the first on the key numbered 1, the second on the key numbered
// one after a key the last step was granted, where the keys are numbered in ascending order of
// the numeric key they are grouped by. So the call takes each distinct key once, in ascending
// numeric order, and none after the first it does not get. It reports a plan that does not
// through Errorf, which is what a control reads (explaintest.RequireControlFails).
func CheckRankTryKeyOrder(t testing.TB, ctx context.Context, q advisorystore.RowQuerier, sql string, projects []string) bool {
	t.Helper()
	try := rankTryFunction(t)
	var raw json.RawMessage
	if err := q.QueryRow(ctx, "explain (verbose, format json) "+sql, projects).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	plan := explaintest.OnePlan(t, raw)
	if problem := explaintest.RankTryPlanProblem(t, plan, advisorystore.IssueRank.Key.First.Text, try); problem != "" {
		t.Errorf("the equal-path try-lock plan does not take each distinct numeric key in ascending order up to the first refused one: %s: %s", problem, raw)
		return false
	}
	t.Logf("PostgreSQL equal-path try-lock plan: %s", raw)
	return true
}
