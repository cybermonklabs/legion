package pmdoc

import (
	"slices"
	"strconv"
	"strings"
)

// carryHead describes syntax before a leaf's first byte, not document content. Each container
// adds its opening syntax or starts a line at its prefix.
type carryHead struct {
	line, footnote       string
	footnoteAt, checkbox int
}

func (h carryHead) syntax(text string) carryHead {
	if at := strings.LastIndexByte(text, '\n'); at >= 0 {
		return carryHead{line: text[at+1:]}
	}
	h.line += text
	return h
}

func appendUniqueHead(into []carryHead, head carryHead) []carryHead {
	if !slices.Contains(into, head) {
		into = append(into, head)
	}
	return into
}

type carryEscape struct {
	at    int
	label string
}

// carryLeaf is a record's leaf written after one of the line starts it can follow (head), once
// for each slot of its context: a typed block around it fenced with three colons (1) and an empty
// code block written with its fences alone (2).
type carryLeaf struct {
	head     carryHead
	writings [4]carryWriting
}

func (r *renderer) carryEscapeFrom(from int) int {
	if r.carryEscapes == nil {
		return 0
	}
	if at := slices.IndexFunc(*r.carryEscapes, func(e carryEscape) bool { return e.at >= from }); at >= 0 {
		return at
	}
	return len(*r.carryEscapes)
}

func (r *renderer) cutCarryEscapes(from int) {
	if r.carryEscapes != nil {
		*r.carryEscapes = (*r.carryEscapes)[:r.carryEscapeFrom(from)]
	}
}

// recordCarryEscape records, while a carry unit is read off a writing (carryEscapes), the backslash
// writeInlineText writes before the `[` at byteOffset of value, the text whose segment starts at
// segmentStart, where it escapes that bracket only because the document defines the footnote
// label the reference after it names: a carry that drops the label's definition drops the
// backslash.
func (r *renderer) recordCarryEscape(value string, byteOffset, segmentStart int, context *escapeContext) {
	if r.carryEscapes == nil || value[byteOffset] != '[' || len(context.footnoteLabels.keys) == 0 {
		return
	}
	without := *context
	without.footnoteLabels = footnoteLabelSet{}
	if needsInlineEscape(value, byteOffset, '[', without) {
		return
	}
	end := strings.IndexByte(value[byteOffset+2:], ']') + byteOffset + 2
	*r.carryEscapes = append(*r.carryEscapes, carryEscape{
		at: r.b.Len() + byteOffset - segmentStart, label: strings.Clone(value[byteOffset+2 : end]),
	})
}

// shiftCarryEscapes moves by bytes each recorded escape past after, as shiftOffsets moves the
// inline run's other offsets.
func (r *renderer) shiftCarryEscapes(after, by int) {
	if r.carryEscapes == nil {
		return
	}
	for i := range *r.carryEscapes {
		if (*r.carryEscapes)[i].at > after {
			(*r.carryEscapes)[i].at += by
		}
	}
}

// noteCarryListLine marks the top-level list whose item is being recorded (carryRecording) as one
// whose markers cannot flip (carryUnit.flipOpaque) where the item's text holds a `-` or `*` as a
// line start on its marker's line (holdLineStart), which reads otherwise beside the other marker.
func (r *renderer) noteCarryListLine(char rune, position *inlinePosition) {
	if r.carryRecording && len(r.scopes) == 1 && r.scopes[0].node.renderType() == "list_item" && !position.afterLine && (char == '-' || char == '*') {
		r.carryOpaque = true
	}
}

// recordCarryMarker records, while a top-level list is recorded (carryRecording), the offset of
// the character of item's marker that the other marker changes (carryUnit.flip), and marks the
// list as one whose markers cannot flip where item writes a rule on its marker's line, which the
// marker spells (renderer.list).
func (r *renderer) recordCarryMarker(item *Node, marker string) {
	if !r.carryRecording || len(r.scopes) != 0 {
		return
	}
	r.carryFlips = append(r.carryFlips, uint32(r.b.Len()-r.carryStart+len(marker)-2))
	if opensWithUnwrittenParagraph(item) && item.Children[1].Type == "hr" {
		r.carryOpaque = true
	}
}

// carryRecord keeps container facts and already-written leaf spellings. No record holds an
// original node, inline content, a transformed document, or a cache indexed by carry options.
// A typed record's attrs and attrErr hold its opening's attributes for each carrySlot.
type carryRecord struct {
	typ                                 string
	children                            []*carryRecord
	count, fact, order, level, column   int
	spread, hardBreak, emptyCode, typed bool
	paragraphFirst                      bool
	checkbox, definition                string
	attrs                               [4]string
	attrErr                             [4]error
	leaves                              []carryLeaf
	codeColons                          *[4][4]int
}

type carrySelection struct {
	record   *carryRecord
	children []*carrySelection
	action   uint8
	fence    int
}

func (n *carrySelection) renderType() string { return n.record.typ }
func (n *carrySelection) renderLen() int {
	if n.record.children != nil {
		return len(n.children)
	}
	return n.record.count
}
func (n *carrySelection) renderChild(i int) renderNode { return n.children[i] }
func (n *carrySelection) renderSpread() bool           { return n.record.spread }
func (n *carrySelection) renderOrder() int             { return n.record.order }
func (n *carrySelection) renderHardBreak() bool        { return n.record.hardBreak }
func (n *carrySelection) renderLevel() int             { return n.record.level }

var carryEmptyRecord = carryRecord{typ: "paragraph", fact: -1}
var carryEmptySelection = carrySelection{record: &carryEmptyRecord}

// selectCarryRecord applies the recorded action vector in NeutralCarry order:
// CutCarryBlocks (filling emptied containers) followed by WithoutCarryReadings.
func selectCarryRecord(record *carryRecord, actions string) *carrySelection {
	return active.Load().selectCarryRecord(record, actions)
}

func (m *compiledManifest) selectCarryRecord(record *carryRecord, actions string) *carrySelection {
	selected := &carrySelection{record: record}
	if record.fact >= 0 {
		selected.action = actions[record.fact]
		if selected.action&actionDrop != 0 {
			return nil
		}
	}
	if record.children != nil {
		selected.children = make([]*carrySelection, 0, len(record.children))
		for _, child := range record.children {
			if next := m.selectCarryRecord(child, actions); next != nil {
				selected.children = append(selected.children, next)
			}
		}
		if len(record.children) > 0 && len(selected.children) == 0 {
			selected.children = append(selected.children, &carryEmptySelection)
		}
		if selected.action&actionReadings != 0 {
			end := len(selected.children)
			for end > 0 && m.admitted[record.typ][selected.children[end-1].record.typ] {
				end--
			}
			selected.children = selected.children[:end]
		}
	}
	if record.typed {
		selected.fence = max(3, selected.closingColons(record.column, record.column)+1)
	}
	return selected
}

// closingColons uses the renderer's column/reach rule. Code lines were reduced to their four
// possible tab alignments at recording time; a surviving typed child supplies its own maximum.
func (n *carrySelection) closingColons(column, at int) int {
	longest := 0
	for _, child := range n.children {
		r := child.record
		if at-column > 3 {
			continue
		}
		switch {
		case r.typed:
			longest = max(longest, child.fence)
		case r.typ == "code_block":
			if r.codeColons != nil {
				longest = max(longest, r.codeColons[column%4][at-column])
			}
		case r.typ == "blockquote", r.typ == "footnote_definition":
			// Quoted lines and indented definitions cannot close an enclosing typed block.
		case r.typ == "bullet_list", r.typ == "ordered_list":
			for index, item := range child.children {
				marker := 2
				if r.typ == "ordered_list" {
					marker = len(strconv.Itoa(r.order+index)) + 2
				}
				longest = max(longest, item.closingColons(column, at+marker))
			}
		default:
			longest = max(longest, child.closingColons(column, at))
		}
	}
	return longest
}

func recordCarryLeaf(node *Node, context *renderer, prefix string, head carryHead, three, bare bool) carryWriting {
	r := &renderer{
		manifest:       context.manifest,
		footnoteLabels: context.footnoteLabels,
		spanBudget:     maxSpanCells,
		bareEmptyCode:  bare,
		breakLineHTML:  context.breakLineHTML,
		scopes:         slices.Clone(context.scopes),
	}
	for i := range r.scopes {
		if typed := r.scopes[i].typed; typed != nil {
			copied := *typed
			copied.colons = 4
			if three {
				copied.colons = 3
			}
			r.scopes[i].typed = &copied
		}
		if node.Type == "code_block" {
			r.scopes[i].listReadsLoose = true
		}
	}
	r.b.WriteString("\n\n" + head.line)
	if head.footnote != "" {
		r.footnoteLineAt, r.footnoteLabel = 2+head.footnoteAt, head.footnote
	}
	if head.checkbox > 0 {
		r.checkboxEnd = 2 + head.checkbox
	}
	return writeCarryBlock(r, node, prefix)
}

// neutralTypedAttrs renders node's typed attributes as a carry case leaves them: an ask's without
// its server-owned attributes, or a check's without marks, the ones it gained.
func neutralTypedAttrs(node *Node, typ BlockTypeSchema, marks CheckMarks) (string, error) {
	return active.Load().neutralTypedAttrs(node, typ, marks)
}

func (m *compiledManifest) neutralTypedAttrs(node *Node, typ BlockTypeSchema, marks CheckMarks) (string, error) {
	switch {
	case m.waitingTypes[node.Type]:
		node, _ = m.withoutServerAttributes(node)
	case node.Type == "check" && marks != 0:
		node = WithoutGainedCheckMarks(node, marks)
	}
	out, _, err := m.renderTypedAttributes(node, typ)
	return out, err
}

func leafNeedsThreeSlot(node *Node, context *renderer, prefix string) bool {
	if node.Type != "paragraph" && node.Type != "heading" {
		return false
	}
	typed := context.scope().typed
	return typed != nil && typed.prefix != prefix && typedFenceReach(typed.prefix, prefix)
}

func leafNeedsBareSlot(node *Node, context *renderer) bool {
	if node.Type != "code_block" || !emptyCode(node) {
		return false
	}
	typed := false
	for index := len(context.scopes) - 1; index >= 0; index-- {
		switch context.scopes[index].node.renderType() {
		case "blockquote", "footnote_definition":
			return false
		case "list_item":
			if !typed {
				continue
			}
			return context.scopes[index].node.renderSpread()
		default:
			typed = true
		}
	}
	return false
}

func buildCarryRecord(node *Node, context *renderer, prefix string, heads []carryHead, canFlip, otherMarker bool, fact *int, refs *[]string) *carryRecord {
	r := &carryRecord{typ: node.Type, count: len(node.Children), fact: -1, column: len(prefix)}
	if context.manifest.carryFact(node.Type) {
		r.fact = *fact
		*fact++
	}
	r.spread, r.order = listSpread(node).Value(), IntOr(attrsOf[OrderedListAttrs](node.Attrs.Core).Order, 1)
	r.level, r.hardBreak = HeadingLevel(node), holdsHardBreak(node.Children)
	typ, isTyped := context.manifest.typedBlock(node.Type)
	r.typed = isTyped
	r.paragraphFirst = context.manifest.opensWithAParagraph(node.Type)
	if isTyped {
		r.attrs[0], _, r.attrErr[0] = context.manifest.renderTypedAttributes(node, typ)
		for slot := 1; slot < len(r.attrs); slot++ {
			r.attrs[slot], r.attrErr[slot] = r.attrs[0], r.attrErr[0]
		}
		switch {
		case context.manifest.waitingTypes[node.Type]:
			attributes, both := carrySlot(actionAttributes), carrySlot(actionReadings|actionAttributes)
			r.attrs[attributes], r.attrErr[attributes] = context.manifest.neutralTypedAttrs(node, typ, 0)
			r.attrs[both], r.attrErr[both] = r.attrs[attributes], r.attrErr[attributes]
		case node.Type == "check":
			// Only marks the check holds can be gained, so a slot naming another is never selected.
			held := CheckMarksOf(node)
			for gained := CheckSubjectMark; gained <= CheckSubjectMark|CheckProgramMark; gained++ {
				if gained&^held == 0 {
					slot := carrySlot(uint8(gained) << actionMarkShift)
					r.attrs[slot], r.attrErr[slot] = context.manifest.neutralTypedAttrs(node, typ, gained)
				}
			}
		}
	}
	container := isTyped || node.Type == "blockquote" || node.Type == "footnote_definition" || isList(node) || node.Type == "list_item"
	if !container {
		if node.Type == "hr" || node.Type == "paragraph" && len(node.Children) == 0 {
			return r
		}
		r.emptyCode = node.Type == "code_block" && emptyCode(node)
		if node.Type == "code_block" {
			for _, text := range node.Children {
				for line := range strings.SplitSeq(text.Text, "\n") {
					colons := fenceColons(line)
					if colons < 3 {
						continue
					}
					for column := range 4 {
						for delta := range 4 {
							if textColumn(line, column+delta)-column <= 3 {
								if r.codeColons == nil {
									r.codeColons = new([4][4]int)
								}
								r.codeColons[column][delta] = max(r.codeColons[column][delta], colons)
							}
						}
					}
				}
			}
		}
		needThree := leafNeedsThreeSlot(node, context, prefix)
		needBare := leafNeedsBareSlot(node, context)
		for _, head := range heads {
			leaf := carryLeaf{head: head}
			leaf.writings[0] = recordCarryLeaf(node, context, prefix, head, false, false)
			if needThree {
				leaf.writings[1] = recordCarryLeaf(node, context, prefix, head, true, false)
			} else {
				leaf.writings[1] = leaf.writings[0]
			}
			if needBare {
				leaf.writings[2] = recordCarryLeaf(node, context, prefix, head, false, true)
				if needThree {
					leaf.writings[3] = recordCarryLeaf(node, context, prefix, head, true, true)
				} else {
					leaf.writings[3] = leaf.writings[2]
				}
			} else {
				leaf.writings[2] = leaf.writings[0]
				leaf.writings[3] = leaf.writings[1]
			}
			for _, escape := range leaf.writings[0].escapes {
				*refs = appendUniqueRef(*refs, escape.label)
			}
			if needThree {
				for _, escape := range leaf.writings[1].escapes {
					*refs = appendUniqueRef(*refs, escape.label)
				}
			}
			r.leaves = append(r.leaves, leaf)
		}
		return r
	}
	r.children = make([]*carryRecord, 0, len(node.Children))
	switch {
	case isList(node):
		ordered := node.Type == "ordered_list"
		loose := loosenessReadsSpread(node)
		for index, item := range node.Children {
			num := orderedListNumber(r.order, index)
			m0 := listItemMarker(ordered, num, otherMarker)
			var itemHeads []carryHead
			if index == 0 {
				for _, h := range heads {
					itemHeads = appendUniqueHead(itemHeads, h.syntax(m0))
				}
				if canFlip {
					m1 := listItemMarker(ordered, num, !otherMarker)
					for _, h := range heads {
						itemHeads = appendUniqueHead(itemHeads, h.syntax(m1))
					}
				}
			} else {
				itemHeads = appendUniqueHead(itemHeads, carryHead{line: prefix + m0})
				if canFlip {
					m1 := listItemMarker(ordered, num, !otherMarker)
					itemHeads = appendUniqueHead(itemHeads, carryHead{line: prefix + m1})
				}
			}
			indent := prefix + strings.Repeat(" ", len(m0))
			context.enterItem(item, indent, loose)
			record := buildCarryRecord(item, context, indent, itemHeads, false, false, fact, refs)
			context.leave()
			r.children = append(r.children, record)
		}
		return r
	case node.Type == "list_item":
		if checked, held := attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get(); held && !opensWithEmptyParagraph(node) {
			r.checkbox = "[ ] "
			if checked {
				r.checkbox = "[x] "
			}
			nextHeads := make([]carryHead, len(heads))
			for i, h := range heads {
				h = h.syntax(r.checkbox)
				h.checkbox = len(h.line)
				nextHeads[i] = h
			}
			heads = nextHeads
		}
		otherMarkers := otherListMarkers(node.Children)
		skippedEmpty := opensWithUnwrittenParagraph(node)
		canBeFirst, seenDroppable := true, false
		for index, child := range node.Children {
			if skippedEmpty && index == 0 {
				r.children = append(r.children, &carryEmptyRecord)
				continue
			}
			var childHeads []carryHead
			if canBeFirst {
				childHeads = append(childHeads, heads...)
				if skippedEmpty && isList(child) {
					childHeads = appendUniqueHead(childHeads, carryHead{line: prefix})
				}
			}
			if index > 0 && (!skippedEmpty || index > 1) {
				childHeads = appendUniqueHead(childHeads, carryHead{line: prefix})
			}
			r.children = append(r.children, buildCarryRecord(child, context, prefix, childHeads, seenDroppable && isList(child), otherMarkers[index], fact, refs))
			if _, typed := context.manifest.typedBlock(child.Type); typed {
				seenDroppable = true
			} else {
				canBeFirst = false
			}
		}
		return r
	case node.Type == "blockquote":
		nextPrefix := prefix + "> "
		var quoteHeads []carryHead
		for _, h := range heads {
			quoteHeads = appendUniqueHead(quoteHeads, h.syntax("> "))
		}
		context.enter(node, nextPrefix)
		defer context.leave()
		otherMarkers := otherListMarkers(node.Children)
		canBeFirst, seenDroppable := true, false
		for index, child := range node.Children {
			var childHeads []carryHead
			if canBeFirst {
				childHeads = append(childHeads, quoteHeads...)
			}
			if index > 0 {
				childHeads = appendUniqueHead(childHeads, carryHead{line: nextPrefix})
			}
			r.children = append(r.children, buildCarryRecord(child, context, nextPrefix, childHeads, seenDroppable && isList(child), otherMarkers[index], fact, refs))
			if _, typed := context.manifest.typedBlock(child.Type); typed {
				seenDroppable = true
			} else {
				canBeFirst = false
			}
		}
		return r
	case node.Type == "footnote_definition":
		r.definition = escapeFootnoteLabel(attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value())
		nextPrefix := prefix + definitionIndent
		var defHeads []carryHead
		for _, h := range heads {
			h.footnoteAt, h.footnote = len(h.line), r.definition
			defHeads = appendUniqueHead(defHeads, h.syntax("[^"+r.definition+"]: "))
		}
		later := carryHead{line: nextPrefix}
		context.enter(node, nextPrefix)
		defer context.leave()
		otherMarkers := otherListMarkers(node.Children)
		canBeFirst, seenDroppable := true, false
		for index, child := range node.Children {
			var childHeads []carryHead
			if canBeFirst {
				childHeads = append(childHeads, defHeads...)
			}
			childHeads = appendUniqueHead(childHeads, later)
			r.children = append(r.children, buildCarryRecord(child, context, nextPrefix, childHeads, seenDroppable && isList(child), otherMarkers[index], fact, refs))
			if _, typed := context.manifest.typedBlock(child.Type); typed {
				seenDroppable = true
			} else {
				canBeFirst = false
			}
		}
		return r
	default:
		// Typed block: opening fence always ends with "\n" + prefix.
		childHeads := []carryHead{{line: prefix}}
		context.enterTyped(node, prefix, typedFence(node, len(prefix)))
		defer context.leave()
		otherMarkers := otherListMarkers(node.Children)
		seenDroppable := false
		for index, child := range node.Children {
			r.children = append(r.children, buildCarryRecord(child, context, prefix, childHeads, seenDroppable && isList(child), otherMarkers[index], fact, refs))
			if _, typed := context.manifest.typedBlock(child.Type); typed {
				seenDroppable = true
			}
		}
		return r
	}
}

func appendUniqueRef(refs []string, label string) []string {
	if !slices.Contains(refs, label) {
		refs = append(refs, label)
	}
	return refs
}

// carryComposer writes only recorded literals and structural syntax. The embedded context is
// used solely by the same pure spacing/scope queries as the renderer, never by block or inline
// rendering. There is no node and no renderer entry point reachable from a record.
type carryComposer struct {
	context renderer
	stream  *CarryStream
	labels  footnoteLabelSet
	head    carryHead
	err     error
}

func (c *carryComposer) syntax(text string) {
	if text == "" {
		return
	}
	c.stream.pieces = append(c.stream.pieces, carryPiece{text: text})
	c.head = c.head.syntax(text)
}

// writing appends a leaf's recorded writing (carryLeaf), whose line start the stream has just
// written, without the escapes the carried labels no longer call for (appendUnescaped).
func (c *carryComposer) writing(writing carryWriting) {
	if writing.err != nil {
		c.err = writing.err
		return
	}
	if writing.blank {
		c.err = &CarryWholeError{Cause: causeBlankEmptyCode}
		return
	}
	c.stream.appendUnescaped(writing.text, nil, writing.escapes, c.labels)
	c.head = carryHead{}
}

func (c *carryComposer) blocks(n *carrySelection, from int, prefix string) {
	var markers listMarkers
	for index := from; index < len(n.children); index++ {
		child := n.children[index]
		if index > from {
			previous := n.children[index-1]
			blanks := 1
			if isList(previous) {
				blanks, _ = c.context.blanksAfterList(previous, child)
			}
			c.syntax("\n" + strings.Repeat(strings.TrimRight(prefix, " ")+"\n", blanks) + prefix)
		}
		c.compose(child, prefix, markers.next(carryMarkerClass(child)), false)
	}
}

func carryMarkerClass(n *carrySelection) blockFlags {
	switch {
	case renderEmpty(n):
		return blockEmptyParagraph
	case n.record.typ == "bullet_list":
		return blockBulletList
	case n.record.typ == "ordered_list":
		return blockOrderedList
	}
	return 0
}

func (c *carryComposer) compose(n *carrySelection, prefix string, other, asterisk bool) {
	if c.err != nil {
		return
	}
	r, context := n.record, &c.context
	switch r.typ {
	case "hr":
		if asterisk {
			c.syntax("***")
		} else {
			c.syntax("---")
		}
	case "blockquote":
		c.syntax("> ")
		context.enter(n, prefix+"> ")
		c.blocks(n, 0, prefix+"> ")
		c.syntax(strings.Repeat("\n"+strings.TrimRight(prefix+"> ", " "), context.quotedListBlanks(renderLast(n), context.quoteEndsAtFence())))
		context.leave()
	case "bullet_list", "ordered_list":
		loose := loosenessReadsSpread(n)
		for index, item := range n.children {
			if index > 0 {
				previous := n.children[index-1]
				blanks := 0
				if context.definitionEndsItem(previous) {
					blanks = context.blanksAfterDefinitionItem(previous, item)
				} else {
					blanks = context.blanksAfterItem(n, previous)
				}
				c.syntax("\n" + strings.Repeat(strings.TrimRight(prefix, " ")+"\n", blanks) + prefix)
			}
			marker := listItemMarker(r.typ == "ordered_list", orderedListNumber(r.order, index), other)
			c.syntax(marker)
			if item.record.checkbox != "" && !opensWithEmptyParagraph(item) {
				c.syntax(item.record.checkbox)
				c.head.checkbox = len(c.head.line)
			}
			indent := prefix + strings.Repeat(" ", len(marker))
			// An empty first paragraph is written as nothing, with the next block on the marker's
			// line (renderer.list).
			from := 0
			if opensWithUnwrittenParagraph(item) {
				from = 1
			}
			context.enterItem(item, indent, loose)
			c.itemBlocks(item, from, item.record.spread, prefix, indent, from == 1 && marker != "* ")
			context.leave()
		}
	case "footnote_definition":
		c.head.footnoteAt, c.head.footnote = len(c.head.line), r.definition
		if context.definitionOpensOnALaterLine() {
			c.syntax("[^" + r.definition + "]:\n" + prefix + definitionIndent)
		} else {
			c.syntax("[^" + r.definition + "]: ")
		}
		tight := context.inTightItemBelowQuotes()
		context.enter(n, prefix+definitionIndent)
		if tight {
			c.itemBlocks(n, 0, false, prefix, prefix+definitionIndent, false)
		} else {
			c.blocks(n, 0, prefix+definitionIndent)
		}
		context.leave()
	default:
		if !r.typed {
			if r.typ == "paragraph" && r.count == 0 {
				return
			}
			slot := 0
			if typed := context.scope().typed; typed != nil && typed.colons == 3 {
				slot |= 1
			}
			if r.emptyCode && context.emptyCodeWrittenBare() {
				slot |= 2
			}
			for _, leaf := range r.leaves {
				if leaf.head == c.head {
					c.writing(leaf.writings[slot])
					return
				}
			}
			panic("carry leaf has no recorded structural context")
		}
		slot := carrySlot(n.action)
		if r.attrErr[slot] != nil {
			c.err = r.attrErr[slot]
			return
		}
		fence := strings.Repeat(":", n.fence)
		if holdsOnlyAnEmptyParagraph(n) && context.itemBelowQuotes() != nil && !itemWritesOnly(context.itemBelowQuotes(), n) {
			c.syntax(fence + r.typ + "{" + r.attrs[slot] + "}\n" + prefix + fence)
			return
		}
		c.syntax(fence + r.typ + "{" + r.attrs[slot] + "}\n" + prefix)
		tight := context.inTightItemBelowQuotes()
		from := 0
		if r.paragraphFirst && opensWithUnwrittenParagraph(n) {
			from = 1
		}
		context.enterTyped(n, prefix, n.fence)
		if tight {
			c.itemBlocks(n, from, false, prefix, prefix, false)
		} else {
			c.blocks(n, from, prefix)
		}
		c.syntax(strings.Repeat("\n"+strings.TrimRight(prefix, " "), context.quotedListBlanks(renderLast(n), true)))
		if !context.inFootnote() && !holdsOnlyAnEmptyParagraph(n) && itemWritesOnly(context.itemBelowQuotes(), n) {
			c.syntax("\n" + strings.TrimRight(prefix, " "))
		}
		context.leave()
		c.syntax("\n" + prefix + fence)
	}
}

func (c *carryComposer) itemBlocks(n *carrySelection, from int, spread bool, prefix, indent string, firstRule bool) {
	var markers listMarkers
	for index := from; index < len(n.children); index++ {
		child := n.children[index]
		afterParagraph := index > from && n.children[index-1].record.typ == "paragraph"
		if index > from {
			previous := n.children[index-1]
			blanks := c.context.itemSeparation(previous, child, spread, spreadElsewhere(n, from))
			c.syntax("\n" + strings.Repeat(strings.TrimRight(prefix, " ")+"\n", blanks) + indent)
			// The quote line renderer.itemBlocks writes before a quote opening with a list that
			// cannot interrupt the paragraph before it.
			if blanks == 0 && afterParagraph && opensWithListThatCannotInterrupt(child) {
				c.syntax(">\n" + indent)
			}
		}
		asterisk := child.record.typ == "hr" && (afterParagraph && !spread || firstRule && index == from)
		c.compose(child, indent, markers.next(carryMarkerClass(child)), asterisk)
	}
}
