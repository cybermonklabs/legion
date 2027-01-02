package pmdoc

import (
	"maps"
	"strings"
)

// BlockTexts holds the text of each block of a document that a batch of edits works on, by the
// block's id. Next moves it on to what the next edit made, and reads alone the nodes that the edit
// replaced, unless two blocks share an id.
type BlockTexts struct {
	blocks   []*Node
	texts    map[string]string
	holders  map[string]int
	repeated int
}

func NewBlockTexts(doc *Node) *BlockTexts {
	t := &BlockTexts{blocks: doc.Children, texts: BlockText(doc), holders: map[string]int{}}
	for _, block := range doc.Children {
		visitAll(block, func(node *Node) { t.count(node, 1) })
	}
	return t
}

// Next answers in gained what BlocksGainingText does, and in added each id that no block held before.
func (t *BlockTexts) Next(after *Node) (gained, added []string) {
	shared := t.repeated > 0
	var gone []string
	var made []*Node
	eachChangedNode(t.blocks, after.Children, func(node *Node) {
		if t.count(node, -1) {
			gone = append(gone, node.ID())
		}
	}, func(node *Node) {
		if t.count(node, 1) {
			made = append(made, node)
		}
	})
	shared = shared || t.repeated > 0
	var texts map[string]string
	if shared {
		gained, texts = BlocksGainingText(t.texts, after)
	} else {
		gained, texts = gainedText(t.texts, func(visit func(id, text string)) {
			for _, node := range made {
				visit(node.ID(), ownInlineText(node))
			}
		})
	}
	for id := range texts {
		if _, held := t.texts[id]; !held {
			added = append(added, id)
		}
	}
	t.blocks = after.Children
	if shared {
		t.texts = texts
		return gained, added
	}
	for _, id := range gone {
		delete(t.texts, id)
	}
	maps.Copy(t.texts, texts)
	return gained, added
}

func (t *BlockTexts) count(node *Node, by int) (named bool) {
	id := node.ID()
	if id == "" || isInlineNodeType(node.Type) {
		return false
	}
	was := t.holders[id]
	now := was + by
	if now == 0 {
		delete(t.holders, id)
	} else {
		t.holders[id] = now
	}
	if max(was, now) == 2 {
		t.repeated += by
	}
	return true
}

// MarkSplits is what ListMarks answers in Split for each mark of a document. Of reads only what the
// document it read before did not hold: a top-level block, or a row, an item or another block in it.
// The zero value keeps what it read of the top-level blocks alone.
type MarkSplits struct {
	blocks []*Node
	runs   []blockMarkRuns
	reads  *NodeReads
}

// MarkSplits is for the batch of edits that d belongs to (ForEdits).
func (d ValidDocument) MarkSplits() *MarkSplits { return &MarkSplits{reads: d.NodeReads()} }

func (s *MarkSplits) Of(doc *Node) map[MarkRef]bool {
	read := markRunsOf
	if s.blocks != nil {
		read = s.joined
	}
	s.runs = keptParts(s.blocks, s.runs, doc.Children, read)
	s.blocks = doc.Children
	splits := map[MarkRef]bool{}
	last := map[MarkRef]int{}
	texts := 0
	for _, block := range s.runs {
		for _, mark := range block.marks {
			at, seen := last[mark.MarkRef]
			splits[mark.MarkRef] = splits[mark.MarkRef] || mark.Split || seen && at < texts+mark.first-1
			last[mark.MarkRef] = texts + mark.last
		}
		texts += block.texts
	}
	return splits
}

func (r *NodeReads) marksIn(unit *Node) blockMarkRuns {
	return r.of(unit, readMarks, func(kept *nodeRead) { kept.marks = (&MarkSplits{reads: r}).joined(unit) }).marks
}

func (s *MarkSplits) joined(node *Node) blockMarkRuns {
	if !holdsUnits(node) {
		return markRunsOf(node)
	}
	var runs blockMarkRuns
	seen := map[MarkRef]int{}
	for _, child := range node.Children {
		inside := s.reads.marksIn(child)
		for _, mark := range inside.marks {
			mark.first, mark.last = mark.first+runs.texts, mark.last+runs.texts
			at, held := seen[mark.MarkRef]
			if !held {
				seen[mark.MarkRef] = len(runs.marks)
				runs.marks = append(runs.marks, mark)
				continue
			}
			span := &runs.marks[at]
			span.Split = span.Split || mark.Split || span.last < mark.first-1
			span.last = mark.last
		}
		runs.texts += inside.texts
		runs.unnamed = runs.unnamed || inside.unnamed
	}
	return runs
}

type blockMarkRuns struct {
	texts   int
	marks   []markRunSpan
	unnamed bool
}

type markRunSpan struct {
	Marked
	first, last int
}

func markRunsOf(node *Node) blockMarkRuns {
	var runs blockMarkRuns
	seen := map[MarkRef]int{}
	Walk(node, func(node *Node) bool {
		if node.Type != "text" {
			runs.unnamed = runs.unnamed || isTextblock(node.Type) && node.ID() == ""
			return true
		}
		runs.texts++
		for _, mark := range node.Marks {
			if !strings.HasPrefix(mark.Type, "proof") && mark.Type != "dispatchAsk" {
				continue
			}
			id, ok := mark.Attrs.ID().Get()
			if !ok {
				continue
			}
			ref := MarkRef{Type: mark.Type, ID: id}
			at, held := seen[ref]
			if !held {
				seen[ref] = len(runs.marks)
				runs.marks = append(runs.marks, markRunSpan{Marked: Marked{MarkRef: ref, By: mark.Attrs.By().Value()}, first: runs.texts, last: runs.texts})
				continue
			}
			span := &runs.marks[at]
			span.Split = span.Split || span.last < runs.texts-1
			span.last = runs.texts
		}
		return true
	})
	return runs
}
