package pmdoc

import "strconv"

// StandInBlocks pairs each block of live with the one block of next, a whole document's markdown
// parsed and carried over live, that stands in its place, as the upload's one alignment finds it
// (alignUpload): the block of a key that occurs once in each tree, an id:X block, a gap anchor, a
// block of a repeated key paired where its sub-gap holds as many blocks of that key on each side,
// and a block of one kind changed in place. An upload writes an anchor's mark again only inside
// the block standing for the one that held it (docs' ReplaceText), so a block with no stand-in
// leaves its anchors with no mark.
//
// written is the id each block of next names in the markdown, by the block's path
// (writtenBlockIDs), which the parse records before it carries or mints any id: a carried id
// says only that the carry paired the two blocks, and a minted one says nothing at all. The
// answer is keyed by the block of live itself and not by its id, since a live document can hold
// one id on two blocks until a settlement repairs it, and two marks in two such blocks must find
// two blocks.
func StandInBlocks(live, next *Node, written map[string]string) map[*Node]*Node {
	return standInBlocksWithin(live, next, written, alignBudget)
}

// standInBlocksWithin is StandInBlocks with budget in place of alignBudget.
func standInBlocksWithin(live, next *Node, written map[string]string, budget int) map[*Node]*Node {
	if live == nil || next == nil {
		return nil
	}
	compared := StripAnchorMarks(live)
	pairs := map[*Node]*Node{}
	for block, pair := range alignUploadWithin(compared, next, written, budget).pairs {
		if pair.standsIn {
			pairs[block] = pair.next
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	stands := make(map[*Node]*Node, len(pairs))
	liveTwins(live, compared, pairs, stands)
	return stands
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
// An id goes to a block of unchanged content, wherever the upload put it among blocks it
// inserted, deleted or moved, and to an untyped container the run rule keeps at its place though
// its contents changed, whose identity is that place rather than what it holds (isUntypedContainer).
// It goes onto nothing else: every other changed block, a leaf included - an edited or retyped
// paragraph, heading, code block or frontmatter - a typed block whose markdown names an id no
// live block holds, a block of a repeated content the alignment leaves out, and every block it
// pairs with nothing still take a fresh id from EnsureBlockIDs. An id next names anywhere is not
// carried, nor is one no ask row or anchor could store (storedBlockID). written is the id each
// block of next names, by path (writtenBlockIDs). A repeat live carries may be carried to both
// holders, and EnsureBlockIDs keeps it for the first, as it would have.
func carryBlockIDs(next, live *Node, written map[string]string) {
	carryBlockIDsWithin(next, live, written, alignBudget)
}

// carryBlockIDsWithin is carryBlockIDs with budget in place of alignBudget.
func carryBlockIDsWithin(next, live *Node, written map[string]string, budget int) {
	if next == nil || live == nil {
		return
	}
	named := blockIDCounts(next)
	for block, pair := range alignUploadWithin(StripAnchorMarks(live), next, written, budget).pairs {
		if !pair.carries || pair.kind == pairChanged && !isUntypedContainer(pair.next.Type) {
			continue
		}
		carryID(pair.next, block, named)
	}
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

// liveTwins translates pairs, keyed by the blocks of the comparison copy, to the blocks of live
// standing at the same places: StripAnchorMarks changes marks and the text runs under them
// alone, so the two trees hold the same blocks in the same order.
func liveTwins(live, compared *Node, pairs map[*Node]*Node, stands map[*Node]*Node) {
	blocks, copies := blockChildren(live), blockChildren(compared)
	if len(blocks) != len(copies) {
		return
	}
	for index, copied := range copies {
		if stand, paired := pairs[copied]; paired {
			stands[blocks[index]] = stand
		}
		liveTwins(blocks[index], copied, pairs, stands)
	}
}

// UnchangedUploadedBlock reports whether next, a block of an upload, holds the content of live -
// the block of the live document it stands for - as it stands: a mark covering live's text at
// one offset covers the same text at that offset in next. The anchor marks a markdown never
// holds are left out, as are the block ids, which say what a block is and not what it holds:
// where a block of the upload stands for a live block, a markdown that named an id named that
// block's own (StandInBlocks), and an id the parse minted or repaired names nothing of the
// content.
func UnchangedUploadedBlock(next, live *Node) bool {
	return equalNode(next, StripAnchorMarks(live), unchangedContentAttrs)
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
// parse records it before it carries or mints any id, so an upload can tell the ids its markdown
// wrote from the ids the carry and the stamp gave (StandInBlocks). Only a typed block's markdown
// names an id, so markdown naming none records nothing.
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
// the tree and not what it holds, the one kind of changed block the run rule's pair gives live's
// id (carryBlockIDs). Each holds blocks and no text of its own, so an edit inside it changes what it holds and
// not which block it is: a bullet or an ordered list is the run of items at its place, and a list
// item, a task item among them (a list item whose checked attribute is set), is one place in that
// run; a blockquote quotes the blocks it holds; a footnote definition holds the blocks of the
// note at its place; a table is the grid at its place, and a header row, a row, a header cell and
// a cell are one row or one cell of that grid, a cell holding the one paragraph written there.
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

// unchangedNode reports whether next leaves live as it is, but for the ids a block may be given
// and a typed block's server attributes (unchangedAttrs). A text run equal node for node is equal
// as a normalized run, so the children need no normalizing to be compared.
func unchangedNode(next, live *Node) bool {
	return equalNode(next, live, unchangedAttrs)
}

// unchangedAttrs compares a block's attributes in next and live: an untyped block's but for its
// id, which is what is carried; a typed block's whose markdown names an id, the one that markdown
// wrote and so part of what the block is, but for the server attributes an upload resets, the
// answer itself apart (attrsEqualOutsideServerState); and a typed block's that names no id but for
// its id, which is then carried like an untyped block's, and the whole of its server state, the
// answer included. The answer is held apart there because an upload resets a typed block's server
// state and the settlement writes back, from the ask's node, what the stored bytes keep of it
// (docs.rollWindowAskAttributes while another build serves, docs.keptAskState once one does), and an
// agent composing a document body cannot know the answer a person gave: an answered ask whose
// question text is unchanged must still read as unchanged, or it takes a fresh id, orphans the row
// holding that answer and opens a second row on the same question.
func unchangedAttrs(next, live *Node) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, next.ID() == "")
}

// unchangedContentAttrs compares a block's attributes with its id left out: an untyped block's
// as unchangedAttrs compares them, and a typed block's as it compares the attributes of one
// whose markdown names no id, the server state an upload resets left out with the id.
func unchangedContentAttrs(next, live *Node) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, true)
}
