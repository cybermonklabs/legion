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
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
)

// TestARerankedTextCutAtItsBoundKeepsNoPartOfAnAsk: the reranker gets an uploaded text file's text,
// read as a document's, up to its first 65,536 characters, and nothing of an ask's attributes or
// question or of a plan task's attributes, wherever that bound falls: in an ask's question, also
// after an opening that the question quotes or in a list item, in its attributes, after its end,
// or in a plan task's attributes. A text keeps its words after an ask's opening quoted in a
// sentence, whether the bound cuts it or not, and after an ask that four colons open and close.
func TestARerankedTextCutAtItsBoundKeepsNoPartOfAnAsk(t *testing.T) {
	t.Parallel()
	const bound, margin, word, asked = 65_536, 128, "sapphirine", "quillwort"
	const before = "a question that stays open:"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	filler := searchtest.DistinctWords(12_000, " ")
	lead := "\n\nThe " + word + " survey asks the crew of the long notes " + before + "\n"
	note := ` note="` + strings.Repeat("shingle ", 40) + `"`
	opening := `:::ask{#survey urgency="med" multiple="false"` + note + "}"
	ask := opening + "\nDoes the " + asked + " survey hold " + strings.Repeat(asked+" ", 40) + "?\n- Keep\n- Drop\n:::\n"
	quoting := opening + "\nWrite :::ask{#example} to ask whether the " + asked + " survey holds " +
		strings.Repeat(asked+" ", 40) + "?\n- Keep\n- Drop\n:::\n"
	plan := `:::plan_task{#gravel needs="dispatch://RBOUND-1/spec#b-gravelpit" issue="dispatch://RBOUND-1"` + note + "}" +
		"\nKeep the log.\n:::\n"
	fourColons := ":" + strings.TrimSuffix(ask, ":::\n") + "::::\n"
	listed := func(marker, indent string) string {
		return marker + strings.ReplaceAll(strings.TrimSuffix(ask, "\n"), "\n", "\n"+indent) + "\n"
	}
	bulleted, numbered, footnoted := listed("- ", "  "), listed("> 1. ", ">    "), listed(`[^h\]i]: `, "    ")
	inQuestion := func(block string) int { return bound - 200 - strings.IndexByte(block, '\n') }
	askParts, planParts := []string{asked, "urgency"}, []string{"needs", "dispatch", "gravelpit"}
	documents := []struct {
		name, block string
		opensAt     int
		parts       []string
		keeps, id   string
	}{
		{name: "in-question.txt", block: ask, opensAt: inQuestion(ask), parts: askParts},
		{name: "past-a-quoted-opening.txt", block: quoting, opensAt: inQuestion(quoting), parts: askParts},
		{name: "in-a-list-item.txt", block: bulleted, opensAt: inQuestion(bulleted), parts: askParts},
		{name: "in-a-quoted-numbered-item.txt", block: numbered, opensAt: inQuestion(numbered), parts: askParts},
		{name: "in-a-footnote.txt", block: footnoted, opensAt: inQuestion(footnoted), parts: askParts},
		{name: "in-attributes.txt", block: ask, opensAt: bound - 200, parts: []string{"urgency"}},
		{name: "after-end.txt", block: ask, opensAt: bound - 50 - len(ask), parts: askParts},
		{name: "in-plan-attributes.txt", block: plan, opensAt: bound - 240, parts: planParts},
		{name: "quoted-in-a-sentence.txt", block: "Write :::ask{#id} to ask a person.\n\n" + filler[:600], opensAt: bound - 300, keeps: "to ask a person"},
		{name: "after-a-four-colon-end.txt", block: fourColons + "The crew keeps the log.\n\n" + filler[:600], opensAt: bound - 200 - len(fourColons), parts: askParts, keeps: "The crew keeps the log"},
		{name: "short.txt", block: "Write :::ask{#id} to ask a person.\n", opensAt: 200, keeps: "to ask a person"},
	}
	if len(filler) < bound {
		t.Fatalf("the filler comes to %d bytes, want at least %d", len(filler), bound)
	}
	for i, document := range documents {
		markdown := filler[:document.opensAt-len(lead)] + lead + document.block
		opens, ends := strings.Index(markdown, document.block), len(markdown)
		cut := document.name != "after-end.txt" && document.name != "short.txt"
		if opens != document.opensAt || opens >= bound || (ends > bound) != cut {
			t.Fatalf("%s: the block spans characters %d to %d around the bound %d, want it to open at %d", document.name, opens, ends, bound, document.opensAt)
		}
		if strings.HasSuffix(document.name, "attributes.txt") && opens+strings.IndexByte(document.block, '}') < bound {
			t.Fatalf("%s: the attribute set closes at character %d, want the bound %d inside it", document.name, opens+strings.IndexByte(document.block, '}'), bound)
		}
		if strings.Contains(document.block, ":::ask{#example}") && strings.Index(markdown, ":::ask{#example}") >= bound {
			t.Fatalf("%s: the quoted opening stands past the bound %d", document.name, bound)
		}
		if 2*len(document.name)+2 >= margin {
			t.Fatalf("%s: the name and its slug take %d characters or more of the reranker's text, want fewer than %d", document.name, 2*len(document.name)+2, margin)
		}
		for _, part := range append([]string{word, before, document.keeps}, document.parts...) {
			if at := strings.Index(markdown, part); at < 0 || at+len(part) > bound-margin {
				t.Fatalf("%s: %q ends at character %d, want it %d characters before the bound %d, so that the name and slug that open the reranker's text leave it in", document.name, part, at+len(part), margin, bound)
			}
		}
		documents[i].id, _ = testserver.UploadFileVersion(t, handler, issue, document.name, "text/plain", []byte(markdown))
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
	page := apitest.SearchResponse(t, handler, url.Values{"q": {word}}.Encode())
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
		if !strings.Contains(got, word) || !strings.Contains(got, before) {
			t.Errorf("the reranker's input of %s lacks the passage that holds %s and the words %q before its block: %q", document.name, word, before, got)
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

// TestARerankedFileCutInsideAnAskAfterAMarkOrALoneCarriageReturnKeepsNoPartOfIt: an uploaded text
// file keeps the byte order mark it starts with and its lone carriage returns, and an ask that opens
// right after that mark or after such a line break, and that the bound cuts, sends the reranker
// nothing of its attributes or question.
func TestARerankedFileCutInsideAnAskAfterAMarkOrALoneCarriageReturnKeepsNoPartOfIt(t *testing.T) {
	t.Parallel()
	const bound, word, asked = 65_536, "sapphirine", "quillwort"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	ask := func(lineEnd string) string {
		return `:::ask{#survey urgency="med" multiple="false"}` + lineEnd + "Does the " + asked + " survey hold " +
			strings.Repeat(asked+" ", bound/len(asked)) + "?" + lineEnd + ":::" + lineEnd
	}
	files := []struct{ name, text, id string }{
		{name: "marked.txt", text: "\uFEFF" + ask("\n") + "\nThe " + word + " survey closes.\n"},
		{name: "carriage.txt", text: "The " + word + " survey opens.\r" + ask("\r")},
	}
	for i, file := range files {
		opens := strings.Index(file.text, ":::ask{")
		if opens < 0 || opens >= 64 || strings.LastIndex(file.text, ":::") < bound {
			t.Fatalf("%s: the ask opens at character %d and closes before the bound %d, want it near the start and cut", file.name, opens, bound)
		}
		files[i].id, _ = testserver.UploadFileVersion(t, handler, issue, file.name, "text/plain", []byte(file.text))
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
	page := apitest.SearchResponse(t, handler, url.Values{"q": {word}}.Encode())
	if page.RerankFallback != "" || len(sent) == 0 {
		t.Fatalf("a search for %s was not reranked: fallback %q, %d inputs", word, page.RerankFallback, len(sent))
	}
	for _, file := range files {
		if !slices.ContainsFunc(page.Results, func(result displaymodel.SearchResult) bool { return result.ID == file.id }) {
			t.Errorf("a reranked search for %s answers no hit for %s: %+v", word, file.name, page.Results)
		}
		at := slices.IndexFunc(sent, func(input rerank.Input) bool { return input.DocumentName == file.name })
		if at < 0 {
			t.Errorf("the reranker got no input of %s: %+v", file.name, sent)
			continue
		}
		got := sent[at].Text + " " + sent[at].Passage
		for _, part := range []string{asked, "urgency"} {
			if strings.Contains(got, part) {
				t.Errorf("the reranker's input of %s holds %q of its ask: %q", file.name, part, got)
			}
		}
	}
}
