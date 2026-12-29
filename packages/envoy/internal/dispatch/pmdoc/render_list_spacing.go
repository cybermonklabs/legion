package pmdoc

import "strings"

func (r *renderer) blanksAfterList(list, next renderNode) (blanks int, exact bool) {
	if last := renderLast(list); r.definitionEndsItem(last) {
		return r.blanksAfterDefinitionItem(last, next), true
	}
	spaced, spacing := r.spacingAfterList(list, next)
	if spaced != nil && spaced.renderSpread() {
		return spacing, true
	}
	opensOnNextLine := isList(next) || opensAfterParagraphAlone(next) || !endsInParagraph(list)
	frame := r.scope()
	blankWouldSpread := spaced != nil && spacing == 1 ||
		frame.footnote != nil && frame.typed != nil && frame.quotes == 0 && !spacedAfter(list, false).renderSpread() ||
		frame.items > 0 && endsInEmptyItem(list)
	if opensOnNextLine && blankWouldSpread {
		return 0, true
	}
	return 1, false
}

func (r *renderer) blanksAfterDefinitionItem(item, next renderNode) int {
	if item.renderSpread() && !spreadByItsOwnLines(item, true, r.scope().items > 0) {
		return definitionSpreadBlanks(next)
	}
	if next != nil && quoteListOrDefinition(next) || next == nil || next.renderType() == "list_item" || endsInClosedList(renderLast(item)) {
		return 0
	}
	return 1
}

func (r *renderer) definitionEndsItem(item renderNode) bool {
	return r.scope().quotes > 0 && !r.inFootnote() && renderLast(item).renderType() == "footnote_definition"
}

func definitionSpreadBlanks(next renderNode) int {
	if next != nil && quoteListOrDefinition(next) {
		return 1
	}
	return 2
}

func quoteListOrDefinition(block renderNode) bool {
	return block.renderType() == "blockquote" || block.renderType() == "footnote_definition" || isList(block)
}

func endsInClosedList(block renderNode) bool {
	switch last := renderLast(block); {
	case isList(last):
		return !endsInParagraph(last)
	case last.renderType() == "blockquote":
		return endsInClosedList(last)
	default:
		return false
	}
}

func (r *renderer) spacingAfterList(list, next renderNode) (renderNode, int) {
	quotes := r.scope().quotes
	container := quoteListOrDefinition(next)
	inTyped := r.inQuotedTypedBlock()
	var spaced renderNode
	blanks := 1
	switch {
	case quotes > 0 && r.inFootnote() && container:
		spaced = spacedAfter(list, false)
	case quotes > 0 && r.inFootnote():
		spaced, blanks = spacedAfter(list, quotes == r.scope().footnote.quotes), 2
	case quotes > 0 && (container || inTyped):
		spaced = spacedAfter(list, true)
		if last := renderLast(spaced); inTyped && renderLast(last).renderType() == "blockquote" {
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

func spreadByItsOwnLines(spaced renderNode, quoted, nested bool) bool {
	if !spaced.renderSpread() {
		return false
	}
	if spaced.renderType() == "list_item" {
		from := 0
		if opensWithUnwrittenParagraph(spaced) {
			from = 1
		}
		if spaced.renderLen()-from == 1 && spaced.renderChild(from).renderType() == "footnote_definition" {
			return spreadElsewhere(spaced.renderChild(from), 0)
		}
		return spaced.renderLen()-from > 1
	}
	if !quoted {
		return false
	}
	for i := range spaced.renderLen() - 1 {
		item := spaced.renderChild(i)
		if !isList(renderLast(item)) && !(nested && holdsOnlyAnEmptyParagraph(item)) {
			return true
		}
	}
	return false
}

func spacedAfter(list renderNode, quoted bool) renderNode {
	last := renderLast(list)
	switch inner := renderLast(last); {
	case isList(inner):
		return spacedAfter(inner, quoted)
	case quoted && inner.renderType() == "footnote_definition":
		return last
	case quoted:
		return list
	default:
		return last
	}
}

// quotedListBlanks is how many quote lines end a quoted container whose last block is last, a
// list that a blank line inside the quote would otherwise spread.
func (r *renderer) quotedListBlanks(last renderNode, atFence bool) int {
	if !isList(last) || r.inFootnote() || r.scope().quotes == 0 {
		return 0
	}
	if spaced := spacedAfter(last, true); spaced.renderSpread() && !spreadByItsOwnLines(spaced, true, r.scope().items > 0) {
		if item := renderLast(spaced); atFence && r.inQuotedTypedBlock() && renderLast(item).renderType() == "blockquote" {
			return 3
		}
		return 2
	}
	return 0
}

func (r *renderer) blanksEndingQuotedList(blocks []*Node, prefix string, atFence bool) {
	r.writeSyntax(strings.Repeat("\n"+strings.TrimRight(prefix, " "), r.quotedListBlanks(blocks[len(blocks)-1], atFence)))
}

func (r *renderer) quoteEndsAtFence() bool {
	child := r.scope().node
	for index := len(r.scopes) - 2; index >= 0; index-- {
		container := r.scopes[index].node
		if container == nil || renderLast(container) != child {
			return false
		}
		if IsTypedBlock(container.renderType()) {
			return true
		}
		if container.renderType() != "blockquote" {
			return false
		}
		child = container
	}
	return false
}

func endsInParagraph(list renderNode) bool {
	return blockEndsInParagraph(renderLast(renderLast(list)))
}

func blockEndsInParagraph(block renderNode) bool {
	switch {
	case isList(block):
		return endsInParagraph(block)
	case block.renderType() == "blockquote":
		return blockEndsInParagraph(renderLast(block))
	default:
		return block.renderType() == "paragraph" && block.renderLen() > 0
	}
}

func endsInEmptyItem(list renderNode) bool {
	return holdsOnlyAnEmptyParagraph(renderLast(list))
}

func opensAfterParagraphAlone(block renderNode) bool {
	if IsTypedBlock(block.renderType()) {
		return true
	}
	switch block.renderType() {
	case "blockquote", "code_block", "hr", "footnote_definition":
		return true
	case "heading":
		return !block.renderHardBreak()
	case "bullet_list", "ordered_list":
		if block.renderType() == "ordered_list" && block.renderOrder() != 1 {
			return false
		}
		return !holdsOnlyAnEmptyParagraph(block.renderChild(0))
	}
	return false
}

func opensAfterBlock(previous, child renderNode) bool {
	if child.renderType() == "table" {
		return previous.renderType() == "paragraph"
	}
	if isList(child) && previous.renderType() != "paragraph" {
		return true
	}
	return opensAfterParagraphAlone(child)
}

func mergesIntoQuote(previous, child renderNode) bool {
	return previous.renderType() == "blockquote" && child.renderType() == "blockquote"
}

func continuesTable(block renderNode) bool {
	switch block.renderType() {
	case "paragraph", "table":
		return true
	case "heading":
		return block.renderHardBreak() && block.renderLevel() <= 2
	case "ordered_list":
		return block.renderOrder() != 1
	}
	return false
}

func opensWithListThatCannotInterrupt(block renderNode) bool {
	for block.renderType() == "blockquote" && block.renderLen() > 0 {
		block = block.renderChild(0)
		if isList(block) {
			return !opensAfterParagraphAlone(block)
		}
	}
	return false
}

// itemSeparation is how many blank lines the container writer puts between previous and child,
// two blocks of a list item, a tight footnote definition or a typed block written tight; spread
// says the item is spread, and elsewhere that a blank line between its blocks spreads it
// wherever it stands (spreadElsewhere). The renderer and the carry composer both ask it.
func (r *renderer) itemSeparation(previous, child renderNode, spread, elsewhere bool) (blanks int) {
	afterParagraph := previous.renderType() == "paragraph"
	if spread || afterParagraph && child.renderType() == "paragraph" || previous.renderType() == "table" && continuesTable(child) ||
		!opensAfterBlock(previous, child) && blockEndsInParagraph(previous) || mergesIntoQuote(previous, child) {
		blanks = 1
	}
	if isList(previous) {
		if after, exact := r.blanksAfterList(previous, child); exact {
			blanks = after
		}
	} else if previous.renderType() == "footnote_definition" && r.scope().quotes > 0 && !quoteListOrDefinition(child) {
		own := 0
		if holdsOnlyAnEmptyParagraph(previous) {
			own = 1
		}
		switch {
		case spread && !elsewhere:
			blanks = definitionSpreadBlanks(child) - own
		case spread || own == 0 && !opensAfterParagraphAlone(child) && !endsInClosedList(previous):
			blanks = 1
		}
	}
	return blanks
}

func (r *renderer) blanksAfterItem(list, item renderNode) int {
	quoted := r.scope().quotes > 0
	switch last := renderLast(item); {
	case r.inFootnote() && quoted && isList(last):
		if spacedAfter(last, r.scope().quotes == r.scope().footnote.quotes).renderSpread() {
			return 2
		}
		return 0
	case r.inFootnote():
		if item.renderSpread() && !spreadByItsOwnLines(item, false, false) {
			return 1
		}
		return 0
	case quoted && isList(last):
		if spaced := spacedAfter(last, true); spaced.renderSpread() && !spreadByItsOwnLines(spaced, true, true) {
			return 2
		}
		return 0
	case quoted && r.scope().items > 0 && holdsOnlyAnEmptyParagraph(item):
		return 0
	case r.scope().items > 0 && holdsOnlyAnEmptyParagraph(item) && spreadAtAnotherItem(list):
		return 0
	case list.renderSpread():
		return 1
	default:
		return 0
	}
}

func spreadAtAnotherItem(list renderNode) bool {
	if !list.renderSpread() {
		return false
	}
	for i := range list.renderLen() - 1 {
		item := list.renderChild(i)
		if !holdsOnlyAnEmptyParagraph(item) && !isList(renderLast(item)) {
			return true
		}
	}
	return false
}
