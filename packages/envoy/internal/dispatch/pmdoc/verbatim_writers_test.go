package pmdoc

// The writers behind P7's flag (verbatim_text.go, dispatch://INFRA-7453, section 18).
// VerbatimTextCause answers one cause for a block holding text the renderer writes as it stands;
// VerbatimTextWriters names which writers that block holds, which the measurement's diagnostic
// counts the flagged states of a window by (`envoy-dispatch agent-edit-share`).
//
// This is a head-only test: VerbatimTextWriters is the head's, so the file compiles at the base
// and the test fails there naming the probe method it cannot find (section 3's rule, the
// round-93 decision). It reaches both functions through the edit-cost probe, found by
// reflection (editCostProbe, headPrimitive, edit_cost_probe_test.go), and names no head-only
// symbol.
//
// The contract this test holds the head to, beside the ones edit_cost_probe_test.go lists:
//
//   - VerbatimTextWriters(block *Node, first bool) []string: the writers block holds, each named
//     once and in the order of verbatimWritersContract below, and empty for a block holding none,
//     which is exactly where VerbatimTextCause is "".

import (
	"fmt"
	"slices"
	"testing"
)

// verbatimWritersContract are the names VerbatimTextWriters answers, in the order it answers
// them, which is the order R1's seventh case names the writers in.
var verbatimWritersContract = []string{
	"first front matter", "later front matter", "inline html",
	"attribute written as it stands", "code span across lines",
}

// verbatimWriterOfField is the writer each flagged field of the inventory stands for, as the
// inventory's blocks hold it: a block of a later front-matter node, since verbatimBlock builds
// the block alone and this test reads it as a later one.
var verbatimWriterOfField = map[verbatimField]string{
	{owner: "frontmatter"}:                       "later front matter",
	{owner: "html", attribute: "value"}:          "inline html",
	{owner: "code_block", attribute: "language"}: "attribute written as it stands",
	{owner: "link", attribute: "title"}:          "attribute written as it stands",
	{owner: "image", attribute: "title"}:         "attribute written as it stands",
	{owner: "inlineCode"}:                        "code span across lines",
}

// The writers of a block are named exactly where the cause flags it, each once and in the
// contract's order, over every block of the corpus and over every shape the inventory of P7's
// seventh case writes (TestEveryVerbatimWriterIsFlagged's own shapes). This is a head-only test:
// at the base it fails naming the probe method the head holds and the base does not.
func TestVerbatimTextWritersNameWhatTheCauseFlags(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	cause := headPrimitive[func(block *Node, first bool) string](t, probe, "VerbatimTextCause")
	writers := headPrimitive[func(block *Node, first bool) []string](t, probe, "VerbatimTextWriters")

	// held names the writers of one block and holds them to the cause: a block the cause flags
	// names at least one writer and a block it does not names none, and every name is one of
	// the contract's, once, in the contract's order.
	held := func(what string, block *Node, first bool) []string {
		t.Helper()
		names := writers(block, first)
		if flagged := cause(block, first) != ""; flagged != (len(names) > 0) {
			t.Errorf("%s: the cause flags it (%t) and its writers are %v", what, flagged, names)
		}
		at := -1
		for _, name := range names {
			index := slices.Index(verbatimWritersContract, name)
			switch {
			case index < 0:
				t.Errorf("%s: %q is no writer of the contract %v", what, name, verbatimWritersContract)
			case index <= at:
				t.Errorf("%s: the writers %v are repeated or out of the contract's order %v", what, names, verbatimWritersContract)
			default:
				at = index
			}
		}
		return names
	}

	// Every top-level block of every corpus document, as the document's first block and as a
	// later one: the two readings differ for a front-matter node alone.
	for _, named := range corpusTrees(t) {
		for at, block := range named.tree.Children {
			held(fmt.Sprintf("%s block %d", named.name, at+1), block, at == 0)
			held(fmt.Sprintf("%s block %d read as a later block", named.name, at+1), block, false)
		}
	}

	// Every shape the inventory writes: a flagged row's block names that field's own writer,
	// and a held row's block names none. A field the inventory has no row for is
	// TestEveryVerbatimWriterIsFlagged's own failure, not this test's.
	for _, field := range verbatimFields(t) {
		row, named := verbatimInventory[field]
		if !named {
			continue
		}
		writer, names := verbatimWriterOfField[field]
		if row.flagged != names {
			t.Errorf("%s is flagged by the inventory (%t) and this test names a writer for it (%t): name the writer of every flagged field",
				field, row.flagged, names)
			continue
		}
		for _, value := range verbatimProbes(field) {
			block, ok := verbatimBlock(field, value)
			if !ok {
				continue
			}
			what := fmt.Sprintf("%s holding %q", field, value)
			got := held(what, block, false)
			if !row.flagged || (row.flags != nil && !row.flags(value)) {
				continue
			}
			if !slices.Contains(got, writer) {
				t.Errorf("%s names the writers %v, want %q among them (%s)", what, got, writer, row.reason)
			}
		}
	}

	// The two front-matter writers, which a block alone cannot tell apart: a first front-matter
	// node the parser reads back as closed front matter covering the whole of it holds no
	// writer, one it does not holds the first writer, and the same node after any other block
	// holds the later writer.
	closed := &Node{Type: "frontmatter", Children: []*Node{{Type: "text", Text: "---\nkey: value\n---"}}}
	open := &Node{Type: "frontmatter", Children: []*Node{{Type: "text", Text: "---\nkey: value"}}}
	for _, row := range []struct {
		what  string
		block *Node
		first bool
		want  []string
	}{
		{"a first front-matter node the parser reads whole", closed, true, nil},
		{"a first front-matter node the parser does not read whole", open, true, []string{"first front matter"}},
		{"a later front-matter node", closed, false, []string{"later front matter"}},
		{"a later front-matter node the parser would not read whole", open, false, []string{"later front matter"}},
	} {
		if got := held(row.what, row.block, row.first); !slices.Equal(got, row.want) {
			t.Errorf("%s names the writers %v, want %v", row.what, got, row.want)
		}
	}

	// A block holding two writers names both, in the contract's order.
	two := &Node{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "a\n~~~\nb", Marks: []Mark{{Type: "inlineCode"}}},
		{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<span>")}}},
	}}
	want := []string{"inline html", "code span across lines"}
	if got := held("a paragraph holding a code span across lines and an html node", two, false); !slices.Equal(got, want) {
		t.Errorf("the paragraph holding two writers names %v, want %v", got, want)
	}
}
