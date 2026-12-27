package pmdoc

import (
	"fmt"
	"slices"
)

// blockStored retains only exceptional readings and spread-bearing nodes. found omits reasons,
// which quote document text and are needed only by the whole path that constructs refusals.
// Spread slots also cover cross-block pairs in unequal-count alignment: a same-shape neighbour
// can be paired instead of the block's own reading when duplicate content surrounds a misread.
type blockStored struct {
	block          int32
	found          []misread
	spreads        []string
	read           []storedFingerprint
	writtenSpreads []storedSpread
	readSpreads    [][]storedSpread
}

type storedSpread struct {
	id    string
	value uint8
}

func (m *compiledManifest) storedSpreads(node *Node, written bool, dst []storedSpread) []storedSpread {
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
		children = m.writtenChildren(node)
	}
	for _, child := range children {
		dst = m.storedSpreads(child, written, dst)
	}
	return dst
}

func recordStored(block *Node, nodes []*Node, record *blockRecord) blockStored {
	return active.Load().recordStored(block, nodes, record)
}

func (m *compiledManifest) recordStored(block *Node, nodes []*Node, record *blockRecord) blockStored {
	record.id, record.typ = block.ID(), block.Type
	record.hw = m.fingerprint(block, true)
	record.c = int32(len(nodes))
	stored := blockStored{writtenSpreads: m.storedSpreads(block, true, nil)}
	var firstRead storedFingerprint
	if len(nodes) == 1 {
		record.flags |= blockReadsOneNode
		firstRead = m.fingerprint(nodes[0], false)
		if record.hw.equal(firstRead, false) {
			record.flags |= blockReadsAsWritten
		} else {
			m.collectMisreads(block, nodes[0], skip{}, &stored.found)
			for index := range stored.found {
				stored.found[index].reason = ""
			}
		}
		m.blockDerivedDifferences(block, nodes[0], func(node, _ *Node, name string) {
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
				stored.read[index] = m.fingerprint(node, false)
			}
			stored.readSpreads[index] = m.storedSpreads(node, false, nil)
		}
	}
	return stored
}

func (s blockStored) nonEmpty() bool {
	return len(s.found) > 0 || len(s.spreads) > 0 || len(s.read) > 0 || len(s.writtenSpreads) > 0
}

func (records *blockRecords) appendStored(index int, stored blockStored) {
	if !stored.nonEmpty() {
		return
	}
	stored.block = int32(index)
	records.stored = append(records.stored, stored)
}

// WithStampedStoredIDs identifies prior read-back differences by the IDs stamped before an edit.
// It parses only stamped blocks' old bytes; no stored counts or written-shape fingerprints change.
func (l *Layout) WithStampedStoredIDs(markdown string, sparse *SparseDocument, indexes []int) (*Layout, error) {
	if l == nil || len(indexes) == 0 {
		return l, nil
	}
	before := sparse.node()
	next := *l
	next.stampedStored = make(map[int]blockStored, len(indexes))
	for _, index := range indexes {
		if index < 0 || index >= len(l.ends) || index >= len(before.Children) || int(l.ends[index]) > len(markdown) {
			return nil, fmt.Errorf("%w: stamped block %d is outside its prior rendering", ErrSchema, index)
		}
		block := before.Children[index]
		if block.Unfilled() {
			return nil, fmt.Errorf("%w: stamped block %d was not read", ErrStandIn, index)
		}
		own := markdown[l.start(index):l.ends[index]]
		nodes, measure := l.schemaContext().manifest.readRenderingBlock(own, index == 0, blockStandIns(own, l.footnoteKeys()))
		if measure.read != nil {
			continue
		}
		var record blockRecord
		stored := l.schemaContext().manifest.recordStored(asWritten(block), nodes, &record)
		stored.block = int32(index)
		next.stampedStored[index] = stored
	}
	return &next, nil
}

// StoredVerdictFromBlocks accepts exactly the stale differences RefuseMisreadStored excuses,
// using the readings captured from each block's stored bytes at render time. It never parses,
// renders, logs or constructs a refusal. A nonempty cause asks the caller to run the unchanged
// whole judgment, with whole trees, for a refusal candidate or an existing whole-path guard.
// before and after need hold only the blocks an edit read; carried records prove unchanged
// stale spreads even when their nodes remain unfilled stand-ins. Where the blocks read as no
// nodes, the whole parse adds an empty paragraph no block's record holds; only the whole
// judgment can pair it or refuse it at the document's end.
func (l *Layout) StoredVerdictFromBlocks(from *Layout, beforeDoc, afterDoc *SparseDocument) (StoredVerdict, string) {
	before, after := beforeDoc.node(), afterDoc.node()
	if l.HoldsDocumentTotals() || from.HoldsDocumentTotals() || from != nil && len(from.stampedStored) > 0 {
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
				known.same = make(map[sameMisread]bool, from.storedMisreadHint())
				from.eachStoredMisread(func(stale misread) bool {
					known.same[sameMisread{stale.id, stale.differs}] = true
					return true
				})
				known.spreads = from.storedSpreadIDs()
				// A carried found slice belongs to the same unchanged block, including its ids and
				// unwritten attributes. Written fingerprints alone cannot prove Node.Equal here.
				if len(known.spreads) > 0 {
					carried = make(map[*misread]bool, len(from.recorded().stored))
					for _, record := range from.recorded().stored {
						if len(record.found) > 0 {
							carried[&record.found[0]] = true
						}
					}
				}
			}
		}
		excused := entry.id != "" && (known.same[sameMisread{entry.id, entry.differs}] || known.keptSpread(entry, before, after))
		if !excused && entry.id != "" && entry.spreadAlone && known.spreads[entry.id] {
			for _, record := range l.recorded().stored {
				if len(record.found) > 0 && carried[&record.found[0]] {
					for _, kept := range record.found {
						if kept.id == entry.id && kept.differs == entry.differs {
							excused = true
							break
						}
					}
				}
				if excused {
					break
				}
			}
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

// storedVerdictFromTotals is StoredVerdictFromBlocks over layouts at least one of which is an
// edit's copy holding totals (WithDocumentTotals): l the new document's, from the old one's. Every
// guard the measured path reads of all blocks is read of the totals (totalsStoredGuard). A block
// the edit left unread keeps its bytes and its own reading, which stands before the change as
// after it, the same reading excusing it, so the verdict is the measured path's over the blocks the
// edit measured: each of their new readings excused by the same reading before or a spread reading
// of a node it kept, or a refusal candidate for the whole judgment. A spread reading excuses by
// the ids of list items in any block (keptSpread), so where one of theirs finds no excuse and a
// block the edit left unread holds a spread reading, the whole judgment runs for that, since only
// it reads the unread block's spreads.
func (l *Layout) storedVerdictFromTotals(from *Layout, before, after *Node) (StoredVerdict, string) {
	now, nowBeside, cause := l.totalsStored()
	if cause != "" {
		return StoredVerdict{}, cause
	}
	was, wasBeside, cause := from.totalsStored()
	if cause != "" {
		return StoredVerdict{}, cause
	}
	var known *storedMisreads
	var verdict StoredVerdict
	for _, stored := range now {
		if !l.storedWritten(int(stored.block)) {
			continue
		}
		for _, entry := range stored.found {
			if known == nil {
				known = &storedMisreads{}
				if before != nil {
					// As the measured path: the same readings are the old written blocks', the
					// spreads every old stored reading's (storedSpreadIDs), the kept blocks the
					// splice rendered again among them.
					known.same = map[sameMisread]bool{}
					known.spreads = map[string]bool{}
					olds := was
					if l.HoldsDocumentTotals() {
						olds = slices.Concat(was, l.partial.rerendered)
					}
					for _, old := range olds {
						if from.storedWritten(int(old.block)) {
							for _, stale := range old.found {
								known.same[sameMisread{stale.id, stale.differs}] = true
							}
						}
						for _, id := range old.spreads {
							known.spreads[id] = true
						}
					}
				}
			}
			// The measured path's further excuse - a spread reading of a block the splice carried
			// whole - excuses a carried block's reading alone, which stands here unread.
			if entry.id == "" || !known.same[sameMisread{entry.id, entry.differs}] && !known.keptSpread(entry, before, after) {
				if nowBeside || wasBeside {
					return StoredVerdict{}, "spread readings beside the edit"
				}
				return StoredVerdict{}, "refusal candidate"
			}
			verdict.Excused = append(verdict.Excused, StoredMisread{Block: entry.id, Kind: entry.kind})
		}
	}
	return verdict, ""
}

// storedWritten is Layout.writtenBlock for a measured layout and for a copy holding totals alike.
func (l *Layout) storedWritten(index int) bool {
	if l.HoldsDocumentTotals() {
		return l.writtenAt(index)
	}
	return l.writtenBlock(index)
}

// totalsStored is the stored readings of the blocks of l it holds the records of, in block order,
// where the measured path's guards hold of all of l's blocks: all of a measured layout's, and the
// blocks an edit measured of a copy holding totals (MeasureBlock, or a splice's own), with whether
// a block it holds no record of holds a spread reading (beside). It answers the cause the whole
// judgment runs for otherwise: the guard's, or "unaligned blocks" where a written block reads back
// as other than one node, whose readings only an alignment of the whole document pairs.
func (l *Layout) totalsStored() (stored []blockStored, beside bool, cause string) {
	if !l.HoldsDocumentTotals() {
		if cause := l.storedGuard(); cause != "" {
			return nil, false, cause
		}
		if !l.storedAligned() {
			return nil, false, "unaligned blocks"
		}
		if len(l.stampedStored) == 0 {
			return l.recorded().stored, false, ""
		}
		stored = slices.Clone(l.recorded().stored)
		for index, entry := range l.stampedStored {
			at, found := slices.BinarySearchFunc(stored, int32(index), func(a blockStored, b int32) int {
				return int(a.block - b)
			})
			if found {
				stored[at] = entry
			} else if entry.nonEmpty() {
				stored = slices.Insert(stored, at, entry)
			}
		}
		return stored, false, ""
	}
	totals := l.partial.totals
	switch {
	case !l.measuredBlocks:
		return nil, false, "unmeasured blocks"
	case !l.emptyRootAttrs:
		return nil, false, "doc attributes"
	case l.labelsFold:
		return nil, false, "folded labels"
	case totals.PaddingRefused != 0 || totals.Padding > int64(maxSpanCells):
		return nil, false, "spans past budget"
	case totals.NotReadingBack != 0:
		return nil, false, "refused block"
	case totals.Reads == 0:
		return nil, false, "unaligned blocks"
	case totals.Unaligned != 0 && totals.Reads == totals.Written:
		return nil, false, "balanced read counts"
	case totals.Unaligned != 0:
		return nil, false, "unaligned blocks"
	}
	indexes := make([]int, 0, len(l.partial.blocks))
	spreading := int64(0)
	for index, block := range l.partial.blocks {
		if len(block.stored.spreads) > 0 {
			spreading++
		}
		if block.stored.nonEmpty() {
			indexes = append(indexes, index)
		}
	}
	slices.Sort(indexes)
	stored = make([]blockStored, 0, len(indexes))
	for _, index := range indexes {
		entry := l.partial.blocks[index].stored
		if stamped, held := l.stampedStored[index]; held {
			entry = stamped
		}
		entry.block = int32(index)
		stored = append(stored, entry)
	}
	return stored, spreading != totals.Spreading, ""
}

func (l *Layout) storedGuard() string {
	if l == nil || !l.measuredBlocks || len(l.recorded().blocks) != len(l.ends) {
		return "unmeasured blocks"
	}
	if !l.emptyRootAttrs {
		return "doc attributes"
	}
	if l.labelsFold {
		return "folded labels"
	}
	var padding, reads, written int64
	unaligned := false
	for index, block := range l.recorded().blocks {
		if block.flags&blockPaddingRefused != 0 {
			return "spans past budget"
		}
		if block.flags&blockReadsBack == 0 {
			return "refused block"
		}
		padding += int64(block.padding)
		reads += int64(block.c)
		if l.writtenBlock(index) {
			written++
			unaligned = unaligned || block.c != 1
		}
	}
	if padding > int64(maxSpanCells) {
		return "spans past budget"
	}
	if reads == 0 {
		return "unaligned blocks"
	}
	if unaligned && reads == written {
		return "balanced read counts"
	}
	return ""
}

func (l *Layout) writtenBlock(index int) bool {
	return len(l.recorded().blocks) == 1 || l.flags[index]&blockEmptyParagraph == 0
}

func (l *Layout) storedAligned() bool {
	for index, block := range l.recorded().blocks {
		if l.writtenBlock(index) && block.c != 1 {
			return false
		}
	}
	return true
}

func (l *Layout) storedMisreadHint() int {
	total := 0
	for _, record := range l.recorded().stored {
		if l.writtenBlock(int(record.block)) {
			total += len(record.found)
		}
	}
	return total
}

func (l *Layout) eachStoredMisread(yield func(misread) bool) {
	if l.storedAligned() {
		for _, record := range l.recorded().stored {
			if l.writtenBlock(int(record.block)) {
				for _, entry := range record.found {
					if !yield(entry) {
						return
					}
				}
			}
		}
		return
	}
	written, back, indexes, _, _, _ := l.storedSequence()
	_, unpaired := fingerprintAlignment(written, back, false)
	for _, index := range unpaired {
		record := l.recorded().blocks[indexes[index]]
		kind := record.typ + " unpaired"
		if !yield(misread{id: record.id, differs: kind, kind: kind}) {
			return
		}
	}
}

// storedSequence flattens the retained read nodes, not the sparse trees. An exact block's read
// fingerprint and spread slots are its written ones, so they need no second retained copy.
func (l *Layout) storedSequence() (written, back []storedFingerprint, indexes []int, slots, readSlots [][]storedSpread, readBlocks []int) {
	at := 0
	records := l.recorded()
	for index, block := range records.blocks {
		var stored blockStored
		if at < len(records.stored) && int(records.stored[at].block) == index {
			stored = records.stored[at]
			at++
		}
		if l.writtenBlock(index) {
			written = append(written, block.hw)
			indexes = append(indexes, index)
			slots = append(slots, stored.writtenSpreads)
		}
		if block.flags&blockReadsAsWritten != 0 {
			back = append(back, block.hw)
			readSlots = append(readSlots, stored.writtenSpreads)
			readBlocks = append(readBlocks, index)
		} else {
			back = append(back, stored.read...)
			readSlots = append(readSlots, stored.readSpreads...)
			for range stored.read {
				readBlocks = append(readBlocks, index)
			}
		}
	}
	return
}

func (l *Layout) storedSpreadIDs() map[string]bool {
	ids := make(map[string]bool)
	if l.storedAligned() {
		for _, stored := range l.recorded().stored {
			for _, id := range stored.spreads {
				ids[id] = true
			}
		}
		return ids
	}
	written, back, indexes, slots, readSlots, readBlocks := l.storedSequence()
	pairs, _ := fingerprintAlignment(written, back, true)
	for _, pair := range pairs {
		i, j := pair[0], pair[1]
		if written[i].hv == back[j].hv {
			continue
		}
		if indexes[i] == readBlocks[j] && l.recorded().blocks[indexes[i]].c == 1 {
			for _, record := range l.recorded().stored {
				if int(record.block) == indexes[i] {
					for _, id := range record.spreads {
						ids[id] = true
					}
					break
				}
			}
			continue
		}
		for index, slot := range slots[i] {
			if slot.value != readSlots[j][index].value {
				ids[slot.id] = true
			}
		}
	}
	return ids
}
