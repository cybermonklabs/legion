package docs

import (
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAFootnoteReferenceAnEditWritesIsAFootnote(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		ops            []model.EditOp
		want           string
		referring      string
		plain          string
	}{
		{
			name:     "a replace and the insert of its definition, in one batch",
			markdown: "Intro.\n\nIt happens.\n",
			ops: []model.EditOp{
				{Op: "replace", Find: "It happens.", With: "It happens.[^1]"},
				{Op: "insert", After: "end", Markdown: "[^1]: Each range is a note."},
			},
			want: "Intro.\n\nIt happens.[^1]\n\n[^1]: Each range is a note.\n",
		},
		{
			name:     "an insert of a paragraph and the insert of its definition, in one batch",
			markdown: "Intro.\n",
			ops: []model.EditOp{
				{Op: "insert", After: "Intro.", Markdown: "It happens.[^1]"},
				{Op: "insert", After: "end", Markdown: "[^1]: Each range is a note."},
			},
			want:      "Intro.\n\nIt happens.[^1]\n\n[^1]: Each range is a note.\n",
			referring: "It happens.",
		},
		{
			name:     "a replace writing blocks and the insert of its definition, in one batch",
			markdown: "Intro.\n\nIt happens.\n",
			ops: []model.EditOp{
				{Op: "replace", Find: "It happens.", With: "It happens.[^1]\n\nMore."},
				{Op: "insert", After: "end", Markdown: "[^1]: Each range is a note."},
			},
			want:      "Intro.\n\nIt happens.[^1]\n\nMore.\n\n[^1]: Each range is a note.\n",
			referring: "It happens.",
		},
		{
			name:     "an insert of a paragraph referring to the document's definition",
			markdown: "It happens.[^1]\n\n[^1]: Each range is a note.\n",
			ops:      []model.EditOp{{Op: "insert", After: "It happens.", Markdown: "And again.[^1]"}},
			want:     "It happens.[^1]\n\nAnd again.[^1]\n\n[^1]: Each range is a note.\n",
		},
		{
			name:     "a replace referring to the document's definition",
			markdown: "It happens.[^1]\n\nAnd again.\n\n[^1]: Each range is a note.\n",
			ops:      []model.EditOp{{Op: "replace", Find: "And again.", With: "And again.[^1]"}},
			want:     "It happens.[^1]\n\nAnd again.[^1]\n\n[^1]: Each range is a note.\n",
		},
		{
			name:      "an insert into a block referring to the document's definition",
			markdown:  ":::decision{#d1}\nWe ship.\n:::\n\nIt happens.[^1]\n\n[^1]: Each range is a note.\n",
			ops:       []model.EditOp{{Op: "insert", Into: "block:d1", Markdown: "On Friday.[^1]"}},
			want:      ":::decision{#d1 replaced=\"false\"}\nWe ship.\n\nOn Friday.[^1]\n:::\n\nIt happens.[^1]\n\n[^1]: Each range is a note.\n",
			referring: "On Friday.",
		},
		{
			name:     "an insert into a block and the insert of its definition, in one batch",
			markdown: ":::decision{#d1}\nWe ship.\n:::\n",
			ops: []model.EditOp{
				{Op: "insert", Into: "block:d1", Markdown: "On Friday.[^1]"},
				{Op: "insert", After: "end", Markdown: "[^1]: Each range is a note."},
			},
			want:      ":::decision{#d1 replaced=\"false\"}\nWe ship.\n\nOn Friday.[^1]\n:::\n\n[^1]: Each range is a note.\n",
			referring: "On Friday.",
		},
		{
			name:      "an insert of a table row referring to the document's definition",
			markdown:  "| a | b |\n| --- | --- |\n| c | d |\n\nIt happens.[^1]\n\n[^1]: Each range is a note.\n",
			ops:       []model.EditOp{{Op: "insert", After: "d", Markdown: "| e[^1] | f |"}},
			want:      "| a | b |\n| --- | --- |\n| c | d |\n| e[^1] | f |\n\nIt happens.[^1]\n\n[^1]: Each range is a note.\n",
			referring: "e",
		},
		{
			name:     "an insert of a table row and the insert of its definition, in one batch",
			markdown: "| a | b |\n| --- | --- |\n| c | d |\n",
			ops: []model.EditOp{
				{Op: "insert", After: "d", Markdown: "| e[^1] | f |"},
				{Op: "insert", After: "end", Markdown: "[^1]: Each range is a note."},
			},
			want:      "| a | b |\n| --- | --- |\n| c | d |\n| e[^1] | f |\n\n[^1]: Each range is a note.\n",
			referring: "e",
		},
		{
			name:     "a label written into a code span keeps the span and stays code",
			markdown: "Write `[^x]` to cite.\n\n[^2]: Note.\n",
			ops:      []model.EditOp{{Op: "replace", Find: "[^x]", With: "[^2]"}},
			want:     "Write `[^2]` to cite.\n\n[^2]: Note.\n",
		},
		{
			name:     "a reference written at the end of a code span's text stays code",
			markdown: "Run `make test` now.\n\n[^1]: Each range is a note.\n",
			ops:      []model.EditOp{{Op: "replace", Find: "make test", With: "make test[^1]"}},
			want:     "Run `make test[^1]` now.\n\n[^1]: Each range is a note.\n",
		},
		{
			name:     "a definition a code block's replace writes as code is no batch label",
			markdown: "Intro.\n\n```\nold\n```\n",
			ops: []model.EditOp{
				{Op: "replace", Find: "old", With: "[^1]: x"},
				{Op: "insert", After: "Intro.", Markdown: "See[^1]"},
			},
			want: "Intro.\n\nSee[^1]\n\n```\n[^1]: x\n```\n",
		},
		{
			name:     "a code block inserted and then replaced does not define a later reference",
			markdown: "Intro.\n",
			ops: []model.EditOp{
				{Op: "insert", After: "end", Markdown: "```\nold\n```"},
				{Op: "replace", Find: "old", With: "[^1]: x"},
				{Op: "insert", After: "Intro.", Markdown: "See[^1]"},
			},
			want:  "Intro.\n\nSee[^1]\n\n```\n[^1]: x\n```\n",
			plain: "See[^1]",
		},
		{
			name:     "a code block inserted and then replaced does not define an earlier reference",
			markdown: "Intro.\n",
			ops: []model.EditOp{
				{Op: "insert", After: "Intro.", Markdown: "See[^1]"},
				{Op: "insert", After: "end", Markdown: "```\nold\n```"},
				{Op: "replace", Find: "old", With: "[^1]: x"},
			},
			want:  "Intro.\n\nSee[^1]\n\n```\n[^1]: x\n```\n",
			plain: "See[^1]",
		},
		{
			name:     "an insert ending in an open fence in a list item keeps main's text",
			markdown: "Intro.\n\n[^1]: Each range is a note.\n",
			ops:      []model.EditOp{{Op: "insert", After: "Intro.", Markdown: "See[^1]\n\n- x\n  ```\n  code"}},
			want:     "Intro.\n\nSee\\[^1]\n\n- x\n  ```\n  code\n  ```\n\n[^1]: Each range is a note.\n",
		},
		{
			name:     "an inline with holding a definition line and an HTML line loses no text",
			markdown: "Intro.\n\nIt happens.\n\n[^1]: Each range is a note.\n",
			ops:      []model.EditOp{{Op: "replace", Find: "happens", With: "happens[^1]\n[^3]: y\n<div>"}},
			want:     "Intro.\n\nIt happens\\[^1] \\[^3]: y <div>.\n\n[^1]: Each range is a note.\n",
		},
		{
			name:     "an inline with holding a definition line and a comment line loses no text",
			markdown: "Intro.\n\nIt happens.\n\n[^1]: Each range is a note.\n",
			ops:      []model.EditOp{{Op: "replace", Find: "happens", With: "happens[^1]\n[^3]: y\n<!-- c -->"}},
			want:     "Intro.\n\nIt happens\\[^1] \\[^3]: y <!-- c -->.\n\n[^1]: Each range is a note.\n",
		},
		{
			name:     "a reference in an image's alt keeps main's text",
			markdown: "Intro.\n",
			ops: []model.EditOp{
				{Op: "insert", After: "Intro.", Markdown: "![chart [^1]](https://x.example/i.png)"},
				{Op: "insert", After: "end", Markdown: "[^1]: Each range is a note."},
			},
			want: "Intro.\n\n![chart \\[\\^1\\]](https://x.example/i.png)\n\n[^1]: Each range is a note.\n",
		},
		{
			name:     "a reference no definition names keeps main's text",
			markdown: "It happens.\n",
			ops:      []model.EditOp{{Op: "replace", Find: "It happens.", With: "It happens.[^9]"}},
			want:     "It happens.[^9]\n",
		},
		{
			name:     "a definition line in a code block the batch inserts keeps main's text",
			markdown: "Intro.\n",
			ops: []model.EditOp{
				{Op: "insert", After: "Intro.", Markdown: "It happens.[^1]"},
				{Op: "insert", After: "end", Markdown: "```\n[^1]: Each range is a note.\n```"},
			},
			want:  "Intro.\n\nIt happens.[^1]\n\n```\n[^1]: Each range is a note.\n```\n",
			plain: "It happens.[^1]",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			batch, err := applyBatch(newBatchTree(tree), test.ops, nil, "", notInTransaction)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(batchDocument(t, batch))
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("the document reads\n%q\nwant\n%q", markdown, test.want)
			}
			if test.plain != "" {
				held := false
				pmdoc.Walk(batchDocument(t, batch), func(node *pmdoc.Node) bool {
					held = held || node.Type == "paragraph" && pmdoc.TextContent(node) == test.plain
					return true
				})
				if !held {
					t.Fatalf("the tree holds no paragraph whose text is %q, want its `[^1]` as text", test.plain)
				}
			}
			if test.referring == "" {
				return
			}
			var labels []string
			pmdoc.Walk(batchDocument(t, batch), func(node *pmdoc.Node) bool {
				if node.Type == "paragraph" && pmdoc.TextContent(node) == test.referring {
					for _, child := range node.Children {
						if child.Type == "footnote_reference" {
							footnote, _ := child.Attrs.Core.(pmdoc.FootnoteAttrs)
							labels = append(labels, footnote.Label.Value())
						}
					}
				}
				return true
			})
			if !slices.Equal(labels, []string{"1"}) {
				t.Fatalf("the paragraph %q holds footnote references to %q, want one reference to 1", test.referring, labels)
			}
		})
	}
}

func TestAWriteReferringToALaterDefinitionIsRefusedWhereTheBatchLeavesNone(t *testing.T) {
	t.Parallel()
	const misread = `outside Proof schema: the markdown the document would be stored as reads back otherwise (a paragraph reads back holding "It happens.[^1]", not "It happens.")`
	defineThenDelete := []model.EditOp{
		{Op: "insert", After: "end", Markdown: ":::callout{#c1 kind=\"note\" title=\"T\"}\n[^1]: Each range is a note.\n:::\n"},
		{Op: "delete", Block: "c1"},
	}
	for _, test := range []struct {
		name, markdown, field string
		write                 model.EditOp
	}{
		{
			name:     "an insert",
			markdown: "Intro.\n",
			field:    "markdown",
			write:    model.EditOp{Op: "insert", After: "Intro.", Markdown: "It happens.[^1]"},
		},
		{
			name:     "a replace writing blocks",
			markdown: "Intro.\n\nIt happens.\n",
			field:    "with",
			write:    model.EditOp{Op: "replace", Find: "It happens.", With: "It happens.[^1]\n\nMore."},
		},
		{
			name:     "a one-line replace",
			markdown: "Intro.\n\nIt happens.\n",
			field:    "with",
			write:    model.EditOp{Op: "replace", Find: "It happens.", With: "It happens.[^1]"},
		},
	} {
		ops := append([]model.EditOp{test.write}, defineThenDelete...)
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			_, err = applyBatch(newBatchTree(tree), ops, nil, "", notInTransaction)
			var invalid *ErrInvalidOp
			want := "operation 0: invalid document operation field \"" + test.field + "\": " + misread
			if !errors.As(err, &invalid) || err.Error() != want {
				t.Fatalf("the batch answered %v, want %q", err, want)
			}
		})
	}
}

func TestRefersAheadAgreesWithAComparisonOfEveryLabelPair(t *testing.T) {
	t.Parallel()
	pairwise := func(fragment, out *pmdoc.Node, footnotes []string) bool {
		var referred []string
		pmdoc.Walk(fragment, func(node *pmdoc.Node) bool {
			if footnote, ok := node.Attrs.Core.(pmdoc.FootnoteAttrs); ok && node.Type == "footnote_reference" {
				if label, held := footnote.Label.Get(); held {
					referred = append(referred, label)
				}
			}
			return true
		})
		var defined []string
		pmdoc.Walk(out, func(node *pmdoc.Node) bool {
			if footnote, ok := node.Attrs.Core.(pmdoc.FootnoteAttrs); ok && node.Type == "footnote_definition" {
				if label, held := footnote.Label.Get(); held {
					defined = append(defined, label)
				}
			}
			return true
		})
		defines := func(labels []string, reference string) bool {
			return slices.ContainsFunc(labels, func(label string) bool {
				return pmdoc.FootnoteLabelKey(label) == pmdoc.FootnoteLabelKey(reference)
			})
		}
		return slices.ContainsFunc(referred, func(reference string) bool {
			return defines(footnotes, reference) && !defines(defined, reference)
		})
	}
	spellings := []string{"a note", "A Note", "a  note", " a note ", "b", "B", "stra\u00dfe", "STRASSE", "c", "d"}
	random := rand.New(rand.NewPCG(1, 2))
	labels := func(most int) []string {
		picked := make([]string, random.IntN(most+1))
		for index := range picked {
			picked[index] = spellings[random.IntN(len(spellings))]
		}
		return picked
	}
	tree := func(nodeType string, labels []string) *pmdoc.Node {
		doc := &pmdoc.Node{Type: "doc"}
		for _, label := range labels {
			node := &pmdoc.Node{Type: nodeType, Attrs: pmdoc.Attrs{Core: pmdoc.FootnoteAttrs{Label: pmdoc.Some(label)}}}
			doc.Children = append(doc.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{node}})
		}
		return doc
	}
	answers := map[bool]int{}
	for range 5000 {
		references, definitions, footnotes := labels(4), labels(4), labels(4)
		fragment, out := tree("footnote_reference", references), tree("footnote_definition", definitions)
		want := pairwise(fragment, out, footnotes)
		if got := refersAhead(fragment, pmdoc.WholeDocument(out), footnotes); got != want {
			t.Fatalf("a write referring to %q, in a document defining %q, whose batch defines %q, refers ahead: %t, want %t", references, definitions, footnotes, got, want)
		}
		answers[want]++
	}
	if answers[true] < 500 || answers[false] < 500 {
		t.Fatalf("the random labels gave the answers %v, want at least 500 of each", answers)
	}
}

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
			markdown, err := renderTree(batchDocument(t, batch))
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Errorf("the document reads\n%q\nwant\n%q", markdown, test.want)
			}
			var footnotes []string
			pmdoc.Walk(batchDocument(t, batch), func(node *pmdoc.Node) bool {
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
	next, err := acceptedSuggestionTree(valid, match, "s1", "[r]: /u\n\n [text][r] ", pmdoc.NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	if markdown, err := renderTree(next); err != nil || markdown != "Hello  [text](/u) .\n" {
		t.Errorf("the document reads %q (%v), want the link inline", markdown, err)
	}
	next, err = acceptedSuggestionTree(valid, match, "s1", "[TODO]: fix", pmdoc.NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	if markdown, err := renderTree(next); err != nil || markdown != "Hello \\[TODO]: fix.\n" {
		t.Errorf("the document reads %q (%v), want the definition nothing uses kept as text", markdown, err)
	}
	if next, err := acceptedSuggestionTree(valid, match, "s1", "[a]: /u\n\"words\" [b]: /v", pmdoc.NewWriteBudget()); err == nil || !strings.Contains(err.Error(), "line 2 stands among link reference definitions") {
		t.Errorf("a suggestion that would lose a line leaves %v (%v), want it refused naming line 2", next, err)
	}
	if next, err := acceptedSuggestionTree(valid, match, "s1", "[][r]\n\n[r]: /u", pmdoc.NewWriteBudget()); err == nil {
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
