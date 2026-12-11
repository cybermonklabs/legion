package pmdoc

import "slices"

// What a render records of each top-level block for the approval carry (INFRA-7453's plan,
// section 6, `moveApprovalAsk` and `carryApproval`): which blocks hold an ask block carrying one
// of the attributes a carry neutralises, and the block ids of the check blocks each block holds
// that carry a mark. The carry's edit side is its own rendering with those blocks, and no other,
// re-rendered neutralised and spliced in (Layout.SpliceSum), so it renders no whole document and
// reads no block the write left alone.

// askBlockAttributes is which of the attributes the manifest declares for an ask block the ask
// blocks of one top-level block carry, a bit for each in the manifest's declaration order, kept
// under the block's index for the blocks that hold one. The attributes a carry takes off are the
// caller's to name (Layout.AskAttributeBlocks): the layout keeps which of the declared ones each
// block holds, so the list the caller reads them against - docs' askServerAttributeNames, which
// that package froze to the eight a stored version may hold - stays that package's own and is
// spelled nowhere here.
type askBlockAttributes struct {
	block int32
	// held is the bit of each declared attribute an ask block of this block carries, whatever
	// its value: `withoutAskAttributes` takes an attribute off by the name its node holds, and
	// a typed block carries no attribute its type does not declare (Node.Validate).
	held uint32
}

// askAttributeBits is how many declared attributes askBlockAttributes.held holds. The shipped
// manifest declares ten for an ask block; a manifest declaring more than this answers no block
// at all (Layout.AskAttributeBlocks), which sends the caller to a read of its own.
const askAttributeBits = 32

// checkBlockMarks is the block ids of the check blocks one top-level block holds that carry a
// mark, in document order, kept under the block's index for the blocks that hold one. A check
// block carrying no id of its own is kept under "", as the approved version's unmarked ids keep
// it (docs' unmarkedCheckIDs).
type checkBlockMarks struct {
	block int32
	ids   []string
}

// checkBlockType is the typed block a check is, and CheckMarkNames its two marks: `subject`,
// what the check reads, and `program`, the program it reads. The names are the schema's
// (schema/blocks.json), which declares no flag for a mark, so they are spelled here, once for
// the fleet: this package reads them off a block it records (checkMarked) and docs reads them
// off the blocks a carry neutralises (its withoutGainedCheckMarks and checkBlockMarked).
const (
	askBlockType   = "ask"
	checkBlockType = "check"
)

// CheckMarkNames are the two marks of a check block, in the schema's order.
var CheckMarkNames = [...]string{"subject", "program"}

// checkMarked reports whether node, a check block, carries a mark: `subject` or `program` held
// as a non-empty string. A mark its node holds as null names none, as the renderer writes no
// null mark, which is how docs' checkBlockMarked reads it too.
func checkMarked(node *Node) bool {
	for _, name := range CheckMarkNames {
		if value, _ := node.Attrs.Block[name].(string); value != "" {
			return true
		}
	}
	return false
}

// recordApproval records what the carry reads of top-level block block, at index: the declared
// ask attributes its ask blocks carry and the ids of the check blocks it holds that carry a
// mark. It walks the block once, as recordUncreatable walks it, and records nothing for a block
// holding neither, which is almost every block of almost every document.
func (l *Layout) recordApproval(index int, block *Node) {
	ask, declared := typedBlock(askBlockType)
	var held uint32
	var ids []string
	Walk(block, func(node *Node) bool {
		switch node.Type {
		case askBlockType:
			for at, attr := range ask.Attributes {
				if at >= askAttributeBits {
					break
				}
				if _, carries := node.Attrs.Block[attr.Name]; carries {
					held |= 1 << at
				}
			}
		case checkBlockType:
			if checkMarked(node) {
				id := node.ID()
				ids = append(ids, id)
			}
		}
		return true
	})
	if declared && held != 0 {
		l.askAttributes = append(l.askAttributes, askBlockAttributes{block: int32(index), held: held})
	}
	if len(ids) > 0 {
		l.checkMarks = append(l.checkMarks, checkBlockMarks{block: int32(index), ids: ids})
	}
}

// carryApproval takes old block old's ask attributes and marked check ids into the new layout,
// under the index the new document gives the block: a block the change leaves alone holds the
// nodes it held, so it carries what the render that wrote it recorded.
func (s *splicer) carryApproval(old, index int) {
	for s.atAskAttributes < len(s.l.askAttributes) && s.l.askAttributes[s.atAskAttributes].block < int32(old) {
		s.atAskAttributes++
	}
	for s.atAskAttributes < len(s.l.askAttributes) && s.l.askAttributes[s.atAskAttributes].block == int32(old) {
		attributes := s.l.askAttributes[s.atAskAttributes]
		s.next.askAttributes = append(s.next.askAttributes, askBlockAttributes{block: int32(index), held: attributes.held})
		s.atAskAttributes++
	}
	for s.atCheckMarks < len(s.l.checkMarks) && s.l.checkMarks[s.atCheckMarks].block < int32(old) {
		s.atCheckMarks++
	}
	for s.atCheckMarks < len(s.l.checkMarks) && s.l.checkMarks[s.atCheckMarks].block == int32(old) {
		marks := s.l.checkMarks[s.atCheckMarks]
		s.next.checkMarks = append(s.next.checkMarks, checkBlockMarks{block: int32(index), ids: marks.ids})
		s.atCheckMarks++
	}
}

// AskAttributeBlocks is the index of each top-level block holding an ask block that carries one
// of names, in document order: the blocks an approval carry re-renders with those attributes
// taken off, and no other block of the document (docs' attributeRemovalCase). A name the
// manifest does not declare for an ask block is held by no block, since a typed block carries no
// attribute its type does not declare.
//
// ok is false where the layout cannot answer: it is nil, or the installed manifest declares more
// ask attributes than a block's record holds (askAttributeBits), and the caller reads the tree
// itself. The names are the caller's: this package keeps which declared attributes each block's
// ask blocks carry and spells no list of its own.
func (l *Layout) AskAttributeBlocks(names []string) (blocks []int, ok bool) {
	if l == nil {
		return nil, false
	}
	wanted, ok := askAttributeMask(names)
	if !ok {
		return nil, false
	}
	for _, attributes := range l.askAttributes {
		if attributes.held&wanted != 0 {
			blocks = append(blocks, int(attributes.block))
		}
	}
	return blocks, true
}

// askAttributeMask is the bit of each attribute of names the manifest declares for an ask block,
// and false where it declares more of them than a record holds (askAttributeBits). A manifest
// declaring no ask block declares no such attribute, so the mask is empty and no block holds one.
func askAttributeMask(names []string) (uint32, bool) {
	ask, declared := typedBlock(askBlockType)
	if declared && len(ask.Attributes) > askAttributeBits {
		return 0, false
	}
	var mask uint32
	if declared {
		for at, attr := range ask.Attributes {
			if slices.Contains(names, attr.Name) {
				mask |= 1 << at
			}
		}
	}
	return mask, true
}

// MarkedCheckBlocks is the index of each top-level block holding a check block that carries a
// mark, in document order: the blocks an approval carry re-renders with the marks its checks
// gained taken off, where the approved version's check of the same id held neither (docs'
// checkMarksCase), and the blocks a document holding no mark at all has none of.
func (l *Layout) MarkedCheckBlocks() []int {
	if l == nil {
		return nil
	}
	blocks := make([]int, 0, len(l.checkMarks))
	for _, marks := range l.checkMarks {
		blocks = append(blocks, int(marks.block))
	}
	if len(blocks) == 0 {
		return nil
	}
	return blocks
}

// MarkedCheckIDs is the block ids of the check blocks top-level block index holds that carry a
// mark, in document order, which a carry reads against the approved version's unmarked ids: none
// for a block holding no marked check. A check block carrying no id of its own stands under "".
// What it answers is the layout's own slice, which the caller only reads.
func (l *Layout) MarkedCheckIDs(index int) []string {
	if l == nil {
		return nil
	}
	for _, marks := range l.checkMarks {
		if marks.block > int32(index) {
			break
		}
		if marks.block == int32(index) {
			return marks.ids
		}
	}
	return nil
}
