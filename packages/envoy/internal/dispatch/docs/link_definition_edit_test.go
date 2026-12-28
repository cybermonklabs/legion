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
	const (
		document   = "Hello world.\n"
		linkedNote = "[^1]: See [text][r].\n\n[r]: /u"
		fencedNote = "---\n~~~\n---\n[^1]: Note.\n\n[r]: /u\n~~~"
		laterCode  = "Intro.\n\n```\nold\nlate\n```\n\none\n"
	)
	note := model.EditOp{Op: "insert", After: "end", Markdown: "[^1]: Note."}
	replace := func(with string) []model.EditOp { return []model.EditOp{{Op: "replace", Find: "world", With: with}} }
	comma := func(with string) []model.EditOp { return []model.EditOp{{Op: "replace", Find: ",", With: with}} }
	first, second := 0, 1
	laterEdits := func(last *int) []model.EditOp {
		return []model.EditOp{
			{Op: "insert", After: "Intro.", Markdown: "See[^one] A[^two]B"},
			{Op: "replace", Find: "old", With: "[^one]: x"},
			{Op: "replace", Find: "one", Occurrence: &second, With: "[t][r]\n\n[r]: /u"},
			{Op: "replace", Find: "late", With: "[^two]: y"},
			{Op: "replace", Find: "A B", Occurrence: last, With: "Done"},
		}
	}
	for _, test := range []struct {
		name, markdown string
		ops            []model.EditOp
		want           string
		footnotes      []string
	}{
		{name: "a definition after its use", markdown: document, ops: replace("[text][ref]\n\n[ref]: /u"), want: "Hello [text](/u).\n"},
		{name: "a definition before its use", markdown: document, ops: replace("[ref]: /u 'title'\n\n[ref] and ![ref]"), want: "Hello [ref](/u \"title\") and ![ref](/u \"title\").\n"},
		{name: "a definition on its use's paragraph", markdown: document, ops: replace("[ref]: /u\n[text][ref]"), want: "Hello [text](/u).\n"},
		{name: "a definition nothing uses", markdown: document, ops: replace("[TODO]: fix"), want: "Hello \\[TODO]: fix.\n"},
		{name: "an insert of a definition nothing uses", markdown: document, ops: []model.EditOp{{Op: "insert", After: "end", Markdown: "[TODO]: fix"}}, want: document + "\n\\[TODO]: fix\n"},
		{name: "spaces before a definition", markdown: "Hello,world.\n", ops: comma(" [and][r] \n\n[r]: /u"), want: "Hello [and](/u) world.\n"},
		{name: "spaces after a definition", markdown: "# Hello,world\n", ops: comma("[r]: /u\n\n [and][r] "), want: "# Hello [and](/u) world\n"},
		{name: "spaces of a definition", markdown: "Hello,world.\n", ops: comma("  [q]: /v\n\n[and][r] [or][q]\n\n[r]: /u "), want: "Hello[and](/u) [or](/v)world.\n"},
		{
			name: "spaces the find holds outside its markup", markdown: "Alpha **beta** gamma.\n",
			ops: []model.EditOp{{Op: "replace", Find: " **beta** ", With: "[a]: /a\n\n [x][a] [y][b] \n\n[b]: /b"}}, want: "Alpha [x](/a) [y](/b) gamma.\n",
		},
		{
			name: "a space after a use the find's own spaces stand before", markdown: "# A betaend\n",
			ops: []model.EditOp{{Op: "replace", Find: "    beta", With: "    [x][r] \n\n[r]: /u"}}, want: "# A [x](/u) end\n",
		},
		{
			name: "a footnote's definition in a field the operation does not write", markdown: document,
			ops: []model.EditOp{{Op: "insert", After: "end", Markdown: "It happens.[^1]", With: "[^1]: See [text][r].\n\n[r]: /u"}}, want: document + "\nIt happens.[^1]\n",
		},
		{
			name: "a footnote's definition written into code", markdown: "Intro.\n\n```\nworld\n```\n",
			ops:  append([]model.EditOp{{Op: "insert", After: "end", Markdown: "It happens.[^1]"}}, replace("[^1]: See [text][r].\n\n[r]: /u")...),
			want: "Intro.\n\n```\n[^1]: See [text][r].\n\n[r]: /u\n```\n\nIt happens.[^1]\n",
		},
		{name: "a heading", markdown: "# Hello world\n", ops: replace("[text][ref]\n\n[ref]: /u"), want: "# Hello [text](/u)\n"},
		{name: "two paragraphs", markdown: "Hello.\n\nworld\n", ops: replace("[text][ref]\n\nmore\n\n[ref]: /u"), want: "Hello.\n\n[text](/u)\n\nmore\n"},
		{
			name: "a footnote's definition written into code after an edit of its reference", markdown: "Intro.\n\n```\nworld\n```\n",
			ops:  append([]model.EditOp{{Op: "insert", After: "end", Markdown: "It happens.[^1]"}, {Op: "replace", Find: "1", With: "2"}}, replace(linkedNote)...),
			want: "Intro.\n\n```\n[^1]: See [text][r].\n\n[r]: /u\n```\n\nIt happens.[^2]\n",
		},
		{
			name: "a footnote's definition written into code after an edit in a callout", markdown: "Intro.\n\n```\nworld\n```\n",
			ops:  append([]model.EditOp{{Op: "insert", After: "end", Markdown: ":::callout{#c1 kind=\"note\" title=\"T\"}\nIt happens.[^1]\n:::"}, {Op: "replace", Find: "[^1]", With: "x"}}, replace(linkedNote)...),
			want: "Intro.\n\n```\n[^1]: See [text][r].\n\n[r]: /u\n```\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nIt happens.x\n:::\n",
		},
		{
			name: "a footnote's definition written into code after an edit in a table", markdown: "Intro.\n\n```\nworld\n```\n",
			ops:  append([]model.EditOp{{Op: "insert", After: "end", Markdown: "| a |\n| --- |\n| b[^1] |"}, {Op: "replace", Find: "[^1]", With: "x"}}, replace(linkedNote)...),
			want: "Intro.\n\n```\n[^1]: See [text][r].\n\n[r]: /u\n```\n\n| a |\n| --- |\n| bx |\n",
		},
		{
			name: "a footnote's definition inside a fence that opens under a rule", markdown: "Intro.\n\nworld\n",
			ops:  append([]model.EditOp{{Op: "insert", After: "Intro.", Markdown: "See[^1]"}, {Op: "replace", Find: "1", With: "2"}}, replace(fencedNote)...),
			want: "Intro.\n\nSee[^2]\n\n---\n\n```\n---\n[^1]: Note.\n\n[r]: /u\n```\n",
		},
		{
			name: "an insert of such a fence before the reference", markdown: "Intro.\n",
			ops:  []model.EditOp{{Op: "insert", After: "Intro.", Markdown: fencedNote}, {Op: "insert", After: "end", Markdown: "See[^1]"}},
			want: "Intro.\n\n---\n\n```\n---\n[^1]: Note.\n\n[r]: /u\n```\n\nSee[^1]\n",
		},
		{
			name: "a replace by such a fence before the reference", markdown: "Intro.\n\nworld\n",
			ops:  append(replace(fencedNote), model.EditOp{Op: "insert", After: "end", Markdown: "See[^1]"}),
			want: "Intro.\n\n---\n\n```\n---\n[^1]: Note.\n\n[r]: /u\n```\n\nSee[^1]\n",
		},
		{
			name: "a footnote a scan takes for front matter, and one written into code", markdown: "Intro.\n\n```\nworld\n```\n",
			ops:  append([]model.EditOp{{Op: "insert", After: "Intro.", Markdown: "See[^1]"}, {Op: "insert", After: "end", Markdown: "---\n[^1]: Note.\n\n---"}}, replace(linkedNote)...),
			want: "Intro.\n\nSee\\[^1]\n\n```\n[^1]: See [text][r].\n\n[r]: /u\n```\n\n---\n\n[^1]: Note.\n\n---\n",
		},
		{
			name: "a definition behind a comment in a line, and one beside a footnote written into code", markdown: "Intro.\n\nHello world now.\n\n```\ncode\n```\n",
			ops:  append([]model.EditOp{{Op: "insert", After: "Intro.", Markdown: "See[^1]"}, {Op: "replace", Find: "code", With: linkedNote}}, replace("<!-- c -->\n[a]: /u\n[x][a]")...),
			want: "Intro.\n\nSee[^1]\n\nHello <!-- c --> \\[a]: /u [x][a] now.\n\n```\n[^1]: See [text][r].\n\n[r]: /u\n```\n",
		},
		{
			name: "a footnote behind a fence a scan takes for a definition", markdown: "Intro.\n\nworld\n",
			ops:  append([]model.EditOp{{Op: "insert", After: "Intro.", Markdown: "See[^1]"}}, replace(fencedNote+"\n\n[^1]: Last.")...),
			want: "Intro.\n\nSee\\[^1]\n\n---\n\n```\n---\n[^1]: Note.\n\n[r]: /u\n```\n\n[^1]: Last.\n",
		},
		{
			name: "a reference beside a fence that a scan takes for its footnote", markdown: "Intro.\n\n[^1]: Real.\n",
			ops:  []model.EditOp{{Op: "insert", After: "Intro.", Markdown: fencedNote + "\n\nSee[^1]"}},
			want: "Intro.\n\n---\n\n```\n---\n[^1]: Note.\n\n[r]: /u\n```\n\nSee[^1]\n\n[^1]: Real.\n", footnotes: []string{"1"},
		},
		{
			name: "a definition that a later edit writes into the label of a footnote in code", markdown: laterCode, ops: laterEdits(nil),
			want: "Intro.\n\nSee[^one] Done\n\n```\n[^[t][r]\n\n[r]: /u]: x\n[^two]: y\n```\n\none\n",
		},
		{
			name: "such a batch whose last edit has a second place to go", markdown: laterCode + "\nA B\n", ops: laterEdits(&first),
			want: "Intro.\n\nSee[^one] Done\n\n```\n[^[t][r]\n\n[r]: /u]: x\n[^two]: y\n```\n\none\n\nA B\n",
		},
		{
			name: "a footnote beside a block a write refuses, in a field the operation does not write", markdown: "Intro.\n",
			ops: []model.EditOp{
				{Op: "insert", After: "end", Markdown: "A[^1]B", With: "[^1]: x\n\n:::plan_task{#task size=\"90m\"}\nBody.\n:::"}, {Op: "replace", Find: "A B", With: "Done."},
			},
			want: "Intro.\n\nDone.\n",
		},
		{
			name: "a footnote in a field the operation does not write, whose reference the batch replaces", markdown: "Intro.\n",
			ops:  []model.EditOp{{Op: "insert", After: "end", Markdown: "A[^1]B", With: "[^1]: x"}, {Op: "replace", Find: "A B", With: "Done."}},
			want: "Intro.\n\nDone.\n",
		},
		{
			name: "a footnote defined beside a link and one defined alone", markdown: document,
			ops: []model.EditOp{
				{Op: "insert", After: "end", Markdown: "[^2]: Note."}, {Op: "insert", After: "Hello world.", Markdown: "It happens.[^1][^2]"}, {Op: "insert", After: "end", Markdown: linkedNote},
			},
			want: document + "\nIt happens.[^1][^2]\n\n[^2]: Note.\n\n[^1]: See [text](/u).\n", footnotes: []string{"1", "2"},
		},
		{
			name: "a footnote defined beside a link before its reference", markdown: document,
			ops:  []model.EditOp{{Op: "insert", After: "end", Markdown: linkedNote}, {Op: "insert", After: "Hello world.", Markdown: "It happens.[^1]"}},
			want: document + "\nIt happens.[^1]\n\n[^1]: See [text](/u).\n", footnotes: []string{"1"},
		},
		{
			name: "a reference to a footnote a later replace defines beside a link", markdown: "Hello.\n\nworld\n",
			ops:  append([]model.EditOp{{Op: "insert", After: "Hello.", Markdown: "It happens.[^1]"}}, replace(linkedNote)...),
			want: "Hello.\n\nIt happens.[^1]\n\n[^1]: See [text](/u).\n", footnotes: []string{"1"},
		},
		{name: "a label and a colon that define nothing", markdown: document, ops: replace("[a]\n[a]: /u"), want: "Hello [a] \\[a]: /u.\n"},
		{name: "a definition after a block of HTML", markdown: document, ops: replace("<!-- c -->\n[a]: /u\n[x][a]"), want: "Hello <!-- c --> \\[a]: /u [x][a].\n"},
		{name: "a definition whose label takes two lines after a block of HTML", markdown: document, ops: replace("<!-- c -->\n[a\nb]: /u\n\"title\" tail"), want: "Hello <!-- c --> \\[a b]: /u \"title\" tail.\n"},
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
	const empty = `links no text to "/u"`
	for _, test := range []struct {
		name          string
		op            model.EditOp
		field, reason string
	}{
		{"a replace by a link without text", model.EditOp{Op: "replace", Find: "world", With: "[][r]\n\n[r]: /u"}, "with", empty},
		{"an insert of a link without text", model.EditOp{Op: "insert", After: "end", Markdown: "[r]: /u\n\n[][r]"}, "markdown", empty},
		{"a reference to a footnote only an unwritten field defines", model.EditOp{Op: "insert", After: "end", Markdown: "It happens.[^1]", With: "[^1]: See text."}, "markdown", "reads back"},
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
	next, err := acceptedSuggestionTree(valid, match, "s1", "[r]: /u\n\n [text][r] ")
	if err != nil {
		t.Fatal(err)
	}
	if markdown, err := renderTree(next); err != nil || markdown != "Hello  [text](/u) .\n" {
		t.Errorf("the document reads %q (%v), want the link inline", markdown, err)
	}
	if next, err := acceptedSuggestionTree(valid, match, "s1", "[][r]\n\n[r]: /u"); err == nil {
		t.Errorf("a suggestion of a link without text leaves %v, want it refused and the text kept", next)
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
