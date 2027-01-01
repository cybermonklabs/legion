//go:build testhooks

package search_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func countedCTE(t testing.TB, statement string) string {
	t.Helper()
	start, end := strings.Index(statement, "counted as ("), strings.Index(statement, "\ntotals as (")
	if strings.Count(statement, "counted as (") != 1 || end < start {
		t.Fatalf("the statement holds no one capped count (counted, then totals):\n%s", statement)
	}
	return statement[start:end]
}

func countIndexMissing(t testing.TB) store.SearchIndexSet {
	t.Helper()
	at := slices.IndexFunc(store.PresentSearchIndexes(), func(index store.SearchIndex) bool { return index.Name == searchkit.SearchBM25CountIndexForTest })
	if at < 0 {
		t.Fatalf("store.PresentSearchIndexes holds no %s", searchkit.SearchBM25CountIndexForTest)
	}
	return store.SearchIndexSet(1) << at
}

func countForms(t testing.TB) []struct {
	name    string
	missing store.SearchIndexSet
} {
	return []struct {
		name    string
		missing store.SearchIndexSet
	}{{"GIN count", 0}, {"count of the fused hits", countIndexMissing(t)}}
}
