package pmdoc

type listPlace struct {
	quoted           bool
	inFootnote       bool
	quotedInFootnote bool
	inTypedBlock     bool
}

func (r *renderer) place() listPlace {
	frame := r.scope()
	place := listPlace{quoted: frame.quotes > 0, inFootnote: frame.footnote != nil}
	place.quotedInFootnote = place.inFootnote && frame.quotes > frame.footnote.quotes
	if typed := frame.typed; typed != nil && typed.footnote == frame.footnote {
		place.inTypedBlock = place.inFootnote || typed.quotes > 0
	}
	return place
}

func (place listPlace) within(container *Node) listPlace {
	switch container.Type {
	case "footnote_definition":
		return listPlace{quoted: place.quoted, inFootnote: true}
	case "blockquote":
		place.quoted, place.quotedInFootnote = true, place.inFootnote
	default:
		if _, typed := typedBlock(container.Type); typed {
			place.inTypedBlock = place.inTypedBlock || place.inFootnote || place.quoted
		}
	}
	return place
}

type belowList int

const (
	containerBelow belowList = iota
	blockBelow
	endBelow
)

func belowListOf(next *Node) belowList {
	if quoteListOrDefinition(next) {
		return containerBelow
	}
	return blockBelow
}

type listMarking struct {
	marked *Node
	blanks int
	place  listPlace
	nested bool
}

func lastChild(container *Node) *Node {
	return container.Children[len(container.Children)-1]
}

func innermostListEnding(block *Node, place listPlace) (*Node, listPlace) {
	switch {
	case isList(block):
		if list, within := innermostListEnding(lastChild(lastChild(block)), place); list != nil {
			return list, within
		}
		return block, place
	case block.Type == "footnote_definition":
		return innermostListEnding(lastChild(block), place.within(block))
	default:
		return nil, place
	}
}

func markingBelow(block *Node, below belowList, place listPlace, nested bool) *listMarking {
	list, within := innermostListEnding(block, place)
	if list == nil {
		return nil
	}
	item := lastChild(list)
	marking := &listMarking{marked: item, blanks: 1, place: within, nested: nested || list != block}
	if below != endBelow && place.inFootnote && (below == containerBelow || place.inTypedBlock) {
		return marking
	}
	if !place.quoted {
		return nil
	}
	last := lastChild(item)
	if !place.quotedInFootnote && last.Type != "footnote_definition" {
		marking.marked = list
	}
	if below == endBelow || below == blockBelow && !place.inTypedBlock {
		marking.blanks = 2
	}
	if place.inTypedBlock && !place.quotedInFootnote && last.Type == "blockquote" {
		marking.blanks++
	}
	return marking
}

func markingBelowItem(item *Node, place listPlace) *listMarking {
	last := lastChild(item)
	if place.quoted || place.inTypedBlock {
		if marking := markingBelow(last, blockBelow, place, true); marking != nil {
			return marking
		}
	}
	switch {
	case place.quoted && last.Type == "footnote_definition":
		return &listMarking{marked: item, blanks: 2, place: place, nested: true}
	case place.inFootnote:
		return &listMarking{marked: item, blanks: 1, place: place, nested: true}
	default:
		return nil
	}
}

func marksBetween(above, below, parent *Node, place listPlace) bool {
	if markingBelow(above, belowListOf(below), place, true) != nil {
		return true
	}
	return parent.Type == "list_item" && above.Type == "footnote_definition" && place.quoted && !quoteListOrDefinition(below)
}

func holdsABlankLine(container *Node, place listPlace) bool {
	blocks := writtenBlocks(container)
	for index, block := range blocks {
		if index > 0 && !marksBetween(blocks[index-1], block, container, place) {
			return true
		}
		if block.Type == "footnote_definition" && holdsABlankLine(block, place.within(block)) {
			return true
		}
	}
	return false
}

func (marking *listMarking) isSpread() bool {
	return listSpread(marking.marked).Value()
}

func (marking *listMarking) isShown() bool {
	if marking.marked.Type == "list_item" {
		return holdsABlankLine(marking.marked, marking.place)
	}
	for _, item := range marking.marked.Children[:len(marking.marked.Children)-1] {
		if marking.nested && holdsOnlyAnEmptyParagraph(item) || marking.place.inTypedBlock && lastChild(item).Type == "blockquote" {
			continue
		}
		if markingBelowItem(item, marking.place) == nil {
			return true
		}
	}
	return false
}

func (marking *listMarking) isNeeded() bool {
	return marking != nil && marking.isSpread() && !marking.isShown()
}
