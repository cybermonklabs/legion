//go:build testhooks

package search_test

import (
	"crypto/sha256"
	"math/bits"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const scratchLooseColumn = ", case when lists.kind in ('comment', 'ask') then exists (select from search_items loose where loose.kind = lists.kind and loose.id = lists.id and coalesce(loose.project_key, '') = '') else false end as loose"

func TestScratchStatementHashes(t *testing.T) {
	missing := []store.SearchIndexSet{0}
	for at := range store.PresentSearchIndexes() {
		missing = append(missing, store.SearchIndexSet(1)<<at)
	}
	for _, lists := range []searchkit.SearchKeywordLists{kindLists, oneList} {
		raw, stripped := sha256.New(), sha256.New()
		sent, holding := 0, 0
		for kinds := searchkit.SearchKinds(0); kinds < searchkit.SearchNoKind; kinds++ {
			left := len(searchkit.SearchIndexedKinds) - bits.OnesCount64(uint64(kinds))
			for _, set := range missing {
				if set != 0 && left != 1 && left != len(searchkit.SearchIndexedKinds) {
					continue
				}
				for _, builtin := range []bool{false, true} {
					read, keyword, meaning := searchkit.SearchStatementTextsForTest(kinds, set, builtin, lists)
					for _, group := range [][]string{read, keyword, meaning} {
						for _, text := range group {
							raw.Write([]byte(text + "\x00"))
							stripped.Write([]byte(strings.ReplaceAll(text, scratchLooseColumn, "") + "\x00"))
							sent++
							if strings.Contains(text, scratchLooseColumn) {
								holding++
							}
						}
					}
				}
			}
		}
		t.Errorf("SCRATCH-HASH lists=%d texts=%d with-column=%d raw=%x without-column=%x", lists, sent, holding, raw.Sum(nil), stripped.Sum(nil))
	}
}
