package api

import (
	"slices"
	"strings"
	"testing"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == searchroutes.SearchBM25CountIndex })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", searchroutes.SearchBM25CountIndex)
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
