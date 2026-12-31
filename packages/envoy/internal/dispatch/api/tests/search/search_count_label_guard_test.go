//go:build testhooks

package search_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func countIndexMissing(t testing.TB) store.SearchIndexSet {
	t.Helper()
	at := slices.IndexFunc(store.PresentSearchIndexes(), func(index store.SearchIndex) bool { return index.Name == core.SearchBM25CountIndexForTest })
	if at < 0 {
		t.Fatalf("store.PresentSearchIndexes holds no %s", core.SearchBM25CountIndexForTest)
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
