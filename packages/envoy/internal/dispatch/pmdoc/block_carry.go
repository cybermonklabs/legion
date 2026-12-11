package pmdoc

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	Unmarked                   map[string]struct{}
	// Typed may supply the approved version's recorded ids. The stream only borrows this map.
	Typed   map[string]struct{}
	Version bool
}

// CarryNode records agreement inputs and the identities removed by each action. Ask is a compact
// wording tree: paragraph text and each option's first child, with shallow-cloned attributes.
// It is not a retained subtree, and is never used for rendering.
type CarryNode struct {
	ID, Type                                string
	Parent                                  int
	Attrs                                   Attrs
	Ask                                     *Node
	ClosesWithReadings, ServerAttrs, Marked bool
	DropIDs, ReadingIDs, Defs               []string
	// AdmittedReadings keeps only the direct trailing reading ids, as written. The typed-node
	// index normalises those ids itself; ReadingIDs also includes typed descendants for carry.
	AdmittedReadings []string
}

type carryVariant struct {
	text  []byte
	err   error
	blank bool
}

// ExactCarryCache holds exact block renderings, not hashes. Kept blocks share the cache across
// layouts; the lock also makes the first render of a complex vector run once.
type ExactCarryCache struct {
	mu     sync.Mutex
	values map[string]carryVariant
}

// CarryUnit is the sparse render-time record of one top-level block. Simple typed blocks have
// all their static variants ready before a verdict. Only complex units, label-sensitive blocks
// and lists whose rule character depends on the marker retain a node.
type CarryUnit struct {
	Nodes      []CarryNode
	Simple     bool
	Root       bool
	Defs       []string
	V          [4][]byte
	Err        [4]error
	Node       *Node
	Refs       []string
	Flip       []uint32
	FlipOpaque bool
	Rule       bool
	blank      [4]bool
	memo       ExactCarryCache
}

type blockCarryUnit struct {
	block int32
	unit  *CarryUnit
}

// CarryWholeError requests one of the renderer's existing whole-document paths. A caller must
// not use a sparse tree for that path.
type CarryWholeError struct{ Cause string }

func (e *CarryWholeError) Error() string { return "carry needs the whole rendering: " + e.Cause }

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

func carryNodes(node *Node, parent int, into []CarryNode) []CarryNode {
	if TypeWaitsOnPerson(node.Type) || node.Type == "decision" || node.Type == "check" {
		_, readings := TypedContent(node)
		fact := CarryNode{ID: node.ID(), Type: node.Type, Parent: parent, Attrs: node.Attrs,
			ClosesWithReadings: len(readings) > 0, Marked: node.Type == "check" && checkMarked(node)}
		fact.Attrs.Block = maps.Clone(node.Attrs.Block)
		if TypeWaitsOnPerson(node.Type) {
			fact.Ask = carryAskFacts(node)
			fact.Ask.Attrs = fact.Attrs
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
	if isTextblock(node.Type) {
		return into
	}
	for _, child := range node.Children {
		into = carryNodes(child, parent, into)
	}
	return into
}

// TypedFactsTree supplies the typed-node index's inputs in document preorder without reading
// live blocks: decision attributes, ask wording for copied-answer matching, and each holder's
// direct trailing readings. Attributes and wording are borrowed immutable render records.
// This synthetic tree is for fact extraction only, not rendering or schema validation.
func (l *Layout) TypedFactsTree() *Node {
	holders, readings := 0, 0
	for _, block := range l.carryUnits {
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
	for _, block := range l.carryUnits {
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
	return tree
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

func carryHasBracket(node *Node) bool {
	if node.Type == "text" {
		return strings.ContainsRune(node.Text, '[')
	}
	for _, child := range node.Children {
		if carryHasBracket(child) {
			return true
		}
	}
	return false
}

func carryRefs(node *Node, refs []string) []string {
	// A textblock's complete text also catches a reference split across differently marked runs.
	if isTextblock(node.Type) {
		if !carryHasBracket(node) {
			return refs
		}
		text := TextContent(node)
		for {
			at := strings.Index(text, "[^")
			if at < 0 {
				return refs
			}
			text = text[at+2:]
			end := strings.IndexByte(text, ']')
			if end < 0 {
				return refs
			}
			refs = append(refs, strings.Clone(text[:end]))
		}
	}
	for _, child := range node.Children {
		refs = carryRefs(child, refs)
	}
	return refs
}

func (l *Layout) recordCarryUnit(index int, block *Node, r *renderer, own []byte) {
	nodes, defs := carryNodes(block, -1, nil), carryDefinitions(block)
	var refs []string
	if r.footnoteLabels.longestRuneCount > 0 {
		refs = carryRefs(block, nil)
	}
	if len(nodes) == 0 && len(defs) == 0 && len(refs) == 0 && len(r.carryFlips) == 0 && block.Type != "hr" {
		return
	}
	root := len(nodes) > 0 && nodes[0].ID == block.ID() && nodes[0].Type == block.Type
	unit := &CarryUnit{Nodes: nodes, Defs: defs, Refs: refs, Rule: block.Type == "hr", Root: root,
		Simple: root && len(nodes) == 1, Flip: slices.Clone(r.carryFlips), FlipOpaque: r.carryOpaque}
	if len(unit.Nodes) > 0 && !unit.Simple || len(unit.Refs) > 0 || unit.FlipOpaque {
		unit.Node = block
	}
	if unit.Simple {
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
			case block.Type == "check" && slot == 1:
				opts.Mask, opts.Version, opts.Unmarked = CarryCheckMarks, true, map[string]struct{}{block.ID(): {}}
			default:
				continue
			}
			next, took := NeutralCarry(&Node{Type: "doc", Children: []*Node{block}}, opts)
			if !took {
				continue
			}
			variant := renderCarryBlock(next.Children[0], r.footnoteLabels, r.otherListMarker, r.bareEmptyCode)
			unit.Err[slot], unit.blank[slot] = variant.err, variant.blank
			if !bytes.Equal(variant.text, own) {
				unit.V[slot] = variant.text
			}
		}
	}
	l.carryUnits = append(l.carryUnits, blockCarryUnit{block: int32(index), unit: unit})
}

func renderCarryBlock(node *Node, labels footnoteLabelSet, other, bare bool) (variant carryVariant) {
	defer recoverPanic(&variant, &variant.err, "rendering an approval carry block")
	// The separator gives every backward-looking inline writer the same context as a whole
	// document. No byte before that separator can affect the block (Layout.Splice).
	r := &renderer{footnoteLabels: labels, otherListMarker: other, spanBudget: maxSpanCells, bareEmptyCode: bare}
	r.b.WriteString("\n\n")
	written := asWritten(node)
	r.breakLineHTML = htmlOnBreakLines(node, written)
	r.block(written, "")
	variant.err, variant.blank = r.err, r.wroteBlankEmptyCode
	if r.spansCutShort {
		variant.err = &CarryWholeError{Cause: causeSpansPastTheBudget}
	}
	variant.text = slices.Clone(r.b.Bytes()[2:])
	return
}

// CarryAskNodes returns immutable agreement facts without reading a live block. A repeated id is
// refused exactly as a whole-tree ask walk refuses it, including the empty id.
func (l *Layout) CarryAskNodes() (map[string]*Node, bool) {
	var nodes map[string]*Node
	if l == nil {
		return nil, false
	}
	for _, held := range l.carryUnits {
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

func carryActions(node CarryNode, opts CarryOptions) uint8 {
	if node.Ask != nil && opts.Mask&CarryAnswer != 0 && opts.ApproverAnswered[node.ID] {
		return 8
	}
	var action uint8
	if opts.Mask&CarryReading != 0 && node.ClosesWithReadings && (node.Type == "decision" || opts.Answered[node.ID]) {
		action |= 1
	}
	if opts.Mask&CarryAttributes != 0 && node.ServerAttrs {
		action |= 2
	}
	if opts.Mask&CarryCheckMarks != 0 && opts.Version && node.Marked {
		if _, held := opts.Unmarked[node.ID]; held {
			action |= 4
		}
	}
	return action
}

func (unit *CarryUnit) vector(opts CarryOptions, removed map[string]struct{}) (string, bool, bool) {
	vector := make([]byte, len(unit.Nodes))
	took, drop := false, false
	for index, node := range unit.Nodes {
		if node.Parent >= 0 && vector[node.Parent]&8 != 0 {
			vector[index] = 8
			continue
		}
		action := carryActions(node, opts)
		vector[index] = action
		took = took || action != 0
		if action&8 != 0 {
			for _, id := range node.DropIDs {
				removed[id] = struct{}{}
			}
			if index == 0 && unit.Root {
				drop = true
			}
		} else if action&1 != 0 {
			for _, id := range node.ReadingIDs {
				removed[id] = struct{}{}
			}
		}
	}
	return string(vector), took, drop
}

func (unit *CarryUnit) rendered(key string, opts CarryOptions, labels footnoteLabelSet, other, bare bool) carryVariant {
	unit.memo.mu.Lock()
	defer unit.memo.mu.Unlock()
	if value, held := unit.memo.values[key]; held {
		return value
	}
	tree, _ := NeutralCarry(&Node{Type: "doc", Children: []*Node{unit.Node}}, opts)
	value := renderCarryBlock(tree.Children[0], labels, other, bare)
	if unit.memo.values == nil {
		unit.memo.values = make(map[string]carryVariant)
	}
	unit.memo.values[key] = value
	return value
}

// CarryStream selects static variants and exact memoised complex renderings. It never reads a
// Yjs block and never renders a whole tree. The only document-wide work is scanning records and
// comparing the output bytes. The offsets supply typed ids even when the live tree is sparse.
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
	removed := make(map[string]struct{})
	var labels []string
	labelKey := ""
	if opts.Mask&CarryAnswer != 0 {
		var drops []string
		for _, held := range l.carryUnits {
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
			for _, held := range l.carryUnits {
				labels = append(labels, held.unit.Defs...)
			}
			for _, drop := range drops {
				if at := slices.Index(labels, drop); at >= 0 {
					labels = slices.Delete(labels, at, at+1)
				}
			}
			keyLabels := slices.Clone(labels)
			slices.Sort(keyLabels)
			labelKey = "L"
			for _, label := range keyLabels {
				labelKey += strconv.Itoa(len(label)) + ":" + label
			}
		}
	}
	escaped := l.footnotes.set
	if labelKey != "" {
		escaped = footnoteLabelsOf(labels)
	}
	var markers listMarkers
	at, survivors, firstIndex := 0, 0, -1
	browserDrops := false
	for index, flags := range l.flags {
		var unit *CarryUnit
		if at < len(l.carryUnits) && int(l.carryUnits[at].block) == index {
			unit = l.carryUnits[at].unit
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
		dirty := unit != nil && labelKey != "" && unit.labelDirty(l.footnotes.set, escaped)
		if !took && !flip && !dirty {
			stream.base(text, l.start(index), int(l.ends[index]))
			continue
		}
		if unit == nil {
			return CarryStream{}, fmt.Errorf("carry lacks a changed block's record")
		}
		var variant carryVariant
		switch {
		case unit.Simple && !dirty && !flip:
			slot := 0
			if len(key) > 0 {
				slot = int(key[0] & 3)
				if key[0]&4 != 0 {
					slot = 1
				}
			}
			variant = carryVariant{text: unit.V[slot], err: unit.Err[slot], blank: unit.blank[slot]}
			if variant.text == nil && variant.err == nil {
				stream.base(text, l.start(index), int(l.ends[index]))
				continue
			}
		case !took && flip && !dirty && !unit.FlipOpaque:
			stream.flipped(text, l.start(index), int(l.ends[index]), unit.Flip)
			continue
		default:
			variant = unit.rendered(key+"/"+strconv.FormatBool(other)+"/"+labelKey, opts, escaped, other, l.carryBareEmptyCode)
		}
		if variant.err != nil {
			return CarryStream{}, variant.err
		}
		if variant.blank {
			return CarryStream{}, &CarryWholeError{Cause: causeBlankEmptyCode}
		}
		stream.variant(variant.text)
	}
	stream.removed = removed
	if survivors == 0 || survivors == 1 && l.flags[firstIndex]&blockEmptyParagraph != 0 {
		stream.pieces = nil
		return stream, nil
	}
	stream.pieces = append(stream.pieces, carryPiece{text: "\n"})
	if firstIndex >= 0 {
		for _, held := range l.carryUnits {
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
		apply(WithoutCarryCheckMarks(tree, opts.Unmarked))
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

// WithoutCarryCheckMarks removes gained marks only from checks whose approved block held neither.
func WithoutCarryCheckMarks(tree *Node, unmarked map[string]struct{}) (*Node, bool) {
	if len(unmarked) == 0 {
		return tree, false
	}
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if node.Type != "check" || !checkMarked(node) {
			return node, false
		}
		if _, held := unmarked[node.ID()]; !held {
			return node, false
		}
		copied := *node
		copied.Attrs.Block = maps.Clone(node.Attrs.Block)
		view := CheckOf(&copied)
		view.ClearSubject()
		view.ClearProgram()
		return &copied, true
	})
}

// WithoutCarryReadings strips trailing admitted readings of decisions and answered asks.
func WithoutCarryReadings(tree *Node, answered map[string]bool) (*Node, bool) {
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if node.Type != "decision" && !(TypeWaitsOnPerson(node.Type) && answered[node.ID()]) {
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
