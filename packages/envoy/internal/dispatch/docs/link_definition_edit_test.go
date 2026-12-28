package docs

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAnEditSpellsAReferenceLinkInline(t *testing.T) {
	t.Parallel()
	const document = "Hello world.\n"
	note := model.EditOp{Op: "insert", After: "end", Markdown: "[^1]: Note."}
	replace := func(with string) []model.EditOp { return []model.EditOp{{Op: "replace", Find: "world", With: with}} }
	for _, test := range []struct {
		name, markdown string
		ops            []model.EditOp
		want           string
		footnotes      []string
	}{
		{name: "a definition after its use", markdown: document, ops: replace("[text][ref]\n\n[ref]: /u"), want: "Hello [text](/u).\n"},
		{name: "a definition before its use", markdown: document, ops: replace("[ref]: /u 'title'\n\n[ref] and ![ref]"), want: "Hello [ref](/u \"title\") and ![ref](/u \"title\").\n"},
		{name: "a definition on its use's paragraph", markdown: document, ops: replace("[ref]: /u\n[text][ref]"), want: "Hello [text](/u).\n"},
		{name: "a definition nothing uses", markdown: document, ops: replace("there\n\n[ref]: /u"), want: "Hello there.\n"},
		{name: "a space before the use", markdown: "Hello,world.\n", ops: []model.EditOp{{Op: "replace", Find: ",", With: " [and][r]\n\n[r]: /u\n"}}, want: "Hello [and](/u)world.\n"},
		{name: "a heading", markdown: "# Hello world\n", ops: replace("[text][ref]\n\n[ref]: /u"), want: "# Hello [text](/u)\n"},
		{name: "two paragraphs", markdown: "Hello.\n\nworld\n", ops: replace("[text][ref]\n\nmore\n\n[ref]: /u"), want: "Hello.\n\n[text](/u)\n\nmore\n"},
		{name: "a label and a colon that define nothing", markdown: document, ops: replace("[a]\n[a]: /u"), want: "Hello [a] \\[a]: /u.\n"},
		{name: "a definition after a block of HTML", markdown: document, ops: replace("<!-- c -->\n[a]: /u\n[x][a]"), want: "Hello <!-- c --> \\[a]: /u [x][a].\n"},
		{name: "an insert", markdown: document, ops: []model.EditOp{{Op: "insert", After: "end", Markdown: "[text][ref]\n\n[ref]: /u"}}, want: document + "\n[text](/u)\n"},
		{
			name: "a replace that refers to a footnote the batch defines", markdown: document,
			ops: append(replace("[text][ref] here[^1]\n\n[ref]: /u"), note), want: "Hello [text](/u) here[^1].\n\n[^1]: Note.\n", footnotes: []string{"1"},
		},
		{
			name: "a replace by blocks that refers to a footnote the batch defines", markdown: "Hello.\n\nworld\n",
			ops: append(replace("[text][ref] here[^1]\n\nmore\n\n[ref]: /u"), note), want: "Hello.\n\n[text](/u) here[^1]\n\nmore\n\n[^1]: Note.\n", footnotes: []string{"1"},
		},
		{
			name: "an insert that refers to a footnote defined beside a link's definition", markdown: document,
			ops: []model.EditOp{
				{Op: "insert", After: "end", Markdown: "[text][ref] here[^1]\n\n[ref]: /u"},
				{Op: "insert", After: "end", Markdown: "[^1]: See [text][ref].\n\n[ref]: /v"},
			},
			want: document + "\n[text](/u) here[^1]\n\n[^1]: See [text](/v).\n", footnotes: []string{"1"},
		},
		{
			name: "an insert into a block that refers to the document's footnote", markdown: ":::callout{#c1 kind=\"note\" title=\"T\"}\nHello[^1].\n:::\n\n[^1]: Note.\n",
			ops:  []model.EditOp{{Op: "insert", Into: "block:c1", Markdown: "[text][ref] here[^1]\n\n[ref]: /u"}},
			want: ":::callout{#c1 kind=\"note\" title=\"T\"}\nHello[^1].\n\n[text](/u) here[^1]\n:::\n\n[^1]: Note.\n", footnotes: []string{"1", "1"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			batch, err := applyOperations(tree, test.ops)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(batch.tree)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Errorf("the document reads\n%q\nwant\n%q", markdown, test.want)
			}
			var footnotes []string
			pmdoc.Walk(batch.tree, func(node *pmdoc.Node) bool {
				if footnote, ok := node.Attrs.Core.(pmdoc.FootnoteAttrs); ok && node.Type == "footnote_reference" {
					footnotes = append(footnotes, footnote.Label.Value())
				}
				return true
			})
			if !slices.Equal(footnotes, test.footnotes) {
				t.Errorf("the document refers to the footnotes %q, want %q", footnotes, test.footnotes)
			}
		})
	}
}

func TestAnEditRefusesDefinitionsItCannotStore(t *testing.T) {
	t.Parallel()
	const alone = "link reference definitions and no text"
	for _, test := range []struct {
		name          string
		op            model.EditOp
		field, reason string
	}{
		{"a replace by definitions alone", model.EditOp{Op: "replace", Find: "world", With: "[a]: /u\n\n[b]: /v"}, "with", alone},
		{"an insert of definitions alone", model.EditOp{Op: "insert", After: "end", Markdown: "[a]: /u"}, "markdown", alone},
		{"a definition beside a block of HTML", model.EditOp{Op: "replace", Find: "world", With: "[a]: /u\n[x][a]\n<div>y</div>"}, "with", "block HTML is not accepted by Proof"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tree, err := parseInput("Hello world.\n")
			if err != nil {
				t.Fatal(err)
			}
			_, err = applyAlone(tree, test.op)
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != test.field || !strings.Contains(invalid.Reason, test.reason) {
				t.Errorf("the edit answers %v, want %s refused for %q", err, test.field, test.reason)
			}
		})
	}
}

func TestABatchPaysForEachReferenceLinkItSpells(t *testing.T) {
	t.Parallel()
	address := "/" + strings.Repeat("a", 999)
	with := strings.Repeat("[r] ", pmdoc.MaxDocumentBytes/len(address)/2+1) + "\n\n[r]: " + address
	tree, err := parseInput("First.\n\nSecond.\n")
	if err != nil {
		t.Fatal(err)
	}
	first := model.EditOp{Op: "replace", Find: "First.", With: with}
	if _, err := applyAlone(tree, first); err != nil {
		t.Fatalf("a replace that adds half of what a write may: %v", err)
	}
	if _, err := applyOperations(tree, []model.EditOp{first, {Op: "replace", Find: "Second.", With: with}}); !errors.Is(err, pmdoc.ErrTooManyElements) {
		t.Fatalf("two of them in one batch answer %v, want them refused as too large", err)
	}
}

func TestAnAcceptedSuggestionSpellsAReferenceLinkInline(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Hello world.\n")
	if err != nil {
		t.Fatal(err)
	}
	valid, err := pmdoc.ValidateDocument(tree, "Splice")
	if err != nil {
		t.Fatal(err)
	}
	match, err := pmdoc.FindQuote(tree, "world", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	next, err := acceptedSuggestionTree(valid, match, "s1", "[text][ref]\n\n[ref]: /u")
	if err != nil {
		t.Fatal(err)
	}
	if markdown, err := renderTree(next); err != nil || markdown != "Hello [text](/u).\n" {
		t.Errorf("the document reads %q (%v), want the link inline", markdown, err)
	}
	if next, err := acceptedSuggestionTree(valid, match, "s1", "[ref]: /u"); err == nil {
		t.Errorf("a suggestion of a definition alone leaves %v, want it refused and the text kept", next)
	}
}

func TestAMarkdownQuestionSpellsAReferenceLinkInline(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, flipDecision)
	settleCurrentGeneration(t, service, artifactID)
	question := "Run it? See [the run][ci] ![Flip rate](https://ci.test/flip.png)\n\n[ci]: https://ci.test/runs/7"
	if err := sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Question: &question, QuestionMarkdown: true}); err != nil {
		t.Fatal(err)
	}
	const want = "\nRun it? See [the run](https://ci.test/runs/7) ![Flip rate](https://ci.test/flip.png)\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n"
	if markdown := liveMarkdownOf(t, service, artifactID); !strings.Contains(markdown, want) {
		t.Errorf("the document reads\n%s\nwant one paragraph with the link inline, and its options", markdown)
	}
}
