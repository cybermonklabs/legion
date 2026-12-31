//go:build testhooks

package search_test

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
)

// TestARerankedTextCutAtItsBoundKeepsNoPartOfAnAsk: the reranker gets a document's text up to its
// first 65,536 characters, and nothing of an ask's attributes or question or of a plan task's
// attributes, wherever that bound falls: in an ask's question, also after an ask's opening that
// the question quotes, in its attributes, in its opening marker, after its end, or in a plan task's
// attributes. A text keeps its words after an ask's opening quoted in a sentence, whether the bound
// cuts it or not.
func TestARerankedTextCutAtItsBoundKeepsNoPartOfAnAsk(t *testing.T) {
	t.Parallel()
	const bound, word, asked = 65_536, "sapphirine", "quillwort"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RBOUND", "Survey of the long notes", "Nothing of note.").Key
	filler := searchtest.DistinctWords(12_000, " ")
	lead := "\n\nThe " + word + " survey asks the crew of the long notes a question that stays open:\n"
	ask := `:::ask{#survey urgency="med" multiple="false"}` + "\nDoes the " + asked + " survey hold " +
		strings.Repeat(asked+" ", 40) + "?\n- Keep\n- Drop\n:::\n"
	quoting := `:::ask{#survey urgency="med" multiple="false"}` + "\nWrite :::ask{#example} to ask whether the " +
		asked + " survey holds " + strings.Repeat(asked+" ", 40) + "?\n- Keep\n- Drop\n:::\n"
	plan := `:::plan_task{#gravel needs="dispatch://RBOUND-1/spec#b-gravelpit" issue="dispatch://RBOUND-1"}` +
		"\nKeep the log.\n:::\n"
	askParts, planParts := []string{asked, "urgency"}, []string{"needs", "dispatch", "gravelpit"}
	documents := []struct {
		name, block string
		opensAt     int
		parts       []string
		keeps, id   string
	}{
		{name: "in-question.md", block: ask, opensAt: bound - 100, parts: askParts},
		{name: "past-a-quoted-opening.md", block: quoting, opensAt: bound - 100, parts: askParts},
		{name: "in-attributes.md", block: ask, opensAt: bound - len(`:::ask{#survey urgency="m`), parts: askParts},
		{name: "in-opening.md", block: ask, opensAt: bound - len(":::a"), parts: askParts},
		{name: "after-end.md", block: ask, opensAt: bound - 50 - len(ask), parts: askParts},
		{name: "in-plan-attributes.md", block: plan, opensAt: bound - len(`:::plan_task{#gravel needs="dispatch://R`), parts: planParts},
		{name: "quoted-in-a-sentence.md", block: "Write :::ask{#id} to ask a person.\n\n" + filler[:600], opensAt: bound - 300, keeps: "to ask a person"},
		{name: "short.md", block: "Write :::ask{#id} to ask a person.\n", opensAt: 200, keeps: "to ask a person"},
	}
	if len(filler) < bound {
		t.Fatalf("the filler comes to %d bytes, want at least %d", len(filler), bound)
	}
	for i, document := range documents {
		markdown := filler[:document.opensAt-len(lead)] + lead + document.block
		opens, ends := strings.Index(markdown, document.block), len(markdown)
		cut := document.name != "after-end.md" && document.name != "short.md"
		if opens != document.opensAt || opens >= bound || (ends > bound) != cut {
			t.Fatalf("%s: the block spans characters %d to %d around the bound %d, want it to open at %d", document.name, opens, ends, bound, document.opensAt)
		}
		if strings.Contains(document.block, ":::ask{#example}") && strings.Index(markdown, ":::ask{#example}") >= bound {
			t.Fatalf("%s: the quoted opening stands past the bound %d", document.name, bound)
		}
		if at := strings.Index(markdown, word); at+len(word) > bound-64 {
			t.Fatalf("%s: %s ends at character %d, want room for the name before the bound %d", document.name, word, at+len(word), bound)
		}
		documents[i].id = testserver.CreateIssueDocument(t, handler, issue, document.name, "A first version.\n").ID
		if written, err := database.Pool.Exec(t.Context(), `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select artifact_id, max(number) + 1, $2, '[]'::jsonb
			  from artifact_versions where artifact_id = $1 group by artifact_id
		`, documents[i].id, markdown); err != nil || written.RowsAffected() != 1 {
			t.Fatalf("store the long version of %s: %v, %d rows; want one", document.name, err, written.RowsAffected())
		}
	}
	apitest.DrainSearchItems(t, t.Context(), database)

	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{
		EverySearch: true,
		Timeout:     time.Minute,
		Client: rerankForTest(func(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
			sent = slices.Clone(inputs)
			order := make([]int, len(inputs))
			for i := range order {
				order[i] = i
			}
			return order, nil
		}),
	}
	page := apitest.SearchResponse(t, handler, url.Values{"q": {word}, "project": {"RBOUND"}}.Encode())
	if page.RerankFallback != "" || len(sent) == 0 {
		t.Fatalf("a search for %s was not reranked: fallback %q, %d inputs", word, page.RerankFallback, len(sent))
	}
	for _, document := range documents {
		if !slices.ContainsFunc(page.Results, func(result displaymodel.SearchResult) bool { return result.ID == document.id }) {
			t.Errorf("a reranked search for %s answers no hit for %s: %+v", word, document.name, page.Results)
		}
		at := slices.IndexFunc(sent, func(input rerank.Input) bool { return input.DocumentName == document.name })
		if at < 0 {
			t.Errorf("the reranker got no input of %s: %+v", document.name, sent)
			continue
		}
		got := sent[at].Text + " " + sent[at].Passage
		if !strings.Contains(got, word) {
			t.Errorf("the reranker's input of %s lacks the passage that holds %s: %q", document.name, word, got)
		}
		for _, part := range document.parts {
			if strings.Contains(got, part) {
				t.Errorf("the reranker's input of %s holds %q of its block: %q", document.name, part, got)
			}
		}
		if !strings.Contains(got, document.keeps) {
			t.Errorf("the reranker's input of %s lacks %q: %q", document.name, document.keeps, got)
		}
	}
}
