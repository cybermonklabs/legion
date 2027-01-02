package pmdoc

import "slices"

// NodeReads keeps what a batch of edits has read of the blocks of its document, and of the rows of its
// tables and the children of its containers, by their nodes. The next edit then reads only the nodes
// that the last one made. It forgets the nodes that have left the document before they weigh an
// eighth of those that it keeps. It serves one goroutine. A nil NodeReads keeps nothing.
type NodeReads struct {
	nodes        map[*Node]*nodeRead
	weight, kept int
	sweeps       int
	idSearches   int
}

type nodeFact uint16

const (
	readSize nodeFact = 1 << iota
	readIDs
	readMarks
	readColons
	spansCells
	endsALine
	holdsPadding
	holdsAList
	leavesAHalf
	definesFootnotes
	readParts
	readText
)

type nodeRead struct {
	known, holds  nodeFact
	sweep, weight int
	size, colons  int
	texts         [2]blockText
	ids           []string
	marks         blockMarkRuns
	parts         *partsBeside
}

type nodeParts struct {
	old, next []int
	alone     *Node
}

type partsBeside struct {
	nodeParts
	before *Node
	ok     bool
}

const (
	nodeReadWeight  = 200
	leastSweptReads = 16 << 10
)

// NodeReads is what the batch of edits that d belongs to keeps (ForEdits).
func (d ValidDocument) NodeReads() *NodeReads {
	if d.parts == nil {
		return &NodeReads{}
	}
	return d.parts.reads
}

func holdsUnits(node *Node) bool { return node.Type == "table" || typeHoldsBlocks(node.Type) }

func (r *NodeReads) inside(node *Node) *NodeReads {
	if holdsUnits(node) {
		return r
	}
	return nil
}

func (r *NodeReads) of(node *Node, fact nodeFact, read func(*nodeRead)) *nodeRead {
	if r == nil {
		kept := &nodeRead{}
		read(kept)
		return kept
	}
	kept, held := r.nodes[node]
	if !held {
		kept = &nodeRead{weight: nodeReadWeight + 8*len(node.Children)}
		if !holdsUnits(node) {
			kept.known, kept.size = readSize, nodeSize(node)
			kept.weight += kept.size
		}
		if r.nodes == nil {
			r.nodes = map[*Node]*nodeRead{}
		}
		r.nodes[node] = kept
		r.weight += kept.weight
	}
	if kept.known&fact == 0 {
		read(kept)
		kept.known |= fact
	}
	return kept
}

func (r *NodeReads) keepOnly(blocks []*Node) {
	if r.weight-r.kept <= r.kept/8+leastSweptReads {
		return
	}
	r.sweeps++
	r.kept = 0
	var keep func(nodes []*Node)
	keep = func(nodes []*Node) {
		for _, node := range nodes {
			if kept, held := r.nodes[node]; held && kept.sweep != r.sweeps {
				kept.sweep = r.sweeps
				r.kept += kept.weight
			}
			if holdsUnits(node) {
				keep(node.Children)
			}
		}
	}
	keep(blocks)
	for node, kept := range r.nodes {
		if kept.sweep != r.sweeps {
			delete(r.nodes, node)
		}
	}
	r.weight = r.kept
}

// Forget drops what was read of nodes, for a caller that changes them in place.
func (r *NodeReads) Forget(nodes []*Node) {
	for _, node := range nodes {
		if kept, held := r.nodes[node]; held {
			r.weight -= kept.weight
			delete(r.nodes, node)
		}
	}
}

func (r *NodeReads) says(node *Node, fact nodeFact, read func() bool) bool {
	return r.of(node, fact, func(kept *nodeRead) {
		if read() {
			kept.holds |= fact
		}
	}).holds&fact != 0
}

func (r *NodeReads) holdsAny(node *Node, fact nodeFact, is func(*Node) bool) bool {
	return r.says(node, fact, func() bool {
		if holdsUnits(node) {
			countTreeWork(1)
			return is(node) || slices.ContainsFunc(node.Children, func(child *Node) bool { return r.holdsAny(child, fact, is) })
		}
		found := false
		Walk(node, func(node *Node) bool {
			found = is(node)
			return !found
		})
		return found
	})
}

func (r *NodeReads) size(node *Node) int {
	return r.of(node, readSize, func(kept *nodeRead) { kept.size = r.measure(node) }).size
}

func (r *NodeReads) measure(node *Node) int {
	if !holdsUnits(node) {
		return nodeSize(node)
	}
	countTreeWork(1)
	size := boundaryTokens(node.Type)
	for _, child := range node.Children {
		size += r.size(child)
	}
	return size
}

func (r *NodeReads) walkNear(node *Node, path []int, pos int, near Range, visit func(n *Node, path []int, pos, end int) bool) bool {
	if !holdsUnits(node) {
		return walkFrom(node, path, pos, visit)
	}
	countTreeWork(1)
	if !visit(node, path, pos, pos+r.size(node)) {
		return false
	}
	pos += boundaryTokens(node.Type) / 2
	for index, child := range node.Children {
		if pos > near.To {
			break
		}
		end := pos + r.size(child)
		if end >= near.From && !r.walkNear(child, append(path, index), pos, near, visit) {
			return false
		}
		pos = end
	}
	return true
}

func (r *NodeReads) textblockHolds(node *Node, pos int, held Range) bool {
	if isTextblock(node.Type) {
		return pos < held.From && held.To < pos+nodeSize(node)
	}
	inside := r.inside(node)
	pos += boundaryTokens(node.Type) / 2
	for _, child := range node.Children {
		end := pos + inside.size(child)
		if held.From < end {
			return r.textblockHolds(child, pos, held)
		}
		pos = end
	}
	return false
}

func (r *NodeReads) idsIn(unit *Node) []string {
	if r == nil || r.idSearches <= searchesOfTheNodes {
		return heldBlockIDs(unit)
	}
	return r.of(unit, readIDs, func(kept *nodeRead) { kept.ids = heldBlockIDs(unit) }).ids
}

func (r *NodeReads) eachBlockID(node *Node, visit func(id string)) {
	if !holdsUnits(node) {
		for _, id := range r.idsIn(node) {
			visit(id)
		}
		return
	}
	if id, named := node.Attrs.BlockID.Get(); named {
		visit(id)
	}
	for _, child := range node.Children {
		r.eachBlockID(child, visit)
	}
}

func (r *NodeReads) findBlock(node *Node, path []int, blockID string) ([]int, Range, bool) {
	if !holdsUnits(node) {
		if r.idSearches > searchesOfTheNodes && !slices.Contains(r.idsIn(node), blockID) {
			return nil, Range{}, false
		}
		return findBlockFrom(node, path, 0, blockID)
	}
	if id, named := node.Attrs.BlockID.Get(); named && id == blockID {
		return slices.Clone(path), Range{To: r.size(node)}, true
	}
	for index, child := range node.Children {
		at, held, found := r.findBlock(child, append(path, index), blockID)
		if !found {
			continue
		}
		start := boundaryTokens(node.Type) / 2
		for _, before := range node.Children[:index] {
			start += r.size(before)
		}
		return at, Range{From: start + held.From, To: start + held.To}, true
	}
	return nil, Range{}, false
}

func heldBlockIDs(block *Node) []string {
	var ids []string
	Walk(block, func(node *Node) bool {
		if id, held := node.Attrs.BlockID.Get(); held && !isInlineNodeType(node.Type) {
			ids = append(ids, id)
		}
		return true
	})
	return ids
}

type unitText struct {
	unit  *Node
	at    int
	value string
}

func (r *NodeReads) textsIn(form textForm) func(block *Node) []unitText {
	return func(block *Node) []unitText {
		var texts []unitText
		if holdsUnits(block) {
			texts = make([]unitText, 0, len(block.Children))
		}
		var read func(node *Node, at int)
		read = func(node *Node, at int) {
			if holdsUnits(node) {
				at += boundaryTokens(node.Type) / 2
				for _, child := range node.Children {
					read(child, at)
					at += r.size(child)
				}
				return
			}
			var text blockText
			if node == block {
				text = form.read(node)
			} else {
				text = r.of(node, readText<<form, func(kept *nodeRead) { kept.texts[form] = form.read(node) }).texts[form]
			}
			if text.held {
				texts = append(texts, unitText{unit: node, at: at, value: text.value})
			}
		}
		read(block, 0)
		return texts
	}
}

func (r *NodeReads) besides(before, after *Node) partsBeside {
	read := func() partsBeside {
		old, next, ok := partsToRead(before, after, r)
		if !ok {
			return partsBeside{before: before}
		}
		alone := blockOfParts(after, next)
		return partsBeside{nodeParts{old, next, alone}, before, r.sharesFence(before, after, alone)}
	}
	first := r.of(after, readParts, func(kept *nodeRead) {
		parts := read()
		kept.parts = &parts
	}).parts
	if first.before == before {
		return *first
	}
	return read()
}

func (r *NodeReads) definitions(blocks []*Node) (labels []string) {
	defines := func(node *Node) bool {
		_, ok := definitionLabel(node)
		return ok
	}
	for _, block := range blocks {
		if block.Type != "table" && r.holdsAny(block, definesFootnotes, defines) {
			labels = append(labels, definitionLabels(block)...)
		}
	}
	slices.Sort(labels)
	return labels
}
