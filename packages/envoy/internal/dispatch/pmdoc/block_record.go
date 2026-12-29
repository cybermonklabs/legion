package pmdoc

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
)

// MeasureBlocks records the rendering's block measurements once, without retaining its nodes.
func (l *Layout) MeasureBlocks(markdown string, read func(int) (*Node, error)) (err error) {
	defer recoverPanic(new(struct{}), &err, "measuring a layout's blocks")
	if l == nil || l.records == nil || len(l.ends) == 0 {
		return fmt.Errorf("%w: the layout records no block to measure", ErrSchema)
	}
	if l.Schema() != ServedSchema() {
		return ErrSchemaChangedTwice
	}
	if l.BlocksMeasured() {
		return nil
	}
	end := int(l.ends[len(l.ends)-1])
	if !(len(markdown) == end+1 && strings.HasSuffix(markdown, "\n") || end == 0 && markdown == "") {
		return fmt.Errorf("%w: a markdown of %d bytes is not the rendering of a layout ending at byte %d", ErrSchema, len(markdown), end)
	}
	l.records.mu.Lock()
	defer l.records.mu.Unlock()
	if l.BlocksMeasured() {
		return nil
	}
	blocks := make([]measuredBlock, len(l.ends))
	for index := range blocks {
		block, err := read(index)
		if err != nil {
			return err
		}
		if block == nil {
			return fmt.Errorf("%w: the reader answers no block %d", ErrSchema, index)
		}
		if block.unfilled() {
			return fmt.Errorf("%w: the reader answers an unread block %d", ErrStandIn, index)
		}
		own := markdown[l.start(index):l.ends[index]]
		written := asWritten(block)
		if _, ok := l.writesItsBytes(index, written, block, own, l.spanCharge(index)); !ok {
			return fmt.Errorf("%w: the reader's block %d writes other bytes than the layout", ErrSchema, index)
		}
		blocks[index] = l.measuredBlockAt(written, own, index, l.footnoteKeys())
		blocks[index].written = l.writtenBlock(index)
	}
	if l.Schema() != ServedSchema() {
		return ErrSchemaChangedTwice
	}
	l.records.measured.Store(measuredLeaf(blocks))
	return nil
}

func (l *Layout) spanCharge(index int) int {
	at, found := slices.BinarySearchFunc(l.charges, int32(index), func(charge blockCharge, index int32) int { return int(charge.block - index) })
	if found {
		return int(l.charges[at].cells)
	}
	return 0
}

func (l *Layout) writesItsBytes(index int, written, source *Node, own string, charge int) (*renderer, bool) {
	if len(l.ends) == 1 && own == "" && holdsOnlyAnEmptyParagraph(&Node{Type: "doc", Children: []*Node{written}}) {
		return &renderer{}, true
	}
	r := &renderer{
		footnoteLabels: l.footnotes.set, breakLineHTML: htmlOnBreakLines(source, written),
		otherListMarker: l.flags[index]&blockOtherListMarker != 0,
		bareEmptyCode: l.records.bareEmptyCode,
		spanBudget: maxSpanCells - l.spanCells + charge,
		asteriskRule: index == 0 && written.Type == "hr" && own == "***",
	}
	if index > 0 {
		r.b.WriteString("\n\n")
	}
	start := r.b.Len()
	r.block(written, "")
	return r, r.err == nil && r.b.String()[start:] == own
}

func (l *Layout) measuredBlockAt(block *Node, own string, index int, labels FootnoteLabelKeys) measuredBlock {
	progress := CountTasks(block)
	spanless, written := blockPaddingCounts(block)
	nodes, measure := readRenderingBlock(own, index == 0, blockStandIns(own, labels))
	record := blockRecord{
		weight: saturatedCount(measure.weight), nodes: saturatedCount(measure.nodes), padding: saturatedCount(measure.padding),
		spanless: saturatedCount(spanless), written: saturatedCount(written), tasks: int32(progress.Total), checked: int32(progress.Done),
		id: block.ID(), typ: block.Type,
	}
	if measure.read == nil {
		record.flags |= blockReadsBack
	} else if measure.paddingRefused {
		record.flags |= blockPaddingRefused
	}
	if measure.counted {
		record.flags |= blockCounted
	}
	var stored blockStored
	if measure.read == nil {
		stored = recordStored(block, nodes, &record)
	}
	out := measuredBlock{record: record, stored: stored, written: block.Type != "paragraph" || len(block.Children) != 0}
	manifest := l.Schema().manifest
	if manifest != nil {
		manifest.eachElement([]*Node{block}, func(element Element) bool {
			if version, held := manifest.versions[element]; held {
				out.since = max(out.since, int32(version.Since))
			}
			if manifest.uncreatable[element] && !slices.Contains(out.uncreatable, element) {
				out.uncreatable = append(out.uncreatable, element)
			}
			return true
		})
	}
	slices.SortFunc(out.uncreatable, func(left, right Element) int {
		return cmp.Or(cmp.Compare(left.Kind, right.Kind), cmp.Compare(left.Block, right.Block), cmp.Compare(left.Attribute, right.Attribute), cmp.Compare(left.Name, right.Name))
	})
	return out
}

func saturatedCount(count int) int32 {
	return int32(min(count, math.MaxInt32))
}

func (l *Layout) writtenBlock(index int) bool {
	return len(l.ends) == 1 || l.flags[index]&blockEmptyParagraph == 0
}

func (l *Layout) carryMeasurements(next *Layout, markdown string, runs []BlockRun, read func(int) (*Node, error), rendered []int) bool {
	if !l.BlocksMeasured() || next == nil || next.records == nil || next.Schema() != l.Schema() {
		return false
	}
	var root *measuredRecords
	old, index := 0, 0
	renderedAt := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockDeleted:
			old += run.Blocks
		case BlockKept:
			end := index + run.Blocks
			for index < end {
				for renderedAt < len(rendered) && rendered[renderedAt] < index {
					renderedAt++
				}
				stop := end
				if renderedAt < len(rendered) {
					stop = min(stop, rendered[renderedAt])
				}
				if (old == 0) != (index == 0) {
					stop = index
				}
				if stop > index {
					root = joinMeasured(root, l.measurements().slice(old, old+stop-index))
					old += stop - index
					index = stop
					continue
				}
				block, err := read(index)
				if err != nil || block == nil || block.unfilled() {
					return false
				}
				own := markdown[next.start(index):next.ends[index]]
				measured := next.measuredBlockAt(asWritten(block), own, index, next.footnoteKeys())
				measured.written = next.writtenBlock(index)
				root = joinMeasured(root, measuredLeaf([]measuredBlock{measured}))
				old++
				index++
			}
		case BlockChanged, BlockInserted:
			blocks := make([]measuredBlock, run.Blocks)
			for at := range blocks {
				block, err := read(index)
				if err != nil || block == nil || block.unfilled() {
					return false
				}
				own := markdown[next.start(index):next.ends[index]]
				blocks[at] = next.measuredBlockAt(asWritten(block), own, index, next.footnoteKeys())
				blocks[at].written = next.writtenBlock(index)
				index++
			}
			root = joinMeasured(root, measuredLeaf(blocks))
			if run.Edit == BlockChanged {
				old += run.Blocks
			}
		}
	}
	if index != len(next.ends) || old != len(l.ends) || l.Schema() != ServedSchema() {
		return false
	}
	next.records.rootEmpty = l.records.rootEmpty
	next.records.readAlone = l.records.readAlone
	next.records.bareEmptyCode = l.records.bareEmptyCode
	next.records.measured.Store(root)
	return true
}

// TasksRecorded returns task counts from this rendering's measured blocks.
func (l *Layout) TasksRecorded() (TaskProgress, bool) {
	if !l.BlocksMeasured() {
		return TaskProgress{}, false
	}
	totals := l.measurements().totals
	return TaskProgress{Total: int(totals.tasks), Done: int(totals.checked)}, true
}

// Measure returns the parser counts of the rendering, using measured blocks where they decide.
func (l *Layout) Measure(markdown string) (weight, nodes, padding int, size DocumentSize) {
	if !l.BlocksMeasured() || !l.blocksReadAlone() || l.measurements().totals.uncounted != 0 {
		return measureMarkdown(markdown)
	}
	totals := l.measurements().totals
	weight, nodes, padding = int(totals.weight), int(totals.nodes), int(totals.padding)
	size.Bytes = len(markdown)
	if nodes <= nodeGuard*MaxDocumentElements && padding <= maxTablePaddingCells {
		size.Elements, size.Counted = weight, true
	}
	return weight, nodes, padding, size
}
