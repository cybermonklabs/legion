package pmdoc

import (
	"maps"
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

// carryNode records agreement inputs and the identities removed by each action. ask is a compact
// wording tree: paragraph text and each option's first child, with shallow-cloned attributes.
// It is not a retained subtree, and is never used for rendering.
type carryNode struct {
	id, typ                         string
	parent                          int
	attrs                           Attrs
	ask                             *Node
	wording                         *AskWording
	closesWithReadings, serverAttrs bool
	marks                           CheckMarks
	dropIDs, readingIDs, defs       []string
	// admittedReadings keeps only the direct trailing reading ids, as written. The typed-node
	// index normalises those ids itself; readingIDs also includes typed descendants for carry.
	admittedReadings []string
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
// kept blocks. Simple typed blocks have all their static variants (variants, one for each
// carrySlot, whose text is empty where the slot writes the block's own bytes) ready before a
// verdict; plain blocks with footnote-label escapes keep escapes; complex units and marker-opaque
// lists keep a finite structural record. No live node is retained and no key-indexed cache grows.
type carryUnit struct {
	nodes      []carryNode
	simple     bool
	root       bool
	defs       []string
	variants   [4]carryWriting
	refs       []string
	escapes    []carryEscape
	record     *carryRecord
	flip       []uint32
	flipOpaque bool
	rule       bool
	// leading is the alternate spelling when a content U+FEFF moves to or from byte zero.
	// It is recorded with the block, including any changed inline escapes, never on a carry key.
	leading *carryWriting
}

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

func carryAskFacts(node *Node) *Node {
	fact := &Node{Type: node.Type, Attrs: node.Attrs}
	// carryNodes already cloned the attributes; both immutable records share that clone.
	content, readings := TypedContent(node)
	for _, child := range content {
		part := &Node{Type: child.Type}
		switch child.Type {
		case "paragraph":
			part.Children = []*Node{{Type: "text", Text: TextContent(child)}}
		case "bullet_list":
			for _, item := range child.Children {
				option := &Node{Type: item.Type}
				if len(item.Children) > 0 {
					option.Children = []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: TextContent(item.Children[0])}}}}
				}
				part.Children = append(part.Children, option)
			}
		}
		fact.Children = append(fact.Children, part)
	}
	if len(readings) > 0 {
		fact.Children = append(fact.Children, &Node{Type: "reading", Children: []*Node{{Type: "paragraph"}}})
	}
	return fact
}

// askWordingOf reads the source node, before rendering rewrites soft breaks or characters.
// When that node is written unchanged, facts already holds its extracted text and is reused.
func askWordingOf(node, facts *Node) *AskWording {
	view := AskOf(node)
	urgency, _ := view.Urgency()
	multiple, _ := view.Multiple()
	if node.ID() == "" || urgency == "" {
		return nil
	}
	extracted := func(node, fact *Node) string {
		if fact != nil {
			return fact.Children[0].Text
		}
		return TextContent(node)
	}
	var paragraphs []string
	var options []AskWordingOption
	content, _ := TypedContent(node)
	for index, child := range content {
		var fact *Node
		if facts != nil {
			fact = facts.Children[index]
		}
		switch child.Type {
		case "paragraph":
			paragraphs = append(paragraphs, strings.TrimSpace(LineFeeds(extracted(child, fact))))
		case "bullet_list":
			for at, item := range child.Children {
				if len(item.Children) == 0 {
					return nil
				}
				var line *Node
				if fact != nil {
					line = fact.Children[at].Children[0]
				}
				label, description, _ := strings.Cut(strings.TrimSpace(LineFeeds(extracted(item.Children[0], line))), ": ")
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
		fact := carryNode{id: node.ID(), typ: node.Type, parent: parent, attrs: node.Attrs,
			closesWithReadings: len(readings) > 0}
		if node.Type == "check" {
			fact.marks = CheckMarksOf(node)
		}
		fact.attrs.Block = maps.Clone(node.Attrs.Block)
		if TypeWaitsOnPerson(node.Type) {
			fact.ask = carryAskFacts(node)
			fact.ask.Attrs = fact.attrs
			var extracted *Node
			if node == source {
				extracted = fact.ask
			}
			fact.wording = askWordingOf(source, extracted)
			fact.dropIDs, fact.defs = carryTypedIDs(node), carryDefinitions(node)
			fact.serverAttrs = holdsServerAttributes(node)
		}
		for _, reading := range readings {
			fact.readingIDs = append(fact.readingIDs, carryTypedIDs(reading)...)
			if reading.Type == "reading" {
				fact.admittedReadings = append(fact.admittedReadings, reading.ID())
			}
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
			if fact.ask != nil {
				visit(fact.id, fact.wording)
			}
		}
	}
	return ok
}

// TypedFactsTree supplies the typed-node index's inputs in document preorder without reading
// live blocks: decision attributes, ask wording for copied-answer matching, and each holder's
// direct trailing readings. Attributes and wording are borrowed immutable records. This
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
				readings += len(fact.admittedReadings)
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
			node.Type, node.Attrs = fact.typ, fact.attrs
			var content []*Node
			if fact.ask != nil {
				content, _ = TypedContent(fact.ask)
			}
			if len(content)+len(fact.admittedReadings) > 0 {
				node.Children = make([]*Node, len(content)+len(fact.admittedReadings))
				copy(node.Children, content)
			}
			for index, id := range fact.admittedReadings {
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
		ownEscapes = make([]carryEscape, 0, len(r.carryBlockEscapes))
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
		defs:       defs,
		refs:       refs,
		escapes:    ownEscapes,
		rule:       block.Type == "hr",
		root:       root,
		simple:     root && len(nodes) == 1,
		flip:       slices.Clone(r.carryFlips),
		flipOpaque: r.carryOpaque,
	}
	if leading {
		variant := renderCarryVariant(block, r.footnoteLabels, r.breakLineHTML, r.otherListMarker, r.bareEmptyCode, index != 0)
		unit.leading = &variant
		for _, escape := range variant.escapes {
			unit.refs = appendUniqueRef(unit.refs, escape.label)
		}
	}
	switch {
	case unit.simple:
		for slot := 1; slot < len(unit.variants); slot++ {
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
				unit.refs = appendUniqueRef(unit.refs, escape.label)
			}
			unit.variants[slot] = variant
		}
	case len(unit.nodes) > 0 || unit.flipOpaque:
		ctx := &renderer{
			footnoteLabels: r.footnoteLabels,
			breakLineHTML:  r.breakLineHTML,
			bareEmptyCode:  r.bareEmptyCode,
			spanBudget:     maxSpanCells,
		}
		fact := 0
		unit.record = buildCarryRecord(block, ctx, "", []carryHead{{line: ""}}, isList(block), r.otherListMarker, &fact, &unit.refs)
	}
	return unit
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

// CarryAskNodes returns immutable agreement facts without reading a live block. A repeated id is
// refused exactly as a whole-tree ask walk refuses it, including the empty id, and a layout holding
// no carry units (carryUnits) answers nil and false too.
func (l *Layout) CarryAskNodes() (map[string]*Node, bool) {
	units, ok := l.carryUnits()
	if !ok {
		return nil, false
	}
	var nodes map[string]*Node
	for _, held := range units {
		for _, node := range held.unit.nodes {
			if node.ask == nil {
				continue
			}
			if _, repeated := nodes[node.id]; repeated {
				return nil, false
			}
			if nodes == nil {
				nodes = make(map[string]*Node)
			}
			nodes[node.id] = node.ask
		}
	}
	return nodes, true
}
