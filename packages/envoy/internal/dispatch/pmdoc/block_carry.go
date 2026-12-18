package pmdoc

import (
	"bytes"
	"fmt"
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

// CarryNode records agreement inputs and the identities removed by each action. Ask is a compact
// wording tree: paragraph text and each option's first child, with shallow-cloned attributes.
// It is not a retained subtree, and is never used for rendering.
type CarryNode struct {
	ID, Type                        string
	Parent                          int
	Attrs                           Attrs
	Ask                             *Node
	Wording                         *AskWording
	ClosesWithReadings, ServerAttrs bool
	Marks                           CheckMarks
	DropIDs, ReadingIDs, Defs       []string
	// AdmittedReadings keeps only the direct trailing reading ids, as written. The typed-node
	// index normalises those ids itself; ReadingIDs also includes typed descendants for carry.
	AdmittedReadings []string
}

type carryVariant struct {
	text    []byte
	escapes []carryEscape
	err     error
	blank   bool
}

// CarryUnit is the sparse render-time record of one top-level block, shared across layouts for
// kept blocks. Simple typed blocks have all their static variants (V, VEscapes, one for each
// carrySlot) ready before a verdict; plain blocks with footnote-label escapes keep Escapes;
// complex units and marker-opaque lists keep a finite structural Record. No live node is
// retained and no key-indexed cache grows.
type CarryUnit struct {
	Nodes      []CarryNode
	Simple     bool
	Root       bool
	Defs       []string
	V          [4][]byte
	VEscapes   [4][]carryEscape
	Err        [4]error
	Refs       []string
	Escapes    []carryEscape
	Record     *carryRecord
	Flip       []uint32
	FlipOpaque bool
	Rule       bool
	// leading is the alternate spelling when a content U+FEFF moves to or from byte zero.
	// It is recorded with the block, including any changed inline escapes, never on a carry key.
	leading *carryVariant
	blank   [4]bool
}

type blockCarryUnit struct {
	block int32
	unit  *CarryUnit
}

// CarryWholeError requests one of the renderer's existing whole-document paths. A caller must
// not use a sparse tree for that path.
type CarryWholeError struct{ Cause string }

func (e *CarryWholeError) Error() string { return "carry needs the whole rendering: " + e.Cause }

const (
	// causeBlocksNotMeasured: the layout's records, which the carry units are measured with, are
	// not measured (MeasureBlocks).
	causeBlocksNotMeasured = "the layout's blocks are not measured"
	// causeCarryBlockAlone: a block the carry reads the writing of writes other bytes alone than at
	// its place in the whole render (measureCarryUnit).
	causeCarryBlockAlone = "a block writes other bytes alone"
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

func carryNodes(node, source *Node, parent int, into []CarryNode) []CarryNode {
	if TypeWaitsOnPerson(node.Type) || node.Type == "decision" || node.Type == "check" {
		_, readings := TypedContent(node)
		fact := CarryNode{ID: node.ID(), Type: node.Type, Parent: parent, Attrs: node.Attrs,
			ClosesWithReadings: len(readings) > 0}
		if node.Type == "check" {
			fact.Marks = CheckMarksOf(node)
		}
		fact.Attrs.Block = maps.Clone(node.Attrs.Block)
		if TypeWaitsOnPerson(node.Type) {
			fact.Ask = carryAskFacts(node)
			fact.Ask.Attrs = fact.Attrs
			var extracted *Node
			if node == source {
				extracted = fact.Ask
			}
			fact.Wording = askWordingOf(source, extracted)
			fact.DropIDs, fact.Defs = carryTypedIDs(node), carryDefinitions(node)
			for _, name := range ServerAttributes(node.Type) {
				if _, held := node.Attrs.Block[name]; held {
					fact.ServerAttrs = true
					break
				}
			}
		}
		for _, reading := range readings {
			fact.ReadingIDs = append(fact.ReadingIDs, carryTypedIDs(reading)...)
			if reading.Type == "reading" {
				fact.AdmittedReadings = append(fact.AdmittedReadings, reading.ID())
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
// order (CarryUnit), and whether l's records are measured (MeasureBlocks), which the units are
// measured with: a layout whose records are not answers false, and no unit.
func (l *Layout) carryUnits() ([]blockCarryUnit, bool) {
	records := l.measuredRecords()
	if records == nil {
		return nil, false
	}
	return records.carryUnits, true
}

// WalkAskWordings visits the immutable wording records in document order and reports whether l's
// records are measured (MeasureBlocks): a layout whose records are not visits none and answers
// false. A nil wording records an ask the wording reader cannot parse, rather than a missing
// record. Kept blocks share these facts through their carry units; only rendered blocks extract
// their wording again.
func (l *Layout) WalkAskWordings(visit func(id string, wording *AskWording)) bool {
	units, ok := l.carryUnits()
	for _, block := range units {
		for _, fact := range block.unit.Nodes {
			if fact.Ask != nil {
				visit(fact.ID, fact.Wording)
			}
		}
	}
	return ok
}

// TypedFactsTree supplies the typed-node index's inputs in document preorder without reading
// live blocks: decision attributes, ask wording for copied-answer matching, and each holder's
// direct trailing readings. Attributes and wording are borrowed immutable records. This
// synthetic tree is for fact extraction only, not rendering or schema validation. A layout whose
// records are not measured (MeasureBlocks) answers nil and false.
func (l *Layout) TypedFactsTree() (*Node, bool) {
	units, ok := l.carryUnits()
	if !ok {
		return nil, false
	}
	holders, readings := 0, 0
	for _, block := range units {
		for _, fact := range block.unit.Nodes {
			if fact.Type == "decision" || TypeWaitsOnPerson(fact.Type) {
				holders++
				readings += len(fact.AdmittedReadings)
			}
		}
	}
	tree := &Node{Type: "doc", Children: make([]*Node, 0, holders)}
	nodes := make([]Node, holders+readings)
	at := 0
	for _, block := range units {
		for _, fact := range block.unit.Nodes {
			if fact.Type != "decision" && !TypeWaitsOnPerson(fact.Type) {
				continue
			}
			node := &nodes[at]
			at++
			node.Type, node.Attrs = fact.Type, fact.Attrs
			var content []*Node
			if fact.Ask != nil {
				content, _ = TypedContent(fact.Ask)
			}
			if len(content)+len(fact.AdmittedReadings) > 0 {
				node.Children = make([]*Node, len(content)+len(fact.AdmittedReadings))
				copy(node.Children, content)
			}
			for index, id := range fact.AdmittedReadings {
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

// carryUnitOf is the carry unit of top-level block index (CarryUnit), block being the block as
// written and source as the tree held it, read off r, a renderer holding the context the block
// was written in that has just written it again with its carry recording on (beginCarryBlock),
// or that wrote nothing where the writing records nothing the carry reads (measureCarryUnit), own
// being the bytes the render wrote for the block: nil for a block the carry reads nothing of.
func carryUnitOf(index int, block, source *Node, r *renderer, own string) *CarryUnit {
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
	root := len(nodes) > 0 && nodes[0].ID == block.ID() && nodes[0].Type == block.Type
	unit := &CarryUnit{
		Nodes:      nodes,
		Defs:       defs,
		Refs:       refs,
		Escapes:    ownEscapes,
		Rule:       block.Type == "hr",
		Root:       root,
		Simple:     root && len(nodes) == 1,
		Flip:       slices.Clone(r.carryFlips),
		FlipOpaque: r.carryOpaque,
	}
	if leading {
		variant := renderCarryVariant(block, r.footnoteLabels, r.breakLineHTML, r.otherListMarker, r.bareEmptyCode, index != 0)
		unit.leading = &variant
		for _, escape := range variant.escapes {
			unit.Refs = appendUniqueRef(unit.Refs, escape.label)
		}
	}
	switch {
	case unit.Simple:
		unit.VEscapes[0] = ownEscapes
		for slot := 1; slot < len(unit.V); slot++ {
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
			case block.Type == "check" && CheckMarks(slot)&^unit.Nodes[0].Marks == 0:
				// A check's slot is the marks it gained (carrySlot): its approved block held
				// every mark it holds but those.
				opts.Mask, opts.Version = CarryCheckMarks, true
				opts.ApprovedMarks = map[string]CheckMarks{block.ID(): unit.Nodes[0].Marks &^ CheckMarks(slot)}
			default:
				continue
			}
			next, took := NeutralCarry(&Node{Type: "doc", Children: []*Node{block}}, opts)
			if !took {
				continue
			}
			variant := renderCarryVariant(next.Children[0], r.footnoteLabels, r.breakLineHTML, r.otherListMarker, r.bareEmptyCode, false)
			unit.Err[slot], unit.blank[slot] = variant.err, variant.blank
			if string(variant.text) != own {
				unit.V[slot] = variant.text
				unit.VEscapes[slot] = variant.escapes
				for _, escape := range variant.escapes {
					unit.Refs = appendUniqueRef(unit.Refs, escape.label)
				}
			}
		}
	case len(unit.Nodes) > 0 || unit.FlipOpaque:
		ctx := &renderer{
			footnoteLabels: r.footnoteLabels,
			breakLineHTML:  r.breakLineHTML,
			bareEmptyCode:  r.bareEmptyCode,
			spanBudget:     maxSpanCells,
		}
		fact := 0
		unit.Record = buildCarryRecord(block, ctx, "", []carryHead{{line: ""}}, isList(block), r.otherListMarker, &fact, &unit.Refs)
	}
	return unit
}

// measureCarryUnit is the carry unit of top-level block index of the document l records
// (carryUnitOf), written being the block as written, source as the tree held it and own the
// bytes the render wrote for it; and whether the block, written again at its place, writes own.
// Only the escapes a block writes against the document's footnote labels and the markers of a
// top-level list's items are read off a writing, so only a list, or a block of a document that
// defines a label, is written again: every other block's unit is read off its nodes and own. A
// block that writes other bytes alone gives the carry no unit to compose from, and the layout's
// carry is the whole rendering's (causeCarryBlockAlone).
func (l *Layout) measureCarryUnit(index int, written, source *Node, own string) (*CarryUnit, bool) {
	labels := l.footnotes.set
	r := &renderer{
		footnoteLabels:  labels,
		breakLineHTML:   htmlOnBreakLines(source, written),
		otherListMarker: l.flags[index]&blockOtherListMarker != 0,
		bareEmptyCode:   l.carryBareEmptyCode,
		spanBudget:      maxSpanCells,
	}
	if !isList(written) && labels.longestRuneCount == 0 {
		return carryUnitOf(index, written, source, r, own), true
	}
	if index > 0 {
		// The separator gives every backward-looking inline writer the context it has in the
		// whole document (renderCarryVariant).
		r.b.WriteString("\n\n")
	}
	r.beginCarryBlock()
	r.block(written, "")
	if r.err != nil || r.spansCutShort || string(r.b.Bytes()[r.carryStart:]) != own {
		return nil, false
	}
	return carryUnitOf(index, written, source, r, own), true
}

// renderCarryVariant renders a static carry variant at layout recording time: a changed
// simple typed block, or a paragraph whose leading content U+FEFF changes spelling at byte zero.
// CarryStream never calls it. first selects the document's start rather than a later block.
func renderCarryVariant(node *Node, labels footnoteLabelSet, breakLineHTML map[*Node]bool, other, bare, first bool) (variant carryVariant) {
	defer recoverPanic(&variant, &variant.err, "rendering an approval carry block")
	var escapes []carryEscape
	r := &renderer{
		footnoteLabels:  labels,
		breakLineHTML:   breakLineHTML,
		otherListMarker: other,
		spanBudget:      maxSpanCells,
		bareEmptyCode:   bare,
	}
	if labels.longestRuneCount > 0 {
		r.carryEscapes = &escapes
	}
	// A later block's separator gives every backward-looking inline writer the context of a
	// whole document. At byte zero the writer spells a content U+FEFF as a reference, which can
	// also change the inline escapes chosen by read-back, so both spellings are recorded.
	if !first {
		r.b.WriteString("\n\n")
	}
	from := r.b.Len()
	r.block(node, "")
	variant.err, variant.blank = r.err, r.wroteBlankEmptyCode
	if r.spansCutShort {
		variant.err = &CarryWholeError{Cause: causeSpansPastTheBudget}
	}
	variant.text = slices.Clone(r.b.Bytes()[from:])
	for _, escape := range escapes {
		if escape.at >= from {
			escape.at -= from
			variant.escapes = append(variant.escapes, escape)
		}
	}
	return
}

// CarryAskNodes returns immutable agreement facts without reading a live block. A repeated id is
// refused exactly as a whole-tree ask walk refuses it, including the empty id, and a layout whose
// records are not measured (MeasureBlocks) answers nil and false too.
func (l *Layout) CarryAskNodes() (map[string]*Node, bool) {
	units, ok := l.carryUnits()
	if !ok {
		return nil, false
	}
	var nodes map[string]*Node
	for _, held := range units {
		for _, node := range held.unit.Nodes {
			if node.Ask == nil {
				continue
			}
			if _, repeated := nodes[node.ID]; repeated {
				return nil, false
			}
			if nodes == nil {
				nodes = make(map[string]*Node)
			}
			nodes[node.ID] = node.Ask
		}
	}
	return nodes, true
}

// carryPiece borrows either a substring of the original rendering or an immutable variant.
// Base ranges let neighbouring kept blocks coalesce, including their separators.
type carryPiece struct {
	text     string
	data     []byte
	from, to int
	base     bool
	flips    []uint32
}

func (p carryPiece) len() int { return len(p.text) + len(p.data) }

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
		if x.len() == 0 || y.len() == 0 {
			return x.len() == y.len()
		}
		n := min(x.len(), y.len())
		same := false
		switch {
		case x.data == nil && y.data == nil:
			same = x.text[:n] == y.text[:n]
		case x.data == nil:
			same = x.text[:n] == string(y.data[:n])
		case y.data == nil:
			same = string(x.data[:n]) == y.text[:n]
		default:
			same = bytes.Equal(x.data[:n], y.data[:n])
		}
		if !same {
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

func (c *carryCursor) window() carryPiece {
	for c.index < len(c.pieces) && c.offset == c.pieces[c.index].len() {
		c.index++
		c.offset = 0
		c.flip = 0
	}
	if c.index == len(c.pieces) {
		return carryPiece{}
	}
	p := c.pieces[c.index]
	end := p.len()
	if c.flip < len(p.flips) {
		at := int(p.flips[c.flip])
		if at == c.offset {
			return carryPiece{text: flippedCarryMarker(p.text[at])}
		}
		end = at
	}
	if p.data != nil {
		return carryPiece{data: p.data[c.offset:end]}
	}
	return carryPiece{text: p.text[c.offset:end]}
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
	for part := cursor.window(); part.len() > 0; part = cursor.window() {
		b.WriteString(part.text)
		b.Write(part.data)
		cursor.advance(part.len())
	}
	return b.String()
}

// closesFrontmatter scans the borrowed pieces with parseFrontmatterBlock's exact line rule:
// a later line of three hyphens followed only by spaces or tabs closes the opener.
func (s CarryStream) closesFrontmatter() bool {
	first, valid, hyphens := true, true, 0
	cursor := carryCursor{pieces: s.pieces}
	for part := cursor.window(); part.len() > 0; part = cursor.window() {
		for index := range part.len() {
			var value byte
			if part.data != nil {
				value = part.data[index]
			} else {
				value = part.text[index]
			}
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
		cursor.advance(part.len())
	}
	return !first && valid && hyphens == 3
}

func carryReferenceEscaped(labels footnoteLabelSet, label string) bool {
	return label != "" && len(label) <= 4*labels.longestRuneCount &&
		(!strings.Contains(label, "[") || labels.hasBracket) && labels.refersTo(label)
}

func (unit *CarryUnit) labelDirty(before, after footnoteLabelSet) bool {
	for _, label := range unit.Refs {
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
func (s *CarryStream) variant(data []byte) {
	if len(s.pieces) > 0 {
		s.pieces = append(s.pieces, carryPiece{text: "\n\n"})
	}
	s.pieces = append(s.pieces, carryPiece{data: data})
}

func (s *CarryStream) flipped(text string, from, to int, flips []uint32) {
	if len(s.pieces) > 0 {
		s.pieces = append(s.pieces, carryPiece{text: "\n\n"})
	}
	s.pieces = append(s.pieces, carryPiece{text: text[from:to], flips: flips})
}

func (s *CarryStream) patchedText(text string, from, to int, flips []uint32, escapes []carryEscape, labels footnoteLabelSet) {
	if len(s.pieces) > 0 {
		s.pieces = append(s.pieces, carryPiece{text: "\n\n"})
	}
	block := text[from:to]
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
				s.pieces = append(s.pieces, carryPiece{text: block[cursor:at]})
			}
			s.pieces = append(s.pieces, carryPiece{text: flippedCarryMarker(block[at])})
			cursor = at + 1
			fi++
		} else {
			at := escapes[ei].at
			if at > cursor {
				s.pieces = append(s.pieces, carryPiece{text: block[cursor:at]})
			}
			cursor = at + 1
			ei++
		}
	}
	if cursor < len(block) {
		s.pieces = append(s.pieces, carryPiece{text: block[cursor:]})
	}
}

func (s *CarryStream) patchedBytes(data []byte, escapes []carryEscape, labels footnoteLabelSet) {
	if len(s.pieces) > 0 {
		s.pieces = append(s.pieces, carryPiece{text: "\n\n"})
	}
	cursor := 0
	for _, escape := range escapes {
		if carryReferenceEscaped(labels, escape.label) {
			continue
		}
		if escape.at > cursor {
			s.pieces = append(s.pieces, carryPiece{data: data[cursor:escape.at]})
		}
		cursor = escape.at + 1
	}
	if cursor < len(data) {
		s.pieces = append(s.pieces, carryPiece{data: data[cursor:]})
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
// static variants (CarryUnit.V) and a record's attributes (carryRecord.attrs): an ask's readings
// and attributes bits, a decision's readings bit, or a check's gained marks. No node takes a mark
// bit beside one of the other two, so the two never share a slot.
func carrySlot(action uint8) int {
	return int(action&(actionReadings|actionAttributes) | action>>actionMarkShift&uint8(CheckSubjectMark|CheckProgramMark))
}

func carryActions(node CarryNode, opts CarryOptions) uint8 {
	if node.Ask != nil && opts.Mask&CarryAnswer != 0 && opts.ApproverAnswered[node.ID] {
		return actionDrop
	}
	var action uint8
	if opts.Mask&CarryReading != 0 && node.ClosesWithReadings && (node.Type == "decision" || opts.Answered[node.ID]) {
		action |= actionReadings
	}
	if opts.Mask&CarryAttributes != 0 && node.ServerAttrs {
		action |= actionAttributes
	}
	if opts.Mask&CarryCheckMarks != 0 && opts.Version && node.Marks != 0 {
		// An id the map does not hold gained nothing: its approved check held both marks, or
		// no approved check holds the id, which is not one that held no mark.
		if approved, held := opts.ApprovedMarks[node.ID]; held {
			action |= uint8(node.Marks&^approved) << actionMarkShift
		}
	}
	return action
}

func (unit *CarryUnit) vector(opts CarryOptions, removed map[string]struct{}) (string, bool, bool) {
	vector := make([]byte, len(unit.Nodes))
	took, drop := false, false
	for index, node := range unit.Nodes {
		if node.Parent >= 0 && vector[node.Parent]&actionDrop != 0 {
			vector[index] = actionDrop
			continue
		}
		action := carryActions(node, opts)
		vector[index] = action
		took = took || action != 0
		if action&actionDrop != 0 {
			for _, id := range node.DropIDs {
				removed[id] = struct{}{}
			}
			if index == 0 && unit.Root {
				drop = true
			}
		} else if action&actionReadings != 0 {
			for _, id := range node.ReadingIDs {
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
func (l *Layout) CarryStream(text string, offsets []BlockOffset, opts CarryOptions) (CarryStream, error) {
	stream := CarryStream{typed: opts.Typed, offsets: offsets}
	if l == nil || len(l.ends) == 0 {
		return stream, fmt.Errorf("carry has no layout")
	}
	if text != "" && len(text) != int(l.ends[len(l.ends)-1])+1 {
		return stream, fmt.Errorf("carry layout does not describe its rendering")
	}
	if l.carryWholeCause != "" {
		return stream, &CarryWholeError{Cause: l.carryWholeCause}
	}
	records := l.measuredRecords()
	switch {
	case records == nil:
		return stream, &CarryWholeError{Cause: causeBlocksNotMeasured}
	case records.carryCause != "":
		return stream, &CarryWholeError{Cause: records.carryCause}
	}
	units := records.carryUnits
	removed := make(map[string]struct{})
	var labels []string
	labelsChanged := false
	if opts.Mask&CarryAnswer != 0 {
		var drops []string
		for _, held := range units {
			for _, node := range held.unit.Nodes {
				if node.Ask == nil || !opts.ApproverAnswered[node.ID] {
					continue
				}
				ancestorDropped := false
				for parent := node.Parent; parent >= 0; parent = held.unit.Nodes[parent].Parent {
					if held.unit.Nodes[parent].Ask != nil && opts.ApproverAnswered[held.unit.Nodes[parent].ID] {
						ancestorDropped = true
						break
					}
				}
				if !ancestorDropped {
					drops = append(drops, node.Defs...)
				}
			}
		}
		if len(drops) > 0 {
			for _, held := range units {
				labels = append(labels, held.unit.Defs...)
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
		var unit *CarryUnit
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
		if unit != nil && unit.leading != nil && (index == 0) != (survivors == 1) {
			variant := unit.leading
			if variant.err != nil {
				return CarryStream{}, variant.err
			}
			if !dirty {
				stream.variant(variant.text)
			} else {
				stream.patchedBytes(variant.text, variant.escapes, escaped)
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
		case unit.Record != nil:
			selected := selectCarryRecord(unit.Record, key)
			if len(stream.pieces) > 0 {
				stream.pieces = append(stream.pieces, carryPiece{text: "\n\n"})
			}
			composer := carryComposer{
				context: renderer{bareEmptyCode: l.carryBareEmptyCode},
				stream:  &stream,
				labels:  escaped,
			}
			composer.compose(selected, "", other, false)
			if composer.err != nil {
				return CarryStream{}, composer.err
			}
		case unit.Simple && !flip:
			slot := 0
			if len(key) > 0 {
				slot = carrySlot(key[0])
			}
			if unit.Err[slot] != nil {
				return CarryStream{}, unit.Err[slot]
			}
			if unit.blank[slot] {
				return CarryStream{}, &CarryWholeError{Cause: causeBlankEmptyCode}
			}
			if unit.V[slot] == nil {
				if !dirty {
					stream.base(text, l.start(index), int(l.ends[index]))
				} else {
					stream.patchedText(text, l.start(index), int(l.ends[index]), nil, unit.Escapes, escaped)
				}
				continue
			}
			if !dirty {
				stream.variant(unit.V[slot])
			} else {
				stream.patchedBytes(unit.V[slot], unit.VEscapes[slot], escaped)
			}
		case !took && !unit.FlipOpaque:
			if flip && !dirty {
				stream.flipped(text, l.start(index), int(l.ends[index]), unit.Flip)
			} else {
				var flips []uint32
				if flip {
					flips = unit.Flip
				}
				stream.patchedText(text, l.start(index), int(l.ends[index]), flips, unit.Escapes, escaped)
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
	if firstIndex >= 0 {
		for _, held := range units {
			if int(held.block) != firstIndex {
				continue
			}
			if held.unit.Rule {
				// The first-rule rewrite is three bytes; its front-matter test scans the
				// borrowed pieces without assembling another document string.
				first := stream.pieces[0]
				stream.pieces[0] = carryPiece{text: "---"}
				if first.len() > 3 {
					if first.data != nil {
						first.data = first.data[3:]
					} else {
						first.text = first.text[3:]
					}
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

// NeutralCarry applies the same four pure transforms used by the whole-tree carry oracle.
func NeutralCarry(tree *Node, opts CarryOptions) (*Node, bool) {
	took := false
	apply := func(next *Node, changed bool) { tree = next; took = took || changed }
	if opts.Mask&CarryAnswer != 0 {
		apply(CutCarryBlocks(tree, func(n *Node) bool { return TypeWaitsOnPerson(n.Type) && opts.ApproverAnswered[n.ID()] }, true))
	}
	if opts.Mask&CarryReading != 0 {
		apply(WithoutCarryReadings(tree, opts.Answered))
	}
	if opts.Mask&CarryAttributes != 0 {
		apply(WithoutCarryAskAttributes(tree))
	}
	if opts.Mask&CarryCheckMarks != 0 && opts.Version {
		apply(WithoutCarryCheckMarks(tree, opts.ApprovedMarks))
	}
	return tree, took
}

func changeCarryBlocks(tree *Node, change func(*Node) (*Node, bool)) (*Node, bool) {
	node, changed := change(tree)
	var children []*Node
	if tree.Type != "text" {
		for index, child := range node.Children {
			next, took := changeCarryBlocks(child, change)
			if !took {
				continue
			}
			if children == nil {
				children = slices.Clone(node.Children)
			}
			children[index] = next
		}
	}
	if children == nil {
		return node, changed
	}
	if !changed {
		copied := *node
		node = &copied
	}
	node.Children = children
	return node, true
}

// WithoutCarryAskAttributes removes the server-owned attributes declared by each ask's schema.
func WithoutCarryAskAttributes(tree *Node) (*Node, bool) {
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if !TypeWaitsOnPerson(node.Type) {
			return node, false
		}
		var attrs BlockValues
		for _, name := range ServerAttributes(node.Type) {
			if _, held := node.Attrs.Block[name]; held {
				if attrs == nil {
					attrs = maps.Clone(node.Attrs.Block)
				}
				delete(attrs, name)
			}
		}
		if attrs == nil {
			return node, false
		}
		copied := *node
		copied.Attrs.Block = attrs
		return &copied, true
	})
}

// WithoutCarryCheckMarks takes off each mark of a check block that the approved check block of
// the same id lacked (CarryOptions.ApprovedMarks), and whether it took any off. A block whose id
// approved does not hold keeps every mark, as does each mark its approved block held.
func WithoutCarryCheckMarks(tree *Node, approved map[string]CheckMarks) (*Node, bool) {
	if len(approved) == 0 {
		return tree, false
	}
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if node.Type != "check" {
			return node, false
		}
		earlier, held := approved[node.ID()]
		if !held {
			return node, false
		}
		gained := CheckMarksOf(node) &^ earlier
		if gained == 0 {
			return node, false
		}
		copied := *node
		copied.Attrs.Block = maps.Clone(node.Attrs.Block)
		withoutCheckMarks(CheckOf(&copied), gained)
		return &copied, true
	})
}

// WithoutCarryReadings strips trailing admitted readings of decisions and answered asks.
func WithoutCarryReadings(tree *Node, answered map[string]bool) (*Node, bool) {
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if node.Type != "decision" && (!TypeWaitsOnPerson(node.Type) || !answered[node.ID()]) {
			return node, false
		}
		content, readings := TypedContent(node)
		if len(readings) == 0 {
			return node, false
		}
		copied := *node
		copied.Children = slices.Clip(content)
		return &copied, true
	})
}

// CutCarryBlocks drops selected descendants, copying only changed paths. fill gives an emptied
// container the paragraph both readers supply, so the resulting tree remains renderable.
func CutCarryBlocks(tree *Node, drop func(*Node) bool, fill bool) (*Node, bool) {
	if tree.Type == "text" || len(tree.Children) == 0 {
		return tree, false
	}
	var children []*Node
	took := false
	for index, child := range tree.Children {
		if drop(child) {
			if children == nil {
				children = slices.Clone(tree.Children[:index])
				if children == nil {
					children = make([]*Node, 0, len(tree.Children))
				}
			}
			took = true
			continue
		}
		next, below := CutCarryBlocks(child, drop, fill)
		if below && children == nil {
			children = make([]*Node, index, len(tree.Children))
			copy(children, tree.Children[:index])
		}
		if children != nil {
			children = append(children, next)
		}
		took = took || below
	}
	if !took {
		return tree, false
	}
	if fill && len(children) == 0 {
		children = []*Node{{Type: "paragraph"}}
	}
	copied := *tree
	copied.Children = children
	return &copied, true
}
