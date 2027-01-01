package pmdoc

import (
	"maps"
	"strings"
)

// BlockTexts holds the text of each block of a document that a batch of edits works on, by the
// block's id. Next moves it on to what the next edit made, and reads the top-level blocks that the
// edit replaced alone, unless two blocks share an id.
type BlockTexts struct {
	blocks   []*Node
	texts    map[string]string
	holders  map[string]int
	repeated int
}

func NewBlockTexts(doc *Node) *BlockTexts {
	t := &BlockTexts{blocks: doc.Children, texts: BlockText(doc), holders: map[string]int{}}
	t.count(doc.Children, 1)
	return t
}

// Next answers in gained what BlocksGainingText does, and in added each id that no block held before.
func (t *BlockTexts) Next(after *Node) (gained, added []string) {
	first, end := changedBlocks(t.blocks, after.Children)
	gone := t.blocks[first : len(t.blocks)-(len(after.Children)-end)]
	made := after.Children[first:end]
	shared := t.repeated > 0
	t.count(gone, -1)
	t.count(made, 1)
	shared = shared || t.repeated > 0
	read := after
	if !shared {
		read = &Node{Type: "doc", Children: made}
	}
	gained, texts := BlocksGainingText(t.texts, read)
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
	for _, block := range gone {
		forEachBlockID(block, func(id string) { delete(t.texts, id) })
	}
	maps.Copy(t.texts, texts)
	return gained, added
}

func (t *BlockTexts) count(blocks []*Node, by int) {
	for _, block := range blocks {
		forEachBlockID(block, func(id string) {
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
		})
	}
}

func forEachBlockID(node *Node, visit func(id string)) {
	Walk(node, func(node *Node) bool {
		if id := node.ID(); id != "" && !isInlineNodeType(node.Type) {
			visit(id)
		}
		return true
	})
}

// MarkSplits is what ListMarks answers in Split for each mark of a document. Of reads only the
// top-level blocks that the document it read before did not hold.
type MarkSplits struct {
	blocks []*Node
	runs   []blockMarkRuns
}

func (s *MarkSplits) Of(doc *Node) map[MarkRef]bool {
	s.runs = keptParts(s.blocks, s.runs, doc.Children, markRunsOf)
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

type blockMarkRuns struct {
	texts int
	marks []markRunSpan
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
