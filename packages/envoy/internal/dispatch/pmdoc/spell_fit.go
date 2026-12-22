package pmdoc

import (
	"slices"
	"strconv"
)

// restoreRawTitles has each block, from the document's end until the rendering fits room, try its
// titles that a reading stepped to their references raw again where that reads back
// (blockSpeller.restoreRawTitles), since a title written raw is no longer than its references.
func (t *boundRendering) restoreRawTitles(room int) error {
	for index := len(t.s.blocks) - 1; index >= 0; index-- {
		if excess, err := t.excess(room, nil); err != nil || excess <= 0 {
			return err
		}
		b := t.s.blocks[index]
		if b == nil || b.removed {
			continue
		}
		for _, n := range b.nodes {
			if (n.kind == ladderLinkTitle || n.kind == ladderImageTitle) && !n.bound && n.rung() == rungReferences {
				if err := t.refreshWith(index, true); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

// fitCandidate is a node fit may take to its fallback, and the index of the block holding it.
type fitCandidate struct {
	block int
	node  *ladderNode
}

// bind takes c's node into the byte bound (bound), recording, where the bound first takes it,
// whether the work bound cut it (cutWhenBound): it stands lossy in a block the stop cut
// (stoppedShort). The caller moves it after.
func (s *documentSpeller) bind(c fitCandidate) {
	if n := c.node; !n.bound {
		n.cutWhenBound = !n.faithful() && s.blocks[c.block].stoppedShort()
	}
	c.node.bound = true
}

// takeFrom walks candidates from at, passing take each whose node moves, until their moves' upper
// bounds (ladderNode.upper) cover excess. It reports where it stopped and whether a node moved.
func takeFrom(candidates []fitCandidate, at, excess int, moves func(*ladderNode) bool, take func(fitCandidate)) (int, bool) {
	saved := 0
	for ; at < len(candidates) && saved < excess; at++ {
		if c := candidates[at]; moves(c.node) {
			saved += max(c.node.upper, 1)
			if take != nil {
				take(c)
			}
		}
	}
	return at, saved > 0
}

// takeStop is where fit's take stops for excess, moving no node: the first pass's next candidate,
// and, where that pass takes none, the second pass's place in later (pastFallbacks).
func takeStop(candidates []fitCandidate, fallback int, later []fitCandidate, excess int) [2]int {
	next, took := takeFrom(candidates, fallback, excess, (*ladderNode).movesToFallback, nil)
	if took {
		return [2]int{next, -1}
	}
	at, _ := takeFrom(later, 0, excess, (*ladderNode).movesPastFallback, nil)
	return [2]int{next, at}
}

func (s *documentSpeller) fit(room int) (bool, error) {
	s.budget.fitting = true
	defer func() { s.budget.fitting = false }()
	trial := newBoundRendering(s)
	if err := trial.restoreRawTitles(room); err != nil {
		return false, err
	}
	if excess, err := trial.excess(room, nil); err != nil || excess <= 0 {
		if err == nil {
			err = trial.emptyCode()
		}
		if err != nil {
			return false, err
		}
		trial.assemble()
		return true, nil
	}
	base, err := s.baseBytes(trial.blankCandidates > 0)
	if err != nil {
		return false, err
	}
	var candidates []fitCandidate
	for index := len(s.blocks) - 1; index >= 0; index-- {
		if b := s.blocks[index]; b != nil {
			for at := len(b.nodes) - 1; at >= 0; at-- {
				candidates = append(candidates, fitCandidate{index, b.nodes[at]})
			}
		}
	}
	fallback := 0
	later := slices.Clone(candidates)
	sameTake := func(low, high int) bool {
		return takeStop(candidates, fallback, later, low) == takeStop(candidates, fallback, later, high)
	}
	for {
		excess, err := trial.excess(room, sameTake)
		if err != nil {
			return false, err
		}
		if excess <= 0 {
			break
		}
		var touched []int
		next, took := takeFrom(candidates, fallback, excess, (*ladderNode).movesToFallback, func(c fitCandidate) {
			s.bind(c)
			c.node.toFallback()
			touched = appendBlock(touched, c.block)
		})
		if fallback = next; took {
			if err := s.readBound(trial, touched, base); err != nil {
				return false, err
			}
			continue
		}
		stepped, err := s.pastFallbacks(trial, &later, base, room, excess)
		if err != nil || !stepped {
			return false, err
		}
	}
	if err := trial.emptyCode(); err != nil {
		return false, err
	}
	trial.assemble()
	return true, nil
}

// appendBlock is touched with the block at index, where it does not end with that block already:
// candidates come block by block, so a block's candidates are taken in a row.
func appendBlock(touched []int, index int) []int {
	if len(touched) == 0 || touched[len(touched)-1] != index {
		touched = append(touched, index)
	}
	return touched
}

// readBound writes again each touched block whose nodes the bound moved, shortens it to the
// release before's bytes for it (shorten), and writes it again for its next reading.
func (s *documentSpeller) readBound(trial *boundRendering, touched []int, base map[int]int) error {
	if err := s.budget.atDeadline(); err != nil {
		return err
	}
	for _, index := range touched {
		s.blocks[index].build()
		if err := trial.refresh(index); err != nil {
			return err
		}
	}
	if err := trial.emptyCodeBetween(); err != nil {
		return err
	}
	if err := s.shorten(trial, touched, base); err != nil {
		return err
	}
	for _, index := range touched {
		s.blocks[index].reading = blockReading{}
		if err := trial.refresh(index); err != nil {
			return err
		}
	}
	return nil
}

// pastFallbacks steps nodes past their fallback, one rung each from the document's end, where
// every node took its fallback and the rendering still passes room: as many as their fallbacks'
// upper bounds (ladderNode.upper) say cover excess. A step past a fallback can save far more than
// that, so once the steps bring the rendering within room, the fewest of them, in their order, that
// do are found by halves and kept. It reports whether a node stepped.
func (s *documentSpeller) pastFallbacks(trial *boundRendering, later *[]fitCandidate, base map[int]int, room, excess int) (bool, error) {
	var steps []fitCandidate
	var touched []int
	takeFrom(*later, 0, excess, (*ladderNode).movesPastFallback, func(c fitCandidate) {
		steps = append(steps, c)
		touched = appendBlock(touched, c.block)
	})
	if len(steps) == 0 {
		return false, nil
	}
	held := make([][]nodeRung, len(touched))
	for at, index := range touched {
		held[at] = s.blocks[index].rungs()
	}
	apply := func(count int) (int, error) {
		for at, index := range touched {
			s.blocks[index].setRungs(held[at])
		}
		for _, c := range steps[:count] {
			s.bind(c)
			c.node.at++
		}
		if err := s.readBound(trial, touched, base); err != nil {
			return 0, err
		}
		return trial.excess(room, nil)
	}
	over, err := apply(len(steps))
	if err != nil {
		return false, err
	}
	if over <= 0 {
		err = s.fewestThatFit(len(steps), func(count int) (bool, error) {
			over, err := apply(count)
			return over <= 0, err
		})
		if err != nil {
			return false, err
		}
	}
	kept := (*later)[:0]
	for _, c := range *later {
		if c.node.at < len(c.node.ladder)-1 {
			kept = append(kept, c)
		}
	}
	*later = kept
	return true, nil
}

// shorten steps on, from each touched block's end, the nodes the bound took (stepBound) until the
// block is no longer than the release before's bytes for it (base). The bytes a step saves are
// predicted (savedBy) without the escapes and padding the renderer writes around them, so a batch
// of steps can take more than the block needs: once a batch brings the block within those bytes,
// the fewest of its steps that do, in their order, are found by halves and kept.
func (s *documentSpeller) shorten(trial *boundRendering, touched []int, base map[int]int) error {
	for _, index := range touched {
		span, measured := base[index]
		if !measured {
			continue
		}
		b := s.blocks[index]
		read := func() error {
			b.build()
			if err := trial.refresh(index); err != nil {
				return err
			}
			return trial.emptyCodeBetween()
		}
		shortest, best := len(s.parts[index].bytes), b.rungs()
		for len(s.parts[index].bytes) > span {
			if err := s.budget.atDeadline(); err != nil {
				return err
			}
			start := b.rungs()
			var steps []int
			for over := len(s.parts[index].bytes) - span; over > 0; {
				at, saved, ok := b.stepBound()
				if !ok {
					break
				}
				steps = append(steps, at)
				over -= max(saved, 1)
			}
			if len(steps) == 0 {
				break
			}
			if err := read(); err != nil {
				return err
			}
			if length := len(s.parts[index].bytes); length > span {
				if length < shortest {
					shortest, best = length, b.rungs()
				}
				continue
			}
			err := s.fewestThatFit(len(steps), func(count int) (bool, error) {
				b.setRungs(start)
				for _, at := range steps[:count] {
					b.nodes[at].at++
				}
				err := read()
				return len(s.parts[index].bytes) <= span, err
			})
			if err != nil {
				return err
			}
			break
		}
		if len(s.parts[index].bytes) > shortest {
			b.setRungs(best)
			if err := read(); err != nil {
				return err
			}
		}
	}
	return nil
}

// fewestThatFit leaves applied the fewest of all steps, in their order, that fit, found by halves,
// where all of them, applied, fit: apply applies the first count and reports whether they fit. Once
// the work bound stopped the spelling it halves no further, leaving applied the fewest it found.
func (s *documentSpeller) fewestThatFit(all int, apply func(count int) (bool, error)) error {
	fewer, enough, last := 0, all, all
	for enough-fewer > 1 && !s.budget.over() {
		if err := s.budget.atDeadline(); err != nil {
			return err
		}
		if s.budget.stopped {
			fitSearchesAfterStop.Add(1)
		}
		last = (fewer + enough) / 2
		fits, err := apply(last)
		if err != nil {
			return err
		}
		if fits {
			enough = last
		} else {
			fewer = last
		}
	}
	if last != enough {
		_, err := apply(enough)
		return err
	}
	return nil
}

// stepBound steps one of the block's nodes the bound took one byte rung, from the block's end:
// each down to its removal first, then each between two texts to one space. It reports the node
// it stepped, the bytes the step is predicted to save (savedBy) and whether one stepped.
func (b *blockSpeller) stepBound() (int, int, bool) {
	for at := len(b.nodes) - 1; at >= 0; at-- {
		if n := b.nodes[at]; n.bound && n.at < n.removal() {
			saved := n.savedBy(n.at + 1)
			n.at++
			return at, saved, true
		}
	}
	for at := len(b.nodes) - 1; at >= 0; at-- {
		if n := b.nodes[at]; n.bound && n.at < len(n.ladder)-1 && n.ladder[len(n.ladder)-1] == rungSpace {
			saved := n.savedBy(n.at + 1)
			n.at++
			return at, saved, true
		}
	}
	return 0, 0, false
}

// baseBytes is the bytes the release before writes for each top-level block of the document as
// written, by its index (BaseBytesWithOffsets): a block's offsets are its id's, and a block with
// none but a typed block's, whose id its opening line writes, is weighed under one only this
// reading gives it. Only blocks holding a candidate are read, so the document is written again
// with its empty code blocks bare only where one of them wrote one with a line between its fences
// (blankCandidates).
func (s *documentSpeller) baseBytes(blankCandidates bool) (map[int]int, error) {
	children := slices.Clone(s.doc.Children)
	ids := make([]string, len(children))
	for index, block := range children {
		ids[index] = block.ID()
		if ids[index] != "" || IsTypedBlock(block.Type) {
			continue
		}
		ids[index] = "spell-measured-" + strconv.Itoa(index)
		copied := *block
		copied.Attrs = cloneAttrs(block.Attrs)
		copied.Attrs.BlockID = Some(ids[index])
		children[index] = &copied
	}
	tree := BaseForm.Tree(&Node{Type: "doc", Attrs: s.doc.Attrs, Children: children})
	if err := checkedDoc(tree, true); err != nil {
		return nil, err
	}
	r, err := writeDocumentDeciding(tree, maxSpanCells, false, renderBase, nil, blankCandidates, s.budget)
	if err != nil {
		return nil, err
	}
	spans := make(map[string]int, len(r.blockOffsets))
	for _, offset := range r.blockOffsets {
		if _, held := spans[offset.ID]; !held {
			spans[offset.ID] = offset.To - offset.From
		}
	}
	base := make(map[int]int, len(ids))
	for index, id := range ids {
		if span, held := spans[id]; held && id != "" {
			base[index] = span
		}
	}
	return base, nil
}
