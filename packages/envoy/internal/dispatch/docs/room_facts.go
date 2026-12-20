package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// emptyDocument is a document with no block, whose since floors a room's required version.
var emptyDocument = &pmdoc.Node{Type: "doc"}

// requiredVersion is the room's required version (roomRendering.required), read without the lock.
func (r *roomRendering) requiredVersion() int {
	return int(r.required.Load())
}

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

// count adds block's facts to the room's counts by by, 1 or -1. A block with since 0 is one the
// room has not counted.
func (r *roomRendering) count(block roomBlock, by int32) {
	if block.since == 0 {
		return
	}
	if r.sinceCounts == nil {
		r.sinceCounts = make(map[int]int32)
	}
	if n := r.sinceCounts[block.since] + by; n == 0 {
		delete(r.sinceCounts, block.since)
	} else {
		r.sinceCounts[block.since] = n
	}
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

// settleRequired makes required the highest since with a count, floored at the empty document's.
func (r *roomRendering) settleRequired() {
	highest := pmdoc.DocumentSince(emptyDocument)
	for since := range r.sinceCounts {
		highest = max(highest, since)
	}
	r.required.Store(int64(highest))
}

// countTouched moves the room's counts by a commit spliced into its rendering or taken from a
// published write: each block touch deleted leaves them, and each block it changed or inserted
// (touch's reread) leaves with the facts it had and comes back with those of its tree as this
// commit read it (readBlock), which the splice validated, or which is the published write's
// validated tree.
func (r *roomRendering) countTouched(blocks []roomBlock) {
	for _, block := range r.scratch.dropped {
		r.count(block, -1)
	}
	for _, index := range r.scratch.reread {
		r.count(blocks[index], -1)
		blocks[index].since, blocks[index].shapes = pmdoc.BlockFacts(r.scratch.nodes[index])
		r.count(blocks[index], 1)
	}
	r.settleRequired()
}

// rebuildFacts counts blocks again from nothing: each block's facts from whole, the whole tree read
// of the state, where it holds one top-level node for each block, each an element, and otherwise
// from the block read through view and validated alone. A block that does not read - newer
// content, outside the schema, a child that is no element - holds no shape the room knows and
// counts its old since or this build's version, whichever is higher, so the room holds back every
// page below this build. The facts are known from here.
func (r *roomRendering) rebuildFacts(view *crdt.ApplyView, blocks []roomBlock, whole *pmdoc.Node) {
	clear(r.sinceCounts)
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
			block.since, block.shapes = pmdoc.BlockFacts(whole.Children[index])
		} else {
			block.since, block.shapes = readBlockFacts(view, block.node, block.since)
		}
		r.count(*block, 1)
	}
	r.factsUnknown = false
	r.settleRequired()
}

// readBlockFacts is the facts of node, a top-level child of the room's fragment, read through view
// and validated as a block of a document; for one that does not read, no shape and old or this
// build's version, whichever is higher.
func readBlockFacts(view *crdt.ApplyView, node crdt.SharedType, old int) (int, []pmdoc.Element) {
	if element, ok := node.(*crdt.YXmlElement); ok {
		if tree, err := pmdoc.ReadBlockForRenderingInView(view, element); err == nil {
			if _, err := pmdoc.ValidateReadDocument(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{tree}}); err == nil {
				return pmdoc.BlockFacts(tree)
			}
		}
	}
	return max(old, pmdoc.SchemaVersion()), nil
}
