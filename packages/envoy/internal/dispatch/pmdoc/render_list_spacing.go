package pmdoc

import "strings"

func (r *renderer) blanksAfterList(list, next *Node) (blanks int, exact bool) {
	if last := list.Children[len(list.Children)-1]; r.definitionEndsItem(last) {
		return r.blanksAfterDefinitionItem(last, next), true
	}
	spaced, spacing := r.spacingAfterList(list, next)
	if spaced != nil && listSpread(spaced).Value() {
		return spacing, true
	}
	opensOnNextLine := isList(next) || opensAfterParagraphAlone(next) || !endsInParagraph(list)
	frame := r.scope()
	blankWouldSpread := spaced != nil && spacing == 1 ||
		frame.footnote != nil && frame.typed != nil && frame.quotes == 0 && !listSpread(spacedAfter(list, false)).Value() ||
		frame.items > 0 && endsInEmptyItem(list)
	if opensOnNextLine && blankWouldSpread {
		return 0, true
	}
	return 1, false
}

func (r *renderer) noteKeepsItsListClose(note, next *Node) bool {
	if note.Type != "footnote_definition" || r.scope().quotes == 0 || !quoteListOrDefinition(next) {
		return false
	}
	list := note.Children[len(note.Children)-1]
	return isList(list) && !listSpread(spacedAfter(list, true)).Value() && (opensAfterParagraphAlone(next) || !endsInParagraph(list))
}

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
	switch last := block.Children[len(block.Children)-1]; {
	case isList(last):
		return !endsInParagraph(last)
	case last.Type == "blockquote":
		return endsInClosedList(last)
	default:
		return false
	}
}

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
		spaced, blanks = spacedAfter(list, quotes == r.scope().footnote.quotes), 2
	case quotes > 0 && (container || inTyped):
		spaced = spacedAfter(list, true)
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

func spacedAfter(list *Node, quoted bool) *Node {
	last := list.Children[len(list.Children)-1]
	switch inner := last.Children[len(last.Children)-1]; {
	case isList(inner):
		return spacedAfter(inner, quoted)
	case quoted && inner.Type == "footnote_definition":
		return last
	case quoted:
		return list
	default:
		return last
	}
}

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
	quoted := r.scope().quotes > 0
	switch last := item.Children[len(item.Children)-1]; {
	case r.inFootnote() && quoted && isList(last):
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
		return 0
	case r.scope().items > 0 && holdsOnlyAnEmptyParagraph(item) && spreadAtAnotherItem(list):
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
