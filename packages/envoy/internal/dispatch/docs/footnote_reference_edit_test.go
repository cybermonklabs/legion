package docs

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A `[^label]` an edit writes is a footnote reference where the document, or the same batch,
// defines that label: a replace whose with ends in `[^1]` in the batch that inserts `[^1]: ...` at
// the end, an insert of a paragraph referring to a definition the same batch inserts, a replace
// whose with writes such a paragraph and another block, an insert of a paragraph referring to a
// definition the document holds, a replace that does the same, an insert into a decision
// referring to a definition the document holds or the same batch inserts, and an insert of a table
// row referring to a definition the document holds or the same batch inserts. A reference no
// definition names keeps the text main stores, so no text main stores is refused, and a `[^1]:`
// line inside a code block the batch inserts is code, which defines nothing (INFRA-4345 R5, from
// dispatch://INFRA-1134's two cases on GTM-8's proposal, where each read back `\[^1]`).
func TestAFootnoteReferenceAnEditWritesIsAFootnote(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		ops            []model.EditOp
		want           string
		// referring is the text of a paragraph whose `[^1]` the tree must hold as a footnote
		// reference node: the rendering shows what a read prints, and the node shows the store
		// holds a reference rather than text a renderer happens to write bare.
		referring string
		// plain is the text of a paragraph that must hold its `[^1]` as text: a reference with no
		// definition renders the same `[^1]`, and a reference node adds no text to its paragraph's.
		plain string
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
			// The with writes blocks, whose read-back, like an insert's, waits for the batch's
			// definition.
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
			// An insert into a block reads its markdown as that block's content, which refers to
			// the document's definitions as any insert's markdown does.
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
			// A row an insert adds to a table is read as rows of that table, which refer to the
			// document's definitions as the insert's other markdown does.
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
		// A reading that refers to the document's or the batch's definitions is taken only where it
		// changes nothing but `[^label]` read as a reference; else the write keeps main's text
		// (TNDeep10486's rows P2-01, 09, P2-03, P2-09, P2-10, P2-11 and P2-13).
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
			batch, err := applyBatch(newBatchTree(tree), test.ops, nil, "")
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

// A write referring to a footnote label that a later operation of its batch defines is read back
// once the batch has applied every operation, and refused where the batch's last tree still reads
// back otherwise: here an insert writes a callout holding the definition, and a later operation
// deletes that callout, so the reference reads back as text. A delete takes everything inside a
// block an insert of the batch wrote, which is that block's own, where it keeps a block an insert
// wrote into a block the document held (resolveDelete, INFRA-6228 R4). The refusal names that
// write's operation and field, and the paragraph that reads back otherwise, whichever path wrote
// the reference (INFRA-4345 R5).
func TestAWriteReferringToALaterDefinitionIsRefusedWhereTheBatchLeavesNone(t *testing.T) {
	t.Parallel()
	const misread = `outside Proof schema: the markdown the document would be stored as reads back otherwise (a paragraph reads back holding "It happens.[^1]", not "It happens.")`
	// The definition is written inside a callout the same insert writes, and goes with it.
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
			_, err = applyBatch(newBatchTree(tree), ops, nil, "")
			var invalid *ErrInvalidOp
			want := "operation 0: invalid document operation field \"" + test.field + "\": " + misread
			if !errors.As(err, &invalid) || err.Error() != want {
				t.Fatalf("the batch answered %v, want %q", err, want)
			}
		})
	}
}
