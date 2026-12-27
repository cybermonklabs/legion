package pmdoc

import (
	"slices"
	"unsafe"
)

// AddedBytesForTest is the block count of l and the bytes of each value it holds of its blocks
// beside the layout's block ends and flags, by part. "carry inputs" (the carry units, their
// nodes, variants, escapes and structural records) and "ask wording digests" (the wording records
// of the asks they hold) are each counted once: the census its render recorded, and the units
// MeasureBlocks measured beside it where it measured them. The other parts are the measured
// records (MeasureBlocks), the footnote labels and marked blocks the render recorded, the span
// charges, the transaction reader's refusals and the totals a splice keeps; each part is named
// even where it holds nothing. A nil layout holds none.
func (l *Layout) AddedBytesForTest() (int, map[string]int) {
	parts := map[string]int{}
	if l == nil {
		return 0, parts
	}
	parts["carry inputs"], parts["ask wording digests"] = 0, 0
	parts["stored task identities"] = l.StoredTaskIDs().AddedBytesForTest()
	parts["schema admission witness"] = 0
	parts["schema witness slot"] = 0
	if l.records != nil {
		parts["schema witness slot"] = int(unsafe.Sizeof(l.records.witness))
		if witness := l.records.witness.Load(); witness != nil {
			parts["schema admission witness"] = schemaWitnessBytesForTest(witness)
		}
	}
	var units []blockCarryUnit
	// The entries of the census and of the measured records are counted by length: their spare
	// capacity is how each was built (a render appends one unit at a time, a splice sizes it for
	// the old layout's units), so a splice and a render of one document hold the same entries and
	// the same units.
	if l.census != nil {
		units = append(units, *l.census...)
		parts["carry inputs"] += len(*l.census) * int(unsafe.Sizeof(blockCarryUnit{}))
	}
	if records := l.measuredRecords(); records != nil {
		units = append(units, records.carryUnits...)
		parts["carry inputs"] += len(records.carryUnits) * int(unsafe.Sizeof(blockCarryUnit{}))
	}
	counted := map[*carryUnit]bool{}
	for _, block := range units {
		unit := block.unit
		if counted[unit] {
			continue
		}
		counted[unit] = true
		parts["carry inputs"] += int(unsafe.Sizeof(*unit)) + sliceBytesForTest(unit.nodes) + sliceBytesForTest(unit.flip)
		if more := unit.more; more != nil {
			parts["carry inputs"] += int(unsafe.Sizeof(*more)) + stringSliceBytesForTest(more.defs) +
				stringSliceBytesForTest(more.refs) + carryEscapesBytesForTest(more.escapes) +
				carryRecordBytesForTest(more.record)
			if variant := more.leading; variant != nil {
				parts["carry inputs"] += int(unsafe.Sizeof(*variant)) + len(variant.text) +
					carryEscapesBytesForTest(variant.escapes)
			}
		}
		if vary := unit.vary; vary != nil {
			parts["carry inputs"] += int(unsafe.Sizeof(*vary))
			if whole := vary.whole; whole != nil {
				parts["carry inputs"] += int(unsafe.Sizeof(*whole)) + sliceBytesForTest(whole.readings)
				for _, variant := range whole.writings {
					parts["carry inputs"] += len(variant.text) + carryEscapesBytesForTest(variant.escapes)
				}
				for _, variant := range []*carryZero{whole.zero, whole.template} {
					if variant != nil {
						parts["carry inputs"] += int(unsafe.Sizeof(*variant)) + len(variant.writing.text) +
							carryEscapesBytesForTest(variant.writing.escapes)
					}
				}
			}
		}
		for _, node := range unit.nodes {
			parts["carry inputs"] += len(node.id) + len(node.typ)
			held := node.held
			if held == nil {
				continue
			}
			parts["carry inputs"] += int(unsafe.Sizeof(*held)) - int(unsafe.Sizeof(held.wording)) +
				sliceBytesForTest(held.block) + sliceBytesForTest(held.parts)
			for _, pair := range held.block {
				parts["carry inputs"] += len(pair.name) + blockValueBytesForTest(pair.value)
			}
			for _, part := range held.parts {
				parts["carry inputs"] += len(part.text) + sliceBytesForTest(part.options)
				for _, option := range part.options {
					parts["carry inputs"] += len(option.text)
				}
			}
			if ids := held.ids; ids != nil {
				parts["carry inputs"] += int(unsafe.Sizeof(*ids)) + stringSliceBytesForTest(ids.dropIDs) +
					stringSliceBytesForTest(ids.readingIDs) + stringSliceBytesForTest(ids.admittedReadings) +
					stringSliceBytesForTest(ids.defs)
			}
			if node.isAsk() {
				parts["ask wording digests"] += int(unsafe.Sizeof(held.wording))
				if wording := held.wording; wording != nil {
					parts["ask wording digests"] += int(unsafe.Sizeof(*wording)) +
						len(wording.Question) + len(wording.Urgency) + sliceBytesForTest(wording.Options)
					for _, option := range wording.Options {
						parts["ask wording digests"] += len(option.ID) + len(option.Label) + len(option.Description)
					}
				}
			} else {
				parts["carry inputs"] += int(unsafe.Sizeof(held.wording))
			}
		}
	}
	records := l.recorded()
	parts["block records"] += sliceBytesForTest(records.blocks) + sliceBytesForTest(records.since)
	parts["stored readings"] += sliceBytesForTest(records.stored)
	parts["uncreatable elements"] += sliceBytesForTest(records.uncreatable)
	for _, block := range records.uncreatable {
		parts["uncreatable elements"] += sliceBytesForTest(block.elements)
	}
	parts["carried state"] += sliceBytesForTest(records.carried)
	parts["declared question blocks"] += sliceBytesForTest(records.questions)
	for _, declared := range records.questions {
		parts["declared question blocks"] += len(declared.question.ID) + len(declared.question.CopiedFrom)
	}
	parts["stored ask attributes"] += sliceBytesForTest(records.askAttributes)
	parts["marked check"] += sliceBytesForTest(records.checkMarks)
	for _, block := range records.checkMarks {
		parts["marked check"] += stringSliceBytesForTest(block.ids)
	}
	parts["footnote labels"] += sliceBytesForTest(l.labels) + sliceBytesForTest(l.sources)
	for _, block := range slices.Concat(l.labels, l.sources) {
		parts["footnote labels"] += stringSliceBytesForTest(block.labels)
	}
	parts["marked blocks"] += sliceBytesForTest(l.marked)
	parts["span charges"] += sliceBytesForTest(l.charges)
	parts["transaction reader"] += sliceBytesForTest(l.readerRefused) + sliceBytesForTest(l.readerErrors)
	partial := 0
	if l.partial != nil {
		partial = int(unsafe.Sizeof(*l.partial)) + sliceBytesForTest(l.partial.totals.UncreatableElements) +
			len(l.partial.blocks)*int(unsafe.Sizeof(0)+unsafe.Sizeof(measuredBlock{})) + sliceBytesForTest(l.partial.rerendered)
	}
	parts["partial records"] = partial
	return len(l.ends), parts
}

// blockValueBytesForTest is the bytes a typed node's block value holds beside its interface word.
func blockValueBytesForTest(value any) int {
	switch value := value.(type) {
	case string:
		return len(value)
	case []string:
		return stringSliceBytesForTest(value)
	}
	return 0
}

func sliceBytesForTest[T any](values []T) int {
	var value T
	return cap(values) * int(unsafe.Sizeof(value))
}

func stringSliceBytesForTest(values []string) int {
	bytes := sliceBytesForTest(values)
	for _, value := range values {
		bytes += len(value)
	}
	return bytes
}

func carryEscapesBytesForTest(escapes []carryEscape) int {
	total := sliceBytesForTest(escapes)
	for _, escape := range escapes {
		total += len(escape.label)
	}
	return total
}

func carryRecordBytesForTest(r *carryRecord) int {
	if r == nil {
		return 0
	}
	total := int(unsafe.Sizeof(*r)) + len(r.typ) + len(r.checkbox) + len(r.definition) +
		sliceBytesForTest(r.children) + sliceBytesForTest(r.leaves)
	// A slot no case changes holds the opening as written, the string of slot 0, and an ask's
	// two attributes slots hold one string: each string is counted once.
	var attrsPtr [len(r.attrs)]*byte
	for slot, attrs := range r.attrs {
		ptr := unsafe.StringData(attrs)
		dup := false
		for _, seen := range attrsPtr[:slot] {
			if seen == ptr {
				dup = true
				break
			}
		}
		attrsPtr[slot] = ptr
		if !dup {
			total += len(attrs)
		}
	}
	if r.codeColons != nil {
		total += int(unsafe.Sizeof(*r.codeColons))
	}
	for _, leaf := range r.leaves {
		total += len(leaf.head.line) + len(leaf.head.footnote)
		var seenPtr [4]*byte
		seenCount := 0
		for _, lit := range leaf.writings {
			ptr := unsafe.StringData(lit.text)
			dup := false
			for i := range seenCount {
				if seenPtr[i] == ptr {
					dup = true
					break
				}
			}
			if !dup {
				seenPtr[seenCount] = ptr
				seenCount++
				total += len(lit.text) + carryEscapesBytesForTest(lit.escapes)
			}
		}
	}
	for _, child := range r.children {
		if child != &carryEmptyRecord {
			total += carryRecordBytesForTest(child)
		}
	}
	return total
}

func schemaWitnessBytesForTest(witness *layoutSchemaWitness) int {
	records := witness.records
	bytes := int(unsafe.Sizeof(*witness)) + int(unsafe.Sizeof(*records)) +
		int(unsafe.Sizeof(layoutRecords{})) +
		sliceBytesForTest(records.blocks) + sliceBytesForTest(records.since) +
		sliceBytesForTest(records.stored) + sliceBytesForTest(records.uncreatable) +
		sliceBytesForTest(records.askAttributes) + sliceBytesForTest(records.checkMarks)
	for _, block := range records.blocks {
		bytes += len(block.id) + len(block.typ)
	}
	for _, stored := range records.stored {
		bytes += sliceBytesForTest(stored.found) + stringSliceBytesForTest(stored.spreads) +
			sliceBytesForTest(stored.read) + sliceBytesForTest(stored.writtenSpreads) +
			sliceBytesForTest(stored.readSpreads)
		for _, spreads := range stored.readSpreads {
			bytes += sliceBytesForTest(spreads)
		}
		for _, found := range stored.found {
			bytes += len(found.id) + len(found.differs) + len(found.kind) + len(found.reason)
		}
		for _, spread := range stored.writtenSpreads {
			bytes += len(spread.id)
		}
		for _, spreads := range stored.readSpreads {
			for _, spread := range spreads {
				bytes += len(spread.id)
			}
		}
	}
	for _, elements := range records.uncreatable {
		bytes += sliceBytesForTest(elements.elements)
	}
	for _, marks := range records.checkMarks {
		bytes += stringSliceBytesForTest(marks.ids)
	}
	return bytes
}
