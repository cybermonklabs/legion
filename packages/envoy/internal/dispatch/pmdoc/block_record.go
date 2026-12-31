package pmdoc

import (
	"cmp"
	"fmt"
	"math"
	"slices"
)

// MeasureBlocks records the rendering's block measurements once, without retaining its nodes.
func (l *Layout) MeasureBlocks(markdown string, read func(int) (*Node, error)) (err error) {
	defer recoverPanic(new(struct{}), &err, "measuring a layout's blocks")
	if l == nil || l.records == nil || len(l.ends) == 0 {
		return fmt.Errorf("%w: the layout records no block to measure", ErrSchema)
	}
	if l.Schema() != ServedSchema() {
		return ErrSchemaMoved
	}
	if l.BlocksMeasured() {
		return nil
	}
	if !l.endsItsRendering(markdown) {
		return fmt.Errorf("%w: a markdown of %d bytes is not the rendering of a layout ending at byte %d", ErrSchema, len(markdown), l.ends[len(l.ends)-1])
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
		return ErrSchemaMoved
	}
	l.records.measured.Store(measuredLeaf(blocks))
	return nil
}

func (l *Layout) endsItsRendering(markdown string) bool {
	if l == nil || len(l.ends) == 0 {
		return false
	}
	end := int(l.ends[len(l.ends)-1])
	return len(markdown) == end+1 && markdown[end] == '\n' || end == 0 && markdown == ""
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
		bareEmptyCode:   l.records.bareEmptyCode,
		spanBudget:      maxSpanCells - l.spanCells + charge,
		asteriskRule:    index == 0 && written.Type == "hr" && own == "***",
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
		typ: block.Type,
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
			if version, held := manifest.versions[element]; held && raisesDeclaredVersion(element) {
				out.since = max(out.since, int32(version.Since))
			}
			if manifest.uncreatable[element] && !slices.Contains(out.uncreatable, element) {
				out.uncreatable = append(out.uncreatable, element)
			}
			return true
		})
		out.since = max(out.since, int32(manifest.writtenDefaultsSince(block)))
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

func (l *Layout) carryMeasurements(next *Layout, oldMarkdown, markdown string, runs []BlockRun, read func(int) (*Node, error), rendered []int) bool {
	if l.HoldsDocumentTotals() {
		return l.carryPartialMeasurements(next, oldMarkdown, markdown, runs, read, rendered)
	}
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

func (l *Layout) carryPartialMeasurements(next *Layout, oldMarkdown, markdown string, runs []BlockRun, read func(int) (*Node, error), rendered []int) bool {
	if next == nil || next.records == nil || next.Schema() != l.Schema() || l.Schema() != ServedSchema() {
		return false
	}
	totals := l.partial.totals.clone()
	for index, stamped := range l.records.stamped {
		at, found := slices.BinarySearchFunc(totals.Stored, int32(index), func(reading StoredBlockReading, index int32) int {
			return int(reading.Block - index)
		})
		if found {
			reading := stamped.reading()
			reading.Measure = totals.Stored[at].Measure
			totals.Stored[at] = reading
		} else if len(stamped.found) > 0 || len(stamped.spreads) > 0 {
			totals.Stored = slices.Insert(totals.Stored, at, stamped.reading())
		}
	}
	blocks := make(map[int]measuredBlock)
	subtract := func(index int) bool {
		block, held := l.measuredAt(index)
		if !held {
			var ok bool
			if block, ok = l.measuredFromBytes(oldMarkdown, index); !ok {
				return false
			}
		}
		block.stored.block = int32(index)
		totals.add(block, l.writtenAt(index), -1)
		return true
	}
	measure := func(index int) bool {
		block, err := read(index)
		if err != nil || block == nil || block.unfilled() {
			return false
		}
		own := markdown[next.start(index):next.ends[index]]
		measured := next.measuredBlockAt(asWritten(block), own, index, next.footnoteKeys())
		measured.written = next.writtenAt(index)
		measured.stored.block = int32(index)
		blocks[index] = measured
		return true
	}
	old, index, renderedAt := 0, 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockChanged, BlockDeleted:
			for at := old; at < old+run.Blocks; at++ {
				if !subtract(at) {
					return false
				}
			}
			old += run.Blocks
			if run.Edit == BlockDeleted {
				continue
			}
			for end := index + run.Blocks; index < end; index++ {
				if !measure(index) {
					return false
				}
			}
		case BlockInserted:
			for end := index + run.Blocks; index < end; index++ {
				if !measure(index) {
					return false
				}
			}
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
					old += stop - index
					index = stop
					continue
				}
				if !subtract(old) || !measure(index) {
					return false
				}
				old++
				index++
			}
		}
	}
	if old != len(l.ends) || index != len(next.ends) {
		return false
	}
	remapStoredReadings(totals.Stored, runs)
	indexes := make([]int, 0, len(blocks))
	for index := range blocks {
		indexes = append(indexes, index)
	}
	slices.Sort(indexes)
	for _, index := range indexes {
		totals.add(blocks[index], next.writtenAt(index), 1)
	}
	if totals.Blocks != int64(len(next.ends)) || !totals.valid() || l.Schema() != ServedSchema() {
		return false
	}
	next.records.rootEmpty = l.records.rootEmpty
	next.records.readAlone = l.records.readAlone
	next.records.bareEmptyCode = l.records.bareEmptyCode
	next.partial = &partialRecords{totals: totals, blocks: blocks}
	return true
}

func (l *Layout) measuredFromBytes(markdown string, index int) (measuredBlock, bool) {
	if !l.blocksReadAlone() || index < 0 || index >= len(l.ends) || !l.endsItsRendering(markdown) {
		return measuredBlock{}, false
	}
	own := markdown[l.start(index):l.ends[index]]
	written := &Node{Type: "paragraph"}
	if own != "" {
		nodes, measure := readRenderingBlock(own, index == 0, blockStandIns(own, l.footnoteKeys()))
		if measure.read != nil || len(nodes) != 1 {
			return measuredBlock{}, false
		}
		written = asWritten(nodes[0])
	}
	block := l.measuredBlockAt(written, own, index, l.footnoteKeys())
	block.written = l.writtenAt(index)
	if at, found := slices.BinarySearchFunc(l.partial.totals.Stored, int32(index), func(reading StoredBlockReading, index int32) int {
		return int(reading.Block - index)
	}); found {
		reading := l.partial.totals.Stored[at]
		if reading.Measure == nil {
			return measuredBlock{}, false
		}
		block.stored = reading.stored()
		block.record.spanless, block.record.written = reading.Measure.Spanless, reading.Measure.Written
		block.record.tasks, block.record.checked = reading.Measure.Tasks, reading.Measure.Checked
		block.since, block.uncreatable = reading.Measure.Since, reading.Measure.Uncreatable
	}
	return block, true
}

func remapStoredReadings(stored []StoredBlockReading, runs []BlockRun) {
	old, index, at := 0, 0, 0
	for _, run := range runs {
		if run.Edit == BlockKept {
			for at < len(stored) && int(stored[at].Block) < old+run.Blocks {
				stored[at].Block += int32(index - old)
				at++
			}
		}
		if run.Edit != BlockInserted {
			old += run.Blocks
		}
		if run.Edit != BlockDeleted {
			index += run.Blocks
		}
	}
}

// TasksRecorded returns task counts from this rendering's measured blocks.
func (l *Layout) TasksRecorded() (TaskProgress, bool) {
	if l.HoldsDocumentTotals() {
		return TaskProgress{Total: int(l.partial.totals.Tasks), Done: int(l.partial.totals.Checked)}, true
	}
	if !l.BlocksMeasured() {
		return TaskProgress{}, false
	}
	totals := l.measurements().totals
	return TaskProgress{Total: int(totals.tasks), Done: int(totals.checked)}, true
}

// Measure returns the parser counts of the rendering, using measured blocks where they decide.
func (l *Layout) Measure(markdown string) (weight, nodes, padding int, size DocumentSize) {
	if l.HoldsDocumentTotals() && l.blocksReadAlone() && l.partial.totals.Uncounted == 0 {
		totals := l.partial.totals
		weight, nodes, padding = int(totals.Weight), int(totals.Nodes), int(totals.Padding)
		size.Bytes = len(markdown)
		if nodes <= nodeGuard*MaxDocumentElements && padding <= maxTablePaddingCells {
			size.Elements, size.Counted = weight, true
		}
		return weight, nodes, padding, size
	}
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
