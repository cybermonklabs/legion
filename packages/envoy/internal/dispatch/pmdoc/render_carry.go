package pmdoc

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// renderNode is the structural interface of the container writer. A carry selection exposes
// these facts without retaining or reconstructing a ProseMirror rendering tree.
type renderNode interface {
	renderType() string
	renderLen() int
	renderChild(int) renderNode
	renderSpread() bool
	renderOrder() int
	renderHardBreak() bool
	renderLevel() int
}

func (n *Node) renderType() string           { return n.Type }
func (n *Node) renderLen() int               { return len(n.Children) }
func (n *Node) renderChild(i int) renderNode { return n.Children[i] }
func (n *Node) renderSpread() bool           { return listSpread(n).Value() }
func (n *Node) renderOrder() int             { return IntOr(attrsOf[OrderedListAttrs](n.Attrs.Core).Order, 1) }
func (n *Node) renderHardBreak() bool        { return holdsHardBreak(n.Children) }
func (n *Node) renderLevel() int             { return HeadingLevel(n) }

func renderLast(n renderNode) renderNode { return n.renderChild(n.renderLen() - 1) }
func renderEmpty(n renderNode) bool      { return n.renderType() == "paragraph" && n.renderLen() == 0 }
func renderOnlyEmpty(n renderNode) bool  { return n.renderLen() == 1 && renderEmpty(n.renderChild(0)) }
func renderOpensEmpty(n renderNode) bool { return n.renderLen() > 0 && renderEmpty(n.renderChild(0)) }
func renderSkipsEmpty(n renderNode) bool { return n.renderLen() > 1 && renderOpensEmpty(n) }
func renderIsList(n renderNode) bool {
	return n.renderType() == "bullet_list" || n.renderType() == "ordered_list"
}

func renderSpreadElsewhere(n renderNode, from int) bool {
	for i := from + 1; i < n.renderLen(); i++ {
		previous := n.renderChild(i - 1)
		if previous.renderType() != "footnote_definition" && !renderIsList(previous) {
			return true
		}
	}
	return false
}

// renderItemWritesOnly reports whether block is the one block item writes, an empty paragraph it
// opens with writing nothing (opensWithUnwrittenParagraph): no blank line between two of item's
// blocks is written there, so a spread item is spread by a line inside block alone.
func renderItemWritesOnly(item, block renderNode) bool {
	if item == nil || !item.renderSpread() {
		return false
	}
	from := 0
	if renderSkipsEmpty(item) {
		from = 1
	}
	return item.renderLen()-from == 1 && item.renderChild(from) == block
}

// renderReadsLoose reports whether goldmark's looseness reads list's and its items' spread as
// list holds them (parseList): an item is spread exactly where it writes more than one block, an
// empty paragraph beside other blocks writing nothing, and the list only where no item is.
func renderReadsLoose(list renderNode) bool {
	anySpread := false
	for i := range list.renderLen() {
		item, written := list.renderChild(i), 0
		for j := range item.renderLen() {
			if !renderEmpty(item.renderChild(j)) {
				written++
			}
		}
		spread := item.renderSpread()
		if spread != (written > 1) {
			return false
		}
		anySpread = anySpread || spread
	}
	return !anySpread || !list.renderSpread()
}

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

type carryLiteral struct {
	text    string
	escapes []carryEscape
	err     error
	blank   bool
}

type carryLeaf struct {
	head     carryHead
	literals [4]carryLiteral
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
			if next := selectCarryRecord(child, actions); next != nil {
				selected.children = append(selected.children, next)
			}
		}
		if len(record.children) > 0 && len(selected.children) == 0 {
			selected.children = append(selected.children, &carryEmptySelection)
		}
		if selected.action&actionReadings != 0 {
			end := len(selected.children)
			for end > 0 && AdmitsAfterContent(record.typ, selected.children[end-1].record.typ) {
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

func recordCarryLeaf(node *Node, context *renderer, prefix string, head carryHead, three, bare bool) (literal carryLiteral) {
	defer recoverPanic(&literal, &literal.err, "recording an approval carry leaf")
	var escapes []carryEscape
	r := &renderer{
		footnoteLabels: context.footnoteLabels,
		spanBudget:     maxSpanCells,
		bareEmptyCode:  bare,
		breakLineHTML:  context.breakLineHTML,
		runEnds:        context.runEnds,
		scopes:         slices.Clone(context.scopes),
	}
	if context.footnoteLabels.longestRuneCount > 0 {
		r.carryEscapes = &escapes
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
	from := r.b.Len()
	r.block(node, prefix)
	literal.text, literal.err, literal.blank = strings.Clone(string(r.b.Bytes()[from:])), r.err, r.wroteBlankEmptyCode
	if r.spansCutShort {
		literal.err = &CarryWholeError{Cause: causeSpansPastTheBudget}
	}
	for _, escape := range escapes {
		if escape.at >= from {
			escape.at -= from
			literal.escapes = append(literal.escapes, escape)
		}
	}
	return literal
}

// neutralTypedAttrs renders node's typed attributes as a carry case leaves them: an ask's without
// its server-owned attributes, or a check's without marks, the ones it gained.
func neutralTypedAttrs(node *Node, typ BlockTypeSchema, marks CheckMarks) (string, error) {
	switch {
	case TypeWaitsOnPerson(node.Type):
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
			out, _, err := renderTypedAttributes(node, typ)
			return out, err
		}
		copied := *node
		copied.Attrs.Block = attrs
		out, _, err := renderTypedAttributes(&copied, typ)
		return out, err
	case node.Type == "check" && marks != 0:
		copied := *node
		copied.Attrs.Block = maps.Clone(node.Attrs.Block)
		withoutCheckMarks(CheckOf(&copied), marks)
		out, _, err := renderTypedAttributes(&copied, typ)
		return out, err
	default:
		out, _, err := renderTypedAttributes(node, typ)
		return out, err
	}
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
	if TypeWaitsOnPerson(node.Type) || node.Type == "decision" || node.Type == "check" {
		r.fact = *fact
		*fact++
	}
	r.spread, r.order = listSpread(node).Value(), IntOr(attrsOf[OrderedListAttrs](node.Attrs.Core).Order, 1)
	r.level, r.hardBreak = HeadingLevel(node), holdsHardBreak(node.Children)
	typ, isTyped := typedBlock(node.Type)
	r.typed = isTyped
	r.paragraphFirst = opensWithAParagraph(node.Type)
	if isTyped {
		r.attrs[0], _, r.attrErr[0] = renderTypedAttributes(node, typ)
		for slot := 1; slot < len(r.attrs); slot++ {
			r.attrs[slot], r.attrErr[slot] = r.attrs[0], r.attrErr[0]
		}
		switch {
		case TypeWaitsOnPerson(node.Type):
			attributes, both := carrySlot(actionAttributes), carrySlot(actionReadings|actionAttributes)
			r.attrs[attributes], r.attrErr[attributes] = neutralTypedAttrs(node, typ, 0)
			r.attrs[both], r.attrErr[both] = r.attrs[attributes], r.attrErr[attributes]
		case node.Type == "check":
			// Only marks the check holds can be gained, so a slot naming another is never selected.
			held := CheckMarksOf(node)
			for gained := CheckSubjectMark; gained <= CheckSubjectMark|CheckProgramMark; gained++ {
				if gained&^held == 0 {
					slot := carrySlot(uint8(gained) << actionMarkShift)
					r.attrs[slot], r.attrErr[slot] = neutralTypedAttrs(node, typ, gained)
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
			leaf.literals[0] = recordCarryLeaf(node, context, prefix, head, false, false)
			if needThree {
				leaf.literals[1] = recordCarryLeaf(node, context, prefix, head, true, false)
			} else {
				leaf.literals[1] = leaf.literals[0]
			}
			if needBare {
				leaf.literals[2] = recordCarryLeaf(node, context, prefix, head, false, true)
				if needThree {
					leaf.literals[3] = recordCarryLeaf(node, context, prefix, head, true, true)
				} else {
					leaf.literals[3] = leaf.literals[2]
				}
			} else {
				leaf.literals[2] = leaf.literals[0]
				leaf.literals[3] = leaf.literals[1]
			}
			for _, escape := range leaf.literals[0].escapes {
				*refs = appendUniqueRef(*refs, escape.label)
			}
			if needThree {
				for _, escape := range leaf.literals[1].escapes {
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
			if TypeWaitsOnPerson(child.Type) {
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
			if TypeWaitsOnPerson(child.Type) {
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
			if TypeWaitsOnPerson(child.Type) {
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
			if TypeWaitsOnPerson(child.Type) {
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

func (c *carryComposer) literal(literal carryLiteral) {
	if literal.err != nil {
		c.err = literal.err
		return
	}
	if literal.blank {
		c.err = &CarryWholeError{Cause: causeBlankEmptyCode}
		return
	}
	from := 0
	for _, escape := range literal.escapes {
		if carryReferenceEscaped(c.labels, escape.label) {
			continue
		}
		if escape.at > from {
			c.stream.pieces = append(c.stream.pieces, carryPiece{text: literal.text[from:escape.at]})
		}
		from = escape.at + 1
	}
	if from < len(literal.text) {
		c.stream.pieces = append(c.stream.pieces, carryPiece{text: literal.text[from:]})
	}
	c.head = carryHead{}
}

func (c *carryComposer) blocks(n *carrySelection, from int, prefix string) {
	var markers listMarkers
	for index := from; index < len(n.children); index++ {
		child := n.children[index]
		if index > from {
			previous := n.children[index-1]
			blanks := 1
			if renderIsList(previous) {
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
		afterTable := context.listAfterTable
		context.listAfterTable = false
		loose := renderReadsLoose(n)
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
			if item.record.checkbox != "" && !renderOpensEmpty(item) {
				c.syntax(item.record.checkbox)
				c.head.checkbox = len(c.head.line)
			}
			indent := prefix + strings.Repeat(" ", len(marker))
			from := 0
			if renderSkipsEmpty(item) {
				from = 1
			}
			bare := from == 1 && firstLineHoldsMarkersAlone(item) && (index != 0 || !afterTable)
			context.enterItem(item, indent, loose)
			if bare {
				c.syntax("\n" + indent)
			}
			c.itemBlocks(item, from, item.record.spread, prefix, indent, from == 1 && !bare && marker != "* ")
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
					c.literal(leaf.literals[slot])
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
		if renderOnlyEmpty(n) && context.itemBelowQuotes() != nil && !renderItemWritesOnly(context.itemBelowQuotes(), n) {
			c.syntax(fence + r.typ + "{" + r.attrs[slot] + "}\n" + prefix + fence)
			return
		}
		c.syntax(fence + r.typ + "{" + r.attrs[slot] + "}\n" + prefix)
		tight := context.inTightItemBelowQuotes()
		from := 0
		if r.paragraphFirst && renderSkipsEmpty(n) {
			from = 1
		}
		context.enterTyped(n, prefix, n.fence)
		if tight {
			c.itemBlocks(n, from, false, prefix, prefix, false)
		} else {
			c.blocks(n, from, prefix)
		}
		c.syntax(strings.Repeat("\n"+strings.TrimRight(prefix, " "), context.quotedListBlanks(renderLast(n), true)))
		if !context.inFootnote() && !renderOnlyEmpty(n) && renderItemWritesOnly(context.itemBelowQuotes(), n) {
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
		afterTable := false
		if index > from {
			previous := n.children[index-1]
			textBeforeTable := index > from+1 && n.children[index-2].record.typ == "paragraph" && n.children[index-2].renderLen() > 0
			blanks, quote := c.context.itemSeparation(previous, child, spread, renderSpreadElsewhere(n, from), textBeforeTable)
			c.syntax("\n" + strings.Repeat(strings.TrimRight(prefix, " ")+"\n", blanks) + indent)
			if quote {
				c.syntax(">\n" + indent)
			}
			afterTable = blanks == 0 && previous.record.typ == "table"
		}
		asterisk := child.record.typ == "hr" && (index > from && n.children[index-1].record.typ == "paragraph" && !spread || firstRule && index == from)
		c.context.listAfterTable = afterTable && renderIsList(child)
		c.compose(child, indent, markers.next(carryMarkerClass(child)), asterisk)
	}
}
