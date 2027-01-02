package docs

import (
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type roomTree struct {
	mu     sync.Mutex
	schema pmdoc.Schema
	weight int64
}

type keptBlocks struct {
	schema pmdoc.Schema
	nodes  []*pmdoc.Node
}

func (r *roomRendering) keptTree() keptBlocks {
	r.tree.mu.Lock()
	defer r.tree.mu.Unlock()
	r.readMissingBlocks()
	kept := keptBlocks{schema: r.tree.schema, nodes: make([]*pmdoc.Node, len(r.blocks))}
	for index := range r.blocks {
		kept.nodes[index] = r.blocks[index].tree
	}
	return kept
}

func (r *roomRendering) keepTree(live *crdt.Doc) {
	live.View(func(*crdt.ApplyView) {
		r.tree.mu.Lock()
		defer r.tree.mu.Unlock()
		r.readMissingBlocks()
	})
}

func (r *roomRendering) readMissingBlocks() {
	if served := pmdoc.ServedSchema(); r.tree.schema != served {
		for index := range r.blocks {
			r.forgetTree(&r.blocks[index])
		}
		r.tree.schema = served
	}
	var missing []int
	var elements []*crdt.YXmlElement
	for index := range r.blocks {
		if element, ok := r.blocks[index].node.(*crdt.YXmlElement); ok && r.blocks[index].tree == nil {
			missing, elements = append(missing, index), append(elements, element)
		}
	}
	if len(missing) == 0 {
		return
	}
	for at, node := range pmdoc.ReadKeptBlocks(r.tree.schema, elements) {
		r.blocks[missing[at]].tree = node
		r.tree.weight += treeWeight(node)
	}
	r.resident.mu.Lock()
	defer r.resident.mu.Unlock()
	r.chargeTreeLocked()
}

func (r *roomRendering) forgetTree(block *roomBlock) {
	r.tree.weight -= treeWeight(block.tree)
	block.tree = nil
}

func (r *roomRendering) chargeTreeLocked() {
	r.resident.tree = r.tree.weight
	r.chargeKeptLocked()
}

func (s *Service) readKeepingTree(doc *crdt.Doc, kept keptBlocks) (markedTree, error) {
	s.forkTrees.read.Add(1)
	tree, err := pmdoc.ReadUnsharedKeeping(doc.GetXmlFragment(fragmentName), kept.schema, kept.nodes)
	if err != nil {
		return markedTree{schema: kept.schema}, documentSchemaError(err)
	}
	s.serviceSeams.runCheckKeptTree(doc, kept, tree)
	return markedTree{tree: tree, schema: kept.schema}, nil
}
