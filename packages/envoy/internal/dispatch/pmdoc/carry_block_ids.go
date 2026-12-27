package pmdoc

import (
	"errors"
	"fmt"
	"strconv"
)

type StandIns struct {
	live, parsed *Node
	blocks       map[*Node]*Node
	unread       map[*Node]bool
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
	comparedLive := stripAnchorMarksShared(live)
	var held map[*Node]*Node
	if comparedLive != live {
		var err error
		held, err = twinBlocks(comparedLive, live)
		if err != nil {
			return nil, fmt.Errorf("pmdoc: the live document without its anchor marks holds other blocks: %w", err)
		}
	}
	liveOf := func(block *Node) *Node {
		if held == nil {
			return block
		}
		return held[block]
	}
	comparedNext := stripAnchorMarksShared(next)
	var uploaded map[*Node]*Node
	if comparedNext != next {
		var err error
		uploaded, err = twinBlocks(comparedNext, next)
		if err != nil {
			return nil, fmt.Errorf("pmdoc: the uploaded document without its anchor marks holds other blocks: %w", err)
		}
	}
	nextOf := func(block *Node) *Node {
		if uploaded == nil {
			return block
		}
		return uploaded[block]
	}
	named := blockIDCounts(next)
	stands := &StandIns{live: live, parsed: next, blocks: map[*Node]*Node{}, unread: map[*Node]bool{}}
	alignment := alignUpload(comparedLive, comparedNext, written, budget)
	for block, pair := range alignment.pairs {
		heldBlock := liveOf(block)
		if pair.standsIn {
			stands.blocks[heldBlock] = nextOf(pair.next)
		}
		if pair.carry == nil {
			continue
		}
		carryID(nextOf(pair.carry), heldBlock, named)
	}
	for block := range alignment.unread {
		stands.unread[liveOf(block)] = true
	}
	return stands, nil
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

func UnchangedUploadedBlock(next, live *Node) bool {
	return equalNodeMarks(stripAnchorMarksShared(next), stripAnchorMarksShared(live), unchangedWrittenAttrs, sameWrittenMark)
}

func unchangedWrittenAttrs(n, o *Node) bool {
	nAttrs, oAttrs := n.Attrs, o.Attrs
	nAttrs.carried, oAttrs.carried = nil, nil
	return unchangedContentAttrs(&Node{Type: n.Type, Attrs: nAttrs}, &Node{Type: o.Type, Attrs: oAttrs})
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

func unchangedContentAttrs(next, live *Node) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, true)
}

func sameContainerAttrs(next, live *Node) bool {
	n, l := &Node{Type: next.Type, Attrs: next.Attrs}, &Node{Type: live.Type, Attrs: live.Attrs}
	setListSpread(n, Attr[bool]{})
	setListSpread(l, Attr[bool]{})
	return unchangedContentAttrs(n, l)
}
