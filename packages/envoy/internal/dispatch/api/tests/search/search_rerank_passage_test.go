//go:build testhooks

package search_test

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"
)

func TestRerankPassageIsTheOneThatBestMatchesTheQuery(t *testing.T) {
	t.Parallel()
	filler := strings.TrimSpace(strings.Repeat("The team met and the notes were kept for the record. ", 20))
	long := filler + "\n\n" + filler + "\n\nThe heron   ledger counts nine grey birds\nat the lock.\n\n" + filler
	for _, tc := range []struct {
		name, query, text, holds, lacks string
	}{
		{"a match far down", "heron ledger", long, "The heron ledger counts nine grey birds at the lock.", ""},
		{"common words do not choose", "where is the heron", long, "heron ledger", ""},
		{"no word matches, so the opening", "zeppelin", long, "The team met", "heron"},
		{"one line longer than a passage is cut at a space", "heron", strings.Repeat("notes ", 700) + "heron ledger", "heron ledger", ""},
		{"a short text is sent whole", "zeppelin", "River  survey\n\nSecond paragraph.", "River survey Second paragraph.", ""},
	} {
		passages := searchkit.RerankPassagesForTest(tc.text)
		passage := passages[searchkit.BestRerankPassageForTest(searchkit.RerankTermsForTest(tc.query), passages)]
		if !strings.Contains(passage, tc.holds) {
			t.Errorf("%s: the passage does not hold %q: %q", tc.name, tc.holds, passage)
		}
		if tc.lacks != "" && strings.Contains(passage, tc.lacks) {
			t.Errorf("%s: the passage holds %q: %q", tc.name, tc.lacks, passage)
		}
		if n := utf8.RuneCountInString(passage); n > searchkit.SearchRerankPassageCharacters {
			t.Errorf("%s: the passage has %d characters, over %d", tc.name, n, searchkit.SearchRerankPassageCharacters)
		}
	}
	if utf8.RuneCountInString(long) <= searchkit.SearchRerankPassageCharacters || strings.Index(long, "heron") <= searchkit.SearchRerankPassageCharacters {
		t.Fatal("control: the long text's match must lie past one passage")
	}
	even := []string{
		"ledger ledger ledger alpha beta", "heron gamma delta epsilon zeta",
		"ledger eta theta iota kappa", "ledger lambda mu nu xi", "ledger omicron pi rho sigma",
	}
	if got := searchkit.BestRerankPassageForTest(searchkit.RerankTermsForTest("ledger heron"), even); got != 1 {
		t.Errorf("among passages of one length, a word one passage holds lost to a word four hold: %q", even[got])
	}
}

func TestASearchWhoseTimeIsUpSendsTheRerankerNothing(t *testing.T) {
	t.Parallel()
	ctx, leave := context.WithTimeout(t.Context(), 0)
	defer leave()
	page := searchkit.NewSearchPageForTest(searchkit.SearchPageFieldsForTest{Inputs: []rerank.Input{{Text: "heron"}}})
	page.Results = make([]displaymodel.SearchResult, 1)
	ranker := core.SearchReranking{Timeout: time.Minute, Client: rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) {
		t.Error("the reranker was called after the search's time was up")
		return []int{0}, nil
	})}
	if err := searchkit.SearchRerankingFinishPageForTest(ranker, ctx, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "heron", Limit: 1}), page); err != nil || page.RerankFallback != core.SearchOutcomeTimedOutForTest {
		t.Errorf("the page ends with %v and fallback %q, want the fused order and %q", err, page.RerankFallback, core.SearchOutcomeTimedOutForTest)
	}
}

func TestTheRerankOpeningCrossesAPassageBoundary(t *testing.T) {
	t.Parallel()
	first := strings.Repeat("a", 599)
	opening := searchkit.RerankOpeningForTest(searchkit.RerankPassagesForTest(first + "\n\n" + strings.Repeat("b", searchkit.SearchRerankPassageCharacters)))
	if opening != first+" " {
		t.Errorf("the opening of a first passage one character short has %d characters, want %d",
			utf8.RuneCountInString(opening), 600)
	}
}

func TestTheRerankerReadsAResultsOpeningAndItsBestPassage(t *testing.T) {
	t.Parallel()
	filler := strings.TrimSpace(strings.Repeat("The team met and the notes were kept for the record. ", 40))
	page := searchkit.NewSearchPageForTest(searchkit.SearchPageFieldsForTest{Inputs: []rerank.Input{
		{Text: "River  survey.\n\n" + filler + "\n\n" + filler + "\n\nThe heron ledger counts nine grey birds."},
		{Text: "A short note about a heron."},
		{Text: "The heron ledger opens here. " + filler},
		{Text: "The heron ledger opens here.\n\n" + filler},
	}})
	if err := searchkit.SearchPageExcerptRerankInputsForTest(page, t.Context(), "heron ledger"); err != nil {
		t.Fatal(err)
	}
	inputs := *searchkit.SearchPageInputsForTest(page)
	long, short, early, stub := inputs[0], inputs[1], inputs[2], inputs[3]
	if utf8.RuneCountInString(early.Text) <= 600 || early.Passage != "" || !strings.HasPrefix(early.Text, "The heron ledger opens here.") {
		t.Errorf("a match in a first passage longer than the opening sends %q and passage %q, want that passage once", early.Text, early.Passage)
	}
	if utf8.RuneCountInString(stub.Text) != 600 || stub.Passage != "" {
		t.Errorf("a match in a first passage shorter than the opening sends %q and passage %q, want the opening once", stub.Text, stub.Passage)
	}
	if !strings.HasPrefix(long.Text, "River survey. The team met") || utf8.RuneCountInString(long.Text) != 600 {
		t.Errorf("the opening is %d characters: %q", utf8.RuneCountInString(long.Text), long.Text)
	}
	if !strings.Contains(long.Passage, "nine grey birds") {
		t.Errorf("the passage does not hold the match past the opening: %q", long.Passage)
	}
	if short.Text != "A short note about a heron." || short.Passage != "" {
		t.Errorf("a short text is %q with passage %q, want it once", short.Text, short.Passage)
	}
}
