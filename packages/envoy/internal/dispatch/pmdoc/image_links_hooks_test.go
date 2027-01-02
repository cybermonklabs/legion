//go:build testhooks

package pmdoc

import (
	"slices"
	"testing"
)

func init() { CreateImageLinksForTest(true) }

// This build reads the link around a picture and does not create it yet, so an open page of the
// release before goes on writing: a document without such a link holds nothing that page would
// remove. A write that brings the first one stores the picture without it, on every way that text
// enters a document, and reports the number for the server's log. Where the document holds a
// linked picture already, the write keeps each link of its text, since one that the document holds
// must never be lost.
//
//nolint:paralleltest // it turns off what the whole process creates (CreateImageLinksForTest).
func TestAWriteBringsNoPicturesLinkIntoADocumentThatHoldsNone(t *testing.T) {
	const (
		linked   = "[![x](i.png \"t\")](https://u.com \"lt\")"
		untitled = "[![x](i.png \"t\")](https://u.com)"
		plain    = "![x](i.png \"t\")"
		table    = "| A |\n| - |\n| one |\n"
	)
	holding := map[string]*Node{}
	for name, markdown := range map[string]string{"no picture": "Before.\n\n" + table, "a linked picture": untitled + "\n\n" + table} {
		tree, err := ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatalf("write a document that holds %s: %v", name, err)
		}
		holding[name] = tree
	}
	restore := CreateImageLinksForTest(false)
	t.Cleanup(restore)

	inline := func(nodes []*Node, err error) (*Node, error) {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: nodes}}}, err
	}
	for _, way := range []struct {
		name string
		read func(held *Node, budget *WriteBudget) (*Node, error)
	}{
		{"a whole text", func(held *Node, budget *WriteBudget) (*Node, error) {
			tree, _, read, err := ParseWritten(linked+"\n", held)
			budget.droppedImageLinks = read.DroppedImageLinks
			return tree, err
		}},
		{"a whole text written anew over the document", func(held *Node, budget *WriteBudget) (*Node, error) {
			tree, _, read, err := ParseWrittenOver(linked+"\n", held)
			budget.droppedImageLinks = read.DroppedImageLinks
			return tree, err
		}},
		{"a fragment", func(held *Node, budget *WriteBudget) (*Node, error) {
			return ParseFragmentHolding(linked+"\n", false, budget, held)
		}},
		{"a line", func(held *Node, budget *WriteBudget) (*Node, error) {
			return inline(ParseInlineReferring(linked, nil, budget, held))
		}},
		{"a line that refers to a footnote", func(held *Node, budget *WriteBudget) (*Node, error) {
			nodes, err := ParseInlineReferring(linked+"[^a]", []string{"a"}, budget, held)
			if err == nil && (len(nodes) != 2 || nodes[1].Type != "footnote_reference") {
				t.Fatalf("the line reads as %d nodes, want the picture and the footnote's reference", len(nodes))
			}
			return inline(slices.Clip(nodes[:min(1, len(nodes))]), err)
		}},
		{"a table's row", func(held *Node, budget *WriteBudget) (*Node, error) {
			valid, err := ValidateDocument(held, "InsertTableRows")
			if err != nil {
				return nil, err
			}
			row, err := FindQuote(held, "one", nil, nil)
			if err != nil {
				return nil, err
			}
			next, inserted, err := valid.InsertTableRows(row, "| "+linked+" |", true, nil, budget)
			if err != nil || !inserted {
				t.Fatalf("insert a table's row: inserted %t, %v", inserted, err)
			}
			rows := next.Children[1].Children
			return inline(rows[len(rows)-1].Children[0].Children[0].Children, nil)
		}},
	} {
		for held, want := range map[string]struct {
			text    string
			dropped int
		}{"no picture": {plain + "\n", 1}, "a linked picture": {linked + "\n", 0}} {
			t.Run(way.name+" into a document that holds "+held, func(t *testing.T) {
				before := mustRender(t, holding[held])
				budget := NewWriteBudget()
				tree, err := way.read(holding[held], budget)
				if err != nil {
					t.Fatalf("read the text: %v", err)
				}
				if got := mustRender(t, tree); got != want.text || budget.DroppedImageLinks() != want.dropped {
					t.Errorf("the write holds %q with %d links dropped, want %q with %d", got, budget.DroppedImageLinks(), want.text, want.dropped)
				}
				if after := mustRender(t, holding[held]); after != before {
					t.Errorf("the document it starts from renders %q afterwards, want %q", after, before)
				}
			})
		}
	}

	replacement, _, err := ParseWrittenAsReplacement(linked + "\n")
	if err != nil {
		t.Fatalf("read a replacement of a document it does not know: %v", err)
	}
	if got := mustRender(t, replacement); got != plain+"\n" {
		t.Errorf("a replacement of a document it does not know holds %q, want %q", got, plain+"\n")
	}
	restore()
	if tree, _, read, err := ParseWritten(linked+"\n", nil); err != nil || mustRender(t, tree) != linked+"\n" || read.DroppedImageLinks != 0 {
		t.Errorf("control: a process that creates the link stores %v with %d links dropped (%v), want the link kept", tree, read.DroppedImageLinks, err)
	}
}
