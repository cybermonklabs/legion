package pmdoc

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// CarryMask selects the four document-independent approval carry cases, in their order.
type CarryMask uint8

const (
	CarryAnswer CarryMask = 1 << iota
	CarryReading
	CarryAttributes
	CarryCheckMarks
)

// CarryOptions holds the facts of a carry that the rendered document does not hold. Version
// tells the new version, whose gained check marks a carry takes off, from the approved one.
type CarryOptions struct {
	Mask                       CarryMask
	ApproverAnswered, Answered map[string]bool
	// ApprovedMarks is the marks each check block of the approved version held, by id, for the
	// blocks that lack one (docs' approvedCheckMarks). A check of the new version takes off only
	// marks its approved block lacked, and none where no approved check holds its id.
	ApprovedMarks map[string]CheckMarks
	// Typed may supply the approved version's typed ids. The stream only borrows this map.
	Typed   map[string]struct{}
	Version bool
}

// carryNode is what a carry reads of one typed node that a unit holds: its identity, its parent
// among the unit's nodes, the facts its cases read, and, for a decision, an ask or a node that
// closes with readings, the rest of what it holds (carryHeld).
type carryNode struct {
	id, typ                         string
	parent                          int32
	marks                           CheckMarks
	closesWithReadings, serverAttrs bool
	ask                             bool
	held                            *carryHeld
}

// carryHeld is what a decision's or an ask's node holds beside a check's: its attributes, its
// block values as name-ordered pairs, an ask's agreement facts (parts), and the ids a carry
// removes with the node (ids), nil where it removes the node's own id alone.
type carryHeld struct {
	attrs Attrs
	block []carryAttr
	parts []carryAskPart
	ids   *carryIDs
}

type carryAttr struct {
	name  string
	value any
}

// carryIDs is the ids a carry removes with a typed node beside its own: every typed id an ask
// holds, itself included, nil where that is its own id alone (dropIDs); the typed ids under the
// readings it closes with (readingIDs); those readings' own ids (admittedReadings); and the
// footnote labels an ask defines (defs).
type carryIDs struct {
	dropIDs, readingIDs, admittedReadings, defs []string
}

var noCarryIDs carryIDs

// carryAskPart is one content child of an ask as its agreement facts hold it: its type, a
// paragraph's text and a bullet list's items.
type carryAskPart struct {
	typ, text string
	options   []carryAskOption
}

// carryAskOption is one item of an ask's bullet list: its type and its first child's text, where
// it holds a child.
type carryAskOption struct {
	typ, text string
	held      bool
}

// carryWriting is one writing of a block, or of a record's leaf: its bytes, the offsets of the
// escapes it wrote against the document's footnote labels, the error the renderer answered, and
// whether it wrote a blank empty code block, which a carry answers with the whole rendering.
type carryWriting struct {
	text    string
	escapes []carryEscape
	err     error
	blank   bool
}

// carryUnit is what a carry reads of one top-level block: its typed nodes, the offsets of the
// list markers a flip changes, and the writings or structural record a carry composes from.
type carryUnit struct {
	nodes                          []carryNode
	flip                           []uint32
	more                           *carryUnitMore
	vary                           *carryVariants
	simple, root, flipOpaque, rule bool
	browserDrops                  bool
}

// carryUnitMore is what few units hold: the footnote labels the block defines (defs) and refers
// to (refs), the escapes its own writing wrote against them, its structural record, and leading,
// the writing of the block where a content U+FEFF moves to or from the document's first byte.
type carryUnitMore struct {
	defs, refs []string
	escapes    []carryEscape
	record     *carryRecord
	leading    *carryWriting
}

var noCarryMore carryUnitMore

func (u *carryUnit) extra() *carryUnitMore {
	if u.more == nil {
		return &noCarryMore
	}
	return u.more
}

type carryVariants struct {
	cuts  [3]carryCut
	whole *carryWholes
}

type carryWholes struct {
	writings [3]carryWriting
	readings []uint32
	zero     *carryZero
	template *carryZero
}

type carryZero struct {
	cut     carryCut
	writing carryWriting
}

type carryCut struct {
	prefix, suffix uint32
	how            uint8
}

const (
	carryOwn uint8 = iota
	carryKept
	carryWhole
)

type blockCarryUnit struct {
	block int32
	unit  *carryUnit
}

// CarryWholeError asks for the whole-tree carry, for the cause it names. A caller must not
// answer it from a sparse tree.
type CarryWholeError struct{ Cause string }

func (e *CarryWholeError) Error() string { return "carry needs the whole rendering: " + e.Cause }

// causeNoCarryCensus is the cause where a layout records no carry census (Layout.carryUnits).
const causeNoCarryCensus = "the layout records no carry census"

func carryTypedIDs(node *Node) []string {
	var ids []string
	Walk(node, func(n *Node) bool {
		if IsTypedBlock(n.Type) {
			ids = append(ids, n.ID())
		}
		return true
	})
	return ids
}

func carryFact(typ string) bool {
	return IsTypedBlock(typ) && typ != readingType
}

func (r *renderer) beginCarryBlock() {
	r.carryStart = r.b.Len()
	r.carryFlips = nil
	r.carryOpaque = false
	r.carryRecording = true
	r.carryBlockEscapes = r.carryBlockEscapes[:0]
	if r.footnoteLabels.longestRuneCount > 0 {
		r.carryEscapes = &r.carryBlockEscapes
	} else {
		r.carryEscapes = nil
	}
}

func carryAskFacts(node *Node) *Node {
	_, readings := splitAdmitted(node.Type, node.Children)
	return askFactsTree(node.Type, node.Attrs, carryAskParts(node), len(readings) > 0)
}

func carryAskParts(node *Node) []carryAskPart {
	content, _ := splitAdmitted(node.Type, node.Children)
	if len(content) == 0 {
		return nil
	}
	parts := make([]carryAskPart, len(content))
	for index, child := range content {
		part := &parts[index]
		part.typ = child.Type
		switch child.Type {
		case "paragraph":
			part.text = TextContent(child)
		case "bullet_list":
			if len(child.Children) > 0 {
				part.options = make([]carryAskOption, len(child.Children))
			}
			for at, item := range child.Children {
				option := &part.options[at]
				option.typ = item.Type
				if len(item.Children) > 0 {
					option.text, option.held = TextContent(item.Children[0]), true
				}
			}
		}
	}
	return parts
}

// askFactsTree is the agreement facts of an ask: its type, attributes and content parts, closing
// with a reading where readings says so, as nodes made for the caller. It is read for agreement
// and never rendered.
func askFactsTree(typ string, attrs Attrs, parts []carryAskPart, readings bool) *Node {
	fact := &Node{Type: typ, Attrs: attrs}
	fact.Children = askFactParts(parts)
	if readings {
		fact.Children = append(fact.Children, &Node{Type: readingType, Children: []*Node{{Type: "paragraph"}}})
	}
	return fact
}

func askFactParts(parts []carryAskPart) []*Node {
	var nodes []*Node
	for _, held := range parts {
		part := &Node{Type: held.typ}
		switch held.typ {
		case "paragraph":
			part.Children = []*Node{{Type: "text", Text: held.text}}
		case "bullet_list":
			for _, item := range held.options {
				option := &Node{Type: item.typ}
				if item.held {
					option.Children = []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: item.text}}}}
				}
				part.Children = append(part.Children, option)
			}
		}
		nodes = append(nodes, part)
	}
	return nodes
}

func carryNodes(node *Node, parent int, into []carryNode) []carryNode {
	if carryFact(node.Type) {
		_, readings := splitAdmitted(node.Type, node.Children)
		waiting := TypeWaitsOnPerson(node.Type)
		fact := carryNode{id: node.ID(), typ: node.Type, parent: int32(parent), closesWithReadings: len(readings) > 0, ask: waiting}
		if node.Type == "check" {
			fact.marks = CheckMarksOf(node)
		}
		var ids carryIDs
		for _, reading := range readings {
			ids.readingIDs = append(ids.readingIDs, carryTypedIDs(reading)...)
			if reading.Type == readingType {
				ids.admittedReadings = append(ids.admittedReadings, reading.ID())
			}
		}
		if waiting || node.Type == "decision" || ids.readingIDs != nil || ids.admittedReadings != nil {
			held := &carryHeld{attrs: node.Attrs, block: carryAttrsOf(node.Attrs.Block)}
			held.attrs.Block = nil
			if waiting {
				held.parts = carryAskParts(node)
				if drops := carryTypedIDs(node); len(drops) != 1 || drops[0] != fact.id {
					ids.dropIDs = drops
				}
				ids.defs = carryDefinitions(node)
				fact.serverAttrs = holdsServerAttributes(node)
			}
			if ids.dropIDs != nil || ids.readingIDs != nil || ids.admittedReadings != nil || ids.defs != nil {
				held.ids = &ids
			}
			fact.held = held
		}
		parent = len(into)
		into = append(into, fact)
	}
	if isTextblock(node.Type) || node.Type == "frontmatter" {
		return into
	}
	for _, child := range node.Children {
		into = carryNodes(child, parent, into)
	}
	return into
}

func carryAttrsOf(values BlockValues) []carryAttr {
	if values == nil {
		return nil
	}
	pairs := make([]carryAttr, 0, len(values))
	for name, value := range values {
		pairs = append(pairs, carryAttr{name: name, value: value})
	}
	slices.SortFunc(pairs, func(a, b carryAttr) int { return strings.Compare(a.name, b.name) })
	return pairs
}

func (n *carryNode) isAsk() bool {
	return n.ask
}

func (n *carryNode) removes() *carryIDs {
	if n.held == nil || n.held.ids == nil {
		return &noCarryIDs
	}
	return n.held.ids
}

// dropIDs visits every typed id the carry removes with n where it drops n, n's own included.
func (n *carryNode) dropIDs(visit func(id string)) {
	if ids := n.removes().dropIDs; ids != nil {
		for _, id := range ids {
			visit(id)
		}
		return
	}
	visit(n.id)
}

func (n *carryNode) attributes() Attrs {
	attrs := n.held.attrs
	if n.held.block != nil {
		attrs.Block = make(BlockValues, len(n.held.block))
		for _, pair := range n.held.block {
			attrs.Block[pair.name] = pair.value
		}
	}
	return attrs
}

func (n *carryNode) askFacts() *Node {
	return askFactsTree(n.typ, n.attributes(), n.held.parts, n.closesWithReadings)
}

// carryUnits is the carry unit of each top-level block a carry reads something of, in document
// order, from the census the render or splice that made l recorded; false where l holds none.
func (l *Layout) carryUnits() ([]blockCarryUnit, bool) {
	if l == nil || l.census == nil {
		return nil, false
	}
	return *l.census, true
}

func carryDefinitions(node *Node) []string {
	if isTextblock(node.Type) {
		return nil
	}
	var labels []string
	Walk(node, func(n *Node) bool {
		if n.Type == "footnote_definition" {
			if label, held := attrsOf[FootnoteAttrs](n.Attrs.Core).Label.Get(); held {
				labels = append(labels, label)
			}
		}
		return true
	})
	return labels
}

// carryUnitOf is the carry unit of top-level block index, block being the block as written,
// read off r, a renderer that has just written it with its carry recording on (beginCarryBlock),
// own being the bytes that writing wrote for the block: nil for a block a carry reads nothing
// of.
func carryUnitOf(index int, block *Node, r *renderer, own string) *carryUnit {
	defer func() {
		r.carryEscapes = nil
		r.carryRecording = false
	}()
	if r.err != nil {
		return nil
	}
	nodes, defs := carryNodes(block, -1, nil), carryDefinitions(block)
	var ownEscapes []carryEscape
	var refs []string
	if len(r.carryBlockEscapes) > 0 {
		mine := 0
		for _, escape := range r.carryBlockEscapes {
			if escape.at >= r.carryStart {
				mine++
			}
		}
		if mine > 0 {
			ownEscapes = make([]carryEscape, 0, mine)
		}
		for _, escape := range r.carryBlockEscapes {
			if escape.at >= r.carryStart {
				ownEscapes = append(ownEscapes, carryEscape{at: escape.at - r.carryStart, label: escape.label})
				refs = appendUniqueRef(refs, escape.label)
			}
		}
	}
	// Empty inline nodes can come before the first written text, and flanking can spell a
	// leading content mark as a reference, so the written prefix alone does not show one.
	leading := block.Type == "paragraph" && (strings.HasPrefix(own, text.ByteOrderMark) ||
		index == 0 && strings.HasPrefix(own, leadingMarkReference))
	if !leading && block.Type == "paragraph" && len(block.Children) > 0 {
		first := block.Children[0]
		leading = first.Type == "text" && len(first.Marks) == 0 && strings.HasPrefix(first.Text, text.ByteOrderMark)
	}
	browserDrops := IsTypedBlock(block.Type) || isList(block) || block.Type == "blockquote" || block.Type == "footnote_definition"
	if len(nodes) == 0 && len(defs) == 0 && len(ownEscapes) == 0 && len(r.carryFlips) == 0 && block.Type != "hr" && !leading && !browserDrops {
		return nil
	}
	root := len(nodes) > 0 && nodes[0].id == block.ID() && nodes[0].typ == block.Type
	unit := &carryUnit{
		nodes:      nodes,
		rule:       block.Type == "hr",
		browserDrops: browserDrops,
		root:       root,
		simple:     root && len(nodes) == 1 && compactCarryShape(block),
		flip:       slices.Clone(r.carryFlips),
		flipOpaque: r.carryOpaque,
	}
	var leadingWriting *carryWriting
	if leading {
		variant := renderCarryVariant(block, r.footnoteLabels, r.breakLineHTML, r.otherListMarker, r.bareEmptyCode, index != 0)
		leadingWriting = &variant
		for _, escape := range variant.escapes {
			refs = appendUniqueRef(refs, escape.label)
		}
	}
	var record *carryRecord
	if unit.simple {
		unit.simple = unit.recordCompactCarry(block, r, own, ownEscapes, &refs)
	}
	if !unit.simple && (len(unit.nodes) > 0 || unit.flipOpaque) {
		context := &renderer{
			footnoteLabels: r.footnoteLabels,
			breakLineHTML:  r.breakLineHTML,
			bareEmptyCode:  r.bareEmptyCode,
			spanBudget:     maxSpanCells,
		}
		fact := 0
		record = buildCarryRecord(block, context, "", []carryHead{{line: ""}}, isList(block), r.otherListMarker, &fact, &refs)
	}
	if defs != nil || refs != nil || ownEscapes != nil || record != nil || leadingWriting != nil {
		unit.more = &carryUnitMore{defs: defs, refs: refs, escapes: ownEscapes, record: record, leading: leadingWriting}
	}
	return unit
}

func (v *carryVariants) with(slot int, variant carryWriting, own string) *carryVariants {
	cut, writing := compactCarryWriting(variant, own)
	if cut.how == carryOwn {
		return v
	}
	if v == nil {
		v = &carryVariants{}
	}
	if slot == 0 {
		v.wholes().zero = &carryZero{cut: cut, writing: writing}
		return v
	}
	v.cuts[slot-1] = cut
	if cut.how == carryWhole || writing.text != "" {
		v.wholes().writings[slot-1] = writing
	}
	return v
}

func compactCarryWriting(variant carryWriting, own string) (carryCut, carryWriting) {
	switch {
	case variant.err != nil || variant.blank:
		variant.text, variant.escapes = "", nil
		return carryCut{how: carryWhole}, variant
	case variant.text == own:
		return carryCut{}, carryWriting{}
	case len(variant.escapes) > 0:
		return carryCut{how: carryWhole}, variant
	}
	prefix := 0
	for prefix < len(own) && prefix < len(variant.text) && own[prefix] == variant.text[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(own)-prefix && suffix < len(variant.text)-prefix && own[len(own)-1-suffix] == variant.text[len(variant.text)-1-suffix] {
		suffix++
	}
	cut := carryCut{prefix: uint32(prefix), suffix: uint32(suffix), how: carryKept}
	return cut, carryWriting{text: strings.Clone(variant.text[prefix : len(variant.text)-suffix])}
}

func (v *carryVariants) wholes() *carryWholes {
	if v.whole == nil {
		v.whole = &carryWholes{}
	}
	return v.whole
}

func (u *carryUnit) variant(slot int) (carryCut, carryWriting) {
	if u.vary == nil {
		return carryCut{}, carryWriting{}
	}
	if slot == 0 {
		if u.vary.whole != nil && u.vary.whole.zero != nil {
			zero := u.vary.whole.zero
			return zero.cut, zero.writing
		}
		return carryCut{}, carryWriting{}
	}
	cut := u.vary.cuts[slot-1]
	if u.vary.whole == nil {
		return cut, carryWriting{}
	}
	return cut, u.vary.whole.writings[slot-1]
}

func renderCarryVariant(node *Node, labels footnoteLabelSet, breakLineHTML map[*Node]bool, other, bare, first bool) carryWriting {
	r := &renderer{
		footnoteLabels:  labels,
		breakLineHTML:   breakLineHTML,
		otherListMarker: other,
		spanBudget:      maxSpanCells,
		bareEmptyCode:   bare,
	}
	// A later block's separator gives every inline writer that looks back the context of a whole
	// document. At byte zero the writer spells a content U+FEFF as a reference, which can change
	// the inline escapes the read-back chooses, so both spellings are recorded.
	if !first {
		r.b.WriteString("\n\n")
	}
	return writeCarryBlock(r, node, "")
}

// writeCarryBlock writes node at prefix with r, a renderer its caller set up with the context the
// writing stands in and the bytes before it, and answers that writing. A table whose spans ran
// past the budget answers the whole rendering's path, as a panic answers ErrPanic.
func writeCarryBlock(r *renderer, node *Node, prefix string) (writing carryWriting) {
	defer recoverPanic(&writing, &writing.err, "writing an approval carry block")
	var escapes []carryEscape
	if r.footnoteLabels.longestRuneCount > 0 {
		r.carryEscapes = &escapes
	}
	from := r.b.Len()
	r.block(node, prefix)
	writing.err, writing.blank = r.err, r.wroteBlankEmptyCode
	if r.spansCutShort {
		writing.err = &CarryWholeError{Cause: causeSpansPastTheBudget}
	}
	writing.text = string(r.b.Bytes()[from:])
	for _, escape := range escapes {
		if escape.at >= from {
			escape.at -= from
			writing.escapes = append(writing.escapes, escape)
		}
	}
	return writing
}

// CarryAskNodes is the agreement facts of every ask the layout's carry units hold, by id, as
// nodes made for the caller, read without a live block. A repeated id, the empty id included, is
// refused as a whole-tree ask walk refuses it, and a layout holding no carry census answers nil
// and false too.
func (l *Layout) CarryAskNodes() (map[string]*Node, bool) {
	units, ok := l.carryUnits()
	if !ok {
		return nil, false
	}
	var nodes map[string]*Node
	for _, held := range units {
		for _, node := range held.unit.nodes {
			if !node.isAsk() {
				continue
			}
			if _, repeated := nodes[node.id]; repeated {
				return nil, false
			}
			if nodes == nil {
				nodes = make(map[string]*Node)
			}
			nodes[node.id] = node.askFacts()
		}
	}
	return nodes, true
}

// HoldsDecision reports whether the layout's carry census holds a decision; ok is false where it
// holds no census.
func (l *Layout) HoldsDecision() (held, ok bool) {
	units, ok := l.carryUnits()
	for _, block := range units {
		for _, node := range block.unit.nodes {
			if node.typ == "decision" {
				return true, true
			}
		}
	}
	return false, ok
}

// MarkedCheckIDs is the id of each check block the layout's carry census holds that carries a
// mark (CheckMarksOf), in document order; ok is false where it holds no census.
func (l *Layout) MarkedCheckIDs() (ids []string, ok bool) {
	units, ok := l.carryUnits()
	for _, block := range units {
		for _, node := range block.unit.nodes {
			if node.typ == "check" && node.marks != 0 {
				ids = append(ids, node.id)
			}
		}
	}
	return ids, ok
}

// CarryTypedIDs is the id of each typed block the offsets name, the set a carry stream's
// surviving ids are compared with.
func CarryTypedIDs(offsets []BlockOffset) map[string]struct{} {
	ids := make(map[string]struct{})
	for _, offset := range offsets {
		if IsTypedBlock(offset.Type) {
			ids[offset.ID] = struct{}{}
		}
	}
	return ids
}
