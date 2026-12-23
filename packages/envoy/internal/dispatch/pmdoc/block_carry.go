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

// CarryOptions contains only facts outside the rendered document. Version distinguishes the
// new version, whose gained check marks may be removed, from the approved version.
type CarryOptions struct {
	Mask                       CarryMask
	ApproverAnswered, Answered map[string]bool
	// ApprovedMarks is the marks each check block of the approved version held, by id, for the
	// blocks lacking one (docs' approvedCheckMarks). A check of the new version takes off only
	// marks its approved block lacked, and none where no approved check holds its id.
	ApprovedMarks map[string]CheckMarks
	// Typed may supply the approved version's recorded ids. The stream only borrows this map.
	Typed   map[string]struct{}
	Version bool
}

// carryNode records agreement inputs and the identities removed by each action, for one typed
// node a unit holds. A check's node holds these alone; a decision's, an ask's and any node closing
// with readings hold the rest in held, which no other node has, since every room's layout keeps
// a node for each typed block of its document.
type carryNode struct {
	id, typ                         string
	parent                          int32
	marks                           CheckMarks
	closesWithReadings, serverAttrs bool
	held                            *carryHeld
}

// carryHeld is what a decision's or an ask's node holds beside a check's: its attributes, the
// block values among them as pairs (carryAttr) that attributes builds into a map where they are
// read, an ask's agreement facts (parts, which askFacts builds into nodes where they are read) and
// its wording, and the ids a carry removes with the node (carryIDs), nil where it removes the
// node's own id alone.
type carryHeld struct {
	attrs   Attrs
	block   []carryAttr
	parts   []carryAskPart
	wording *AskWording
	ids     *carryIDs
}

// carryAttr is one block value of a typed node.
type carryAttr struct {
	name  string
	value any
}

// carryIDs is the ids a carry removes with a typed node, where it holds any beside its own: every
// typed id an ask holds, itself included, nil where that is its own id alone (dropIDs); the typed
// ids under the readings it closes with (readingIDs); those readings' own ids, as written, which
// the typed-node index normalises itself (admittedReadings); and the footnote labels an ask
// defines (defs).
type carryIDs struct {
	dropIDs, readingIDs, admittedReadings, defs []string
}

// noCarryIDs is the ids of a node holding none beside its own.
var noCarryIDs carryIDs

// carryAskPart is one content child of an ask as its agreement facts hold it (carryAskFacts): its
// type, a paragraph's text and a bullet list's items.
type carryAskPart struct {
	typ, text string
	options   []carryAskOption
}

// carryAskOption is one item of an ask's bullet list: its type and its first child's text, where
// it holds a child (held).
type carryAskOption struct {
	typ, text string
	held      bool
}

// carryWriting is one writing of a block, or of a record's leaf, read when a layout's records
// are measured (writeCarryBlock): its bytes, the offsets of the escapes it wrote against the
// document's footnote labels, the error the renderer answered, and whether it wrote a blank empty
// code block, which a carry that selects it answers with the whole rendering's path.
type carryWriting struct {
	text    string
	escapes []carryEscape
	err     error
	blank   bool
}

// carryUnit is the sparse render-time record of one top-level block, shared across layouts for
// kept blocks. Simple typed blocks have all their static variants (vary) ready before a verdict;
// plain blocks with footnote-label escapes keep escapes; complex units and marker-opaque lists
// keep a finite structural record. No live node is retained and no key-indexed cache grows. The
// census holds a unit for each typed block and each list of every room's document, so what few
// units hold is in more (carryUnitMore).
type carryUnit struct {
	nodes                          []carryNode
	flip                           []uint32
	more                           *carryUnitMore
	vary                           *carryVariants
	simple, root, flipOpaque, rule bool
}

// carryUnitMore is what few units hold: the footnote labels the block defines (defs) and refers
// to (refs), the escapes its own writing wrote against them, its structural record, and leading,
// the alternate spelling when a content U+FEFF moves to or from byte zero, recorded with the
// block, including any changed inline escapes, never on a carry key.
type carryUnitMore struct {
	defs, refs []string
	escapes    []carryEscape
	record     *carryRecord
	leading    *carryWriting
}

// noCarryMore is the more of a unit holding none of it.
var noCarryMore carryUnitMore

// extra is u's carryUnitMore, an empty one where it holds none.
func (u *carryUnit) extra() *carryUnitMore {
	if u.more == nil {
		return &noCarryMore
	}
	return u.more
}

// carryVariants is a simple unit's static variant of each carry slot but the first (carrySlot),
// slot s at index s-1: the writing of the block that the slot's carry makes, as the bytes of the
// block's own writing it keeps at its start and its end around a middle of its own (carryCut),
// where the writing escapes nothing, errs not and writes no blank empty code block, and as a
// writing whole otherwise. whole holds those writings and the middles that are not empty, nil
// where none is.
type carryVariants struct {
	cuts  [3]carryCut
	whole *[3]carryWriting
}

// carryCut is how a slot's variant stands to the block's own writing: the own writing itself
// (carryOwn), its first prefix and last suffix bytes around a middle (carryKept), or a writing
// whole (carryWhole).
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

// CarryWholeError requests one of the renderer's existing whole-document paths. A caller must
// not use a sparse tree for that path.
type CarryWholeError struct{ Cause string }

func (e *CarryWholeError) Error() string { return "carry needs the whole rendering: " + e.Cause }

const (
	// causeBlocksNotMeasured: the layout holds no carry units, neither the census its render
	// recorded nor measured records (carryUnits).
	causeBlocksNotMeasured = "the layout's blocks are not measured"
)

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

func carryBrowserDrops(node *Node) bool {
	switch node.Type {
	case "bullet_list", "ordered_list", "blockquote", "footnote_definition":
		return true
	}
	return IsTypedBlock(node.Type)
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

// carryAskFacts is an ask's agreement facts as a compact wording tree: paragraph text and each
// option's first child, under node's own attributes. It is not a retained subtree, and is never
// used for rendering.
func carryAskFacts(node *Node) *Node {
	_, readings := TypedContent(node)
	return askFactsTree(node.Type, node.Attrs, carryAskParts(node), len(readings) > 0)
}

// carryAskParts is the content of ask node as its agreement facts hold it (carryAskPart).
func carryAskParts(node *Node) []carryAskPart {
	content, _ := TypedContent(node)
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

// askFactsTree is the agreement facts of an ask of type typ, attributes attrs and content parts,
// closing with a reading where readings says so, as nodes made for the caller (carryAskFacts).
func askFactsTree(typ string, attrs Attrs, parts []carryAskPart, readings bool) *Node {
	fact := &Node{Type: typ, Attrs: attrs}
	fact.Children = askFactParts(parts)
	if readings {
		fact.Children = append(fact.Children, &Node{Type: "reading", Children: []*Node{{Type: "paragraph"}}})
	}
	return fact
}

// askFactParts is parts as the content nodes of an ask's agreement facts, nil for none.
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

// askWordingOf reads the source node, before rendering rewrites soft breaks or characters.
// When that node is written unchanged, parts already holds its extracted text and is reused.
func askWordingOf(node *Node, parts []carryAskPart) *AskWording {
	view := AskOf(node)
	urgency, _ := view.Urgency()
	multiple, _ := view.Multiple()
	if node.ID() == "" || urgency == "" {
		return nil
	}
	var paragraphs []string
	var options []AskWordingOption
	content, _ := TypedContent(node)
	for index, child := range content {
		switch child.Type {
		case "paragraph":
			text := ""
			if parts != nil {
				text = parts[index].text
			} else {
				text = TextContent(child)
			}
			paragraphs = append(paragraphs, strings.TrimSpace(LineFeeds(text)))
		case "bullet_list":
			for at, item := range child.Children {
				if len(item.Children) == 0 {
					return nil
				}
				line := ""
				if parts != nil {
					line = parts[index].options[at].text
				} else {
					line = TextContent(item.Children[0])
				}
				label, description, _ := strings.Cut(strings.TrimSpace(LineFeeds(line)), ": ")
				label = strings.TrimSpace(label)
				if label == "" {
					return nil
				}
				options = append(options, AskWordingOption{Label: label, Description: strings.TrimSpace(description)})
			}
		default:
			return nil
		}
	}
	question := strings.TrimSpace(strings.Join(paragraphs, "\n\n"))
	if question == "" {
		return nil
	}
	return NewAskWording(question, options, multiple, string(urgency))
}

func carryNodes(node, source *Node, parent int, into []carryNode) []carryNode {
	if TypeWaitsOnPerson(node.Type) || node.Type == "decision" || node.Type == "check" {
		_, readings := TypedContent(node)
		fact := carryNode{id: node.ID(), typ: node.Type, parent: int32(parent), closesWithReadings: len(readings) > 0}
		if node.Type == "check" {
			fact.marks = CheckMarksOf(node)
		}
		var ids carryIDs
		for _, reading := range readings {
			ids.readingIDs = append(ids.readingIDs, carryTypedIDs(reading)...)
			if reading.Type == "reading" {
				ids.admittedReadings = append(ids.admittedReadings, reading.ID())
			}
		}
		if TypeWaitsOnPerson(node.Type) || node.Type == "decision" || ids.readingIDs != nil || ids.admittedReadings != nil {
			held := &carryHeld{attrs: node.Attrs, block: carryAttrsOf(node.Attrs.Block)}
			held.attrs.Block = nil
			if TypeWaitsOnPerson(node.Type) {
				held.parts = carryAskParts(node)
				var extracted []carryAskPart
				if node == source {
					extracted = held.parts
				}
				held.wording = askWordingOf(source, extracted)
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
	for index, child := range node.Children {
		into = carryNodes(child, source.Children[index], parent, into)
	}
	return into
}

// carryAttrsOf is values as pairs (carryAttr), in name order: nil for no map, and an empty slice
// for an empty one.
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

// isAsk reports whether n is an ask's node, which holds its agreement facts (TypeWaitsOnPerson).
func (n *carryNode) isAsk() bool {
	return n.held != nil && TypeWaitsOnPerson(n.typ)
}

// removes is the ids a carry removes with n beside its own (carryIDs).
func (n *carryNode) removes() *carryIDs {
	if n.held == nil || n.held.ids == nil {
		return &noCarryIDs
	}
	return n.held.ids
}

// dropIDs is every typed id the carry removes with n where it drops n, n's own included.
func (n *carryNode) dropIDs(visit func(id string)) {
	if ids := n.removes().dropIDs; ids != nil {
		for _, id := range ids {
			visit(id)
		}
		return
	}
	visit(n.id)
}

// attributes is the attributes of n, a node holding them (held), with its block values in a map
// of their own.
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

// askFacts is the agreement facts of n, an ask's node (isAsk), as nodes made for the caller
// (carryAskFacts).
func (n *carryNode) askFacts() *Node {
	return askFactsTree(n.typ, n.attributes(), n.held.parts, n.closesWithReadings)
}

// carryUnits is the carry unit of each top-level block the carry reads something of, in document
// order (carryUnit), and whether l holds them: measured records (MeasureBlocks) hold the units
// they were measured with, and a layout a render or a splice made holds the census of units its
// render recorded (renderWithLayout). A layout holding neither answers false, and no unit.
func (l *Layout) carryUnits() ([]blockCarryUnit, bool) {
	records := l.measuredRecords()
	if records == nil {
		if l != nil && l.census != nil {
			return *l.census, true
		}
		return nil, false
	}
	return records.carryUnits, true
}

// WalkAskWordings visits the immutable wording records in document order and reports whether l
// holds its blocks' carry units (carryUnits): the census its render recorded, or its measured
// records. A layout holding neither visits none and answers false. A nil wording records an ask
// the wording reader cannot parse, rather than a missing record. Kept blocks share these facts
// through their carry units; only rendered blocks extract their wording again.
func (l *Layout) WalkAskWordings(visit func(id string, wording *AskWording)) bool {
	units, ok := l.carryUnits()
	for _, block := range units {
		for _, fact := range block.unit.nodes {
			if fact.isAsk() {
				visit(fact.id, fact.held.wording)
			}
		}
	}
	return ok
}

// TypedFactsTree supplies the typed-node index's inputs in document preorder without reading
// live blocks: decision attributes, ask wording for copied-answer matching, and each holder's
// direct trailing readings, built for the caller from the immutable records the units hold. This
// synthetic tree is for fact extraction only, not rendering or schema validation. A layout holding
// no carry units (carryUnits) answers nil and false.
func (l *Layout) TypedFactsTree() (*Node, bool) {
	units, ok := l.carryUnits()
	if !ok {
		return nil, false
	}
	holders, readings := 0, 0
	for _, block := range units {
		for _, fact := range block.unit.nodes {
			if fact.typ == "decision" || TypeWaitsOnPerson(fact.typ) {
				holders++
				readings += len(fact.removes().admittedReadings)
			}
		}
	}
	tree := &Node{Type: "doc", Children: make([]*Node, 0, holders)}
	nodes := make([]Node, holders+readings)
	at := 0
	for _, block := range units {
		for _, fact := range block.unit.nodes {
			if fact.typ != "decision" && !TypeWaitsOnPerson(fact.typ) {
				continue
			}
			node := &nodes[at]
			at++
			node.Type, node.Attrs = fact.typ, fact.attributes()
			var content []*Node
			if fact.isAsk() {
				content = askFactParts(fact.held.parts)
			}
			admitted := fact.removes().admittedReadings
			if len(content)+len(admitted) > 0 {
				node.Children = make([]*Node, len(content)+len(admitted))
				copy(node.Children, content)
			}
			for index, id := range admitted {
				reading := &nodes[at]
				at++
				reading.Type, reading.Attrs.BlockID = "reading", Some(id)
				node.Children[len(content)+index] = reading
			}
			tree.Children = append(tree.Children, node)
		}
	}
	return tree, true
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

// carryUnitOf is the carry unit of top-level block index (carryUnit), block being the block as
// written and source as the tree held it, read off r, a renderer holding the context the block
// was written in that has just written it with its carry recording on (beginCarryBlock: the one
// writing MeasureBlocks checks the block's bytes with, readsItsBytes, or the one a splice makes,
// splicer.measure), own being the bytes that writing wrote for the block: nil for a block the
// carry reads nothing of.
func carryUnitOf(index int, block, source *Node, r *renderer, own string) *carryUnit {
	defer func() {
		r.carryEscapes = nil
		r.carryRecording = false
	}()
	if r.err != nil {
		return nil
	}
	nodes, defs := carryNodes(block, source, -1, nil), carryDefinitions(block)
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
	// Empty inline nodes can precede the first written text. Flanking can also spell its
	// leading content mark as a decimal reference, so emitted prefixes alone are insufficient.
	leading := block.Type == "paragraph" && (strings.HasPrefix(own, text.ByteOrderMark) ||
		index == 0 && strings.HasPrefix(own, leadingMarkReference))
	if !leading && block.Type == "paragraph" && len(block.Children) > 0 {
		first := block.Children[0]
		leading = first.Type == "text" && len(first.Marks) == 0 && strings.HasPrefix(first.Text, text.ByteOrderMark)
	}
	if len(nodes) == 0 && len(defs) == 0 && len(ownEscapes) == 0 && len(r.carryFlips) == 0 && block.Type != "hr" && !leading {
		return nil
	}
	root := len(nodes) > 0 && nodes[0].id == block.ID() && nodes[0].typ == block.Type
	unit := &carryUnit{
		nodes:      nodes,
		rule:       block.Type == "hr",
		root:       root,
		simple:     root && len(nodes) == 1,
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
	switch {
	case unit.simple:
		for slot := 1; slot <= len(carryVariants{}.cuts); slot++ {
			opts := CarryOptions{}
			switch {
			case TypeWaitsOnPerson(block.Type):
				if slot&1 != 0 {
					opts.Mask |= CarryReading
					opts.Answered = map[string]bool{block.ID(): true}
				}
				if slot&2 != 0 {
					opts.Mask |= CarryAttributes
				}
			case block.Type == "decision" && slot == 1:
				opts.Mask = CarryReading
			case block.Type == "check" && CheckMarks(slot)&^unit.nodes[0].marks == 0:
				// A check's slot is the marks it gained (carrySlot): its approved block held
				// every mark it holds but those.
				opts.Mask, opts.Version = CarryCheckMarks, true
				opts.ApprovedMarks = map[string]CheckMarks{block.ID(): unit.nodes[0].marks &^ CheckMarks(slot)}
			default:
				continue
			}
			next, took := NeutralCarry(&Node{Type: "doc", Children: []*Node{block}}, opts)
			if !took {
				continue
			}
			variant := renderCarryVariant(next.Children[0], r.footnoteLabels, r.breakLineHTML, r.otherListMarker, r.bareEmptyCode, false)
			if variant.text == own {
				// The slot writes the block's own bytes, which the carry borrows from the rendering.
				variant.text, variant.escapes = "", nil
			}
			for _, escape := range variant.escapes {
				refs = appendUniqueRef(refs, escape.label)
			}
			unit.vary = unit.vary.with(slot, variant, own)
		}
	case len(unit.nodes) > 0 || unit.flipOpaque:
		ctx := &renderer{
			footnoteLabels: r.footnoteLabels,
			breakLineHTML:  r.breakLineHTML,
			bareEmptyCode:  r.bareEmptyCode,
			spanBudget:     maxSpanCells,
		}
		fact := 0
		record = buildCarryRecord(block, ctx, "", []carryHead{{line: ""}}, isList(block), r.otherListMarker, &fact, &refs)
	}
	if defs != nil || refs != nil || ownEscapes != nil || record != nil || leadingWriting != nil {
		unit.more = &carryUnitMore{defs: defs, refs: refs, escapes: ownEscapes, record: record, leading: leadingWriting}
	}
	return unit
}

// with is v with variant, the writing of carry slot slot of a block whose own writing is own, a
// writing whose text is empty where it is the own writing itself: v itself where variant is, and
// a new carryVariants otherwise, made where v is nil. A writing that escapes nothing, errs not and
// writes no blank empty code block is kept as the bytes of own it keeps at its start and its end
// around a middle, which whole holds where it is not empty.
func (v *carryVariants) with(slot int, variant carryWriting, own string) *carryVariants {
	plain := variant.err == nil && !variant.blank
	if plain && variant.text == "" {
		return v
	}
	if v == nil {
		v = &carryVariants{}
	}
	at := slot - 1
	if !plain || len(variant.escapes) > 0 {
		v.cuts[at].how = carryWhole
		v.wholes()[at] = variant
		return v
	}
	prefix := 0
	for prefix < len(own) && prefix < len(variant.text) && own[prefix] == variant.text[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(own)-prefix && suffix < len(variant.text)-prefix && own[len(own)-1-suffix] == variant.text[len(variant.text)-1-suffix] {
		suffix++
	}
	v.cuts[at] = carryCut{prefix: uint32(prefix), suffix: uint32(suffix), how: carryKept}
	if middle := variant.text[prefix : len(variant.text)-suffix]; middle != "" {
		v.wholes()[at].text = strings.Clone(middle)
	}
	return v
}

// wholes is v's whole, made where v holds none.
func (v *carryVariants) wholes() *[3]carryWriting {
	if v.whole == nil {
		v.whole = &[3]carryWriting{}
	}
	return v.whole
}

// variant is the static variant of carry slot slot of u (carryVariants): how it stands to the
// block's own writing, and the writing it holds for it, zero for the own writing.
func (u *carryUnit) variant(slot int) (carryCut, carryWriting) {
	if slot == 0 || u.vary == nil {
		return carryCut{}, carryWriting{}
	}
	cut := u.vary.cuts[slot-1]
	if u.vary.whole == nil {
		return cut, carryWriting{}
	}
	return cut, u.vary.whole[slot-1]
}

// renderCarryVariant writes a static carry variant at layout recording time: a changed simple
// typed block, or a paragraph whose leading content U+FEFF changes spelling at byte zero.
// CarryStream never calls it. first selects the document's start rather than a later block.
func renderCarryVariant(node *Node, labels footnoteLabelSet, breakLineHTML map[*Node]bool, other, bare, first bool) carryWriting {
	r := &renderer{
		footnoteLabels:  labels,
		breakLineHTML:   breakLineHTML,
		otherListMarker: other,
		spanBudget:      maxSpanCells,
		bareEmptyCode:   bare,
	}
	// A later block's separator gives every backward-looking inline writer the context of a
	// whole document. At byte zero the writer spells a content U+FEFF as a reference, which can
	// also change the inline escapes chosen by read-back, so both spellings are recorded.
	if !first {
		r.b.WriteString("\n\n")
	}
	return writeCarryBlock(r, node, "")
}

// writeCarryBlock writes node at prefix with r, a renderer its caller set up with the context the
// writing stands in and the bytes before it, and answers that writing: the bytes after those, the
// escapes it wrote against r's footnote labels, offset from its start, and what went wrong. A
// table whose spans ran past the budget answers the whole rendering's path, as a panic answers
// ErrPanic (recoverPanic).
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

// CarryAskNodes returns the agreement facts of every ask the units hold, as nodes made for the
// caller from the immutable records the units hold, without reading a live block. A repeated id
// is refused exactly as a whole-tree ask walk refuses it, including the empty id, and a layout
// holding no carry units (carryUnits) answers nil and false too.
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
