package pmdoc

import (
	"fmt"
	"testing"
)

// Six operations an edit makes over a tree it has already validated are methods on ValidDocument,
// each with a plain-tree function of the same name that validates and then calls the method:
// MoveBlock, FindHeading, DeleteTableRow, DeleteTableColumn, TableRowMarks and TableColumnMarks.

// blockIDsIn is every block id the tree carries, in document order.
func blockIDsIn(tree *Node) []string {
	var ids []string
	Walk(tree, func(node *Node) bool {
		if node.Type != "doc" && !isInlineNodeType(node.Type) {
			if id := node.ID(); id != "" {
				ids = append(ids, id)
			}
		}
		return true
	})
	return ids
}

// headingTitlesIn is the text of every document-level heading, as FindHeading matches it.
func headingTitlesIn(tree *Node) []string {
	var titles []string
	for _, child := range tree.Children {
		if child.Type == "heading" {
			titles = append(titles, TextContent(child))
		}
	}
	return titles
}

// errorDiff reports how two errors differ, or "" when they do not, by their text: every caller
// serves an error's own words.
func errorDiff(wantErr, gotErr error) string {
	switch {
	case (wantErr == nil) != (gotErr == nil):
		return fmt.Sprintf("errors: want %v, got %v", wantErr, gotErr)
	case wantErr != nil && wantErr.Error() != gotErr.Error():
		return fmt.Sprintf("errors: want %q, got %q", wantErr.Error(), gotErr.Error())
	}
	return ""
}

// The zero ValidDocument refuses each of the six with the words its plain-tree function gives a
// nil tree, and reaches no nil dereference.
func TestTheZeroValidDocumentRefusesTheBlockAndTableOperations(t *testing.T) {
	t.Parallel()
	zero := ValidDocument{}
	for _, test := range []struct {
		name string
		want func() error
		got  func() error
	}{
		{
			name: "MoveBlock",
			want: func() error { _, err := MoveBlock(nil, "b", Range{}, true); return err },
			got:  func() error { _, err := zero.MoveBlock("b", Range{}, true); return err },
		},
		{
			name: "FindHeading",
			want: func() error { _, err := FindHeading(nil, "title", nil); return err },
			got:  func() error { _, err := zero.FindHeading("title", nil); return err },
		},
		{
			name: "DeleteTableRow",
			want: func() error { _, err := DeleteTableRow(nil, "b", 0); return err },
			got:  func() error { _, err := zero.DeleteTableRow("b", 0); return err },
		},
		{
			name: "DeleteTableColumn",
			want: func() error { _, err := DeleteTableColumn(nil, "b", 0); return err },
			got:  func() error { _, err := zero.DeleteTableColumn("b", 0); return err },
		},
		{
			name: "TableRowMarks",
			want: func() error { _, err := TableRowMarks(nil, "b", 0); return err },
			got:  func() error { _, err := zero.TableRowMarks("b", 0); return err },
		},
		{
			name: "TableColumnMarks",
			want: func() error { _, err := TableColumnMarks(nil, "b", 0); return err },
			got:  func() error { _, err := zero.TableColumnMarks("b", 0); return err },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			want, got := test.want(), test.got()
			if !isSchemaRefusal(got, test.name+" wants a document") {
				t.Fatalf("the zero ValidDocument's %s = %v, want the wants-a-document refusal", test.name, got)
			}
			if diff := errorDiff(want, got); diff != "" {
				t.Fatalf("the zero ValidDocument's %s %s", test.name, diff)
			}
		})
	}
}
