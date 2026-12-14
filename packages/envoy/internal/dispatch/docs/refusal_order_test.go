package docs

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A write's refusals all read the document-level blocks it changed. The write now finds those
// blocks once and passes the answer on (matchedBlocks), where each refusal found them for itself,
// so these tests hold the one walk to the two lookups it replaced and the refusals to the words
// they are given in.

// TestEditRefusalsKeepTheirWords pins the refusals that read a write's changed blocks: each case
// trips one, and the whole message is the one this package gives. A write whose changed blocks
// were found over the wrong tree, or over the wrong range of it, waves one of these through or
// names another block.
func TestEditRefusalsKeepTheirWords(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		document string
		tableID  string
		op       model.EditOp
		field    string
		reason   string
	}{
		{
			name:     "html that opens a block where it lands",
			document: "Intro.\n\nBody.\n",
			op:       model.EditOp{Op: "replace", Find: "Body.", With: "<div>x</div>"},
			field:    "with",
			reason:   `with "<div>x</div>" is HTML that opens a block where it lands, and the Proof schema carries no block HTML; keep the HTML inside a line, where it opens no block. ` + pmdoc.NothingStoredSendAgain,
		},
		{
			name:     "a line break that reshapes the block it lands in",
			document: "# Body.\n",
			op:       model.EditOp{Op: "replace", Find: "Body.", With: "a `x\ny` b"},
			field:    "with",
			reason:   "with \"a `x\\ny` b\" is text the document reads back as another block where it lands (the document's end reads back as a paragraph); write it inside a line of text. " + pmdoc.NothingStoredSendAgain,
		},
		{
			name:     "code holding a pipe in a table cell",
			document: "| h |\n| --- |\n| Body. |\n",
			tableID:  "table-1",
			op:       model.EditOp{Op: "replace", Find: "Body.", With: "`a\\|b`"},
			field:    "with",
			reason:   "with \"`a\\\\|b`\" leaves code the document cannot store where it lands: table \"table-1\" holds code in row 1, column 0 (under the header \"h\") whose text has a | right after a backslash, \"a\\|b\", which a table cell's markdown cannot write: in a cell a | is written \\|, in code too, \\\\| ends the cell, and a backslash escapes nothing in code; drop the backslash before the |, or end the code before the | and write the | as text. " + pmdoc.NothingStoredSendAgain,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := refusalTree(t, test.document, test.tableID)
			_, err := applyAlone(tree, test.op)
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) {
				t.Fatalf("%s = %v, want an *ErrInvalidOp", test.op.Op, err)
			}
			if invalid.Field != test.field || invalid.Reason != test.reason {
				t.Fatalf("refusal = {%q, %q}, want {%q, %q}", invalid.Field, invalid.Reason, test.field, test.reason)
			}
		})
	}
}

// Three covered refusals that no input sent through their routes reaches still tell the sender,
// after their reason, that nothing was stored: each is called on a tree its write could leave. A
// line feed inside a heading's code reshapes the heading, which the replace's and the accept's
// refusals of code that reshapes its block answer; and an empty suggestion over the end of one
// table and the start of the next, spliced and settled as an accept splices and settles it, leaves
// a table that reads back as another block, which the accept's refusal of text that empties a
// paragraph answers.
func TestCoveredRefusalsNoRouteReachesSayNothingWasStored(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, err error, says, then string) {
		t.Helper()
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) || !strings.Contains(invalid.Reason, says) || !strings.Contains(invalid.Reason, ". "+then) {
			t.Fatalf("refusal = %v, want an *ErrInvalidOp saying %q and then %q", err, says, then)
		}
	}
	valid := func(t *testing.T, tree *pmdoc.Node) pmdoc.ValidDocument {
		t.Helper()
		document, err := pmdoc.ValidateDocument(tree, t.Name())
		if err != nil {
			t.Fatal(err)
		}
		return document
	}

	t.Run("code that reshapes the block holding it", func(t *testing.T) {
		before := refusalTree(t, "# a `x` b\n", "")
		at, ok := pmdoc.ContainingTextblock(before, 1)
		if !ok || at.Node.Type != "heading" {
			t.Fatalf("position 1 of %v is in %v, want the heading", before, at.Node)
		}
		found, err := matchedBlocks(valid(t, before), at.Content)
		if err != nil {
			t.Fatal(err)
		}
		after := refusalTree(t, "# a `x` b\n", "")
		reshaped := false
		for _, child := range after.Children[0].Children {
			if child.Text == "x" {
				child.Text, reshaped = "x\ny", true
			}
		}
		if !reshaped {
			t.Fatalf("the heading %v holds no code x", after.Children[0])
		}
		refused(t, refuseCodeThatReshapesItsBlock(valid(t, before), after, found, at, "with", "x\ny", blockReadBacks{}),
			"changes how the block holding this code block reads back", pmdoc.NothingStoredSendAgain)
		refused(t, refuseAcceptedCodeThatReshapes(valid(t, before), after, found, at, "x\ny", blockReadBacks{}),
			"changes how the heading reads back", pmdoc.NothingStoredAcceptAgain+" Or reply asking for a change that stays inside the code block.")
	})

	t.Run("an accepted suggestion that empties a paragraph its block needs", func(t *testing.T) {
		const markdown = "| AAA | BBB |\n| :--- | :--- |\n| CCC | DDD |\n\n| EEE | FFF |\n| :--- | :--- |\n| GGG | HHH |\n"
		before := refusalTree(t, markdown, "")
		cell := func(text string) pmdoc.TextblockAt {
			t.Helper()
			for position := range 128 {
				if held, ok := pmdoc.ContainingTextblock(before, position); ok && len(held.Node.Children) == 1 && held.Node.Children[0].Text == text {
					return held
				}
			}
			t.Fatalf("%q holds no cell %s", markdown, text)
			return pmdoc.TextblockAt{}
		}
		at := cell("DDD")
		match := pmdoc.Range{From: at.Content.From, To: cell("FFF").Content.To}
		document := valid(t, before)
		found, err := matchedBlocks(document, match)
		if err != nil {
			t.Fatal(err)
		}
		emptied := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph"}}}
		after, _, err := document.SpliceCut(match, emptied)
		if err != nil {
			t.Fatal(err)
		}
		after = settleAccepted(document, after, found, "")
		err = refuseUnreadableAccept(document, after, found, match, at, "", emptied, blockReadBacks{})
		if err == nil {
			err = refuseReshapedAccept(document, after, found, match, at, "", emptied, blockReadBacks{})
		}
		refused(t, err, "empties the paragraph this table cell holds, and the table cell cannot be written with it empty", pmdoc.NothingStoredAcceptAgain)
	})
}

// The positive control for those refusals: a replacement that leaves the block readable, in its
// own shape, and its code writable in a cell is applied, so none of them refuses a write by
// reading blocks the write never changed.
func TestEditRefusalsKeepAWriteTheyDoNotJudge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, document, with, want string }{
		{"html inside a line", "Intro.\n\nfoo Body. bar\n", "<div>x</div>", "Intro.\n\nfoo <div>x</div> bar\n"},
		{"code without a pipe in a cell", "| h |\n| --- |\n| Body. |\n", "`a b`", "| h |\n| --- |\n| `a b` |\n"},
		{"plain text over a heading", "# Body.\n", "Other", "# Other\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := refusalTree(t, test.document, "")
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "Body.", With: test.with})
			if err != nil {
				t.Fatalf("replace: %v", err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("markdown = %q, want %q", markdown, test.want)
			}
		})
	}
}

// refusalTree parses document and, with tableID given, names its first block, so a refusal that
// quotes that block's id reads the same at every run.
func refusalTree(t *testing.T, document, tableID string) *pmdoc.Node {
	t.Helper()
	tree, err := parseInput(document)
	if err != nil {
		t.Fatal(err)
	}
	if tableID != "" {
		tree.Children[0].Attrs.BlockID = pmdoc.Some(tableID)
	}
	return tree
}
