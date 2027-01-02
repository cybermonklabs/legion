package docupload

import (
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Document is the document that an upload makes. Tree holds no mark of a comment and no attribute that
// the server sets, since an upload never gives them. Changes makes its text of the stored one. A change
// without Written has a text that the parts did not give: it holds an id that this document gave, or
// lacks an attribute that they had.
type Document struct {
	Tree    *pmdoc.Node
	Stands  *pmdoc.StandIns
	Changes []doctext.Change
}

// WithoutImageLinks is r with each image of the document without the link around it.
func (r Reading) WithoutImageLinks() Reading {
	r.unlinks = true
	return r
}

// Document puts the reading and the stored blocks that stay together, makes the checks that need the
// whole document, and gives the blocks their ids. live is the tree of stored, without its image links
// where r goes without them. A reading of the whole text that is refused or Broken has no document.
func (r Reading) Document(stored *pmdoc.RenderedDocument, live *pmdoc.Node) (Document, error) {
	parts, blocks := r.Changes, r.kept
	if r.Whole != nil {
		whole := doctext.Change{To: len(stored.Tree.Children), Blocks: r.Whole.Blocks}
		if r.Whole.Written != nil {
			whole.Written = *r.Whole.Written
		}
		parts, blocks = []doctext.Change{whole}, make([]*pmdoc.Node, whole.To)
	}
	tree := &pmdoc.Node{Type: stored.Tree.Type, Attrs: stored.Tree.Attrs}
	var changes []doctext.Change
	var places []int
	at := 0
	add := func(change doctext.Change) {
		changes, places = append(changes, change), append(places, len(tree.Children))
		tree.Children = append(tree.Children, change.Blocks...)
		at = change.To
	}
	keep := func(to int) {
		for at < to {
			change := doctext.Change{From: at, To: at + 1}
			if blocks[at] != nil {
				change.Blocks = blocks[at : at+1]
			}
			add(change)
		}
	}
	for index, part := range parts {
		if index > 0 && part.Inside != nil && part.From == parts[index-1].From && part.To == parts[index-1].To {
			changes, places = append(changes, part), append(places, places[len(places)-1])
			continue
		}
		keep(part.From)
		add(part)
	}
	keep(len(blocks))
	read := tree.Children
	if r.unlinks {
		tree, _ = pmdoc.WithoutImageLinks(tree)
	}
	tree, stands, err := pmdoc.IdentifyUpload(tree, live)
	if err != nil {
		return Document{}, err
	}
	pmdoc.StripServerOwnedAttrs(tree)
	out := Document{Tree: tree, Stands: stands}
	for index, change := range changes {
		first := places[index]
		last := first + len(change.Blocks)
		blocks := tree.Children[first:last:last]
		if r.Whole == nil && change.To == change.From+1 && !change.Written.Same && len(blocks) == 1 && r.kept[change.From] != nil && blocks[0].EqualWithBlockIDs(r.kept[change.From]) {
			continue
		}
		change.Blocks = blocks
		if !change.Written.Same || !same(blocks, read[first:last]) {
			change.Written, change.Inside = doctext.Writing{}, nil
		}
		if last := len(out.Changes) - 1; last >= 0 && change.Inside == nil && change.From < change.To && out.Changes[last].From == change.From && out.Changes[last].To == change.To {
			continue
		}
		out.Changes = append(out.Changes, change)
	}
	stands.GivePageIDs()
	return out, nil
}

func same(blocks, others []*pmdoc.Node) bool {
	for index := range blocks {
		if !blocks[index].Equal(others[index]) {
			return false
		}
	}
	return true
}
