//go:build testhooks

package search_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// TestOnlyASearchWithoutAFilterWalksToTheNearDepth holds the depth of the document and comment walks:
// a search without a filter takes the kind's near depth and batch, and one with a status, an author or
// a date, whose walk tests the filter in its first batch alone, keeps the full depth, as every search
// does with DISPATCH_SEARCH_MEANING_DEPTH=deep.
func TestOnlyASearchWithoutAFilterWalksToTheNearDepth(t *testing.T) {
	t.Parallel()
	at := time.Now()
	filters := map[string]func(*searchkit.SearchParameters){
		"status": func(p *searchkit.SearchParameters) { p.Status = "todo" },
		"author": func(p *searchkit.SearchParameters) { p.Author = "alice" },
		"since":  func(p *searchkit.SearchParameters) { p.Since = &at },
		"until":  func(p *searchkit.SearchParameters) { p.Until = &at },
	}
	type depths struct {
		walk, merge int
		batch       string
	}
	measured := 0
	for _, arm := range *searchkit.MeaningVectorArmKindsForTest() {
		kind := searchkit.MeaningVectorArmKindGraphForTest(arm)
		for _, project := range []string{"", "VLKA"} {
			read := func(deep bool, change func(*searchkit.SearchParameters)) depths {
				parameters := searchkit.SearchParameters{Project: project}
				if change != nil {
					change(&parameters)
				}
				server := &core.Server{}
				server.Deps.SearchMeaningDeep = deep
				q := searchkit.ServerNewMeaningQueueForTest(server, parameters, []*searchkit.MeaningVectorArmKindForTest{arm}, nil, at.Add(time.Minute), embed.BedrockModel)
				return depths{searchkit.MeaningQueueWalkDepthForTest(q, arm), searchkit.MeaningQueueMergeDepthForTest(q, arm), searchkit.MeaningQueueWalkSearchForTest(q, arm)}
			}
			full := read(true, nil)
			for name, filter := range filters {
				if got := read(false, filter); got != full {
					t.Errorf("a search of %q by its %s walks the %s graph to %+v, want the full depth %+v", project, name, kind.Key, got, full)
				}
			}
			near := read(false, nil)
			if kind.Near == nil {
				if near != full {
					t.Errorf("the %s graph has no near depth, and a search of %q walks it to %+v, want %+v", kind.Key, project, near, full)
				}
				continue
			}
			measured++
			if near.walk >= full.walk || near.merge >= full.merge {
				t.Errorf("a search of %q without a filter walks the %s graph to %+v, want less than the full depth %+v", project, kind.Key, near, full)
			}
		}
	}
	if want := 2 * len([]string{"document", "comment"}); measured != want {
		t.Errorf("%d walks have a near depth, want %d: documents and comments, over one project and several", measured, want)
	}
}
