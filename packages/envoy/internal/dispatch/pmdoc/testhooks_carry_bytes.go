package pmdoc

import "unsafe"

// AddedBytesForTest is the block count of l and the bytes its carry units hold, under "carry
// inputs" (the carry units, their nodes, variants, escapes and structural records) and "ask
// wording digests" (the wording records of the asks they hold), each byte counted once: the
// census its render recorded, and the units MeasureBlocks measured beside it where it measured
// them. A nil layout holds none.
func (l *Layout) AddedBytesForTest() (int, map[string]int) {
	parts := map[string]int{}
	if l == nil {
		return 0, parts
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
	seen := map[*Node]bool{}
	counted := map[*carryUnit]bool{}
	for _, block := range units {
		unit := block.unit
		if counted[unit] {
			continue
		}
		counted[unit] = true
		parts["carry inputs"] += int(unsafe.Sizeof(*unit)) + sliceBytesForTest(unit.nodes) +
			stringSliceBytesForTest(unit.defs) + stringSliceBytesForTest(unit.refs) +
			sliceBytesForTest(unit.flip) + carryEscapesBytesForTest(unit.escapes) +
			carryRecordBytesForTest(unit.record)
		if variant := unit.leading; variant != nil {
			parts["carry inputs"] += int(unsafe.Sizeof(*variant)) + len(variant.text) +
				carryEscapesBytesForTest(variant.escapes)
		}
		for _, node := range unit.nodes {
			parts["carry inputs"] += len(node.id) + len(node.typ) +
				stringSliceBytesForTest(node.dropIDs) + stringSliceBytesForTest(node.readingIDs) +
				stringSliceBytesForTest(node.admittedReadings) + stringSliceBytesForTest(node.defs)
			if node.ask != nil {
				parts["ask wording digests"] += int(unsafe.Sizeof(node.wording))
				parts["carry inputs"] -= int(unsafe.Sizeof(node.wording))
				if wording := node.wording; wording != nil {
					parts["ask wording digests"] += int(unsafe.Sizeof(*wording)) +
						len(wording.Question) + len(wording.Urgency) + sliceBytesForTest(wording.Options)
					for _, option := range wording.Options {
						parts["ask wording digests"] += len(option.ID) + len(option.Label) + len(option.Description)
					}
				}
				// The ask's wording facts share the fact's cloned attributes (carryAskFacts).
				parts["carry inputs"] += nodeBytesForTest(node.ask, seen)
			} else {
				parts["carry inputs"] += blockValuesBytesForTest(node.attrs.Block)
			}
		}
		for _, variant := range unit.variants {
			parts["carry inputs"] += len(variant.text) + carryEscapesBytesForTest(variant.escapes)
		}
	}
	return len(l.ends), parts
}

func nodeBytesForTest(node *Node, seen map[*Node]bool) int {
	if node == nil || seen[node] {
		return 0
	}
	seen[node] = true
	bytes := int(unsafe.Sizeof(*node)) + len(node.Text) + sliceBytesForTest(node.Marks) +
		sliceBytesForTest(node.Children) + blockValuesBytesForTest(node.Attrs.Block)
	for _, child := range node.Children {
		bytes += nodeBytesForTest(child, seen)
	}
	return bytes
}

func blockValuesBytesForTest(values BlockValues) int {
	bytes := 0
	for name, value := range values {
		bytes += len(name) + int(unsafe.Sizeof(value))
		switch value := value.(type) {
		case string:
			bytes += len(value)
		case []string:
			bytes += stringSliceBytesForTest(value)
		}
	}
	return bytes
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
