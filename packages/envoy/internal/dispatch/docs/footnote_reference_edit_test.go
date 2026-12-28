package docs

import (
	"errors"
	"math/rand/v2"
	"slices"
	"testing"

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
			markdown, err := renderTree(batch.tree)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("the document reads\n%q\nwant\n%q", markdown, test.want)
			}
			if test.plain != "" {
				held := false
				pmdoc.Walk(batch.tree, func(node *pmdoc.Node) bool {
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
			pmdoc.Walk(batch.tree, func(node *pmdoc.Node) bool {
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
		if got := refersAhead(fragment, out, footnotes); got != want {
			t.Fatalf("a write referring to %q, in a document defining %q, whose batch defines %q, refers ahead: %t, want %t", references, definitions, footnotes, got, want)
		}
		answers[want]++
	}
	if answers[true] < 500 || answers[false] < 500 {
		t.Fatalf("the random labels gave the answers %v, want at least 500 of each", answers)
	}
}
