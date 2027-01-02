package doctext

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Splice puts changed blocks beside the stored text of the blocks that stay.
func Splice(_ context.Context, _ Codec, before *pmdoc.RenderedDocument, changes []Change) (*pmdoc.RenderedDocument, error) {
	tree := &pmdoc.Node{Type: before.Tree.Type, Attrs: before.Tree.Attrs}
	at := 0
	for _, change := range changes {
		if change.Inside != nil && change.To == at {
			continue
		}
		tree.Children = append(append(tree.Children, before.Tree.Children[at:change.From]...), change.Blocks...)
		at = change.To
	}
	tree.Children = append(tree.Children, before.Tree.Children[at:]...)
	text, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	return &pmdoc.RenderedDocument{Tree: tree, Markdown: text, Offsets: offsets, Layout: layout, Schema: before.Schema}, err
}
