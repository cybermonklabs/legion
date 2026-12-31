package pmdoc

// RenderedDocument is a document with what rendering it gave: Tree is the document as it was
// rendered, and Markdown, Offsets and Layout are what RenderWithLayout answered for it. Schema is
// the mark that ServedSchema gave before Tree was read. A document can have no Layout, and Schema
// then still says which schema its Markdown was written under.
//
// Layout.Splice reads Tree after an edit, so nothing may change it. An edit works on a tree of its
// own.
type RenderedDocument struct {
	Tree     *Node
	Markdown string
	Offsets  []BlockOffset
	Layout   *Layout
	Schema   Schema
}
