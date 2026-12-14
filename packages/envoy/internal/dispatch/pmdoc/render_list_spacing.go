package pmdoc

import "strings"

// blanksAfterList is how many blank lines separate list from next, the block after it: as many as
// spread what they space there (spacingAfterList) when it is spread; none where next can open on
// the list's next line and one blank line would spread something; and one everywhere else, which
// spaces nothing. In a quote a list ending in a footnote definition takes the definition's count
// (blanksAfterDefinitionItem). exact reports whether the count is one of the first two; the one
// blank line everywhere else spaces nothing, so a list item may write none instead.
func (r *renderer) blanksAfterList(list, next *Node) (blanks int, exact bool) {
	if last := list.Children[len(list.Children)-1]; r.definitionEndsItem(last) {
		return r.blanksAfterDefinitionItem(last, next), true
	}
	spaced, spacing := r.spacingAfterList(list, next)
	if spaced != nil && listSpread(spaced).Value() {
		return spacing, true
	}
	// next can open on the list's next line: a list opens there whatever its first item, and so
	// does a block that opens after a paragraph as well (opensAfterParagraphAlone), or anything where
	// the list ends in no paragraph it would continue (endsInParagraph).
	opensOnNextLine := isList(next) || opensAfterParagraphAlone(next) || !endsInParagraph(list)
	// One blank line would spread something: what it spaces, where one does (spacingAfterList); in
	// a typed block in a footnote definition outside quotes, the list's last item, which the
	// browser editor reads any blank line after the list as spreading (spacedAfter), unless it is
	// spread already; and inside a list item, a list ending in an empty item, at a blank line after
	// which goldmark ends the list item around it or a quote the list stands in
	// (emptyItemEndsOuterItem).
	frame := r.scope()
	blankWouldSpread := spaced != nil && spacing == 1 ||
		frame.footnote != nil && frame.typed != nil && frame.quotes == 0 && !listSpread(spacedAfter(list, false)).Value() ||
		frame.items > 0 && (endsInEmptyItem(list) || holdsEmptyParagraphItem(list) && endsInNestedEmptyItem(list))
	if opensOnNextLine && blankWouldSpread {
		return 0, true
	}
	return 1, false
}

// blanksAfterDefinitionItem is how many blank lines are written after item, in a list in a quote,
// where it ends in a footnote definition, before next, the next item or the block after the list:
// those lines are the definition's, as the reader's port reads them (the footnote definition's
// continuation in lineMachine.continueContainer, read by readSpreads), so an item spread by none
// of its own lines takes as many as spread it (definitionSpreadBlanks), and none spreads the list.
// Otherwise none is written before a quote, a list or a definition and before the next item, and
// one before anything else, which would continue the definition's paragraph - except after a
// definition ending in a list no line continues (endsInClosedList), where none is.
func (r *renderer) blanksAfterDefinitionItem(item, next *Node) int {
	if listSpread(item).Value() && !spreadByItsOwnLines(item, true, r.scope().items > 0) {
		return definitionSpreadBlanks(next)
	}
	if next != nil && quoteListOrDefinition(next) || next == nil || next.Type == "list_item" || endsInClosedList(item.Children[len(item.Children)-1]) {
		return 0
	}
	return 1
}

func (r *renderer) definitionEndsItem(item *Node) bool {
	return r.scope().quotes > 0 && !r.inFootnote() && item.Children[len(item.Children)-1].Type == "footnote_definition"
}

// definitionSpreadBlanks is how many blank lines, written after a footnote definition in a quote,
// spread the list item holding it, before next, as the browser editor's parser counts them there,
// where they are the definition's (lineMachine.continueContainer's definition continuation, read
// by readSpreads): one before a quote, a list or a definition, and two before anything else, the
// next item and the quote's end included.
func definitionSpreadBlanks(next *Node) int {
	if next != nil && quoteListOrDefinition(next) {
		return 1
	}
	return 2
}

// quoteListOrDefinition reports whether block is a quote, a list or a footnote definition, which
// the browser editor's parser keeps open across lines by their prefix.
func quoteListOrDefinition(block *Node) bool {
	return block.Type == "blockquote" || block.Type == "footnote_definition" || isList(block)
}

// endsInClosedList reports whether block's last block is a list, directly or at the end of a quote
// it ends in, that ends in no paragraph a line of text after it would continue (endsInParagraph).
// In a quote, a blank line after such a list at the end of a footnote definition is the list's
// (readSpreads), and the block after it opens on the next line without one.
func endsInClosedList(block *Node) bool {
	switch last := block.Children[len(block.Children)-1]; {
	case isList(last):
		return !endsInParagraph(last)
	case last.Type == "blockquote":
		return endsInClosedList(last)
	default:
		return false
	}
}

// spacingAfterList is what the browser editor's parser reads blank lines after list, before next,
// as spacing (spacedAfter), and how many it takes, where the lines carry a quote's or a footnote
// definition's prefix; nil where they space nothing, or what they space is spread without them
// (spreadByItsOwnLines). In a quote they space the list, one before a quote or a list (or
// anything, in a typed block inside the quote) and two before anything else; in a footnote
// definition, its last item, one before a quote or a list; in both, the last item, one before a
// quote or a list and two before anything else, which with the definition inside the quote space
// the list instead.
func (r *renderer) spacingAfterList(list, next *Node) (*Node, int) {
	quotes := r.scope().quotes
	container := quoteListOrDefinition(next)
	inTyped := r.inQuotedTypedBlock()
	var spaced *Node
	blanks := 1
	switch {
	case quotes > 0 && r.inFootnote() && container:
		spaced = spacedAfter(list, false)
	case quotes > 0 && r.inFootnote():
		// The quote stands inside the definition when the definition's lines carry fewer quote
		// markers than the list's.
		spaced, blanks = spacedAfter(list, quotes == r.scope().footnote.quotes), 2
	case quotes > 0 && (container || inTyped):
		spaced = spacedAfter(list, true)
		// In a typed block inside the quote, a quote the last item ends in takes one blank line.
		if last := spaced.Children[len(spaced.Children)-1]; inTyped && last.Children[len(last.Children)-1].Type == "blockquote" {
			blanks = 2
		}
	case quotes > 0:
		spaced, blanks = spacedAfter(list, true), 2
	case r.inFootnote() && container:
		spaced = spacedAfter(list, false)
	}
	if spaced == nil || spreadByItsOwnLines(spaced, quotes > 0 && !r.inFootnote(), r.scope().items > 0) {
		return nil, 0
	}
	return spaced, blanks
}

func (r *renderer) inQuotedTypedBlock() bool {
	frame := r.scope()
	return frame.quotes > 0 && frame.typed != nil && frame.typed.quotes > 0
}

func spreadByItsOwnLines(spaced *Node, quoted, nested bool) bool {
	if !listSpread(spaced).Value() {
		return false
	}
	if spaced.Type == "list_item" {
		written := spaced.Children
		if opensWithUnwrittenParagraph(spaced) {
			written = written[1:]
		}
		if len(written) == 1 && written[0].Type == "footnote_definition" {
			return spreadElsewhere(written[0].Children)
		}
		return len(written) > 1
	}
	if !quoted {
		return false
	}
	for _, item := range spaced.Children[:len(spaced.Children)-1] {
		if !isList(item.Children[len(item.Children)-1]) && !(nested && holdsOnlyAnEmptyParagraph(item)) {
			return true
		}
	}
	return false
}

// spacedAfter is what the browser editor's parser spaces by blank lines after list: in a quote, the
// list, and in a footnote definition, its last item - or, when the last item ends in a list, what
// that list's blank lines space.
func spacedAfter(list *Node, quoted bool) *Node {
	last := list.Children[len(list.Children)-1]
	switch inner := last.Children[len(last.Children)-1]; {
	case isList(inner):
		return spacedAfter(inner, quoted)
	case quoted && inner.Type == "footnote_definition":
		// The blank lines after an item ending in a footnote definition are the definition's,
		// and spread the item (readSpreads, prepare_list.go).
		return last
	case quoted:
		return list
	default:
		return last
	}
}

// blanksEndingQuotedList writes the two blank lines that, at the end of a quote or of a typed block
// inside one, spread the list its blocks end in, where nothing else does - three at a typed block's
// fence (atFence) that stands in a quote, where the list's last item ends in a quote, which takes
// one of them.
func (r *renderer) blanksEndingQuotedList(blocks []*Node, prefix string, atFence bool) {
	last := blocks[len(blocks)-1]
	if !isList(last) || r.inFootnote() || r.scope().quotes == 0 {
		return
	}
	if spaced := spacedAfter(last, true); listSpread(spaced).Value() && !spreadByItsOwnLines(spaced, true, r.scope().items > 0) {
		blanks := 2
		if item := spaced.Children[len(spaced.Children)-1]; atFence && r.inQuotedTypedBlock() && item.Children[len(item.Children)-1].Type == "blockquote" {
			blanks = 3
		}
		r.writeSyntax(strings.Repeat("\n"+strings.TrimRight(prefix, " "), blanks))
	}
}

// quoteEndsAtFence reports whether the quote whose blocks are being written ends at the fence of
// the typed block around it: it is that block's last block, or the last block of a quote that is.
// Nothing of the quote stands between its list and that fence, so the browser editor's parser
// counts the blank lines before the fence as it counts them at the end of a typed block a list
// ends (readSpreads, blanksEndingQuotedList).
func (r *renderer) quoteEndsAtFence() bool {
	child := r.scope().node
	for index := len(r.scopes) - 2; index >= 0; index-- {
		container := r.scopes[index].node
		if container == nil || container.Children[len(container.Children)-1] != child {
			return false
		}
		if _, typed := typedBlock(container.Type); typed {
			return true
		}
		if container.Type != "blockquote" {
			return false
		}
		child = container
	}
	return false
}

// endsInParagraph reports whether list's last item ends in a paragraph holding text, directly or in
// a list, quote or footnote definition it ends in, or in an empty link of its leading run
// (endsInEmptyRun), which a line of text after the list would continue.
func endsInParagraph(list *Node) bool {
	last := list.Children[len(list.Children)-1]
	return blockEndsInParagraph(last.Children[len(last.Children)-1]) || endsInEmptyRun(list)
}

// blockEndsInParagraph reports whether block ends in a paragraph holding text, directly or in a
// list, quote or footnote definition it ends in, which a line of text right after it would
// continue: a definition's indentation does not close its paragraph in either reader. A quote that
// ends in a definition is not one, so its writing stays main's. Inside a quote, the definition
// branch of itemBlocks decides the lines after a definition, and keeps main's bytes there.
func blockEndsInParagraph(block *Node) bool {
	switch {
	case isList(block):
		return endsInParagraph(block)
	case block.Type == "blockquote":
		last := block.Children[len(block.Children)-1]
		return last.Type != "footnote_definition" && blockEndsInParagraph(last)
	case block.Type == "footnote_definition":
		return blockEndsInParagraph(block.Children[len(block.Children)-1])
	default:
		return block.Type == "paragraph" && len(block.Children) > 0
	}
}

func endsInEmptyItem(list *Node) bool {
	return holdsOnlyAnEmptyParagraph(list.Children[len(list.Children)-1])
}

// endsInNestedEmptyItem reports whether list ends, through its last item's last block at any
// depth, in an empty item. Goldmark ends every list item around that item at a following blank
// line, which a derived ancestor spread must not write.
func endsInNestedEmptyItem(list *Node) bool {
	last := list.Children[len(list.Children)-1]
	if holdsOnlyAnEmptyParagraph(last) {
		return true
	}
	end := last.Children[len(last.Children)-1]
	return isList(end) && endsInNestedEmptyItem(end)
}

func isList(n *Node) bool {
	return n.Type == "bullet_list" || n.Type == "ordered_list"
}

// opensAfterParagraphAlone reports whether block opens on the line after a paragraph without a blank
// line: a quote, a code block (written fenced), a heading written on one line, a rule, a typed
// block, a footnote definition, a bullet list, or an ordered list starting at one, whose first line
// holds more than list markers (firstLineHoldsMarkersAlone). Both parsers decide once for a line
// whether it interrupts the paragraph above it, and a marker with nothing after it does not, however
// many markers stand before it on the line (emptyItemGuard): `- P\n  - - ` reads back as an item
// holding the text `-`. A list written on an empty item's marker line has more than markers on that
// line (writesSublistOnMarkerLine), so every marker on it interrupts. Two blocks answer to
// opensAfterBlock instead, since what stands before them decides: a table, and a list, which opens
// after a container whatever its first item is.
func opensAfterParagraphAlone(block *Node) bool {
	if _, typed := typedBlock(block.Type); typed {
		return true
	}
	switch block.Type {
	case "blockquote", "code_block", "hr", "footnote_definition":
		return true
	case "heading":
		return !holdsHardBreak(block.Children)
	case "bullet_list", "ordered_list":
		if block.Type == "ordered_list" && IntOr(attrsOf[OrderedListAttrs](block.Attrs.Core).Order, 1) != 1 {
			return false
		}
		return !firstLineHoldsMarkersAlone(block.Children[0])
	}
	return false
}

// opensAfterBlock reports whether child, written on the line after previous with no blank line
// between them, opens as itself: what opensAfterParagraphAlone says of it, except for two blocks
// whose answer the block before decides. A table's header row interrupts a paragraph of its own
// container as GitHub's tables do, while after a list, a quote or another container it is read as
// one more line of the paragraph that container ends in. A list opens on the line after a
// container whatever its first item is, since only a paragraph of the same block takes that line
// as its own text: a list that interrupts no paragraph - one starting past one, or one whose
// first line holds list markers alone - still opens after a quote or a list.
func opensAfterBlock(previous, child *Node) bool {
	if child.Type == "table" {
		return previous.Type == "paragraph"
	}
	if isList(child) && previous.Type != "paragraph" {
		return true
	}
	return opensAfterParagraphAlone(child)
}

// mergesIntoQuote reports whether child, written on the line after previous with no blank line
// between them, is read as part of a quote previous ends in rather than as itself: a quote opens
// with the very marker that continues the quote before it, so both parsers read the two as one.
func mergesIntoQuote(previous, child *Node) bool {
	return previous.Type == "blockquote" && child.Type == "blockquote"
}

// continuesTable reports whether block's first line, written on the line after a table's last row,
// would continue the table rather than open block: a paragraph's text, or the text of a heading
// written setext (a level-one or level-two heading holding a hard break before another inline
// node), which both parsers read as a row; another table's header row, a row too; an ordered list
// starting past one, which cannot interrupt a paragraph and which Parse refuses there; and a list
// whose first item holds only an empty paragraph, written as its marker alone, which cannot
// interrupt a paragraph either.
// Goldmark reads the table as a paragraph first, so Parse refuses an ordered marker alone there as
// one more row, and a lone `-` where afterText - a paragraph holding text stands right before the
// table, in the paragraph goldmark reads - as the setext underline of that text. With no such text
// both readers read a lone `-` there as an empty item, which is written on that line; a list right
// after a table is written with `-`, never with the other bullet (otherListMarkers). Every other
// block is written on that line: a list whose first item opens with an empty paragraph and another
// block writes that block on its marker's line there (list).
func continuesTable(block *Node, afterText bool) bool {
	switch block.Type {
	case "paragraph", "table":
		return true
	case "heading":
		return holdsHardBreak(block.Children) && HeadingLevel(block) <= 2
	case "ordered_list":
		return IntOr(attrsOf[OrderedListAttrs](block.Attrs.Core).Order, 1) != 1 || holdsOnlyAnEmptyParagraph(block.Children[0])
	case "bullet_list":
		return afterText && holdsOnlyAnEmptyParagraph(block.Children[0])
	}
	return false
}

func opensWithListThatCannotInterrupt(block *Node) bool {
	for block.Type == "blockquote" && len(block.Children) > 0 {
		block = block.Children[0]
		if isList(block) {
			return !opensAfterParagraphAlone(block)
		}
	}
	return false
}

// blanksAfterItem is how many blank lines are written after item, before the next item of list.
// The browser editor's parser reads them as spreading the list, so one is written where the list
// is spread and none where it is tight, except where the lines carry a quote's or a footnote
// definition's prefix, and after an empty item at a blank line after which goldmark ends the item
// around the list. In a footnote definition, a quote around it or inside it included, one spreads
// the item, and is written only where its own lines do not already (spreadByItsOwnLines). In a
// quote the blank lines after an item that ends in a list are that list's, and two of them spread
// what that list's blank lines space (spacedAfter): two are written where that is spread - outside
// a footnote definition, only where its own lines do not spread it already - and none otherwise.
func (r *renderer) blanksAfterItem(list, item *Node) int {
	quoted := r.scope().quotes > 0
	switch last := item.Children[len(item.Children)-1]; {
	case r.inFootnote() && quoted && isList(last):
		// The blank lines are the list's, spacing what they would after its last item there.
		if listSpread(spacedAfter(last, r.scope().quotes == r.scope().footnote.quotes)).Value() {
			return 2
		}
		return 0
	case r.inFootnote():
		if listSpread(item).Value() && !spreadByItsOwnLines(item, false, false) {
			return 1
		}
		return 0
	case quoted && isList(last):
		if spaced := spacedAfter(last, true); listSpread(spaced).Value() && !spreadByItsOwnLines(spaced, true, true) {
			return 2
		}
		return 0
	case quoted && r.scope().items > 0 && holdsOnlyAnEmptyParagraph(item):
		// Goldmark ends the list item around this list at a blank line after an empty item
		// (emptyItemEndsOuterItem); in a quote, blank lines after another item or after the list
		// spread it instead (spreadByItsOwnLines).
		return 0
	case r.scope().items > 0 && holdsOnlyAnEmptyParagraph(item) && spreadAtAnotherItem(list):
		// Goldmark ends the list item around this list at a blank line after an empty item
		// (emptyItemEndsOuterItem), and one after another item spreads the list as well.
		return 0
	case listSpread(list).Value():
		return 1
	default:
		return 0
	}
}

// spreadAtAnotherItem reports whether list is spread and one of its items but the last is neither
// empty nor ends in a list, so that blank lines after it spread the list.
func spreadAtAnotherItem(list *Node) bool {
	if !listSpread(list).Value() {
		return false
	}
	for _, item := range list.Children[:len(list.Children)-1] {
		if !holdsOnlyAnEmptyParagraph(item) && !isList(item.Children[len(item.Children)-1]) {
			return true
		}
	}
	return false
}
