package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// countedCTE is the counted CTE of statement, a statement of the present (searchBM25Totals): its
// text from `counted as (` to the totals CTE after it, which binds the count statement's answer or,
// while the count's GIN index is missing, holds the count. It fails t unless statement holds one.
func countedCTE(t testing.TB, statement string) string {
	t.Helper()
	start, end := strings.Index(statement, "counted as ("), strings.Index(statement, "\ntotals as (")
	if strings.Count(statement, "counted as (") != 1 || end < start {
		t.Fatalf("the statement holds no one capped count (counted, then totals):\n%s", statement)
	}
	return statement[start:end]
}

// countIndexMissing is the set of search indexes that holds the capped count's GIN index alone
// (searchBM25CountIndex), as MissingSearchIndexes answers while it alone builds: a statement read
// around it counts the fused hits alone (searchBM25Totals).
func countIndexMissing(t testing.TB) store.SearchIndexSet {
	t.Helper()
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == searchBM25CountIndex })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", searchBM25CountIndex)
	}
	return store.SearchIndexSet(1) << at
}

// countForms is the capped count's two forms, by the missing indexes that choose them: its read
// through the GIN index, and its count of the fused hits alone while that index is missing.
func countForms(t testing.TB) []struct {
	name    string
	missing store.SearchIndexSet
} {
	return []struct {
		name    string
		missing store.SearchIndexSet
	}{{"GIN count", 0}, {"count of the fused hits", countIndexMissing(t)}}
}
