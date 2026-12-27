package pmdoc

import (
	"fmt"
	"slices"
)

type layoutSchemaWitness struct {
	context SchemaContext
	records *blockRecords
}

func (c SchemaContext) refreshStoredAdmission(layout *Layout, markdown string) {
	var records *blockRecords
	if previous := layout.measuredRecords(); previous != nil {
		copy := *previous
		copy.blocks = slices.Clone(previous.blocks)
		records = &copy
		layout.records = heldRecords(records)
	}
	if records == nil && layout.partial == nil {
		return
	}
	var partial *partialRecords
	if records == nil {
		copy := *layout.partial
		copy.totals = copy.totals.clone()
		copy.blocks = make(map[int]measuredBlock, len(layout.partial.blocks))
		for index, block := range layout.partial.blocks {
			copy.blocks[index] = block
		}
		partial = &copy
		layout.partial = partial
		partial.totals.NotReadingBack = 0
		partial.totals.PaddingRefused = 0
		partial.totals.Uncounted = 0
		partial.totals.Weight = 0
		partial.totals.Nodes = 0
		partial.totals.Padding = 0
		partial.totals.Reads = 0
		partial.totals.Unaligned = 0
	}
	keys := layout.footnoteKeys()
	for index := range layout.ends {
		own := markdown[layout.start(index):layout.ends[index]]
		nodes, measure := c.manifest.readRenderingBlock(own, index == 0, blockStandIns(own, keys))
		if records != nil {
			refreshStoredRecord(&records.blocks[index], nodes, measure)
			continue
		}
		if block, held := partial.blocks[index]; held {
			refreshStoredRecord(&block.record, nodes, measure)
			partial.blocks[index] = block
		}
		partial.totals.Weight += int64(saturatedCount(measure.weight))
		partial.totals.Nodes += int64(saturatedCount(measure.nodes))
		partial.totals.Padding += int64(saturatedCount(measure.padding))
		partial.totals.Reads += int64(len(nodes))
		if measure.read != nil {
			partial.totals.NotReadingBack++
		}
		if measure.paddingRefused {
			partial.totals.PaddingRefused++
		}
		if !measure.counted {
			partial.totals.Uncounted++
		}
		if layout.writtenAt(index) && len(nodes) != 1 {
			partial.totals.Unaligned++
		}
	}
}

func refreshStoredRecord(record *blockRecord, nodes []*Node, measure blockMeasure) {
	record.weight = saturatedCount(measure.weight)
	record.nodes = saturatedCount(measure.nodes)
	record.padding = saturatedCount(measure.padding)
	record.c = int32(len(nodes))
	record.flags &^= blockReadsBack | blockPaddingRefused | blockCounted
	if measure.read == nil {
		record.flags |= blockReadsBack
	} else if measure.paddingRefused {
		record.flags |= blockPaddingRefused
	}
	if measure.counted {
		record.flags |= blockCounted
	}
}

// RefreshLayoutForSchema refreshes measured resident admission from its original
// written blocks and exact retained bytes without a whole render or retained tree.
// Padded holders require their candidate-context blockPaddingCounts measurement.
// readBlock must answer the blocks of this exact rendering under the owner's
// rendering-identity fence. Text-only owners use RefreshStoredTaskIDs instead.
func (c SchemaContext) RefreshLayoutForSchema(layout *Layout, markdown string, readBlock func(index int) (*Node, error)) (refreshed *Layout, err error) {
	defer recoverPanic(&refreshed, &err, "refreshing a layout's schema admission")
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	if layout == nil {
		return nil, nil
	}
	previous := layout.measuredRecords()
	unmeasured := previous == nil && layout.partial == nil
	if unmeasured && readBlock == nil {
		refreshed, err := c.RefreshStoredTaskIDs(layout, markdown)
		if refreshed != nil {
			refreshed.records = &layoutRecords{}
		}
		return refreshed, err
	}
	if readBlock == nil {
		return nil, fmt.Errorf("%w: measured schema refresh requires its original written block reader", ErrSchema)
	}
	empty := len(layout.ends) == 1 && layout.ends[0] == 0 && markdown == ""
	if len(layout.ends) == 0 || !empty && len(markdown) != int(layout.ends[len(layout.ends)-1])+len("\n") || previous != nil && len(previous.blocks) != len(layout.ends) {
		return nil, fmt.Errorf("%w: schema refresh rendering does not match layout", ErrSchema)
	}
	var records blockRecords
	if previous != nil {
		records = *previous
	}
	records.blocks = make([]blockRecord, 0, len(layout.ends))
	records.since = make([]int32, 0, len(layout.ends))
	records.stored = nil
	records.uncreatable = nil
	records.askAttributes = nil
	records.checkMarks = nil
	keys := layout.footnoteKeys()
	for index := range layout.ends {
		block, err := readBlock(index)
		if err != nil {
			return nil, err
		}
		if block == nil {
			return nil, fmt.Errorf("%w: schema refresh reader answers no block %d", ErrSchema, index)
		}
		if block.Unfilled() {
			return nil, fmt.Errorf("%w: schema refresh reader answers unfilled block %d", ErrStandIn, index)
		}
		written := asWritten(block)
		record, stored := c.manifest.measureAdmissionBlock(written, markdown[layout.start(index):layout.ends[index]], index == 0, keys)
		records.blocks = append(records.blocks, record)
		records.since = append(records.since, int32(c.manifest.documentSince(written)))
		records.appendStored(index, stored)
		c.manifest.recordUncreatable(&records, index, written)
		c.manifest.recordApproval(&records, index, written)
	}
	next := *layout
	if previous != nil {
		next.records = heldRecords(&records)
	} else {
		next.records = &layoutRecords{}
		next.records.witness.Store(&layoutSchemaWitness{context: c, records: &records})
		if !unmeasured {
			partial := &partialRecords{blocks: make(map[int]measuredBlock, len(layout.partial.blocks))}
			storedAt, elementsAt := 0, 0
			for index, record := range records.blocks {
				block := measuredBlock{record: record}
				for _, stored := range takeBlock(records.stored, &storedAt, func(record blockStored) int32 { return record.block }, index) {
					block.stored = stored
				}
				for _, elements := range takeBlock(records.uncreatable, &elementsAt, func(record blockElements) int32 { return record.block }, index) {
					block.elements = elements.elements
				}
				partial.totals.add(block, layout.writtenAt(index), 1)
				if _, held := layout.partial.blocks[index]; held {
					partial.blocks[index] = block
				}
			}
			next.partial = partial
		}
	}
	next.stampedStored = nil
	c.recordTaskIDs(&next, markdown)
	return c.refreshCarryLayout(&next, markdown, readBlock)
}

func (m *compiledManifest) measureAdmissionBlock(block *Node, markdown string, first bool, keys FootnoteLabelKeys) (blockRecord, blockStored) {
	progress := CountTasks(block)
	spanless, written := m.blockPaddingCounts(block)
	record := blockRecord{
		spanless: saturatedCount(spanless), written: saturatedCount(written),
		tasks: int32(progress.Total), checked: int32(progress.Done),
		id: block.ID(), typ: block.Type, hw: m.fingerprint(block, true),
	}
	return m.measured(record, block, markdown, first, keys)
}

func (c SchemaContext) refreshWitnessForSplice(next *Layout, markdown string, runs []BlockRun, changed map[int]*Node, old *blockRecords) (*layoutSchemaWitness, error) {
	records := *old
	records.blocks = make([]blockRecord, 0, len(next.ends))
	records.since = make([]int32, 0, len(next.ends))
	records.stored, records.uncreatable = nil, nil
	records.askAttributes, records.checkMarks = nil, nil
	oldIndex, index := 0, 0
	keys := next.footnoteKeys()
	storedAt, elementsAt, attributesAt, marksAt := 0, 0, 0, 0
	appendWritten := func(block *Node) error {
		if block == nil || block.Unfilled() {
			return fmt.Errorf("%w: candidate holder %d has no original written source", ErrStandIn, index)
		}
		written := asWritten(block)
		measured, stored := c.manifest.measureAdmissionBlock(written, markdown[next.start(index):next.ends[index]], index == 0, keys)
		records.blocks = append(records.blocks, measured)
		records.since = append(records.since, int32(c.manifest.documentSince(written)))
		records.appendStored(index, stored)
		c.manifest.recordUncreatable(&records, index, written)
		c.manifest.recordApproval(&records, index, written)
		index++
		return nil
	}
	for _, run := range runs {
		for range run.Blocks {
			switch run.Edit {
			case BlockDeleted:
				oldIndex++
			case BlockKept:
				if block := changed[index]; block != nil {
					if err := appendWritten(block); err != nil {
						return nil, err
					}
				} else {
					if (oldIndex == 0) != (index == 0) {
						return nil, fmt.Errorf("%w: moved first holder lacks original source", ErrStandIn)
					}
					records.blocks = append(records.blocks, old.blocks[oldIndex])
					records.since = append(records.since, old.since[oldIndex])
					for _, stored := range takeBlock(old.stored, &storedAt, func(record blockStored) int32 { return record.block }, oldIndex) {
						records.appendStored(index, stored)
					}
					for _, elements := range takeBlock(old.uncreatable, &elementsAt, func(record blockElements) int32 { return record.block }, oldIndex) {
						records.uncreatable = append(records.uncreatable, blockElements{block: int32(index), elements: elements.elements})
					}
					for _, attributes := range takeBlock(old.askAttributes, &attributesAt, func(record askBlockAttributes) int32 { return record.block }, oldIndex) {
						attributes.block = int32(index)
						records.askAttributes = append(records.askAttributes, attributes)
					}
					for _, marks := range takeBlock(old.checkMarks, &marksAt, func(record checkBlockMarks) int32 { return record.block }, oldIndex) {
						marks.block = int32(index)
						records.checkMarks = append(records.checkMarks, marks)
					}
					index++
				}
				oldIndex++
			case BlockChanged, BlockInserted:
				if err := appendWritten(changed[index]); err != nil {
					return nil, err
				}
				if run.Edit == BlockChanged {
					oldIndex++
				}
			}
		}
	}
	if index != len(next.ends) {
		return nil, fmt.Errorf("%w: candidate splice holder count differs", ErrSchema)
	}
	return &layoutSchemaWitness{context: c, records: &records}, nil
}

func (witness *layoutSchemaWitness) apply(measured *blockRecords) *blockRecords {
	next := *measured
	next.blocks = slices.Clone(measured.blocks)
	for index := range next.blocks {
		next.blocks[index] = witness.records.blocks[index]
	}
	next.since = witness.records.since
	next.stored = witness.records.stored
	next.uncreatable = witness.records.uncreatable
	next.askAttributes = witness.records.askAttributes
	next.checkMarks = witness.records.checkMarks
	return &next
}

func (l *Layout) schemaMeasuredBlock(index int, written *Node, own string, keys FootnoteLabelKeys) measuredBlock {
	if l == nil || l.records == nil {
		return l.schemaContext().manifest.measureOneBlock(index, written, own, keys)
	}
	witness := l.records.witness.Load()
	if witness == nil {
		return l.schemaContext().manifest.measureOneBlock(index, written, own, keys)
	}
	measured := measuredBlock{record: witness.records.blocks[index]}
	if at, found := slices.BinarySearchFunc(witness.records.stored, int32(index), func(record blockStored, target int32) int {
		return int(record.block - target)
	}); found {
		measured.stored = witness.records.stored[at]
	}
	if at, found := slices.BinarySearchFunc(witness.records.uncreatable, int32(index), func(record blockElements, target int32) int {
		return int(record.block - target)
	}); found {
		measured.elements = witness.records.uncreatable[at].elements
	}
	return measured
}
