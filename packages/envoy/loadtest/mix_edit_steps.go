package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const mixEditOpsMax = 40

func (w *mixEditWalk) fallBack() {
	b := mixEditWalk{texts: w.texts[:1:1], back: w.back, fallback: true}
	for i, step := range w.steps {
		whole := b.carryOver(step, w.texts[i+1])
		if !whole && i >= w.depth {
			break
		}
		if !whole {
			b.texts, b.steps = w.texts[i+1:i+2:i+2], nil
		}
		if i+1 == w.depth {
			b.depth = len(b.steps)
		}
	}
	if len(b.steps) > 0 {
		*w = b
	}
}

func (w *mixEditWalk) carryOver(step mixEditStep, older string) (whole bool) {
	source := w.texts[len(w.texts)-1]
	targets, whole := mixEditTexts(source, older)
	for _, target := range targets {
		w.steps = append(w.steps, mixEditStep{
			undo: mixEditBody{Summary: step.undo.Summary, source: source, target: target},
			redo: mixEditBody{Summary: step.redo.Summary, source: target, target: source},
		})
		w.texts = append(w.texts, target)
		source = target
	}
	return whole
}

func mixEditTexts(newer, older string) (texts []string, whole bool) {
	from, err := readMixEditTree(newer)
	if err != nil {
		return []string{older}, true
	}
	to, err := readMixEditTree(older)
	if err != nil {
		return []string{older}, true
	}
	s := splitMixEdit(from, to)
	for held, done := from.blocks, 0; !fitsOneEdit(held, to.blocks); {
		text, blocks, units := s.next(done, held, texts)
		if units == done {
			return texts, false
		}
		texts, held, done = append(texts, text), blocks, units
	}
	return append(texts, older), true
}

func fitsOneEdit(was, now []mixEditBlock) bool {
	undo, _ := blockOps(was, now)
	redo, _ := blockOps(now, was)
	return max(len(undo), len(redo)) <= mixEditOpsMax
}

type mixEditTree struct {
	doc    *pmdoc.Node
	blocks []mixEditBlock
}

func readMixEditTree(text string) (mixEditTree, error) {
	doc, err := pmdoc.ParseRendering(text)
	if err != nil {
		return mixEditTree{}, err
	}
	blocks, err := editBlocks(doc)
	if len(blocks) == 0 {
		doc.Children = nil
	}
	return mixEditTree{doc: doc, blocks: blocks}, err
}

type mixEditUnit struct{ run, removed, added int }

type mixEditSplit struct {
	from, to mixEditTree
	runs     []diffRun
	units    []mixEditUnit
	kept     []string
}

func splitMixEdit(from, to mixEditTree) *mixEditSplit {
	s := &mixEditSplit{from: from, to: to}
	s.runs, _ = blockRuns(from.blocks, to.blocks)
	for i, run := range s.runs {
		removed, added := 0, 0
		for _, pair := range typedPairs(run) {
			s.replace(i, pair[0]-removed, pair[1]-added)
			s.replace(i, 1, 1)
			removed, added = pair[0]+1, pair[1]+1
		}
		s.replace(i, len(run.removed)-removed, len(run.added)-added)
	}
	was, now := mixEditBlockIDs(from.doc), mixEditBlockIDs(to.doc)
	for id := range was {
		if now[id] > 0 {
			s.kept = append(s.kept, id)
		}
	}
	return s
}

func (s *mixEditSplit) replace(run, removed, added int) {
	n := max(removed, added)
	for k := range n {
		s.units = append(s.units, mixEditUnit{run: run, removed: (k+1)*removed/n - k*removed/n, added: (k+1)*added/n - k*added/n})
	}
}

func typedPairs(run diffRun) [][2]int {
	var pairs [][2]int
	added, next := chunkTexts(run.added), 0
	for i, old := range chunkTexts(run.removed) {
		id := typedBlockID(old)
		if id == "" {
			continue
		}
		if j := slices.IndexFunc(added[next:], func(chunk string) bool { return typedBlockID(chunk) == id }); j >= 0 {
			pairs = append(pairs, [2]int{i, next + j})
			next += j + 1
		}
	}
	return pairs
}

func mixEditBlockIDs(doc *pmdoc.Node) map[string]int {
	ids := map[string]int{}
	pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			ids[id]++
		}
		return true
	})
	return ids
}

func (s *mixEditSplit) next(done int, held []mixEditBlock, texts []string) (string, []mixEditBlock, int) {
	units := done
	for changed := 0; units < len(s.units); units++ {
		if changed += s.units[units].removed + s.units[units].added; changed > mixEditOpsMax {
			break
		}
	}
	for ; units > done; units-- {
		text, blocks, ok := s.stored(units)
		if ok && fitsOneEdit(held, blocks) && !slices.Contains(texts, text) {
			return text, blocks, units
		}
	}
	return "", nil, done
}

func (s *mixEditSplit) stored(units int) (string, []mixEditBlock, bool) {
	doc := s.after(units)
	ids := mixEditBlockIDs(doc)
	for _, n := range ids {
		if n > 1 {
			return "", nil, false
		}
	}
	for _, id := range s.kept {
		if ids[id] == 0 {
			return "", nil, false
		}
	}
	text, err := pmdoc.Render(doc)
	if err != nil {
		return "", nil, false
	}
	blocks, err := editBlocks(doc)
	if err != nil {
		return "", nil, false
	}
	back, err := readMixEditTree(text)
	return text, blocks, err == nil && slices.EqualFunc(back.blocks, blocks, func(read, made mixEditBlock) bool { return read.markdown == made.markdown })
}

func (s *mixEditSplit) after(units int) *pmdoc.Node {
	removed, added := make([]int, len(s.runs)), make([]int, len(s.runs))
	for _, u := range s.units[:units] {
		removed[u.run] += u.removed
		added[u.run] += u.added
	}
	doc := *s.from.doc
	doc.Children = nil
	at, shift := 0, 0
	for i, run := range s.runs {
		end, first := run.at+len(run.removed), run.at+shift
		doc.Children = slices.Concat(doc.Children, s.from.doc.Children[at:run.at], s.to.doc.Children[first:first+added[i]], s.from.doc.Children[run.at+removed[i]:end])
		at, shift = end, shift+len(run.added)-len(run.removed)
	}
	doc.Children = append(doc.Children, s.from.doc.Children[at:]...)
	return &doc
}
