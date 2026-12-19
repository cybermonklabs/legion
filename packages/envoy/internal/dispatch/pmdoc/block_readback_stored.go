package pmdoc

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
		blockSpreadDifferences(block, nodes[0], func(node, _ *Node) {
			stored.spreads = append(stored.spreads, node.ID())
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

func (records *blockRecords) appendStored(index int, stored blockStored) {
	if !stored.nonEmpty() {
		return
	}
	stored.block = int32(index)
	records.stored = append(records.stored, stored)
}

// StoredVerdictFromBlocks accepts exactly the stale differences RefuseMisreadStored excuses,
// using the readings captured from each block's stored bytes at render time. It never parses,
// renders, logs or constructs a refusal. A nonempty cause asks the caller to run the unchanged
// whole judgment, with whole trees, for a refusal candidate or an existing whole-path guard.
// before and after need hold only the blocks an edit read; carried records prove unchanged
// stale spreads even when their nodes remain unfilled stand-ins.
func (l *Layout) StoredVerdictFromBlocks(from *Layout, before, after *Node) (StoredVerdict, string) {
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
