package pmdoc

import (
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestMoveWriteRetiresCrossedXMLBlockOwners(t *testing.T) {
	t.Parallel()
	paragraph := func(id, text string) *Node {
		return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}, Children: []*Node{{Type: "text", Text: text}}}
	}
	first := paragraph("725355ff-9761-42c9-afa3-b683bac8bfad", "The curtain is red.")
	second := paragraph("1458bb47-e1db-48b7-ba84-ea56a1f4494f", "The bell is brass.")
	last := paragraph("3f7c2e15-751c-44a5-89d1-63097187b10e", "The door is open.")
	initial := &Node{Type: "doc", Children: []*Node{first, second, last}}
	reordered := &Node{Type: "doc", Children: []*Node{second, first, last}}
	before, err := ValidateDocument(initial, "seed a document for a move")
	if err != nil {
		t.Fatal(err)
	}
	want, err := ValidateDocument(reordered, "move the first paragraph")
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New()
	defer doc.Destroy()
	root := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(tx *crdt.Transaction) { err = UpdateDocument(tx, root, before, nil) })
	if err != nil {
		t.Fatal(err)
	}
	originalOwners := root.Children()
	doc.Transact(func(tx *crdt.Transaction) {
		_, err = UpdateMovedDocument(tx, root, before, nil, want, initial)
	})
	if err != nil {
		t.Fatal(err)
	}
	owners := root.Children()
	if len(owners) != 3 {
		t.Fatalf("the move left %d owners, want 3", len(owners))
	}
	for i, id := range []string{second.ID(), first.ID(), last.ID()} {
		owner, ok := owners[i].(*crdt.YXmlElement)
		if !ok || blockIDOf(owner) != id {
			t.Fatalf("owner %d is %v, want block %s", i, owners[i], id)
		}
	}
	if owners[0] == originalOwners[0] || owners[1] == originalOwners[1] {
		t.Fatal("the move kept a paragraph's original XML owner under a different block ID")
	}
	if owners[2] != originalOwners[2] {
		t.Fatal("the move retired the untouched paragraph's XML owner")
	}
}
