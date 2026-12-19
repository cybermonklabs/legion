package pmdoc

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// carryPiece borrows a substring of the original rendering or of a recorded writing
// (carryWriting). Base ranges let neighbouring kept blocks coalesce, including their separators.
type carryPiece struct {
	text     string
	from, to int
	base     bool
	flips    []uint32
}

// CarryStream is a rendering as borrowed pieces. Its surviving typed ids are read only where a
// caller asks for them (TypedIDs), once its pieces compare equal: a comparison that tells two
// renderings apart builds no set of ids at all.
type CarryStream struct {
	pieces []carryPiece
	Took   bool
	// typed borrows the caller's ids (CarryOptions.Typed), and offsets the rendering's offsets,
	// which name them where the caller supplies none; removed is each id a case took out.
	typed   map[string]struct{}
	offsets []BlockOffset
	removed map[string]struct{}
}

// TypedIDs is the exact set of the stream's surviving typed ids: the caller's ids, or the
// typed blocks the offsets name, less each id a case took out. It answers the caller's own map
// where no case took an id out of it, which the caller must then not modify, and a set of its own
// otherwise.
func (s CarryStream) TypedIDs() map[string]struct{} {
	if s.typed != nil {
		if len(s.removed) == 0 {
			return s.typed
		}
		ids := maps.Clone(s.typed)
		for id := range s.removed {
			delete(ids, id)
		}
		return ids
	}
	ids := make(map[string]struct{})
	for _, offset := range s.offsets {
		if !IsTypedBlock(offset.Type) {
			continue
		}
		if _, gone := s.removed[offset.ID]; !gone {
			ids[offset.ID] = struct{}{}
		}
	}
	return ids
}

// Equal compares windows across both piece lists. It assumes nothing about block or piece
// boundaries, and uses no digest or document-sized temporary allocation.
func (s CarryStream) Equal(other CarryStream) bool {
	a, b := carryCursor{pieces: s.pieces}, carryCursor{pieces: other.pieces}
	for {
		x, y := a.window(), b.window()
		if len(x) == 0 || len(y) == 0 {
			return len(x) == len(y)
		}
		n := min(len(x), len(y))
		if x[:n] != y[:n] {
			return false
		}
		a.advance(n)
		b.advance(n)
	}
}

type carryCursor struct {
	pieces              []carryPiece
	index, offset, flip int
}

func (c *carryCursor) window() string {
	for c.index < len(c.pieces) && c.offset == len(c.pieces[c.index].text) {
		c.index++
		c.offset = 0
		c.flip = 0
	}
	if c.index == len(c.pieces) {
		return ""
	}
	p := c.pieces[c.index]
	end := len(p.text)
	if c.flip < len(p.flips) {
		at := int(p.flips[c.flip])
		if at == c.offset {
			return flippedCarryMarker(p.text[at])
		}
		end = at
	}
	return p.text[c.offset:end]
}

func (c *carryCursor) advance(n int) {
	c.offset += n
	if flips := c.pieces[c.index].flips; c.flip < len(flips) && int(flips[c.flip]) < c.offset {
		c.flip++
	}
}

func flippedCarryMarker(marker byte) string {
	switch marker {
	case '-':
		return "*"
	case '*':
		return "-"
	case '.':
		return ")"
	case ')':
		return "."
	}
	panic("a recorded carry marker is not a list marker")
}

// String materialises a stream for diagnostics and tests.
func (s CarryStream) String() string {
	var b strings.Builder
	cursor := carryCursor{pieces: s.pieces}
	for part := cursor.window(); len(part) > 0; part = cursor.window() {
		b.WriteString(part)
		cursor.advance(len(part))
	}
	return b.String()
}

// closesFrontmatter scans the borrowed pieces with parseFrontmatterBlock's exact line rule:
// a later line of three hyphens followed only by spaces or tabs closes the opener.
func (s CarryStream) closesFrontmatter() bool {
	first, valid, hyphens := true, true, 0
	cursor := carryCursor{pieces: s.pieces}
	for part := cursor.window(); len(part) > 0; part = cursor.window() {
		for index := range len(part) {
			value := part[index]
			if value == '\n' {
				if !first && valid && hyphens == 3 {
					return true
				}
				first, valid, hyphens = false, true, 0
			} else if valid && hyphens < 3 && value == '-' {
				hyphens++
			} else if hyphens != 3 || value != ' ' && value != '\t' {
				valid = false
			}
		}
		cursor.advance(len(part))
	}
	return !first && valid && hyphens == 3
}

func carryReferenceEscaped(labels footnoteLabelSet, label string) bool {
	return label != "" && len(label) <= 4*labels.longestRuneCount &&
		(!strings.Contains(label, "[") || labels.hasBracket) && labels.refersTo(label)
}

func (unit *carryUnit) labelDirty(before, after footnoteLabelSet) bool {
	for _, label := range unit.refs {
		if carryReferenceEscaped(before, label) != carryReferenceEscaped(after, label) {
			return true
		}
	}
	return false
}

func (s *CarryStream) base(text string, from, to int) {
	if len(s.pieces) > 0 {
		last := &s.pieces[len(s.pieces)-1]
		if last.base && last.to+2 == from {
			last.to = to
			last.text = text[last.from:to]
			return
		}
		s.pieces = append(s.pieces, carryPiece{text: "\n\n"})
	}
	s.pieces = append(s.pieces, carryPiece{text: text[from:to], from: from, to: to, base: true})
}

// variant appends a recorded writing of a block as it was recorded.
func (s *CarryStream) variant(text string) {
	if len(s.pieces) > 0 {
		s.pieces = append(s.pieces, carryPiece{text: "\n\n"})
	}
	s.pieces = append(s.pieces, carryPiece{text: text})
}

func (s *CarryStream) flipped(text string, from, to int, flips []uint32) {
	if len(s.pieces) > 0 {
		s.pieces = append(s.pieces, carryPiece{text: "\n\n"})
	}
	s.pieces = append(s.pieces, carryPiece{text: text[from:to], flips: flips})
}

// patched appends block, a block's writing, as the carry changes it (appendUnescaped).
func (s *CarryStream) patched(block string, flips []uint32, escapes []carryEscape, labels footnoteLabelSet) {
	if len(s.pieces) > 0 {
		s.pieces = append(s.pieces, carryPiece{text: "\n\n"})
	}
	s.appendUnescaped(block, flips, escapes, labels)
}

// appendUnescaped appends text, a writing whose escapes and top-level list markers were recorded
// with it, as the carry writes it: the marker at each of flips written with its kind's other
// character (flippedCarryMarker), and the backslash of each of escapes left out where labels, the
// carried document's footnote labels, no longer call for it (carryReferenceEscaped). Both lists
// are in text's order.
func (s *CarryStream) appendUnescaped(text string, flips []uint32, escapes []carryEscape, labels footnoteLabelSet) {
	cursor, fi, ei := 0, 0, 0
	for {
		for ei < len(escapes) && carryReferenceEscaped(labels, escapes[ei].label) {
			ei++
		}
		hasFlip, hasSkip := fi < len(flips), ei < len(escapes)
		if !hasFlip && !hasSkip {
			break
		}
		if hasFlip && (!hasSkip || int(flips[fi]) < escapes[ei].at) {
			at := int(flips[fi])
			if at > cursor {
				s.pieces = append(s.pieces, carryPiece{text: text[cursor:at]})
			}
			s.pieces = append(s.pieces, carryPiece{text: flippedCarryMarker(text[at])})
			cursor = at + 1
			fi++
		} else {
			at := escapes[ei].at
			if at > cursor {
				s.pieces = append(s.pieces, carryPiece{text: text[cursor:at]})
			}
			cursor = at + 1
			ei++
		}
	}
	if cursor < len(text) {
		s.pieces = append(s.pieces, carryPiece{text: text[cursor:]})
	}
}

// The actions carryActions takes on one recorded typed node, a bit each: its trailing readings
// go, its server-owned ask attributes go, the check marks it gained go (actionMarkShift places
// CheckMarks there), or the whole node goes.
const (
	actionReadings   uint8 = 1
	actionAttributes uint8 = 2
	actionMarkShift        = 2
	actionDrop       uint8 = 16
)

// carrySlot is which of the four variants of a typed node an action selects, for a simple unit's
// static variants (carryUnit.variants) and a record's attributes (carryRecord.attrs): an ask's
// readings and attributes bits, a decision's readings bit, or a check's gained marks. No node
// takes a mark bit beside one of the other two, so the two never share a slot.
func carrySlot(action uint8) int {
	return int(action&(actionReadings|actionAttributes) | action>>actionMarkShift&uint8(CheckSubjectMark|CheckProgramMark))
}

func carryActions(node carryNode, opts CarryOptions) uint8 {
	if node.ask != nil && opts.Mask&CarryAnswer != 0 && opts.ApproverAnswered[node.id] {
		return actionDrop
	}
	var action uint8
	if opts.Mask&CarryReading != 0 && node.closesWithReadings && (node.typ == "decision" || opts.Answered[node.id]) {
		action |= actionReadings
	}
	if opts.Mask&CarryAttributes != 0 && node.serverAttrs {
		action |= actionAttributes
	}
	if opts.Mask&CarryCheckMarks != 0 && opts.Version && node.marks != 0 {
		// An id the map does not hold gained nothing: its approved check held both marks, or
		// no approved check holds the id, which is not one that held no mark.
		if approved, held := opts.ApprovedMarks[node.id]; held {
			action |= uint8(node.marks&^approved) << actionMarkShift
		}
	}
	return action
}

func (unit *carryUnit) vector(opts CarryOptions, removed map[string]struct{}) (string, bool, bool) {
	vector := make([]byte, len(unit.nodes))
	took, drop := false, false
	for index, node := range unit.nodes {
		if node.parent >= 0 && vector[node.parent]&actionDrop != 0 {
			vector[index] = actionDrop
			continue
		}
		action := carryActions(node, opts)
		vector[index] = action
		took = took || action != 0
		if action&actionDrop != 0 {
			for _, id := range node.dropIDs {
				removed[id] = struct{}{}
			}
			if index == 0 && unit.root {
				drop = true
			}
		} else if action&actionReadings != 0 {
			for _, id := range node.readingIDs {
				removed[id] = struct{}{}
			}
		}
	}
	return string(vector), took, drop
}

// CarryStream selects static variants and composes recorded structures from the records
// MeasureBlocks measured, with no lazy render. It never reads a Yjs block, walks no ProseMirror
// node, calls no renderer or parser, and grows no cache across answer keys. The only
// document-wide work is scanning records and comparing the output bytes. The offsets supply
// typed ids even when the live tree is sparse. A layout whose records are not measured, or
// whose render or one of whose blocks the carry cannot compose from, answers a CarryWholeError.
// A panic in the composer answers ErrPanic (recoverPanic).
func (l *Layout) CarryStream(text string, offsets []BlockOffset, opts CarryOptions) (answer CarryStream, err error) {
	defer recoverPanic(&answer, &err, "composing an approval carry")
	stream := CarryStream{typed: opts.Typed, offsets: offsets}
	if l == nil || len(l.ends) == 0 {
		return stream, fmt.Errorf("carry has no layout")
	}
	// Only the layout of a document holding one empty paragraph describes an empty rendering.
	if want := int(l.ends[len(l.ends)-1]) + 1; len(text) != want && (text != "" || len(l.ends) != 1 || l.flags[0]&blockEmptyParagraph == 0) {
		return stream, fmt.Errorf("carry layout does not describe its rendering")
	}
	if l.carryWholeCause != "" {
		return stream, &CarryWholeError{Cause: l.carryWholeCause}
	}
	units, held := l.carryUnits()
	if !held {
		return stream, &CarryWholeError{Cause: causeBlocksNotMeasured}
	}
	// A carry census holds the units of the typed blocks alone (WithCarryCensus): a plain block it
	// holds none of is written from its own bytes, and where the carry's drops would write one
	// otherwise the carry is answered whole (censusPlainChange).
	census := l.measuredRecords() == nil
	removed := make(map[string]struct{})
	var labels []string
	labelsChanged := false
	if opts.Mask&CarryAnswer != 0 {
		var drops []string
		for _, held := range units {
			for _, node := range held.unit.nodes {
				if node.ask == nil || !opts.ApproverAnswered[node.id] {
					continue
				}
				ancestorDropped := false
				for parent := node.parent; parent >= 0; parent = held.unit.nodes[parent].parent {
					if held.unit.nodes[parent].ask != nil && opts.ApproverAnswered[held.unit.nodes[parent].id] {
						ancestorDropped = true
						break
					}
				}
				if !ancestorDropped {
					drops = append(drops, node.defs...)
				}
			}
		}
		if len(drops) > 0 {
			for _, held := range units {
				labels = append(labels, held.unit.defs...)
			}
			for _, drop := range drops {
				if at := slices.Index(labels, drop); at >= 0 {
					labels = slices.Delete(labels, at, at+1)
				}
			}
			labelsChanged = true
		}
	}
	escaped := l.footnotes.set
	if labelsChanged {
		escaped = footnoteLabelsOf(labels)
	}
	var markers listMarkers
	at, survivors, firstIndex := 0, 0, -1
	browserDrops := false
	for index, flags := range l.flags {
		var unit *carryUnit
		if at < len(units) && int(units[at].block) == index {
			unit = units[at].unit
			at++
		}
		key, took, drop := "", false, false
		if unit != nil {
			key, took, drop = unit.vector(opts, removed)
		}
		stream.Took = stream.Took || took
		if drop {
			continue
		}
		if firstIndex < 0 {
			firstIndex = index
		}
		survivors++
		browserDrops = browserDrops || flags&blockBrowserDrops != 0
		other := markers.next(flags & blockMarkerClass)
		flip := other != (flags&blockOtherListMarker != 0)
		dirty := unit != nil && labelsChanged && unit.labelDirty(l.footnotes.set, escaped)
		if census && unit == nil && l.censusPlainChange(flip, labelsChanged, (index == 0) != (survivors == 1), text[l.start(index):l.ends[index]]) {
			return CarryStream{}, &CarryWholeError{Cause: causeCensusPlainBlock}
		}
		if unit != nil && unit.leading != nil && (index == 0) != (survivors == 1) {
			variant := unit.leading
			if variant.err != nil {
				return CarryStream{}, variant.err
			}
			if !dirty {
				stream.variant(variant.text)
			} else {
				stream.patched(variant.text, nil, variant.escapes, escaped)
			}
			continue
		}
		if !took && !flip && !dirty {
			stream.base(text, l.start(index), int(l.ends[index]))
			continue
		}
		if unit == nil {
			return CarryStream{}, fmt.Errorf("carry lacks a changed block's record")
		}
		switch {
		case unit.record != nil:
			selected := selectCarryRecord(unit.record, key)
			if len(stream.pieces) > 0 {
				stream.pieces = append(stream.pieces, carryPiece{text: "\n\n"})
			}
			composer := carryComposer{
				context: renderer{bareEmptyCode: l.bareEmptyCode},
				stream:  &stream,
				labels:  escaped,
			}
			composer.compose(selected, "", other, false)
			if composer.err != nil {
				return CarryStream{}, composer.err
			}
		case unit.simple && !flip:
			slot := 0
			if len(key) > 0 {
				slot = carrySlot(key[0])
			}
			variant := unit.variants[slot]
			if variant.err != nil {
				return CarryStream{}, variant.err
			}
			if variant.blank {
				return CarryStream{}, &CarryWholeError{Cause: causeBlankEmptyCode}
			}
			if variant.text == "" {
				if !dirty {
					stream.base(text, l.start(index), int(l.ends[index]))
				} else {
					stream.patched(text[l.start(index):l.ends[index]], nil, unit.escapes, escaped)
				}
				continue
			}
			if !dirty {
				stream.variant(variant.text)
			} else {
				stream.patched(variant.text, nil, variant.escapes, escaped)
			}
		case !took && !unit.flipOpaque:
			if flip && !dirty {
				stream.flipped(text, l.start(index), int(l.ends[index]), unit.flip)
			} else {
				var flips []uint32
				if flip {
					flips = unit.flip
				}
				stream.patched(text[l.start(index):l.ends[index]], flips, unit.escapes, escaped)
			}
		default:
			return CarryStream{}, fmt.Errorf("carry lacks a changed block's record")
		}
	}
	stream.removed = removed
	if survivors == 0 || survivors == 1 && l.flags[firstIndex]&blockEmptyParagraph != 0 {
		stream.pieces = nil
		return stream, nil
	}
	stream.pieces = append(stream.pieces, carryPiece{text: "\n"})
	if census && firstIndex >= 0 && censusUnit(units, firstIndex) == nil {
		// A rule first takes its spelling from what follows it (the first-rule rewrite below),
		// which the census holds no unit to say: a plain rule the drops left first is answered
		// whole.
		if own := text[l.start(firstIndex):l.ends[firstIndex]]; own == "---" || own == "***" || own == "___" {
			return CarryStream{}, &CarryWholeError{Cause: causeCensusPlainBlock}
		}
	}
	if firstIndex >= 0 {
		for _, held := range units {
			if int(held.block) != firstIndex {
				continue
			}
			if held.unit.rule {
				// The first-rule rewrite is three bytes; its front-matter test scans the
				// borrowed pieces without assembling another document string.
				first := stream.pieces[0]
				stream.pieces[0] = carryPiece{text: "---"}
				if len(first.text) > 3 {
					first.text = first.text[3:]
					first.base = false
					stream.pieces = slices.Insert(stream.pieces, 1, first)
				}
				if browserDrops {
					stream.pieces[0].text = "***"
				} else if stream.closesFrontmatter() {
					stream.pieces[0].text = "***"
				}
			}
			break
		}
	}
	return stream, nil
}
