package pmdoc

import (
	"fmt"
	"slices"
)

type blockStored struct {
	block          int32
	found          []misread
	spreads        []string
	read           []storedFingerprint
	writtenSpreads []storedSpread
	readSpreads    [][]storedSpread
}

type StoredBlockReading struct {
	Block    int32                     `json:"block"`
	Misreads []StoredReadingDifference `json:"misreads,omitempty"`
	Spreads  []string                  `json:"spreads,omitempty"`
	Measure  *StoredBlockMeasure        `json:"measure,omitempty"`
}

type StoredReadingDifference struct {
	ID          string `json:"id"`
	Differs     string `json:"differs"`
	Kind        string `json:"kind"`
	SpreadAlone bool   `json:"spread_alone,omitempty"`
}

type StoredBlockMeasure struct {
	Spanless    int32     `json:"spanless"`
	Written     int32     `json:"written"`
	Tasks       int32     `json:"tasks"`
	Checked     int32     `json:"checked"`
	Since       int32     `json:"since"`
	Uncreatable []Element `json:"uncreatable,omitempty"`
}

func (s blockStored) reading() StoredBlockReading {
	reading := StoredBlockReading{Block: s.block, Spreads: slices.Clone(s.spreads)}
	for _, found := range s.found {
		reading.Misreads = append(reading.Misreads, StoredReadingDifference{
			ID: found.id, Differs: found.differs, Kind: found.kind, SpreadAlone: found.spreadAlone,
		})
	}
	return reading
}

func (r StoredBlockReading) stored() blockStored {
	stored := blockStored{block: r.Block, spreads: r.Spreads}
	for _, found := range r.Misreads {
		stored.found = append(stored.found, misread{
			id: found.ID, differs: found.Differs, kind: found.Kind, spreadAlone: found.SpreadAlone,
		})
	}
	return stored
}

type storedSpread struct {
	id    string
	value uint8
}

func storedSpreads(node *Node, written bool, dst []storedSpread) []storedSpread {
	if derivedAttribute(node.Type) == "spread" {
		value := uint8(0)
		if spread, held := listSpread(node).Get(); held {
			value = 1
			if spread {
				value = 2
			}
		}
		dst = append(dst, storedSpread{id: node.ID(), value: value})
	}
	if isTextblock(node.Type) {
		return dst
	}
	children := node.Children
	if written {
		children = writtenChildren(node)
	}
	for _, child := range children {
		dst = storedSpreads(child, written, dst)
	}
	return dst
}

func recordStored(block *Node, nodes []*Node, record *blockRecord) blockStored {
	record.id, record.typ = block.ID(), block.Type
	record.hw = fingerprint(block, true)
	record.c = int32(len(nodes))
	stored := blockStored{writtenSpreads: storedSpreads(block, true, nil)}
	var firstRead storedFingerprint
	if len(nodes) == 1 {
		record.flags |= blockReadsOneNode
		firstRead = fingerprint(nodes[0], false)
		if record.hw.equal(firstRead, false) {
			record.flags |= blockReadsAsWritten
		} else {
			collectMisreads(block, nodes[0], skip{}, &stored.found)
			for index := range stored.found {
				stored.found[index].reason = ""
			}
		}
		blockDerivedDifferences(block, nodes[0], func(node, _ *Node, name string) {
			if name == "spread" {
				stored.spreads = append(stored.spreads, node.ID())
			}
		})
	}
	if record.flags&blockReadsAsWritten == 0 {
		stored.read = make([]storedFingerprint, len(nodes))
		stored.readSpreads = make([][]storedSpread, len(nodes))
		for index, node := range nodes {
			if index == 0 && len(nodes) == 1 {
				stored.read[0] = firstRead
			} else {
				stored.read[index] = fingerprint(node, false)
			}
			stored.readSpreads[index] = storedSpreads(node, false, nil)
		}
	}
	return stored
}

func (s blockStored) nonEmpty() bool {
	return len(s.found) > 0 || len(s.spreads) > 0 || len(s.read) > 0 || len(s.writtenSpreads) > 0
}

// WithStampedStoredIDs identifies existing differences by the IDs assigned before the edit.
func (l *Layout) WithStampedStoredIDs(markdown string, sparse *SparseDocument, indexes []int) (*Layout, error) {
	if l == nil || len(indexes) == 0 {
		return l, nil
	}
	if !l.BlocksMeasured() && !l.HoldsDocumentTotals() {
		return nil, fmt.Errorf("%w: the stamped layout has no block measurements or totals", ErrSchema)
	}
	if l.Schema() != ServedSchema() {
		return nil, ErrSchemaChangedTwice
	}
	before := sparse.node()
	next := *l
	next.records = heldRecords(l.measurements())
	next.records.schema, next.records.rootEmpty = l.records.schema, l.records.rootEmpty
	next.records.readAlone, next.records.bareEmptyCode = l.records.readAlone, l.records.bareEmptyCode
	next.records.stamped = make(map[int]blockStored, len(l.records.stamped)+len(indexes))
	for index, stored := range l.records.stamped {
		next.records.stamped[index] = stored
	}
	for _, index := range indexes {
		if before == nil || index < 0 || index >= len(l.ends) || index >= len(before.Children) || int(l.ends[index]) > len(markdown) {
			return nil, fmt.Errorf("%w: stamped block %d is outside its prior rendering", ErrSchema, index)
		}
		block := before.Children[index]
		if block == nil || block.unfilled() {
			return nil, fmt.Errorf("%w: stamped block %d was not read", ErrStandIn, index)
		}
		own := markdown[l.start(index):l.ends[index]]
		nodes, measure := readRenderingBlock(own, index == 0, blockStandIns(own, l.footnoteKeys()))
		if measure.read != nil {
			continue
		}
		var record blockRecord
		stored := recordStored(asWritten(block), nodes, &record)
		stored.block = int32(index)
		next.records.stamped[index] = stored
	}
	if l.Schema() != ServedSchema() {
		return nil, ErrSchemaChangedTwice
	}
	return &next, nil
}

// StoredVerdictFromBlocks returns the stored verdict or a cause requiring the exact whole check.
func (l *Layout) StoredVerdictFromBlocks(from *Layout, beforeDoc, afterDoc *SparseDocument) (StoredVerdict, string) {
	before, after := beforeDoc.node(), afterDoc.node()
	if before != nil && len(writtenAttrs(before)) != 0 || after != nil && len(writtenAttrs(after)) != 0 {
		return StoredVerdict{}, "doc attributes"
	}
	if l.HoldsDocumentTotals() || from.HoldsDocumentTotals() {
		return l.storedVerdictFromTotals(from, before, after)
	}
	for _, layout := range []*Layout{l, from} {
		if cause := layout.storedGuard(); cause != "" {
			return StoredVerdict{}, cause
		}
	}
	var known *storedMisreads
	var carried map[*misread]bool
	var verdict StoredVerdict
	refused := false
	l.eachStoredMisread(func(entry misread) bool {
		if known == nil {
			known = &storedMisreads{}
			if before != nil {
				known.same = map[sameMisread]bool{}
				from.eachStoredMisread(func(stale misread) bool {
					known.same[sameMisread{stale.id, stale.differs}] = true
					return true
				})
				known.spreads = from.storedSpreadIDs()
				if len(known.spreads) > 0 {
					carried = map[*misread]bool{}
					from.eachStored(func(_ int, _ *measuredBlock, record blockStored) bool {
						if len(record.found) > 0 {
							carried[&record.found[0]] = true
						}
						return true
					})
				}
			}
		}
		excused := entry.id != "" && (known.same[sameMisread{entry.id, entry.differs}] || known.keptSpread(entry, before, after))
		if !excused && entry.id != "" && entry.spreadAlone && known.spreads[entry.id] {
			l.eachStored(func(_ int, _ *measuredBlock, record blockStored) bool {
				if len(record.found) > 0 && carried[&record.found[0]] {
					for _, kept := range record.found {
						if kept.id == entry.id && kept.differs == entry.differs {
							excused = true
							return false
						}
					}
				}
				return true
			})
		}
		if !excused {
			refused = true
			return false
		}
		verdict.Excused = append(verdict.Excused, StoredMisread{Block: entry.id, Kind: entry.kind})
		return true
	})
	if refused {
		return StoredVerdict{}, "refusal candidate"
	}
	return verdict, ""
}

func (l *Layout) storedVerdictFromTotals(from *Layout, before, after *Node) (StoredVerdict, string) {
	now, cause := l.totalsStored()
	if cause != "" {
		return StoredVerdict{}, cause
	}
	was, cause := from.totalsStored()
	if cause != "" {
		return StoredVerdict{}, cause
	}
	known := &storedMisreads{}
	if before != nil {
		known.same, known.spreads = map[sameMisread]bool{}, map[string]bool{}
		for _, old := range was {
			if from.writtenAt(int(old.block)) {
				for _, stale := range old.found {
					known.same[sameMisread{stale.id, stale.differs}] = true
				}
			}
			for _, id := range old.spreads {
				known.spreads[id] = true
			}
		}
	}
	var verdict StoredVerdict
	for _, stored := range now {
		if !l.writtenAt(int(stored.block)) {
			continue
		}
		for _, entry := range stored.found {
			if entry.id == "" || !known.same[sameMisread{entry.id, entry.differs}] && !known.keptSpread(entry, before, after) {
				return StoredVerdict{}, "refusal candidate"
			}
			verdict.Excused = append(verdict.Excused, StoredMisread{Block: entry.id, Kind: entry.kind})
		}
	}
	if l.Schema() != ServedSchema() || from.Schema() != ServedSchema() {
		return StoredVerdict{}, "schema changed"
	}
	return verdict, ""
}

func (l *Layout) totalsStored() ([]blockStored, string) {
	if !l.HoldsDocumentTotals() {
		if cause := l.storedGuard(); cause != "" {
			return nil, cause
		}
		if l.measurements().totals.unaligned != 0 {
			return nil, "unaligned blocks"
		}
		var stored []blockStored
		l.eachStored(func(index int, _ *measuredBlock, block blockStored) bool {
			block.block = int32(index)
			stored = append(stored, block)
			return true
		})
		return stored, ""
	}
	totals := l.partial.totals
	switch {
	case l.Schema() != ServedSchema() || !l.blocksReadAlone():
		return nil, "unmeasured blocks"
	case !l.records.rootEmpty:
		return nil, "doc attributes"
	case l.folded || foldedLabels(l.FootnoteLabels()):
		return nil, "folded labels"
	case totals.PaddingRefused != 0 || totals.Padding > int64(maxSpanCells):
		return nil, "spans past budget"
	case totals.NotReadingBack != 0:
		return nil, "refused block"
	case totals.Unaligned != 0 || totals.Reads == 0:
		return nil, "unaligned blocks"
	}
	stored := make([]blockStored, 0, len(totals.Stored)+len(l.records.stamped))
	for _, reading := range totals.Stored {
		block := reading.stored()
		if stamped, held := l.records.stamped[int(reading.Block)]; held {
			block = stamped
		}
		stored = append(stored, block)
	}
	for index, stamped := range l.records.stamped {
		at, held := slices.BinarySearchFunc(stored, int32(index), func(block blockStored, index int32) int {
			return int(block.block - index)
		})
		if !held && stamped.nonEmpty() {
			stored = slices.Insert(stored, at, stamped)
		}
	}
	return stored, ""
}

func (l *Layout) storedGuard() string {
	if !l.BlocksMeasured() || !l.blocksReadAlone() {
		return "unmeasured blocks"
	}
	if !l.records.rootEmpty {
		return "doc attributes"
	}
	if l.folded || foldedLabels(l.FootnoteLabels()) {
		return "folded labels"
	}
	totals := l.measurements().totals
	switch {
	case totals.paddingRefused != 0 || totals.padding > int64(maxSpanCells):
		return "spans past budget"
	case totals.refused != 0:
		return "refused block"
	case totals.reads == 0:
		return "unaligned blocks"
	case totals.unaligned != 0 && totals.reads == totals.blocksWritten:
		return "balanced read counts"
	}
	return ""
}

func (l *Layout) eachStored(visit func(int, *measuredBlock, blockStored) bool) bool {
	return l.measurements().eachExceptional(0, func(index int, block *measuredBlock) bool {
		stored := block.stored
		if stamped, held := l.records.stamped[index]; held {
			stored = stamped
		}
		return visit(index, block, stored)
	})
}

func (n *measuredRecords) eachExceptional(offset int, visit func(int, *measuredBlock) bool) bool {
	if n == nil || n.totals.exceptional == 0 {
		return true
	}
	if n.leaf != nil {
		for index := range n.leaf {
			if block := &n.leaf[index]; block.stored.nonEmpty() && !visit(offset+index, block) {
				return false
			}
		}
		return true
	}
	return n.left.eachExceptional(offset, visit) && n.right.eachExceptional(offset+n.left.count, visit)
}

func (l *Layout) eachStoredMisread(yield func(misread) bool) {
	if l.measurements().totals.unaligned == 0 {
		l.eachStored(func(index int, _ *measuredBlock, stored blockStored) bool {
			if l.writtenBlock(index) {
				for _, entry := range stored.found {
					if !yield(entry) {
						return false
					}
				}
			}
			return true
		})
		return
	}
	written, back, indexes, _, _, _ := l.storedSequence()
	_, unpaired := fingerprintAlignment(written, back, false)
	for _, index := range unpaired {
		record := l.measurements().at(indexes[index]).record
		kind := record.typ + " unpaired"
		if !yield(misread{id: record.id, differs: kind, kind: kind}) {
			return
		}
	}
}

func (l *Layout) storedSequence() (written, back []storedFingerprint, indexes []int, slots, readSlots [][]storedSpread, readBlocks []int) {
	l.measurements().each(func(index int, block *measuredBlock) bool {
		record, stored := block.record, block.stored
		if stamped, held := l.records.stamped[index]; held {
			stored = stamped
		}
		if l.writtenBlock(index) {
			written = append(written, record.hw)
			indexes = append(indexes, index)
			slots = append(slots, stored.writtenSpreads)
		}
		if record.flags&blockReadsAsWritten != 0 {
			back = append(back, record.hw)
			readSlots = append(readSlots, stored.writtenSpreads)
			readBlocks = append(readBlocks, index)
		} else {
			back = append(back, stored.read...)
			readSlots = append(readSlots, stored.readSpreads...)
			for range stored.read {
				readBlocks = append(readBlocks, index)
			}
		}
		return true
	})
	return
}

func (l *Layout) storedSpreadIDs() map[string]bool {
	ids := map[string]bool{}
	if l.measurements().totals.unaligned == 0 {
		l.eachStored(func(_ int, _ *measuredBlock, stored blockStored) bool {
			for _, id := range stored.spreads {
				ids[id] = true
			}
			return true
		})
		return ids
	}
	written, back, indexes, slots, readSlots, readBlocks := l.storedSequence()
	pairs, _ := fingerprintAlignment(written, back, true)
	for _, pair := range pairs {
		i, j := pair[0], pair[1]
		if written[i].hv == back[j].hv {
			continue
		}
		if indexes[i] == readBlocks[j] && l.measurements().at(indexes[i]).record.c == 1 {
			for _, id := range l.measurements().at(indexes[i]).stored.spreads {
				ids[id] = true
			}
			continue
		}
		for index, slot := range slots[i] {
			if index < len(readSlots[j]) && slot.value != readSlots[j][index].value {
				ids[slot.id] = true
			}
		}
	}
	return ids
}

func keptLabels(records []blockLabels, runs []BlockRun) []string {
	var labels []string
	at, old := 0, 0
	for _, run := range runs {
		if run.Edit == BlockInserted {
			continue
		}
		old += run.Blocks
		for ; at < len(records) && int(records[at].block) < old; at++ {
			if run.Edit == BlockKept {
				labels = append(labels, records[at].labels...)
			}
		}
	}
	return labels
}

