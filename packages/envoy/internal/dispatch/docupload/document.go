package docupload

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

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
	whole   bool
	held    []heldAsk
	renamed map[string]string
}

// Rendered is the text of the document. The blocks that stay keep the bytes that stored has for them.
func (d Document) Rendered(ctx context.Context, codec doctext.Codec, stored *pmdoc.RenderedDocument) (*pmdoc.RenderedDocument, error) {
	if !d.whole {
		spliced, err := doctext.Splice(ctx, codec, d.withNewIDs(stored), d.Changes)
		if err == nil {
			spliced.Tree = d.Tree
		}
		if !errors.Is(err, doctext.ErrWriteWhole) {
			return spliced, err
		}
	} else if written := d.Changes[0].Written; written != nil {
		if written.Refused != nil {
			return nil, written.Refused
		}
		return d.laidOut(codec, stored.Schema, *written)
	}
	blocks := withStandIns(d.Tree.Children, d.held)
	writings, err := codec.Write(ctx, []doctext.Run{{Blocks: blocks, Place: doctext.Whole}})
	if err != nil {
		return nil, err
	}
	if writings[0].Refused != nil {
		return nil, writings[0].Refused
	}
	if err := putBack(ctx, codec, d.held, &doctext.Reading{Blocks: blocks, Written: &writings[0]}); err != nil {
		return nil, err
	}
	return d.laidOut(codec, stored.Schema, *withIDs(writings[0], d.Tree.Children))
}

func (d Document) withNewIDs(stored *pmdoc.RenderedDocument) *pmdoc.RenderedDocument {
	if len(d.renamed) == 0 {
		return stored
	}
	out := *stored
	out.Offsets = slices.Clone(stored.Offsets)
	for index := range out.Offsets {
		if id, changed := d.renamed[out.Offsets[index].ID]; changed {
			out.Offsets[index].ID = id
		}
	}
	return &out
}

func newIDs(ids map[string]string, stored, read, given *pmdoc.Node) {
	here := map[string]string{}
	pmdoc.Walk(stored, func(block *pmdoc.Node) bool {
		if id := block.ID(); id != "" {
			here[id] = ""
		}
		return true
	})
	var pair func(read, given *pmdoc.Node)
	pair = func(read, given *pmdoc.Node) {
		if _, stays := here[read.ID()]; stays {
			here[read.ID()] = given.ID()
		}
		for index, child := range read.Children {
			pair(child, given.Children[index])
		}
	}
	pair(read, given)
	for id, now := range here {
		if id != now {
			ids[id] = now
		}
	}
}

func (d Document) laidOut(codec doctext.Codec, schema pmdoc.Schema, written doctext.Writing) (*pmdoc.RenderedDocument, error) {
	document, ok := pmdoc.LayoutOf(schema, written.Markdown, d.Tree.Children, written.Starts, written.Offsets, pmdoc.TextCounts(written.Counts))
	if !ok {
		return nil, fmt.Errorf("%w: the text of a whole upload does not say where its %d blocks stand", doctext.ErrRequest, len(d.Tree.Children))
	}
	if _, edits := codec.Editor(); edits && written.Same {
		blocks := document.Layout.Blocks()
		document.Layout = document.Layout.WithEditorBytes(func(block int) []pmdoc.Bytes {
			return []pmdoc.Bytes{{To: blocks[block].To - blocks[block].From}}
		})
	}
	return document, nil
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
		whole.Written = r.Whole.Written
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
	out := Document{Tree: tree, Stands: stands, whole: r.Whole != nil, held: r.held, renamed: map[string]string{}}
	var before [][]*pmdoc.Node
	for index, change := range changes {
		first := places[index]
		last := first + len(change.Blocks)
		blocks := tree.Children[first:last:last]
		if r.Whole == nil && change.To == change.From+1 && change.Written == nil && len(blocks) == 1 && r.kept[change.From] != nil && blocks[0].EqualWithBlockIDs(r.kept[change.From]) {
			continue
		}
		change.Blocks = blocks
		if change.Written == nil || !same(blocks, read[first:last]) {
			change.Written, change.Inside = nil, nil
		}
		if change.From == change.To && len(blocks) == 0 {
			continue
		}
		if last := len(out.Changes) - 1; last >= 0 && change.Inside == nil && change.From < change.To && out.Changes[last].From == change.From && out.Changes[last].To == change.To {
			continue
		}
		out.Changes, before = append(out.Changes, change), append(before, read[first:last])
	}
	stands.GivePageIDs()
	for index := range out.Changes {
		change := &out.Changes[index]
		if change.Written != nil {
			change.Written = withIDs(*change.Written, change.Blocks)
		}
		if change.Inside != nil && (index == 0 || out.Changes[index-1].From != change.From) {
			newIDs(out.renamed, stored.Tree.Children[change.From], before[index][0], change.Blocks[0])
		}
	}
	return out, nil
}

func withIDs(written doctext.Writing, blocks []*pmdoc.Node) *doctext.Writing {
	offsets := written.Offsets
	written.Offsets = make([]pmdoc.BlockOffset, 0, len(offsets))
	for _, offset := range offsets {
		if path, unnamed := strings.CutPrefix(offset.ID, "/"); unnamed {
			offset.ID = blockAt(blocks, path).ID()
		}
		if offset.ID != "" {
			written.Offsets = append(written.Offsets, offset)
		}
	}
	return &written
}

func blockAt(blocks []*pmdoc.Node, path string) *pmdoc.Node {
	var block *pmdoc.Node
	for step := range strings.SplitSeq(path, ".") {
		index, err := strconv.Atoi(step)
		if err != nil || index < 0 || index >= len(blocks) {
			return &pmdoc.Node{}
		}
		block = blocks[index]
		blocks = block.Children
	}
	return block
}

func movedPath(id string, above []int, by int) string {
	path, unnamed := strings.CutPrefix(id, "/")
	if !unnamed {
		return id
	}
	first, below, deeper := strings.Cut(path, ".")
	index, err := strconv.Atoi(first)
	if err != nil {
		return id
	}
	var out strings.Builder
	out.WriteByte('/')
	for _, step := range above {
		out.WriteString(strconv.Itoa(step) + ".")
	}
	out.WriteString(strconv.Itoa(index + by))
	if deeper {
		out.WriteString("." + below)
	}
	return out.String()
}

func (s *stretch) path() []int {
	if s.outer == nil {
		return []int{0}
	}
	return append(s.outer.path(), s.at)
}

func same(blocks, others []*pmdoc.Node) bool {
	for index := range blocks {
		if !blocks[index].Equal(others[index]) {
			return false
		}
	}
	return true
}
