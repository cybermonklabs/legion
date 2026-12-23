package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestAnExactProjectReadScoresEachWindowOnce holds the exact read a statement holds inline
// (searchMeaningVectorArmAt), of the project's rows of embeddings, to computing each window's full
// distance once: the ask arm's read of one project executes one vector-computing read and reaches
// the 100 items its depth allows. The control computes the distance twice in the exact read's
// projection, and the count of vector-computing reads fails.
func TestAnExactProjectReadScoresEachWindowOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exact := newSearchResultsFixture(t)
	settings := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local statement_timeout = 0",
		"set local enable_indexscan = off", "set local enable_bitmapscan = off", "set local jit = off")
	parameters := searchParameters{text: "unmatchedlexeme", project: exact.projects[0], status: "todo",
		limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << searchAskKind), viewer: everyProjectViewer}
	arguments := presentMeaningArguments(t, ctx, exact.database, parameters,
		exact.embedder.vectors["quokka"], exact.embedder.Identity())
	statement := parameters.kinds.statements().meaningScoped
	explain := func(statement string) ([]explaintest.Node, []byte) {
		var raw []byte
		runSearchStatement(t, ctx, exact.database, "explain (analyze, verbose, format json) "+statement, arguments, settings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		return explaintest.Nodes(t, explaintest.OnePlan(t, raw)), raw
	}
	nodes, _ := explain(statement)
	if computingReads := countMeaningDistanceReads(t, nodes); computingReads != 1 {
		t.Errorf("an exact project read executes %d vector-computing reads, want one", computingReads)
	}
	answer := readStatementAnswer(t, ctx, exact.database, statement, arguments, settings)
	if answer.reachable != 100 {
		t.Errorf("an exact project read reaches %d items, want 100", answer.reachable)
	}
	const distance = "(w.embedding <=> $9::vector) + 0 as distance"
	if !strings.Contains(statement, distance) {
		t.Fatalf("the statement holds no exact read distance %q", distance)
	}
	twice, raw := explain(strings.Replace(statement, distance,
		"(w.embedding <=> $9::vector) + 0 * (w.embedding <=> $9::vector) as distance", 1))
	explaintest.RequireControlFails(t, "the ask arm's exact read", "the control",
		"a read that computes the full distance once from one that computes it twice", explaintest.OnePlan(t, raw),
		func(tb testing.TB) { countMeaningDistanceReads(tb, twice) })
}

// countMeaningDistanceReads counts the lowest executed projections that compute a distance: parent
// sorts and joins can print expressions their children already computed. A one-time gate with zero
// output rows evaluates no output expression. A walked row is ordered by its prefix's distance and
// scored by its full vector's, so a projection may compute each once; no projection may compute
// either twice.
func countMeaningDistanceReads(t testing.TB, nodes []explaintest.Node) int {
	t.Helper()
	cosines := func(node explaintest.Node) (full, prefix int) {
		for _, expression := range node.Output {
			all, ofPrefix := strings.Count(expression, "<=>"), strings.Count(expression, "embedding_prefix <=>")
			full, prefix = full+all-ofPrefix, prefix+ofPrefix
		}
		return full, prefix
	}
	reads := 0
	for at, node := range nodes {
		if node.Loops == 0 || node.Rows == 0 {
			continue
		}
		full, prefix := cosines(node)
		if full+prefix == 0 {
			continue
		}
		lowest := true
		for _, child := range nodes {
			if childFull, childPrefix := cosines(child); child.Parent == at && child.Loops > 0 && child.Rows > 0 && childFull+childPrefix > 0 {
				lowest = false
				break
			}
		}
		if lowest {
			reads++
			if full > 1 || prefix > 1 {
				t.Errorf("%s computes the full distance %d times and the prefix's %d times in one row projection, want each at most once: %s",
					node.String(), full, prefix, strings.Join(node.Output, ", "))
			}
		}
	}
	return reads
}
