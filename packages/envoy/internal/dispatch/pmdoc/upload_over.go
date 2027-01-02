package pmdoc

import "fmt"

// BlocksAsRead is the top-level blocks of tree as a read of its Markdown makes them, with the ids that
// they have. A block that Markdown does not write is nil. It answers false where only a read of the
// Markdown can say how a block reads.
func BlocksAsRead(tree *Node) ([]*Node, bool) {
	form, ok := readForm(asWritten(tree))
	if !ok || len(form.Children) != len(tree.Children) {
		return nil, false
	}
	for index := range form.Children {
		if !isWritten(form, index) {
			form.Children[index] = nil
		}
	}
	return form.Children, true
}

// IdentifyUpload makes the checks of ParseWritten on the blocks that an upload gives a document, and
// gives them the ids that the blocks of live have. An untyped block loses the id that it has in doc.
// Who wrote the blocks proves that their Markdown reads back.
func IdentifyUpload(doc, live *Node) (*Node, *StandIns, error) {
	doc = withoutUntypedIDs(doc)
	if err := validateBesideChildren(doc, 0); err != nil {
		return nil, nil, fmt.Errorf("check the blocks of an upload: %w", err)
	}
	return identifiedForWrite(doc, live, live, false)
}

// GivePageIDs gives a heading the id that the page gave it. No Markdown holds that id, so it comes
// after the text is written.
func (s *StandIns) GivePageIDs() { s.givePageIDs() }

// UploadContentError says what breaks the content rule of a typed block in the blocks that an upload
// writes.
func UploadContentError(blocks []*Node) error {
	doc := &Node{Type: "doc", Children: blocks}
	var broken error
	Walk(doc, func(node *Node) bool {
		if broken == nil && IsTypedBlock(node.Type) {
			broken = validateContent(node)
		}
		return broken == nil
	})
	if broken != nil {
		return broken
	}
	if err := writtenContentError(doc); err != nil {
		return err
	}
	return AskWrittenContentError(doc)
}

// BrokenContentError is the refusal of a typed block that a reader could not make a block of: broke
// stands in it, and rule is what its type allows.
func BrokenContentError(name, id, rule, broke string) error {
	if TypeWaitsOnPerson(name) {
		return askBreakError(id, "", broke)
	}
	return contentRuleError(name, BlockContentRule(rule))
}

func isWritten(node *Node, index int) bool {
	child := node.Children[index]
	if len(node.Children) == 1 || child.Type != "paragraph" || len(child.Children) != 0 {
		return true
	}
	return index == 0 && node.Children[1].Type != "paragraph" && (node.Type == "list_item" || opensWithAParagraph(node.Type))
}

// ReadBackOf is what ParseWritten answers of an upload that d renders, where who wrote d has proved
// that its text reads back. No node of d stands in it.
func (d *RenderedDocument) ReadBackOf() WrittenReadBack {
	return WrittenReadBack{Markdown: d.Markdown, Tree: cloneNode(d.Tree), reading: d.Layout.Reading(), schema: d.Schema, written: d}
}
