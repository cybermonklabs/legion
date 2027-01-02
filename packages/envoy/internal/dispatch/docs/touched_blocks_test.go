package docs

import (
	"slices"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const maxTouchedBlocks = 64

type touchedBlocks struct {
	blocks []crdt.SharedType
	whole  bool
}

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

func (t *touchedBlocks) reset() {
	clear(t.blocks)
	t.blocks, t.whole = t.blocks[:0], false
}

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
