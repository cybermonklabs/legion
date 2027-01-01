//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"
)

// TestARerankedSearchKeepsTheCountsAndPagesOfTheOneKeywordList reads the pages of one search with the
// reranker off and on, with DISPATCH_SEARCH_KEYWORD_LIST=one, for a person who reads every project and
// for a restricted member with each value of DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED. The search has
// 120 matches of one kind: the one list of the person who reads every project holds them all, and the
// lists of the restricted member hold 100 of a kind. With the
// reranker, the first 50 hits come in its order and the others in their own, no page repeats a hit, and
// each page has the numbers of the page without it.
//
// Negative control: a reranked page that reads the lists of each kind reaches 100 of the 120.
func TestARerankedSearchKeepsTheCountsAndPagesOfTheOneKeywordList(t *testing.T) {
	t.Parallel()
	const matches, limit = 120, 40
	w := newSettingWorld(t)
	for n := range matches {
		apitest.SearchComment(t, w.handler, "HOME-1", "alice", fmt.Sprintf("The heron stands on the quay at watch %d.", n))
	}
	apitest.DrainSearchItems(t, t.Context(), w.database)
	calls := 0
	on := core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		for _, input := range inputs {
			if !strings.Contains(input.Text, "heron") {
				t.Errorf("the reranker got the text %q, want the comment's", input.Text)
			}
		}
		if len(inputs) != searchkit.SearchRerankDepth {
			t.Errorf("the reranker got %d hits, want %d", len(inputs), searchkit.SearchRerankDepth)
		}
		return reverseRerank(ctx, q, inputs)
	})}
	for _, row := range []struct {
		reader          string
		restricted, one bool
		reachable       int
	}{
		{settingFullReader, false, true, matches},
		{settingRestrictedReader, true, true, 100},
		{settingRestrictedReader, false, false, 100},
	} {
		read := func(reranking core.SearchReranking) (ids, numbers []string) {
			t.Helper()
			api.ServerDepsForTest(w.served).SearchReranking = reranking
			for offset := 0; offset < matches; offset += limit {
				answer := w.search(t, true, row.restricted, row.reader, fmt.Sprintf("q=heron&limit=%d&offset=%d", limit, offset))
				if one := strings.HasPrefix(answer.path, "one-"); one != row.one {
					t.Errorf("the search of %s reads on %s, want the one list: %t", row.reader, answer.path, row.one)
				}
				var page struct {
					Total, Reachable int
					Fallback         string `json:"rerank_fallback"`
					Items            []struct{ ID string }
				}
				if err := json.Unmarshal([]byte(answer.body), &page); err != nil {
					t.Fatal(err)
				}
				for _, item := range page.Items {
					ids = append(ids, item.ID)
				}
				numbers = append(numbers, fmt.Sprintf("total %d, reachable %d, fallback %q", page.Total, page.Reachable, page.Fallback))
			}
			return ids, numbers
		}
		want, numbers := read(core.SearchReranking{})
		if first := fmt.Sprintf("total %d, reachable %d, fallback %q", matches, row.reachable, ""); len(want) != row.reachable || numbers[0] != first {
			t.Fatalf("control: without the reranker %s gets %d hits with %s, want %d with %s", row.reader, len(want), numbers[0], row.reachable, first)
		}
		slices.Reverse(want[:searchkit.SearchRerankDepth])
		before := calls
		got, reranked := read(on)
		if !slices.Equal(got, want) {
			t.Errorf("with the reranker %s gets %v, want %v", row.reader, got, want)
		}
		if !slices.Equal(reranked, numbers) {
			t.Errorf("with the reranker the pages of %s have %q, want %q", row.reader, reranked, numbers)
		}
		if calls-before != 2 {
			t.Errorf("%s: the reranker was asked %d times for three pages, want for the two that begin before place %d", row.reader, calls-before, searchkit.SearchRerankDepth)
		}
	}
}
