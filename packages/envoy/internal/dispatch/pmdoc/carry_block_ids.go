package pmdoc

import (
	"errors"
	"fmt"
	"strconv"
)

// StandIns is the block of an upload that stands in for each block of the live document it
// replaces, as the upload's one alignment found it (alignUpload) in the parse that carried the
// ids (ParseWritten): the block every reading of the two texts keeps it at, unchanged or edited in
// place (align). An upload writes an anchor's mark again only inside the block standing
// for the one that held it (docs' ReplaceText), so a block with no stand-in leaves its anchors
// with no mark.
type StandIns struct {
	// live is the live document the parse aligned, parsed the parse's own tree, and blocks the
	// block of parsed standing in for each block of live.
	live, parsed *Node
	blocks       map[*Node]*Node
}

// In is each block of live paired with the block of tree that stands in for it, keyed by the
// block of live itself and not by its id, since a live document can hold one id on two blocks
// until a settlement repairs it, and two marks in two such blocks must find two blocks.
//
// live must be the very tree the parse aligned: In tells it by its root pointer, since a tree
// equal to it is a document read at another time. tree is the parse's tree or a copy holding
// each of its blocks where the parse put it, as docs' asUploaded copies it, and In finds each
// stand-in in tree by that place. It refuses another live tree, and a tree whose blocks stand
// elsewhere or are of another type, rather than drop a stand-in it cannot place, which would
// leave an anchor with no mark and no word of why. A parse over no live document has no
// stand-ins (nil), which In reads as none over no live document and refuses over one.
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

// twinBlocks pairs each block of from with the block of to at its place: its index among the
// block children of its parent, under the twin of that parent. It refuses two trees whose blocks
// differ in number or in type at any place.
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

// carryBlockIDs gives each block of next, a whole document's markdown parsed over live, the id of
// the live block the upload's one alignment pairs it with (alignUpload), where next names no id
// of its own for it. The markdown names no untyped block's id (GET /text renders none), so without
// this every such block took a fresh id, and Update wrote a blockId tombstone for each block of
// the document on every upload. A typed block's markdown names its id when it was rendered from
// the document, and that id is then part of what the block is; a body an agent composed names
// none, and an ask that took a fresh id there orphaned the ask row holding a person's answer and
// opened a second row on the same question. An untouched block keeping its id is what keeps an
// upload from writing those, and keeps an anchor or a reference keyed on the block on it.
//
// An id goes along one best reading of the two texts (align): to a block of the live
// block's whole content, wherever the upload put it among blocks it inserted, deleted or moved,
// and to an untyped container whose contents alone an edit in place changed, whose identity is
// its place rather than what it holds (isUntypedContainer); and a block whose whole content occurs
// once in each text gives its id to the block of that content, at any budget and whatever the
// reading. It goes onto nothing else: every other changed block, a leaf included - an edited or
// retyped paragraph, heading, code block or frontmatter - a block whose values outside the schema
// the upload dropped, a typed block whose markdown names an id no live block holds, the other
// blocks of a part of the readings past the budget, and every block the reading pairs with
// nothing still take a fresh id from EnsureBlockIDs. An id
// next names anywhere is not carried, nor is one no ask row or anchor could store
// (storedBlockID). written is the id each block of next names, by path (writtenBlockIDs). A
// repeat live carries may be carried to both holders, and EnsureBlockIDs keeps it for the first,
// as it would have.
//
// It answers the stand-ins of the same alignment, keyed by the blocks of live, nil where there is
// no live document. The alignment reads a copy of live without its anchor marks (StripAnchorMarks),
// whose blocks are live's at the same places; the refusal is of a copy that holds them otherwise,
// which would be a defect of that copy.
func carryBlockIDs(next, live *Node, written map[string]string) (*StandIns, error) {
	return carryBlockIDsWithin(next, live, written, alignBudget)
}

// carryBlockIDsWithin is carryBlockIDs with budget in place of alignBudget.
func carryBlockIDsWithin(next, live *Node, written map[string]string, budget int) (*StandIns, error) {
	if next == nil || live == nil {
		return nil, nil
	}
	compared := StripAnchorMarks(live)
	held, err := twinBlocks(compared, live)
	if err != nil {
		return nil, fmt.Errorf("pmdoc: the live document without its anchor marks holds other blocks: %w", err)
	}
	named := blockIDCounts(next)
	stands := &StandIns{live: live, parsed: next, blocks: map[*Node]*Node{}}
	for block, pair := range alignUpload(compared, next, written, budget).pairs {
		if pair.standsIn {
			stands.blocks[held[block]] = pair.next
		}
		if pair.carry == nil {
			continue
		}
		carryID(pair.carry, block, named)
	}
	return stands, nil
}

// carryID gives next live's id when next names no id of its own, unless next names live's id
// elsewhere (named counts the ids next names) or no ask row or anchor could store it. A block
// whose markdown names an id, which a typed block's does when it was rendered from the document,
// keeps the one it names.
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

// UnchangedUploadedBlock reports whether next, a block of an upload, holds the content of live -
// the block of the live document it stands for - as an upload can write it: a mark covering
// live's text at one offset covers the same text at that offset in next. The anchor marks a
// markdown never holds are left out, as are the block ids, which say what a block is and not what
// it holds: where a block of the upload stands for a live block, a markdown that named an id named
// that block's own (StandIns), and an id the parse minted or repaired names nothing of the
// content. So are the attribute values outside the schema of each node and mark, which no
// markdown writes and which move no offset, as the stand-ins leave them out (writtenKey).
func UnchangedUploadedBlock(next, live *Node) bool {
	return equalNodeMarks(next, StripAnchorMarks(live), unchangedWrittenAttrs, sameWrittenMark)
}

// unchangedWrittenAttrs is unchangedContentAttrs over the attributes an upload writes: the values
// outside the schema left out.
func unchangedWrittenAttrs(n, o *Node) bool {
	nAttrs, oAttrs := n.Attrs, o.Attrs
	nAttrs.carried, oAttrs.carried = nil, nil
	return unchangedContentAttrs(&Node{Type: n.Type, Attrs: nAttrs}, &Node{Type: o.Type, Attrs: oAttrs})
}

// sameWrittenMark is sameMark over the attributes an upload writes: the values outside the schema
// left out.
func sameWrittenMark(a, b Mark) bool {
	return a.Type == b.Type && markAttrsEqual(MarkAttrs{Core: a.Attrs.Core}, MarkAttrs{Core: b.Attrs.Core})
}

// blockChildren is the blocks among node's children, in document order: every child but the
// inline nodes a textblock holds. The stand-in rules and the paths a parse records its written
// ids by count these alone, so a merge of two text runs cannot move a block's place.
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

// blockPathKey is the path of one block: its index among the block children of its parent, after
// the path of that parent, which is empty for the document.
func blockPathKey(parent string, index int) string {
	if parent == "" {
		return strconv.Itoa(index)
	}
	return parent + "/" + strconv.Itoa(index)
}

// writtenBlockIDs is the id each block of doc names, keyed by the block's path (blockPathKey). A
// parse records it before it carries or mints any id, so the upload's alignment reads the ids
// its markdown wrote and no id the carry or the stamp gave (alignUpload). Only a typed block's
// markdown names an id, so markdown naming none records nothing.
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

// isUntypedContainer reports whether nodeType is an untyped block whose identity is its place in
// the tree and not what it holds, the one kind of block that keeps live's id through an edit in
// place (carryBlockIDs). Each holds blocks and no text of its own, so an edit inside it changes
// what it holds and not which block it is: a bullet or an ordered list is the run of items at its
// place, and a list item, a task item among them (a list item whose checked attribute is set), is
// one place in that run; a blockquote quotes the blocks it holds; a footnote definition holds the
// blocks of the note at its place; a table is the grid at its place, and a header row, a row, a
// header cell and a cell are one row or one cell of that grid, a cell holding the one paragraph
// written there.
// Nothing else is on the list: a textblock and a frontmatter block are their text, an hr has
// neither content nor attributes to change, and html, an image, a hard break and a footnote
// reference are inline atoms, which hold no block id.
func isUntypedContainer(nodeType string) bool {
	switch nodeType {
	case "bullet_list", "ordered_list", "list_item", "blockquote", "footnote_definition",
		"table", "table_header_row", "table_row", "table_header", "table_cell":
		return true
	}
	return false
}

// unchangedContentAttrs compares a block's attributes in an upload, next, and in the live
// document with its id left out, which is what the carry gives: an untyped block's whole, and a
// typed block's but for the server state an upload resets, the answer included. The answer is
// held apart because the settlement writes back, from the ask's node, what the stored bytes keep
// of it (docs.rollWindowAskAttributes while another build serves, docs.keptAskState once one
// does), and an agent composing a document body cannot know the answer a person gave: an answered
// ask whose question text is unchanged must still read as unchanged, or it takes a fresh id,
// orphans the row holding that answer and opens a second row on the same question.
func unchangedContentAttrs(next, live *Node) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, true)
}

// sameContainerAttrs compares an untyped container's own attributes in next and live as its id
// reads them: as unchangedContentAttrs compares them, the values outside the schema included, but
// for a list's or a list item's spread, which follows the blocks its items hold and the blank
// lines between them, so that an insert into a tight item changes it and no person sets it alone.
func sameContainerAttrs(next, live *Node) bool {
	n, l := &Node{Type: next.Type, Attrs: next.Attrs}, &Node{Type: live.Type, Attrs: live.Attrs}
	setListSpread(n, Attr[bool]{})
	setListSpread(l, Attr[bool]{})
	return unchangedContentAttrs(n, l)
}
