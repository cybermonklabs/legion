package pmdoc

// The display tree's encoding carries what a reader needs to draw the document and nothing
// else. It is the encoding alone that is cut: ReadForDisplay's tree is untouched, so the
// cross-reader differential, which holds that tree against the browser's engines
// (gen/differential.sh), still compares whole trees.
//
// What is left out is what the browser's schema puts back by itself. The dashboard builds the
// document node by node with `schema.nodes[type].create(attrs, content, marks)`
// (documentFromJSON, packages/dispatch/web/src/features/refs/markdown-engine.ts), and
// ProseMirror's NodeType.create fills every attribute the object does not name from that
// attribute's declared default. An attribute standing at its default is therefore bytes a
// reader pays for and then writes the same value over.
//
// The core attribute declarations specify which defaults may be left out.
// A field not marked for omission is written whole: a link's href has no
// editor default, and a table cell's alignment is written null for a column
// aligned nowhere, since a browser built before the editor's "none" default
// fills an absent alignment with "left". An image's link and link title are
// written whole too: the display read sets them only on a linked image, so an
// image with no link carries neither key (imageFields).
//
// The encoding writes every attribute a typed block holds.
// Its defaults are its own schema's, which the store can install over the built one while the
// process runs (Install), and a stored tree is keyed by its text, its mode and DisplayTreeVersion,
// never by a schema (texttrees): a default left out under one schema would be filled back under
// whichever schema the reader holds when that tree is served. Written whole, a typed block reads
// the same under every schema. Leaving those defaults out would change every tree that holds a
// typed block, testdata/display.json's among them, and so raise DisplayTreeVersion; the change
// that would read them from the manifest instead has to answer a schema
// installed while the process runs first.

// toDisplayJSON is node as a reader is sent it: its own JSON shape with every attribute that
// stands at its omittable default left out, and nothing written where that leaves an
// empty object or array (jsonNode's omitempty). The children are sized once rather than
// appended to, since a display tree is encoded whole and often.
func (n *Node) toDisplayJSON() *jsonNode {
	j := &jsonNode{Type: n.Type, Attrs: jsonSafeAttrs(n.Attrs.asMap(n.Type, true)), Text: n.Text}
	if len(n.Marks) > 0 {
		j.Marks = make([]jsonMark, len(n.Marks))
		for index, mark := range n.Marks {
			j.Marks[index] = jsonMark{Type: mark.Type, Attrs: jsonSafeAttrs(mark.Attrs.asMap(mark.Type, true))}
		}
	}
	if len(n.Children) > 0 {
		j.Content = make([]*jsonNode, len(n.Children))
		for index, child := range n.Children {
			j.Content[index] = child.toDisplayJSON()
		}
	}
	return j
}
