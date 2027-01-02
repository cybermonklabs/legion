package docs

import (
	"slices"
	"sync"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const keptTreeAfterUse = 5 * time.Minute

type roomTree struct {
	mu     sync.Mutex
	schema pmdoc.Schema
	weight int64
	used   time.Time
}

type keptBlocks struct {
	schema pmdoc.Schema
	nodes  []*pmdoc.Node
}

func (r *roomRendering) keptTree() keptBlocks {
	r.tree.mu.Lock()
	defer r.tree.mu.Unlock()
	r.tree.used = r.clock.Now()
	r.readMissingBlocks()
	return r.standingBlocks()
}

func (r *roomRendering) standingTree() keptBlocks {
	r.tree.mu.Lock()
	defer r.tree.mu.Unlock()
	return r.standingBlocks()
}

func (r *roomRendering) renewTree() {
	r.tree.mu.Lock()
	defer r.tree.mu.Unlock()
	if !r.tree.used.IsZero() {
		r.tree.used = r.clock.Now()
	}
}

func (r *roomRendering) standingBlocks() keptBlocks {
	kept := keptBlocks{schema: r.tree.schema, nodes: make([]*pmdoc.Node, len(r.blocks))}
	for index := range r.blocks {
		kept.nodes[index] = r.blocks[index].tree
	}
	return kept
}

func (r *roomRendering) documentOfTree(schema pmdoc.Schema) *pmdoc.Node {
	kept := r.keptTree()
	if kept.schema != schema || slices.Contains(kept.nodes, nil) {
		return nil
	}
	return &pmdoc.Node{Type: "doc", Children: kept.nodes}
}

func (r *roomRendering) dropTree(live *crdt.Doc, unusedSince time.Time) {
	live.View(func(*crdt.ApplyView) {
		r.tree.mu.Lock()
		defer r.tree.mu.Unlock()
		if !r.tree.used.IsZero() && !r.tree.used.After(unusedSince) {
			r.endTree()
		}
	})
}

func (r *roomRendering) endTree() {
	r.tree.used = time.Time{}
	r.forgetBlocks()
	r.resident.mu.Lock()
	defer r.resident.mu.Unlock()
	r.resident.entry, r.resident.flight = nil, nil
	r.chargeTreeLocked()
}

func (s *Service) dropUnusedTree(room string, now time.Time) {
	live := s.srv.GetDoc(room)
	if live == nil {
		return
	}
	if rendering := s.renderingOf(live); rendering != nil {
		rendering.dropTree(live, now.Add(-keptTreeAfterUse))
	}
}

func (r *roomRendering) readMissingBlocks() {
	if served := pmdoc.ServedSchema(); r.tree.schema != served {
		r.forgetBlocks()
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
	r.paths.treeBlockReads.Add(uint64(len(missing)))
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

func (r *roomRendering) forgetBlocks() {
	for index := range r.blocks {
		r.blocks[index].tree = nil
	}
	r.tree.weight = 0
}

func (r *roomRendering) checkTree(live *crdt.Doc, kept keptBlocks, read *pmdoc.Node) {
	if kept.schema != pmdoc.ServedSchema() || len(kept.nodes) != len(read.Children) {
		return
	}
	for index, node := range kept.nodes {
		if node == nil || node.EqualWithBlockIDs(read.Children[index]) {
			continue
		}
		logTo(r.logger).Error("dispatch: an open document kept a block otherwise than it holds it; its tree is read again", "room", r.room, "block", index, "blocks", len(kept.nodes))
		live.View(func(*crdt.ApplyView) {
			r.tree.mu.Lock()
			defer r.tree.mu.Unlock()
			r.endTree()
		})
		return
	}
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
