package docs

import (
	"slices"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// touchedBlocks is what a transaction touched under a document fragment, as noteChangedTypes
// records it: blocks lists the top-level blocks it changed something in, each once, and whole says
// that it changed the fragment itself, touched more blocks than blocks holds (maxTouchedBlocks), or
// changed something no walk could place in a block. This file holds the head's form of the
// touched-block assertion TestEveryCommitIntoALiveRoomIsClassifiedOnce makes (touchWatch,
// commit_classification_test.go); the base tree's form, with the same names and signatures, is
// production code in its replica.go.
type touchedBlocks struct {
	blocks []crdt.SharedType
	whole  bool
}

// touch records block, a top-level block of the fragment, as changed by the update, unless the
// update is already rendered whole; a block past maxTouchedBlocks renders it whole.
func (t *touchedBlocks) touch(block crdt.SharedType) {
	if t.whole || slices.Contains(t.blocks, block) {
		return
	}
	if len(t.blocks) == maxTouchedBlocks {
		t.whole = true
		return
	}
	t.blocks = append(t.blocks, block)
}

// reset forgets what the last update touched, dropping its references to the blocks and keeping
// the list's array for the next update.
func (t *touchedBlocks) reset() {
	clear(t.blocks)
	t.blocks, t.whole = t.blocks[:0], false
}

// noteChangedTypes records into what txn, a transaction of fragment's document, changed under
// fragment: each type ygo says txn changed (crdt.Transaction.ChangedTypes) is fragment itself, so
// the update is rendered whole, or sits in a top-level block, the type just below fragment on its
// Parent chain, which it records as touched; a chain that ends at another root type is outside
// what the rendering reads, and touches nothing. A type more than pmdoc.MaxTreeDepth levels down
// stands deeper than any node a document in the schema holds, so the walk up from it stops there
// and the update is rendered whole: each walk costs at most the schema's depth, however deep a
// peer nested the types it changed. The commit note records the blocks a commit touched by its own
// walk, with no cap (roomRendering.note).
func noteChangedTypes(txn *crdt.Transaction, fragment *crdt.YXmlFragment, into *touchedBlocks) {
	if into.whole {
		return
	}
	root := crdt.SharedType(fragment)
	for _, changed := range txn.ChangedTypes() {
		block, whole := fragmentChange(root, changed)
		if whole {
			into.whole = true
			return
		}
		if block == nil {
			continue
		}
		into.touch(block)
		if into.whole {
			return
		}
	}
}

// fragmentChange is the top-level block a changed type belongs to, or nil for another root.
// whole means the fragment itself changed or the parent chain exceeded the schema's depth.
func fragmentChange(root, changed crdt.SharedType) (block crdt.SharedType, whole bool) {
	if changed == root {
		return nil, true
	}
	block, parent := changed, changed.Parent()
	for level := 1; parent != nil && parent != root; level++ {
		if level == pmdoc.MaxTreeDepth {
			return nil, true
		}
		block, parent = parent, parent.Parent()
	}
	if parent == nil {
		return nil, false
	}
	return block, false
}
