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

func keptOrderSentTo(sent *[]rerank.Input) rerankForTest {
	return func(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
		*sent = slices.Clone(inputs)
		order := make([]int, len(inputs))
		for i := range order {
			order[i] = i
		}
		return order, nil
	}
}

// TestARerankedTextCutAtItsBoundKeepsNoPartOfAnAsk: the reranker gets an uploaded text file's text,
// read as a document's, up to its first 65,536 characters and, where an ask opens in them, up to
// its first opening alone, wherever it stands. So nothing of an ask's attributes or question
// reaches it, also where the ask holds a shorter, an indented or a quoted line of colons, a quoted
// ask holds a deeper quoted one, a four-colon ask holds readings or code, an ask opens with no
// attributes, in a list item or a footnote, or after thousands of openings, which the search reads
// within its bound, and nothing of a plan task's attributes either. A cut text loses its words
// after its first ask, also after an ask that closes or an opening quoted in a sentence. A cut text
// without an ask keeps its words up to the bound itself, which its name and slug do not shorten, a
// shorter text keeps them, and an issue's specification is cut the same way.
func TestARerankedTextCutAtItsBoundKeepsNoPartOfAnAsk(t *testing.T) {
	t.Parallel()
	const bound, word, asked = 65_536, "sapphirine", "quillwort"
	const before, logged = "a question that stays open:", "The crew keeps the log"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	filler := searchtest.DistinctWords(12_000, " ")
	lead := "\n\nThe " + word + " survey asks the crew of the long notes " + before + "\n"
	note := ` note="` + strings.Repeat("shingle ", 40) + `"`
	opening := `:::ask{#survey urgency="med" multiple="false"` + note + "}"
	question := "Does the " + asked + " survey hold " + strings.Repeat(asked+" ", 40) + "?\n- Keep\n- Drop\n"
	ask := opening + "\n" + question + ":::\n"
	holding := func(opener, colons string) string {
		return opener + "\nWhat about this example?\n" + colons + "\n" + question
	}
	plan := `:::plan_task{#gravel needs="dispatch://RBOUND-1/spec#b-gravelpit" issue="dispatch://RBOUND-1"` + note + "}" +
		"\nKeep the log.\n:::\n"
	listed := func(marker, indent, block string) string {
		return marker + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n"+indent) + "\n"
	}
	manyOpenings := strings.Repeat(":::ask{}\n", 6_000) + ":::\n" + opening + "\n" + question + strings.Repeat(asked+" ", 2_000)
	shorter, indented, quoted := holding(":"+opening, ":::"), holding(opening, "    :::"), holding(opening, "> :::")
	deeper, bare := listed("> ", "> ", holding(opening, "> :::")), ":::ask\n"+question
	readings := holding(":"+opening, ":::reading{#r1}\nThe first reading.\n:::\n:::reading{#r2}")
	code := holding(":"+opening, "```\n:::\n```")
	bulleted, numbered, footnoted := listed("- ", "  ", ask), listed("> 1. ", ">    ", ask), listed(`[^h\]i]: `, "    ", ask)
	inQuestion := func(block string) int { return bound - 300 - strings.IndexByte(block, '\n') }
	askParts, planParts := []string{asked, "urgency"}, []string{"needs", "dispatch", "gravelpit"}
	documents := []struct {
		name, block  string
		opensAt      int
		parts        []string
		keeps, id    string
		whole        bool
		inAttributes bool
	}{
		{name: "in-question.txt", block: ask, opensAt: inQuestion(ask), parts: askParts},
		{name: "shorter-colons.txt", block: shorter, opensAt: inQuestion(shorter), parts: askParts},
		{name: "indented-colons.txt", block: indented, opensAt: inQuestion(indented), parts: askParts},
		{name: "quoted-colons.txt", block: quoted, opensAt: inQuestion(quoted), parts: askParts},
		{name: "deeper-quote.txt", block: deeper, opensAt: inQuestion(deeper), parts: askParts},
		{name: "readings.txt", block: readings, opensAt: inQuestion(readings), parts: askParts},
		{name: "code.txt", block: code, opensAt: inQuestion(code), parts: askParts},
		{name: "bare-opening.txt", block: bare, opensAt: inQuestion(bare), parts: []string{asked}},
		{name: "in-a-list-item.txt", block: bulleted, opensAt: inQuestion(bulleted), parts: askParts},
		{name: "in-a-quoted-numbered-item.txt", block: numbered, opensAt: inQuestion(numbered), parts: askParts},
		{name: "in-a-footnote.txt", block: footnoted, opensAt: inQuestion(footnoted), parts: askParts},
		{name: "after-many-openings.txt", block: manyOpenings, opensAt: bound - 300 - strings.LastIndex(manyOpenings, opening) - len(opening), parts: askParts},
		{name: "in-attributes.txt", block: ask, opensAt: bound - 200, parts: []string{"urgency"}, inAttributes: true},
		{name: "in-plan-attributes.txt", block: plan, opensAt: bound - 240, parts: planParts, inAttributes: true},
		{name: "after-a-closed-ask.txt", block: ask + logged + ".\n\n" + filler[:600], opensAt: bound - 200 - len(ask), parts: append([]string{logged}, askParts...)},
		{name: "quoted-in-a-sentence.txt", block: "Write :::ask{#id} to ask a person.\n\n" + filler[:600], opensAt: bound - 300, parts: []string{"to ask a person"}, keeps: "Write"},
		{name: "no-ask.txt", block: logged + ".\n\n" + filler[:600], opensAt: bound - len(logged), keeps: logged},
		{name: "short.txt", block: "Write :::ask{#id} to ask a person.\n", opensAt: 200, keeps: "to ask a person", whole: true},
	}
	if len(filler) < bound {
		t.Fatalf("the filler comes to %d bytes, want at least %d", len(filler), bound)
	}
	placed := func(name, block string, opensAt int, whole, inAttributes bool, kept []string) string {
		markdown := filler[:opensAt-len(lead)] + lead + block
		opens, ends := strings.Index(markdown, block), len(markdown)
		if opens != opensAt || opens >= bound || (ends > bound) == whole {
			t.Fatalf("%s: the block spans characters %d to %d around the bound %d, want it to open at %d", name, opens, ends, bound, opensAt)
		}
		if inAttributes && opens+strings.IndexByte(block, '}') < bound {
			t.Fatalf("%s: the attribute set closes at character %d, want the bound %d inside it", name, opens+strings.IndexByte(block, '}'), bound)
		}
		for _, part := range append([]string{word, before}, kept...) {
			if at := strings.Index(markdown, part); at < 0 || at+len(part) > bound {
				t.Fatalf("%s: %q ends at character %d, want it within the bound %d", name, part, at+len(part), bound)
			}
		}
		return markdown
	}
	for i, document := range documents {
		markdown := placed(document.name, document.block, document.opensAt, document.whole, document.inAttributes, append([]string{document.keeps}, document.parts...))
		documents[i].id, _ = testserver.UploadFileVersion(t, handler, issue, document.name, "text/plain", []byte(markdown))
	}
	specAsk := holding(`::::ask{#ask-1 urgency="med" multiple="false"}`, ":::") + "::::\n"
	spec := placed("spec", specAsk+filler[:600], inQuestion(specAsk), false, false, askParts)
	specIssue := apitest.CreateSearchIssue(t, handler, "FILES", "Long crew notes", spec)
	apitest.DrainSearchItems(t, t.Context(), database)

	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: keptOrderSentTo(&sent)}
	page := apitest.SearchResponse(t, handler, url.Values{"q": {word}}.Encode())
	if page.RerankFallback != "" || len(sent) == 0 {
		t.Fatalf("a search for %s was not reranked: fallback %q, %d inputs", word, page.RerankFallback, len(sent))
	}
	check := func(name, got string, parts []string, keeps string) {
		if !strings.Contains(got, word) || !strings.Contains(got, before) {
			t.Errorf("the reranker's input of %s lacks the passage that holds %s and the words %q before its block: %q", name, word, before, got)
		}
		for _, part := range parts {
			if strings.Contains(got, part) {
				t.Errorf("the reranker's input of %s holds %q of its block: %q", name, part, got)
			}
		}
		if !strings.Contains(got, keeps) {
			t.Errorf("the reranker's input of %s lacks %q: %q", name, keeps, got)
		}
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
		check(document.name, sent[at].Text+" "+sent[at].Passage, document.parts, document.keeps)
	}
	at := slices.IndexFunc(sent, func(input rerank.Input) bool { return input.Kind == "issue" && input.OwnerKey == specIssue })
	if at < 0 {
		t.Fatalf("the reranker got no input of the issue %s: %+v", specIssue, sent)
	}
	check("the issue "+specIssue, sent[at].Text+" "+sent[at].Passage, askParts, "")
	at = slices.IndexFunc(sent, func(input rerank.Input) bool { return input.Kind == "document" && input.OwnerKey == specIssue })
	if at < 0 {
		t.Fatalf("the reranker got no input of the specification of %s: %+v", specIssue, sent)
	}
	check("the specification of "+specIssue, sent[at].Text+" "+sent[at].Passage, askParts, "")
	for _, input := range sent {
		if got := input.Text + " " + input.Passage; input.OwnerKey == specIssue && (strings.Contains(got, asked) || strings.Contains(got, "urgency")) {
			t.Errorf("the reranker's %s input of the issue %s holds a part of its ask: %q", input.Kind, specIssue, got)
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
	files := []struct{ name, text, keeps, id string }{
		{name: "marked.txt", text: "\uFEFF" + ask("\n") + "\nThe " + word + " survey closes.\n"},
		{name: "carriage.txt", text: "The " + word + " survey opens.\r" + ask("\r"), keeps: "The " + word + " survey opens."},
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
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: keptOrderSentTo(&sent)}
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
		if !strings.Contains(got, file.keeps) {
			t.Errorf("the reranker's input of %s lacks %q before its ask: %q", file.name, file.keeps, got)
		}
		for _, part := range []string{asked, "urgency"} {
			if strings.Contains(got, part) {
				t.Errorf("the reranker's input of %s holds %q of its ask: %q", file.name, part, got)
			}
		}
	}
}
