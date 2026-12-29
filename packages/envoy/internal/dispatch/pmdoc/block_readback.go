package pmdoc

import (
	"errors"
	"slices"
)

func (l *Layout) touchedBlocks(runs []BlockRun) ([]int, bool) {
	if l == nil {
		return nil, false
	}
	if _, ok := newBlocks(runs, len(l.ends)); !ok {
		return nil, false
	}
	var touched []int
	index := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockDeleted:
		case BlockKept:
			index += run.Blocks
		default:
			for range run.Blocks {
				touched = append(touched, index)
				index++
			}
		}
	}
	return touched, true
}

func (l *Layout) keptMeasurements(runs []BlockRun) (blockTotals, bool) {
	if l.HoldsDocumentTotals() {
		totals, ok := l.keptTotals(runs)
		if !ok {
			return blockTotals{}, false
		}
		return blockTotals{
			spanless: totals.ReadSpanless, written: totals.ReadWritten,
			unrenderable: totals.Unrenderable, refused: totals.NotReadingBack,
			unaligned: totals.Unaligned,
		}, true
	}
	if !l.BlocksMeasured() {
		return blockTotals{}, false
	}
	var totals blockTotals
	old := 0
	for _, run := range runs {
		if run.Edit == BlockInserted {
			continue
		}
		if old+run.Blocks > len(l.ends) {
			return blockTotals{}, false
		}
		if run.Edit == BlockKept {
			totals = totals.plus(l.measurements().rangeTotals(old, old+run.Blocks))
		}
		old += run.Blocks
	}
	return totals, old == len(l.ends)
}

// RefuseMisreadWrite uses touched blocks where they decide, otherwise the unchanged whole check.
func (l *Layout) RefuseMisreadWrite(before, after *SparseDocument, runs []BlockRun) error {
	if l.WriteReadsBackFromBlocks(before, after, runs) {
		return nil
	}
	wholeBefore, err := before.Whole()
	if err != nil {
		return err
	}
	wholeAfter, err := after.Whole()
	if err != nil {
		return err
	}
	return RefuseMisreadWrite(wholeBefore, wholeAfter)
}

// WriteReadsBackFromBlocks reports whether the touched blocks prove the whole write acceptable.
func (l *Layout) WriteReadsBackFromBlocks(beforeDoc, afterDoc *SparseDocument, runs []BlockRun) bool {
	return l.writeReadsBackFromBlocks(nil, beforeDoc.node(), afterDoc.node(), runs)
}

// WriteReadsBackWithLayout uses the candidate rendering's contextual block classification.
func (l *Layout) WriteReadsBackWithLayout(next *Layout, beforeDoc, afterDoc *SparseDocument, runs []BlockRun) bool {
	if next == nil || !next.BlocksMeasured() && !next.HoldsDocumentTotals() || !next.blocksReadAlone() || next.Schema() != l.Schema() {
		return false
	}
	return l.writeReadsBackFromBlocks(next, beforeDoc.node(), afterDoc.node(), runs)
}

func (l *Layout) writeReadsBackFromBlocks(next *Layout, before, after *Node, runs []BlockRun) bool {
	if len(runs) == 0 || !l.blocksDecideWithLayout(next, before, after, runs) || !l.firstPlaceReads(before, after, runs) {
		return false
	}
	touched, ok := l.touchedBlocks(runs)
	if !ok {
		return false
	}
	kept, ok := l.keptMeasurements(runs)
	soleEmpty := len(l.ends) == 1 && l.flags[0]&blockEmptyParagraph != 0
	if !ok || kept.unrenderable != 0 || kept.unaligned != 0 && !soleEmpty {
		return false
	}
	unrenderable, spanless := int64(0), int64(0)
	if l.HoldsDocumentTotals() {
		unrenderable, spanless = l.partial.totals.Unrenderable, l.partial.totals.ReadSpanless
	} else {
		totals := l.measurements().totals
		unrenderable, spanless = totals.unrenderable, totals.spanless
	}
	if unrenderable != 0 || spanless > int64(maxSpanCells) {
		return false
	}
	padding := kept.spanless
	for _, index := range touched {
		if index < 0 || index >= len(after.Children) || after.Children[index] == nil || after.Children[index].unfilled() {
			return false
		}
		read := readBackBlock(after.Children[index], index, 0, l.footnoteKeys())
		if read.read != nil || !read.asWritten {
			return false
		}
		padding += int64(read.padding)
		if padding > int64(maxSpanCells) {
			return false
		}
	}
	return l.Schema() == ServedSchema()
}

// ReadsBackFromBlocks gives the whole read-back's parse verdict when measured blocks decide it.
func (l *Layout) ReadsBackFromBlocks(before, after *Node, runs []BlockRun) (readsBack, decided bool) {
	if !l.blocksDecide(before, after, runs) || !l.firstPlaceReads(before, after, runs) {
		return false, false
	}
	touched, ok := l.touchedBlocks(runs)
	if !ok {
		return false, false
	}
	kept, ok := l.keptMeasurements(runs)
	if !ok || kept.unrenderable != 0 || kept.refused != 0 {
		return false, false
	}
	padding := kept.written
	for _, index := range touched {
		if index >= len(after.Children) || after.Children[index] == nil || after.Children[index].unfilled() {
			return false, false
		}
		read := readBackBlock(after.Children[index], index, maxSpanCells, l.footnoteKeys())
		if read.read != nil {
			return false, !errors.Is(read.read, ErrTooManyElements) && l.Schema() == ServedSchema()
		}
		padding += int64(read.padding)
	}
	if l.Schema() != ServedSchema() {
		return false, false
	}
	return padding <= int64(maxSpanCells), true
}

// ReadsBack answers the whole parse verdict, using the exact whole path only when undecided.
func (l *Layout) ReadsBack(before, after *Node, runs []BlockRun) bool {
	if ok, decided := l.ReadsBackFromBlocks(before, after, runs); decided {
		return ok
	}
	_, err := ReadBack(after)
	return err == nil
}

func (l *Layout) blocksDecide(before, after *Node, runs []BlockRun) bool {
	return l.blocksDecideWithLayout(nil, before, after, runs)
}

func (l *Layout) blocksDecideWithLayout(next *Layout, before, after *Node, runs []BlockRun) bool {
	if before == nil || after == nil || !l.BlocksMeasured() && !l.HoldsDocumentTotals() || !l.blocksReadAlone() || len(l.ends) != len(before.Children) {
		return false
	}
	if !l.records.rootEmpty || len(writtenAttrs(after)) != 0 {
		return false
	}
	if len(runs) == 0 {
		return len(after.Children) == len(before.Children)
	}
	blocks, ok := newBlocks(runs, len(l.ends))
	if !ok || blocks != len(after.Children) {
		return false
	}
	touchesLabels := false
	old, index := 0, 0
	for _, run := range runs {
		if run.Edit != BlockInserted {
			if run.Edit != BlockKept && (l.definesLabels(old, old+run.Blocks) || l.definesSources(old, old+run.Blocks)) {
				touchesLabels = true
			}
			old += run.Blocks
		}
		if run.Edit == BlockDeleted {
			continue
		}
		if run.Edit != BlockKept {
			for at, block := range after.Children[index : index+run.Blocks] {
				if block == nil || block.unfilled() {
					return false
				}
				if next == nil && VerbatimTextCause(block, index+at == 0) != "" {
					return false
				}
				touchesLabels = touchesLabels || holdsFootnoteDefinition(block)
			}
		}
		index += run.Blocks
	}
	if next == nil && len(l.marked) > 0 && !keepsEvery(runs, len(l.ends)) {
		return false
	}
	return !touchesLabels || l.labelsStand(after, runs)
}

func (l *Layout) labelsStand(after *Node, runs []BlockRun) bool {
	labels, sources := keptLabels(l.labels, runs), keptLabels(l.sources, runs)
	index := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			index += run.Blocks
		case BlockChanged, BlockInserted:
			for _, block := range after.Children[index : index+run.Blocks] {
				if holdsFootnoteDefinition(block) {
					labels = append(labels, FootnoteDefinitionLabels(block)...)
					r, err := render(&Node{Type: "doc", Children: []*Node{block}}, maxSpanCells)
					if err != nil {
						return false
					}
					sources = append(sources, sourceLabelsAt(r.b.String(), index == 0)...)
				}
				index++
			}
		}
	}
	return sameLabels(l.FootnoteLabels(), labels) && sameLabels(l.SourceLabels(), sources)
}

func (l *Layout) firstPlaceReads(before, after *Node, runs []BlockRun) bool {
	if len(runs) == 0 {
		return true
	}
	stands := func(typ string) bool { return typ != "" && typ != "hr" && typ != "frontmatter" }
	written := func() bool {
		return len(after.Children) > 0 && after.Children[0] != nil && !after.Children[0].unfilled() && stands(after.Children[0].Type)
	}
	switch runs[0].Edit {
	case BlockKept, BlockChanged:
		return true
	case BlockInserted:
		if !written() {
			return false
		}
		return len(runs) == 1 || runs[1].Edit != BlockKept || stands(l.recordedType(before, 0))
	case BlockDeleted:
		if len(runs) == 1 {
			return false
		}
		if runs[1].Edit == BlockKept {
			return stands(l.recordedType(before, runs[0].Blocks))
		}
		return written()
	}
	return false
}

func (l *Layout) recordedType(before *Node, index int) string {
	if index < 0 || index >= len(before.Children) {
		return ""
	}
	if block := before.Children[index]; block != nil && !block.unfilled() {
		return block.Type
	}
	if record := l.measurements().at(index); record != nil {
		return record.record.typ
	}
	if block, held := l.measuredAt(index); held {
		return block.record.typ
	}
	return ""
}

func inPlaceRuns(blocks int, changed []int) []BlockRun {
	var runs []BlockRun
	at := 0
	for _, index := range slices.Sorted(slices.Values(changed)) {
		if index < at {
			continue
		}
		if index > at {
			runs = append(runs, BlockRun{Edit: BlockKept, Blocks: index - at})
		}
		runs = AppendBlockRun(runs, BlockChanged, 1)
		at = index + 1
	}
	if blocks > at {
		runs = append(runs, BlockRun{Edit: BlockKept, Blocks: blocks - at})
	}
	return runs
}
