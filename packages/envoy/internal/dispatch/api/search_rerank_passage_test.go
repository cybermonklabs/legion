package api

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/rerank"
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
		{"a plural matches its singular", "grey bird", long, "nine grey birds", ""},
		{"a rarer word outweighs a repeated one", "record heron", long, "heron ledger", ""},
		{"no word matches, so the opening", "zeppelin", long, "The team met", "heron"},
		{"one line longer than a passage is cut at a space", "heron", strings.Repeat("notes ", 700) + "heron ledger", "heron ledger", ""},
		{"a short text is sent whole", "zeppelin", "River  survey\n\nSecond paragraph.", "River survey Second paragraph.", ""},
	} {
		passages := rerankPassages(tc.text)
		passage := passages[bestRerankPassage(rerankTerms(tc.query), passages)]
		if !strings.Contains(passage, tc.holds) {
			t.Errorf("%s: the passage does not hold %q: %q", tc.name, tc.holds, passage)
		}
		if tc.lacks != "" && strings.Contains(passage, tc.lacks) {
			t.Errorf("%s: the passage holds %q: %q", tc.name, tc.lacks, passage)
		}
		if n := utf8.RuneCountInString(passage); n > searchRerankPassageCharacters {
			t.Errorf("%s: the passage has %d characters, over %d", tc.name, n, searchRerankPassageCharacters)
		}
	}
	if utf8.RuneCountInString(long) <= searchRerankPassageCharacters || strings.Index(long, "heron") <= searchRerankPassageCharacters {
		t.Fatal("control: the long text's match must lie past one passage")
	}
}

func TestTheRerankerReadsAResultsOpeningAndItsBestPassage(t *testing.T) {
	t.Parallel()
	filler := strings.TrimSpace(strings.Repeat("The team met and the notes were kept for the record. ", 40))
	bound := ":::plan_task{#t needs=\"a1,a2\" issue = \"SECRET-7\"}\nWeigh the heron.\n:::"
	page := searchPage{inputs: []rerank.Input{
		{Text: "River  survey.\n\n" + filler + "\n\n" + filler + "\n\nThe heron ledger counts nine grey birds."},
		{Text: "A short note about a heron."},
		{Text: bound},
		{Text: "The heron ledger opens here. " + filler},
		{Text: "The heron ledger opens here.\n\n" + filler},
	}}
	page.excerptRerankInputs("heron ledger")
	long, short, plan, early, stub := page.inputs[0], page.inputs[1], page.inputs[2], page.inputs[3], page.inputs[4]
	if utf8.RuneCountInString(early.Text) <= searchRerankCharacters || early.Passage != "" || !strings.HasPrefix(early.Text, "The heron ledger opens here.") {
		t.Errorf("a match in a first passage longer than the opening sends %q and passage %q, want that passage once", early.Text, early.Passage)
	}
	if utf8.RuneCountInString(stub.Text) != searchRerankCharacters || stub.Passage != "" {
		t.Errorf("a match in a first passage shorter than the opening sends %q and passage %q, want the opening once", stub.Text, stub.Passage)
	}
	if !strings.HasPrefix(long.Text, "River survey. The team met") || utf8.RuneCountInString(long.Text) != searchRerankCharacters {
		t.Errorf("the opening is %d characters: %q", utf8.RuneCountInString(long.Text), long.Text)
	}
	if !strings.Contains(long.Passage, "nine grey birds") {
		t.Errorf("the passage does not hold the match past the opening: %q", long.Passage)
	}
	if short.Text != "A short note about a heron." || short.Passage != "" {
		t.Errorf("a short text is %q with passage %q, want it once", short.Text, short.Passage)
	}
	if strings.Contains(plan.Text+plan.Passage, "SECRET-7") || !strings.Contains(plan.Text, "Weigh the heron.") {
		t.Errorf("a plan task's bindings reach the reranker: %q, %q", plan.Text, plan.Passage)
	}
}
