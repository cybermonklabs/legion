package pmdoc

import (
	"fmt"
	"slices"
	"strings"
)

func (m *compiledManifest) carryFact(typ string) bool {
	_, typed := m.typedBlock(typ)
	return typed && typ != readingType
}

func (m *compiledManifest) compactCarryShape(root *Node) bool {
	if opensWithUnwrittenParagraph(root) {
		return false
	}
	from := compactReadings(root)
	for index, child := range root.Children {
		if index >= from && opensWithUnwrittenParagraph(child) {
			return false
		}
		plain := true
		Walk(child, func(node *Node) bool {
			_, typed := m.typedBlock(node.Type)
			plain = (!typed || node == child && index >= from) && (node.Type != "code_block" || !emptyCode(node))
			return plain
		})
		if !plain {
			return false
		}
	}
	return true
}

func compactReadings(root *Node) int {
	at := len(root.Children)
	for at > 0 && root.Children[at-1].Type == readingType {
		at--
	}
	return at
}

func (unit *carryUnit) recordCompactCarry(root *Node, r *renderer, own string, escapes []carryEscape, refs *[]string) bool {
	from := compactReadings(root)
	var readings []uint32
	if from < len(root.Children) {
		readings = make([]uint32, len(root.Children)-from)
	}
	left := len(readings)
	for index := len(r.blockOffsets) - 1; left > 0 && index >= 0 && r.blockOffsets[index].From >= r.carryStart; index-- {
		offset := r.blockOffsets[index]
		if offset.Type != readingType {
			continue
		}
		left--
		at := offset.From - r.carryStart
		if _, _, ok := compactHeaderRange(own, at, readingType); !ok || offset.ID != root.Children[from+left].ID() {
			return false
		}
		readings[left] = uint32(at)
	}
	if _, _, ok := compactHeaderRange(own, 0, root.Type); !ok || left > 0 {
		return false
	}
	var withoutReadings carryWriting
	if len(readings) > 0 {
		reduced := *root
		reduced.Children = slices.Clip(root.Children[:from])
		withoutReadings = r.manifest.renderCarryVariant(&reduced, r.footnoteLabels, r.breakLineHTML, r.otherListMarker, r.bareEmptyCode, false)
		for _, escape := range withoutReadings.escapes {
			*refs = appendUniqueRef(*refs, escape.label)
		}
	}
	unit.vary = r.manifest.compactVariants(root, carryWriting{text: own, escapes: escapes}, withoutReadings, readings)
	return true
}

func (m *compiledManifest) compactVariants(root *Node, own, withoutReadings carryWriting, readings []uint32) *carryVariants {
	from := len(root.Children) - len(readings)
	headers := make([]compactCarryHeader, 1+len(readings))
	headers[0] = m.compactHeader(0, root, false, 0)
	for index, at := range readings {
		headers[1+index] = m.compactHeader(int(at), root.Children[from+index], false, 0)
	}
	plain, waiting := headers[0], m.waitingTypes[root.Type]
	var neutral compactCarryHeader
	if waiting {
		neutral = m.compactHeader(0, root, true, 0)
	}
	var variants *carryVariants
	for slot := 1; slot <= len(carryVariants{}.cuts); slot++ {
		dropReadings, header := slot&1 != 0 && len(readings) > 0, plain
		switch {
		case waiting:
			if slot&1 != 0 && len(readings) == 0 {
				continue
			}
			if slot&2 != 0 {
				header = neutral
			}
		case root.Type == "check":
			if CheckMarks(slot)&^CheckMarksOf(root) != 0 {
				continue
			}
			dropReadings, header = false, m.compactHeader(0, root, true, CheckMarks(slot))
		case slot != 1 || len(readings) == 0:
			continue
		}
		var variant carryWriting
		if dropReadings {
			variant = replaceCompactHeaders(withoutReadings, []compactCarryHeader{header})
		} else {
			headers[0] = header
			variant = replaceCompactHeaders(own, headers)
		}
		variants = variants.with(slot, variant, own.text)
	}
	headers[0] = plain
	variants = variants.with(0, replaceCompactHeaders(own, headers), own.text)
	if len(readings) > 0 {
		if variants == nil {
			variants = &carryVariants{}
		}
		whole := variants.wholes()
		whole.readings = readings
		if root.Type == "check" && !waiting || whole.writings[0].err != nil && withoutReadings.err == nil {
			cut, writing := compactCarryWriting(withoutReadings, own.text)
			whole.template = &carryZero{cut: cut, writing: writing}
		}
	}
	return variants
}

type compactCarryHeader struct {
	at, start, end int
	typ, attrs     string
	err            error
}

func (m *compiledManifest) compactHeader(at int, node *Node, neutral bool, marks CheckMarks) compactCarryHeader {
	header := compactCarryHeader{at: at, typ: node.Type}
	typ, typed := m.typedBlock(node.Type)
	switch {
	case !typed:
		header.err = fmt.Errorf("%w: cannot render block %q", ErrSchema, node.Type)
	case neutral:
		header.attrs, header.err = m.neutralTypedAttrs(node, typ, marks)
	default:
		header.attrs, _, header.err = m.renderTypedAttributes(node, typ)
	}
	return header
}

func replaceCompactHeaders(writing carryWriting, headers []compactCarryHeader) carryWriting {
	if writing.err != nil {
		return writing
	}
	changed, size := false, len(writing.text)
	for index := range headers {
		header := &headers[index]
		if header.err != nil {
			return carryWriting{err: header.err}
		}
		var ok bool
		if header.start, header.end, ok = compactHeaderRange(writing.text, header.at, header.typ); !ok {
			return carryWriting{err: fmt.Errorf("%w: a compact carry writing holds no %q opening at byte %d", ErrSchema, header.typ, header.at)}
		}
		changed = changed || writing.text[header.start:header.end] != header.attrs
		size += len(header.attrs) - (header.end - header.start)
	}
	if !changed {
		return writing
	}
	var text strings.Builder
	text.Grow(size)
	cursor := 0
	for _, header := range headers {
		text.WriteString(writing.text[cursor:header.start])
		text.WriteString(header.attrs)
		cursor = header.end
	}
	text.WriteString(writing.text[cursor:])
	respelled := carryWriting{text: text.String(), blank: writing.blank}
	if len(writing.escapes) > 0 {
		respelled.escapes = make([]carryEscape, len(writing.escapes))
		at, delta := 0, 0
		for index, escape := range writing.escapes {
			for ; at < len(headers) && headers[at].end <= escape.at; at++ {
				delta += len(headers[at].attrs) - (headers[at].end - headers[at].start)
			}
			escape.at += delta
			respelled.escapes[index] = escape
		}
	}
	return respelled
}

func compactHeaderRange(text string, at int, typ string) (int, int, bool) {
	if at < 0 || at > len(text) {
		return 0, 0, false
	}
	start := at
	for start < len(text) && text[start] == ':' {
		start++
	}
	if start-at < 3 || !strings.HasPrefix(text[start:], typ) || !strings.HasPrefix(text[start+len(typ):], "{") {
		return 0, 0, false
	}
	start += len(typ) + 1
	end := strings.IndexByte(text[start:], '\n')
	if end < 1 || text[start+end-1] != '}' {
		return 0, 0, false
	}
	return start, start + end - 1, true
}

func (c SchemaContext) refreshCompactCarry(unit *carryUnit, written, original *Node, own string) *carryUnit {
	next := *unit
	next.nodes = c.manifest.carryNodes(written, original, -1, nil)
	if len(next.nodes) == 0 {
		return &next
	}
	var readings []uint32
	var withoutReadings carryWriting
	if unit.vary != nil && unit.vary.whole != nil && len(unit.vary.whole.readings) > 0 {
		readings = unit.vary.whole.readings
		cut, writing := unit.variant(1)
		if template := unit.vary.whole.template; template != nil {
			cut, writing = template.cut, template.writing
		}
		if cut.how == carryKept {
			writing.text = own[:cut.prefix] + writing.text + own[len(own)-int(cut.suffix):]
		}
		withoutReadings = writing
	}
	next.vary = c.manifest.compactVariants(written, carryWriting{text: own, escapes: unit.extra().escapes}, withoutReadings, readings)
	return &next
}
