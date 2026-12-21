package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// holdsShape reports whether a block of the room holds the content shape e; false while the
// room's facts are unknown. The caller holds the document's lock.
func (r *roomRendering) holdsShape(e pmdoc.Element) bool {
	return !r.factsUnknown && r.shapeCounts[e] > 0
}

// contentSince is the highest since among the content shapes the room holds, 0 for none, and this
// build's version while the room's facts are unknown. The caller holds the document's lock.
func (r *roomRendering) contentSince() int {
	if r.factsUnknown {
		return pmdoc.SchemaVersion()
	}
	highest := 0
	for e := range r.shapeCounts {
		if versions, declared := e.ContentVersions(); declared {
			highest = max(highest, versions.Since)
		}
	}
	return highest
}

// count adds the content shapes block holds to the room's counts by by, 1 or -1.
func (r *roomRendering) count(block roomBlock, by int32) {
	if len(block.shapes) > 0 && r.shapeCounts == nil {
		r.shapeCounts = make(map[pmdoc.Element]int32)
	}
	for _, e := range block.shapes {
		if n := r.shapeCounts[e] + by; n == 0 {
			delete(r.shapeCounts, e)
		} else {
			r.shapeCounts[e] = n
		}
	}
}

// countTouched moves the room's counts by a commit spliced into its rendering or taken from a
// published write: each block touch deleted leaves them, and each block it changed or inserted
// (touch's reread) leaves with the shapes it held and comes back with those of its tree as this
// commit read it (readBlock), which the splice validated, or which is the published write's
// validated tree.
func (r *roomRendering) countTouched(blocks []roomBlock) {
	for _, block := range r.scratch.dropped {
		r.count(block, -1)
	}
	for _, index := range r.scratch.reread {
		r.count(blocks[index], -1)
		_, blocks[index].shapes = pmdoc.BlockFacts(r.scratch.nodes[index])
		r.count(blocks[index], 1)
	}
}

// rebuildFacts counts blocks again from nothing: each block's shapes from whole, the whole tree
// read of the state, where it holds one top-level node for each block, each an element, and
// otherwise from the block read through view and validated alone. A block that does not read -
// newer content, outside the schema, a child that is no element - holds no shape the room knows.
// The facts are known from here.
func (r *roomRendering) rebuildFacts(view *crdt.ApplyView, blocks []roomBlock, whole *pmdoc.Node) {
	clear(r.shapeCounts)
	byChild := whole != nil && len(whole.Children) == len(blocks)
	for _, block := range blocks {
		if _, element := block.node.(*crdt.YXmlElement); !element {
			byChild = false
			break
		}
	}
	for index := range blocks {
		block := &blocks[index]
		if byChild {
			_, block.shapes = pmdoc.BlockFacts(whole.Children[index])
		} else {
			block.shapes = readBlockShapes(view, block.node)
		}
		r.count(*block, 1)
	}
	r.factsUnknown = false
}

// readBlockShapes is the content shapes of node, a top-level child of the room's fragment, read
// through view and validated as a block of a document; none for one that does not read.
func readBlockShapes(view *crdt.ApplyView, node crdt.SharedType) []pmdoc.Element {
	if element, ok := node.(*crdt.YXmlElement); ok {
		if tree, err := pmdoc.ReadBlockForRenderingInView(view, element); err == nil {
			if _, err := pmdoc.ValidateReadDocument(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{tree}}); err == nil {
				_, shapes := pmdoc.BlockFacts(tree)
				return shapes
			}
		}
	}
	return nil
}
