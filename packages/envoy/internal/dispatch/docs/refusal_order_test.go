package docs

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// If this test fails because it is brittle, delete it.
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
			reason:   `with "<div>x</div>" is HTML that opens a block where it lands, and the Proof schema carries no block HTML; keep the HTML inside a line, where it opens no block`,
		},
		{
			name:     "a line break in a heading of one line",
			document: "### Body.\n",
			op:       model.EditOp{Op: "replace", Find: "Body.", With: "a x\\\ny b"},
			field:    "with",
			reason:   "with \"a x\\\\\\ny b\" carries a hard break, which a heading or a table cell cannot hold: it is written on one line, so the break would end the block there; write the text without the break, or insert a new block after this one",
		},
		{
			name:     "code holding a pipe in a table cell",
			document: "| h |\n| --- |\n| Body. |\n",
			tableID:  "table-1",
			op:       model.EditOp{Op: "replace", Find: "Body.", With: "`a\\|b`"},
			field:    "with",
			reason:   "with \"`a\\\\|b`\" leaves code the document cannot store where it lands: table \"table-1\" holds code in row 1, column 0 (under the header \"h\") whose text has a | right after a backslash, \"a\\|b\", which a table cell's markdown cannot write: in a cell a | is written \\|, in code too, \\\\| ends the cell, and a backslash escapes nothing in code; drop the backslash before the |, or end the code before the | and write the | as text",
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

// If this test fails because it is brittle, delete it.
func TestEditRefusalsKeepAWriteTheyDoNotJudge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, document, with, want string }{
		{"html inside a line", "Intro.\n\nfoo Body. bar\n", "<div>x</div>", "Intro.\n\nfoo <div>x</div> bar\n"},
		{"code without a pipe in a cell", "| h |\n| --- |\n| Body. |\n", "`a b`", "| h |\n| --- |\n| `a b` |\n"},
		{"plain text over a heading", "# Body.\n", "Other", "# Other\n"},
		{"code over two lines in a heading", "# Body.\n", "a `x\ny` b", "a `x\ny` b\n===\n"},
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
