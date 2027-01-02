package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
)

type StandIns struct {
	live, parsed *Node
	blocks       map[*Node]*Node
	unread       map[*Node]bool
	pageNamed    map[*Node]*Node
}

func (s *StandIns) Unread(block *Node) bool {
	return s != nil && s.unread[block]
}

func (s *StandIns) In(live, tree *Node) (map[*Node]*Node, error) {
	if s == nil {
		if live != nil {
			return nil, errors.New("pmdoc: the upload's parse aligned no live document, so it has no stand-ins for one")
		}
		return nil, nil
	}
	if live != s.live {
		return nil, errors.New("pmdoc: the stand-ins are read over a live document other than the one the upload's parse aligned")
	}
	placed, err := twinBlocks(s.parsed, tree)
	if err != nil {
		return nil, fmt.Errorf("pmdoc: the uploaded tree does not hold the parse's blocks where the parse put them: %w", err)
	}
	stands := make(map[*Node]*Node, len(s.blocks))
	for held, stand := range s.blocks {
		stands[held] = placed[stand]
	}
	return stands, nil
}

// givePageIDs comes after the proof that the upload reads back. A refusal names what a block reads
// back without, and no Markdown holds the id that a page gave a heading.
func (s *StandIns) givePageIDs() {
	if s == nil {
		return
	}
	for next, live := range s.pageNamed {
		if next.ID() == live.ID() {
			attrs := attrsOf[HeadingAttrs](next.Attrs.Core)
			attrs.ID = attrsOf[HeadingAttrs](live.Attrs.Core).ID
			next.Attrs.Core = attrs
		}
	}
}

func twinBlocks(from, to *Node) (map[*Node]*Node, error) {
	twins := map[*Node]*Node{}
	var pair func(from, to *Node, path string) error
	pair = func(from, to *Node, path string) error {
		fromKids, toKids := blockChildren(from), blockChildren(to)
		if len(fromKids) != len(toKids) {
			return fmt.Errorf("the block at %q holds %d blocks, its twin %d", path, len(fromKids), len(toKids))
		}
		for index, kid := range fromKids {
			at := blockPathKey(path, index)
			if kid.Type != toKids[index].Type {
				return fmt.Errorf("the block at %q is a %s, its twin a %s", at, kid.Type, toKids[index].Type)
			}
			twins[kid] = toKids[index]
			if err := pair(kid, toKids[index], at); err != nil {
				return err
			}
		}
		return nil
	}
	return twins, pair(from, to, "")
}

func carryBlockIDs(next, live *Node, written map[string]string) (*StandIns, error) {
	return carryBlockIDsWithin(next, live, written, alignBudget)
}

func carryBlockIDsWithin(next, live *Node, written map[string]string, budget int) (*StandIns, error) {
	if next == nil || live == nil {
		return nil, nil
	}
	comparedLive, liveOf, err := treeToCompare(live, "live")
	if err != nil {
		return nil, err
	}
	comparedNext, nextOf, err := treeToCompare(next, "uploaded")
	if err != nil {
		return nil, err
	}
	named := blockIDCounts(next)
	stands := &StandIns{live: live, parsed: next, blocks: map[*Node]*Node{}, unread: map[*Node]bool{}, pageNamed: map[*Node]*Node{}}
	alignment := alignUpload(comparedLive, comparedNext, written, budget)
	for block, pair := range alignment.pairs {
		heldBlock := liveOf(block)
		if pair.standsIn {
			stands.blocks[heldBlock] = nextOf(pair.next)
		}
		if pair.carry == nil {
			continue
		}
		uploaded := nextOf(pair.carry)
		carryID(uploaded, heldBlock, named)
		if attrsOf[HeadingAttrs](heldBlock.Attrs.Core).ID.Value() != "" {
			stands.pageNamed[uploaded] = heldBlock
		}
	}
	for block := range alignment.unread {
		stands.unread[liveOf(block)] = true
	}
	return stands, nil
}

func treeToCompare(tree *Node, document string) (*Node, func(*Node) *Node, error) {
	compared := asReadBack(tree)
	if compared == tree {
		return tree, func(block *Node) *Node { return block }, nil
	}
	twins, err := twinBlocks(compared, tree)
	if err != nil {
		return nil, nil, fmt.Errorf("pmdoc: the %s document as its markdown reads back holds other blocks: %w", document, err)
	}
	for read, block := range twins {
		if id := block.ID(); read.ID() != id {
			read.SetID(id)
		}
	}
	return compared, func(block *Node) *Node { return twins[block] }, nil
}

func carryID(next, live *Node, named map[string]int) {
	if _, has := storedBlockID(next); has {
		return
	}
	id, storable := storedBlockID(live)
	if !storable || named[id] > 0 {
		return
	}
	next.Attrs = next.Attrs.withID(id)
}

func keepBlockIDs(doc, live *Node, kept map[int]string) {
	if doc == nil || live == nil || len(kept) == 0 {
		return
	}
	holders := make(map[string]*Node, len(live.Children))
	for _, block := range live.Children {
		if id, stored := storedBlockID(block); stored {
			holders[id] = block
		}
	}
	taken := blockIDCounts(doc)
	for index, id := range kept {
		holder := holders[id]
		if index < 0 || index >= len(doc.Children) || holder == nil || holder.Type != doc.Children[index].Type {
			continue
		}
		carryID(doc.Children[index], holder, taken)
		taken[id]++
	}
}

func UnchangedUploadedBlock(next, live *Node) bool {
	return equalNodeMarks(asReadBack(next), asReadBack(live), unchangedWrittenAttrs, sameWrittenMark)
}

func asReadBack(tree *Node) *Node {
	written := asWritten(tree)
	if read := inlineAsReadBack(written, false); read != written {
		return asWritten(read)
	}
	return written
}

func inlineAsReadBack(node *Node, onOneLine bool) *Node {
	switch node.Type {
	case "text":
		return textAsReadBack(node)
	case "hardbreak":
		if onOneLine {
			return &Node{Type: "text", Text: " "}
		}
		return node
	case "heading":
		onOneLine = HeadingLevel(node) > 2
	case "table_header", "table_cell":
		onOneLine = true
	}
	children, kept := node.Children, true
	for index, child := range children {
		read := inlineAsReadBack(child, onOneLine)
		if read == child {
			continue
		}
		if kept {
			children, kept = slices.Clone(children), false
		}
		children[index] = read
	}
	if kept {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
}

func textAsReadBack(node *Node) *Node {
	marks, kept := make([]Mark, 0, len(node.Marks)), true
	for _, mark := range node.Marks {
		switch {
		case mark.Type == "link" && readsAsAddress(mark, node):
			kept = false
			continue
		case mark.Type == "strong" && attrsOf[StrongAttrs](mark.Attrs.Core).Marker.Value() != "*":
			mark.Attrs.Core, kept = StrongAttrs{Marker: Some("*")}, false
		case mark.Type == "emphasis" && attrsOf[EmphasisAttrs](mark.Attrs.Core).Marker.Value() != "*":
			mark.Attrs.Core, kept = EmphasisAttrs{Marker: Some("*")}, false
		}
		marks = append(marks, mark)
	}
	if kept {
		return node
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: marks}
}

func readsAsAddress(mark Mark, node *Node) bool {
	if writtenAsItsText(mark, []*Node{node}) {
		return true
	}
	link := attrsOf[LinkAttrs](mark.Attrs.Core)
	length, www := literalURL([]byte(node.Text), &literalDomains{from: -1, end: -1})
	return length > 0 && length == len(node.Text) && !www && link.Href.Value() == node.Text && link.Title.Value() == ""
}

func unchangedWrittenAttrs(n, o *Node) bool {
	nAttrs, oAttrs := n.Attrs, o.Attrs
	nAttrs.carried, oAttrs.carried = nil, nil
	nAttrs.Core, oAttrs.Core = withoutEditorName(nAttrs.Core), withoutEditorName(oAttrs.Core)
	return unchangedAttrs(&Node{Type: n.Type, Attrs: nAttrs}, &Node{Type: o.Type, Attrs: oAttrs}, false)
}

func withoutEditorName(core CoreAttrs) CoreAttrs {
	if heading, named := core.(HeadingAttrs); named {
		heading.ID = Attr[string]{}
		return heading
	}
	return core
}

func sameWrittenMark(a, b Mark) bool {
	return a.Type == b.Type && markAttrsEqual(MarkAttrs{Core: a.Attrs.Core}, MarkAttrs{Core: b.Attrs.Core})
}

func blockChildren(node *Node) []*Node {
	if node == nil {
		return nil
	}
	count := 0
	for _, child := range node.Children {
		if child != nil && !isInlineNodeType(child.Type) {
			count++
		}
	}
	if count == 0 {
		return nil
	}
	blocks := make([]*Node, 0, count)
	for _, child := range node.Children {
		if child != nil && !isInlineNodeType(child.Type) {
			blocks = append(blocks, child)
		}
	}
	return blocks
}

func blockPathKey(parent string, index int) string {
	if parent == "" {
		return strconv.Itoa(index)
	}
	return parent + "/" + strconv.Itoa(index)
}

func writtenBlockIDs(doc *Node) map[string]string {
	var written map[string]string
	var read func(node *Node, path string)
	read = func(node *Node, path string) {
		for index, child := range blockChildren(node) {
			key := blockPathKey(path, index)
			if id, carried := storedBlockID(child); carried {
				if written == nil {
					written = map[string]string{}
				}
				written[key] = id
			}
			read(child, key)
		}
	}
	read(doc, "")
	return written
}

func isUntypedContainer(nodeType string) bool {
	switch nodeType {
	case "bullet_list", "ordered_list", "list_item", "blockquote", "footnote_definition",
		"table", "table_header_row", "table_row", "table_header", "table_cell":
		return true
	}
	return false
}

func unchangedAttrs(next, live *Node, matchWrittenID bool) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(withoutHeadingID(next.Attrs), withoutHeadingID(live.Attrs))
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, !matchWrittenID || next.ID() == "")
}

func withoutHeadingID(attrs Attrs) Attrs {
	if heading, ok := attrs.Core.(HeadingAttrs); ok {
		heading.ID = Attr[string]{}
		attrs.Core = heading
	}
	return attrs
}

func sameContainerAttrs(next, live *Node) bool {
	n, l := &Node{Type: next.Type, Attrs: next.Attrs}, &Node{Type: live.Type, Attrs: live.Attrs}
	setListSpread(n, Attr[bool]{})
	setListSpread(l, Attr[bool]{})
	return unchangedAttrs(n, l, false)
}
