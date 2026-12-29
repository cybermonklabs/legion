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
// ApprovedMarks is the marks each check block of the approved version held, by id, for the
// blocks that lack one: a check of the new version takes off only marks its approved block
// lacked, and none where no approved check holds its id.
type CarryOptions struct {
	Mask                       CarryMask
	ApproverAnswered, Answered map[string]bool
	ApprovedMarks              map[string]CheckMarks
	Version                    bool
}

type carryNode struct {
	id, typ                         string
	parent                          int32
	marks                           CheckMarks
	closesWithReadings, serverAttrs bool
	ask                             bool
	held                            *carryHeld
}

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

type carryIDs struct {
	dropIDs, readingIDs, admittedReadings, defs []string
}

var noCarryIDs carryIDs

type carryAskPart struct {
	typ, text string
	options   []carryAskOption
}

type carryAskOption struct {
	typ, text string
	held      bool
}

type carryWriting struct {
	text    string
	escapes []carryEscape
	err     error
	blank   bool
}

type carryUnit struct {
	nodes                          []carryNode
	source                         *carrySource
	flip                           []uint32
	more                           *carryUnitMore
	vary                           *carryVariants
	simple, root, flipOpaque, rule bool
	browserDrops                   bool
}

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
	return carryPartsOf(content)
}

func carryPartsOf(content []*Node) []carryAskPart {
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

func carryUnitOf(index int, block, source *Node, r *renderer, own string) *carryUnit {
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
	schema := ServedSchema()
	if r.layout != nil {
		schema = r.layout.Schema()
	}
	sourceFacts := carrySourceOf(source, schema)
	root := len(nodes) > 0 && nodes[0].id == block.ID() && nodes[0].typ == block.Type
	unit := &carryUnit{
		nodes:        nodes,
		source:       sourceFacts,
		rule:         block.Type == "hr",
		browserDrops: browserDrops,
		root:         root,
		simple:       root && len(nodes) == 1 && compactCarryShape(block),
		flip:         slices.Clone(r.carryFlips),
		flipOpaque:   r.carryOpaque,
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
	if !first {
		r.b.WriteString("\n\n")
	}
	return writeCarryBlock(r, node, "")
}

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

type carrySource struct {
	schema Schema
	nodes  []carrySourceNode
}

type carrySourceNode struct {
	id, typ  string
	attrs    Attrs
	block    []carryAttr
	parts    []carryAskPart
	readings []string
	ask      bool
}

func carrySourceOf(node *Node, schema Schema) *carrySource {
	if node == nil || schema.manifest == nil {
		return nil
	}
	source := &carrySource{schema: schema}
	complete := true
	Walk(node, func(node *Node) bool {
		if node.unfilled() {
			complete = false
			return false
		}
		if _, typed := schema.manifest.types[node.Type]; !typed {
			return true
		}
		fact := carrySourceNode{
			id: node.ID(), typ: node.Type, attrs: node.Attrs,
			block: carryAttrsOf(node.Attrs.Block), ask: schema.manifest.waitingTypes[node.Type],
		}
		fact.attrs.Block = nil
		if fact.typ == "decision" || fact.ask {
			end := len(node.Children)
			admits := schema.manifest.admitted[node.Type]
			for end > 0 && node.Children[end-1] != nil && admits[node.Children[end-1].Type] {
				end--
			}
			if fact.ask {
				fact.parts = carryPartsOf(node.Children[:end])
			}
			for _, reading := range node.Children[end:] {
				if reading.Type == readingType {
					fact.readings = append(fact.readings, reading.ID())
				}
			}
		}
		source.nodes = append(source.nodes, fact)
		return true
	})
	if !complete {
		return nil
	}
	return source
}

func (n *carrySourceNode) attributes() Attrs {
	attrs := n.attrs
	if n.block != nil {
		attrs.Block = make(BlockValues, len(n.block))
		for _, attribute := range n.block {
			attrs.Block[attribute.name] = attribute.value
		}
	}
	return attrs
}

func (l *Layout) sourceCarryUnits() ([]blockCarryUnit, bool) {
	units, ok := l.carryUnits()
	if !ok || l.Schema().manifest == nil || l.Schema() != ServedSchema() {
		return nil, false
	}
	previous := int32(-1)
	for _, block := range units {
		if block.block <= previous || int(block.block) >= len(l.ends) || block.unit == nil ||
			block.unit.source == nil || block.unit.source.schema != l.Schema() {
			return nil, false
		}
		previous = block.block
	}
	return units, true
}

// TypedFactsTree returns extraction-only source holders and their direct readings.
// Its attribute values are immutable borrowed values; the tree is not a renderable document.
func (l *Layout) TypedFactsTree() (*Node, bool) {
	units, ok := l.sourceCarryUnits()
	if !ok {
		return nil, false
	}
	tree := &Node{Type: "doc"}
	for _, block := range units {
		for index := range block.unit.source.nodes {
			fact := &block.unit.source.nodes[index]
			if fact.typ != "decision" && !fact.ask {
				continue
			}
			node := &Node{Type: fact.typ, Attrs: fact.attributes()}
			if fact.ask {
				node.Children = askFactParts(fact.parts)
			}
			for _, id := range fact.readings {
				node.Children = append(node.Children, &Node{Type: readingType, Attrs: Attrs{BlockID: Some(id)}})
			}
			tree.Children = append(tree.Children, node)
		}
	}
	return tree, true
}

// TypedAttributesTree returns all typed source attributes in document preorder.
// Its borrowed values are immutable, and its content-free nodes are not renderable.
func (l *Layout) TypedAttributesTree() (*Node, bool) {
	units, ok := l.sourceCarryUnits()
	if !ok {
		return nil, false
	}
	tree := &Node{Type: "doc"}
	for _, block := range units {
		for index := range block.unit.source.nodes {
			fact := &block.unit.source.nodes[index]
			tree.Children = append(tree.Children, &Node{Type: fact.typ, Attrs: fact.attributes()})
		}
	}
	return tree, true
}

// BlockPointers returns the complete source pointer view in document order.
// The first typed holder suppresses later holders even when it writes no pointer.
func (l *Layout) BlockPointers() ([]BlockPointer, bool) {
	return l.sourceBlockPointers(false)
}

// BlockPointersForWrite includes qualified issue needs used by introduction validation.
func (l *Layout) BlockPointersForWrite() ([]BlockPointer, bool) {
	return l.sourceBlockPointers(true)
}

func (l *Layout) sourceBlockPointers(includeIssueNeeds bool) ([]BlockPointer, bool) {
	units, ok := l.sourceCarryUnits()
	if !ok {
		return nil, false
	}
	manifest := l.Schema().manifest
	if len(manifest.linkKinds) == 0 {
		return nil, true
	}
	var pointers []BlockPointer
	held := make(map[string]struct{})
	for _, block := range units {
		for index := range block.unit.source.nodes {
			fact := &block.unit.source.nodes[index]
			id := nulAsReplacement(fact.id)
			if id != "" {
				if _, repeated := held[id]; repeated {
					continue
				}
				held[id] = struct{}{}
			}
			if len(manifest.pointerAttributes[fact.typ]) == 0 {
				continue
			}
			node := Node{Type: fact.typ, Attrs: fact.attributes()}
			pointers = appendBlockPointers(pointers, manifest, id, &node, includeIssueNeeds)
		}
	}
	return pointers, true
}
