//go:build testhooks

package search_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAListForEachKindSendsTheStatementsItSentBeforeTheOneList holds every statement of a search
// with DISPATCH_SEARCH_KEYWORD_LIST=kinds, of every set of kinds and with each index missing, to
// the hash of its text before the one list came. A change that means to alter one of those texts
// takes the hash that this test prints.
func TestAListForEachKindSendsTheStatementsItSentBeforeTheOneList(t *testing.T) {
	t.Parallel()
	missing := []store.SearchIndexSet{0}
	for at := range store.PresentSearchIndexes() {
		missing = append(missing, store.SearchIndexSet(1)<<at)
	}
	reads, keywordPages, meaningPages := sha256.New(), sha256.New(), sha256.New()
	sent := 0
	for kinds := core.SearchKinds(0); kinds < core.SearchNoKindForTest; kinds++ {
		for _, set := range missing {
			for _, builtin := range []bool{false, true} {
				read, keyword, meaning := core.SearchStatementTextsForTest(kinds, set, builtin, true)
				for _, text := range read {
					reads.Write([]byte(text + "\x00"))
				}
				for _, text := range keyword {
					keywordPages.Write([]byte(text + "\x00"))
				}
				for _, text := range meaning {
					meaningPages.Write([]byte(text + "\x00"))
				}
				sent += len(read) + len(keyword) + len(meaning)
			}
		}
	}
	for _, group := range []struct{ name, got, want string }{
		{"keyword reads and counts", hex.EncodeToString(reads.Sum(nil)), "8d12877816ca484ad6503ff740526ebec3ae99364193958294dc410197e001f8"},
		{"keyword pages", hex.EncodeToString(keywordPages.Sum(nil)), "b226dc603a0eca6b75fa967332972a09ceca6014d8287b38d585f3a87e427a70"},
		{"meaning pages", hex.EncodeToString(meaningPages.Sum(nil)), "e371d24d2fe2cca49f16920d34c78839fbcaab60494997bc47f38fdab4db1fd3"},
	} {
		if group.got != group.want {
			t.Errorf("the %s hash to %s, want %s", group.name, group.got, group.want)
		}
	}
	if sent == 0 {
		t.Error("no statement was hashed")
	}
}
