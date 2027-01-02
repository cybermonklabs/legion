package pmdoc

import "strings"

func (r *renderer) blanksAfterList(list, next *Node) (blanks int, exact bool) {
	if last := lastChild(list); r.definitionEndsItem(last) {
		return r.blanksAfterDefinitionItem(last, next), true
	}
	marking := markingBelow(list, belowListOf(next), r.place())
	if marking.isNeeded() {
		return marking.blanks, true
	}
	if r.scope().quotes > 0 && !r.inFootnote() && endsInClosedNote(lastChild(list)) && !quoteListOrDefinition(next) {
		return 0, true
	}
	blankWouldSpread := marking != nil && !marking.isSpread() && marking.oneSpreads || r.place().inItem && endsInEmptyItem(list)
	if blankWouldSpread && (opensBelowList(next) || !endsInParagraph(list)) {
		return 0, true
	}
	return 1, false
}

func (r *renderer) blanksAfterNote(note, next *Node, otherwise int) int {
	marking := markingBelow(note, belowListOf(next), r.place())
	switch {
	case marking.isNeeded():
		return marking.blanks
	case marking == nil || marking.isSpread() || !marking.oneSpreads:
		return otherwise
	case opensBelowList(next) || !blockEndsInParagraph(note):
		return 0
	default:
		return 1
	}
}

func opensBelowList(next *Node) bool {
	return isList(next) || opensAfterParagraphAlone(next)
}

func (r *renderer) blanksAfterDefinitionItem(item, next *Node) int {
	spread, last := listSpread(item).Value(), lastChild(item)
	switch {
	case spread && !holdsABlankLine(item, r.place()):
		return definitionSpreadBlanks(next)
	case next == nil || next.Type == "list_item" || quoteListOrDefinition(next):
		return 0
	case endsInClosedList(last) || !spread && holdsOnlyAnEmptyParagraph(last):
		return 0
	default:
		return 1
	}
}

func (r *renderer) definitionEndsItem(item *Node) bool {
	last := lastChild(item)
	if r.scope().quotes == 0 || r.inFootnote() || last.Type != "footnote_definition" {
		return false
	}
	list, _ := innermostListEnding(last, r.place())
	return list == nil
}

func definitionSpreadBlanks(next *Node) int {
	if next != nil && quoteListOrDefinition(next) {
		return 1
	}
	return 2
}

func quoteListOrDefinition(block *Node) bool {
	return block.Type == "blockquote" || block.Type == "footnote_definition" || isList(block)
}

func endsInClosedList(block *Node) bool {
	switch last := lastChild(block); {
	case isList(last):
		return !endsInParagraph(last)
	case last.Type == "blockquote":
		return endsInClosedList(last)
	default:
		return false
	}
}

func endsInClosedNote(item *Node) bool {
	last := lastChild(item)
	return last.Type == "footnote_definition" && !blockEndsInParagraph(last)
}

func (r *renderer) blanksEndingQuotedList(blocks []*Node, prefix string, atFence bool) {
	place := r.place()
	marking := markingBelow(blocks[len(blocks)-1], endBelow, place)
	if !marking.isNeeded() {
		return
	}
	blanks := marking.blanks
	if !atFence {
		blanks = 2
	}
	r.writeSyntax(strings.Repeat("\n"+strings.TrimRight(prefix, " "), blanks))
}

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

func endsInParagraph(list *Node) bool {
	last := list.Children[len(list.Children)-1]
	return blockEndsInParagraph(last.Children[len(last.Children)-1])
}

func blockEndsInParagraph(block *Node) bool {
	switch {
	case isList(block):
		return endsInParagraph(block)
	case block.Type == "blockquote" || block.Type == "footnote_definition":
		return blockEndsInParagraph(block.Children[len(block.Children)-1])
	default:
		return block.Type == "paragraph" && len(block.Children) > 0
	}
}

func endsInEmptyItem(list *Node) bool {
	return holdsOnlyAnEmptyParagraph(list.Children[len(list.Children)-1])
}

func isList(n *Node) bool {
	return n.Type == "bullet_list" || n.Type == "ordered_list"
}

func opensAfterParagraphAlone(block *Node) bool {
	if _, typed := typedBlock(block.Type); typed {
		return true
	}
	switch block.Type {
	case "blockquote", "code_block", "hr", "footnote_definition":
		return true
	case "heading":
		return !spansLines(block.Children)
	case "bullet_list", "ordered_list":
		if block.Type == "ordered_list" && IntOr(attrsOf[OrderedListAttrs](block.Attrs.Core).Order, 1) != 1 {
			return false
		}
		if item := block.Children[0]; opensWithUnwrittenParagraph(item) && isList(item.Children[1]) {
			return opensAfterParagraphAlone(item.Children[1])
		}
		return !holdsOnlyAnEmptyParagraph(block.Children[0])
	}
	return false
}

func opensAfterBlock(previous, child *Node) bool {
	if child.Type == "table" {
		return previous.Type == "paragraph"
	}
	if isList(child) && previous.Type != "paragraph" {
		return true
	}
	return opensAfterParagraphAlone(child)
}

func mergesIntoQuote(previous, child *Node) bool {
	return previous.Type == "blockquote" && child.Type == "blockquote"
}

func continuesTable(block *Node) bool {
	switch block.Type {
	case "paragraph", "table":
		return true
	case "heading":
		return spansLines(block.Children) && HeadingLevel(block) <= 2
	case "ordered_list":
		return IntOr(attrsOf[OrderedListAttrs](block.Attrs.Core).Order, 1) != 1
	}
	return false
}

func runsIntoTable(previous, next *Node) bool {
	last := previous
	for isList(last) || last.Type == "list_item" || last.Type == "footnote_definition" || last.Type == "blockquote" {
		last = lastChild(last)
	}
	return last.Type == "table" && continuesTable(next) && (last == previous || !isList(next))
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

func (r *renderer) blanksAfterItem(list, item *Node) int {
	place := r.place()
	marking := markingBelowItem(item, place)
	switch {
	case marking.isNeeded() && place.quoted && isList(lastChild(item)):
		return 2
	case marking.isNeeded():
		return marking.blanks
	case marking != nil:
		return 0
	case place.inItem && holdsOnlyAnEmptyParagraph(item) && (place.quoted || spreadAtAnotherItem(list)):
		return 0
	case listSpread(list).Value():
		return 1
	default:
		return 0
	}
}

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
