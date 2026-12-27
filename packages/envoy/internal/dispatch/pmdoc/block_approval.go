package pmdoc

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
)

// Per-block ask attributes and check marks let approval readers find the blocks whose state
// matters without reading live holders. The approval carry compares the layout's recorded
// variants through Layout.CarryStream; it neither re-renders nor splices neutralised trees.

// askBlockAttributes is which of the attributes the manifest declares for an ask block the ask
// blocks of one top-level block carry, a bit for each in the manifest's declaration order, kept
// under the block's index for the blocks that hold one. The attributes a caller takes off are
// the caller's to name (Layout.AskAttributeBlocks): this package records every declared name,
// rather than keeping a second list of server-owned attributes.
type askBlockAttributes struct {
	block int32
	// held is the bit of each declared attribute an ask block of this block carries, whatever
	// its value: `withoutAskAttributes` takes an attribute off by the name its node holds, and
	// a typed block carries no attribute its type does not declare (Node.Validate).
	held uint32
}

// askAttributeBits is how many declared attributes askBlockAttributes.held holds. A manifest
// declaring more answers no block at all (Layout.AskAttributeBlocks), which sends the caller
// to a read of its own.
const askAttributeBits = 32

// checkBlockMarks is the block ids of the check blocks one top-level block holds that carry a
// mark (CheckMarksOf), in document order, kept under the block's index for the blocks that hold
// one. A check block carrying no id of its own is kept under "", as the approved version's marks
// keep it (docs' approvedCheckMarks).
type checkBlockMarks struct {
	block int32
	ids   []string
}

// askBlockType and checkBlockType name the typed blocks whose approval state the layout records.
const (
	askBlockType   = "ask"
	checkBlockType = "check"
)

// CheckMarks is which of a check block's two marks a block holds, a bit for each: subject names
// what the check reads, and program names the program it reads. schema/blocks.json declares no
// mark flag, so CheckMarksOf names the two attributes explicitly.
type CheckMarks uint8

const (
	CheckSubjectMark CheckMarks = 1 << iota
	CheckProgramMark
)

// CheckMarksOf reads which marks node, a check block, holds: a mark is held where the block holds
// the attribute as a string, whatever its value, an empty program included. A mark the node holds
// as null is none, as the renderer writes no null mark (nullReadsAbsent). The daemon's
// sameCheckBlock reads a mark the same way, so Dispatch and Legion read a check that gains one
// alike.
func CheckMarksOf(node *Node) CheckMarks {
	view := CheckOf(node)
	var marks CheckMarks
	if _, held := view.Subject(); held {
		marks |= CheckSubjectMark
	}
	if _, held := view.Program(); held {
		marks |= CheckProgramMark
	}
	return marks
}

// withoutCheckMarks takes marks off the check block attributes view reads, which the caller owns.
func withoutCheckMarks(view CheckView, marks CheckMarks) {
	if marks&CheckSubjectMark != 0 {
		view.ClearSubject()
	}
	if marks&CheckProgramMark != 0 {
		view.ClearProgram()
	}
}

// recordApproval records what the carry reads of top-level block block, at index: the declared
// ask attributes its ask blocks carry and the ids of the check blocks it holds that carry a
// mark. It walks the block once, as recordUncreatable walks it, and records nothing for a block
// holding neither, which is almost every block of almost every document.
func (records *blockRecords) recordApproval(index int, block *Node) {
	active.Load().recordApproval(records, index, block)
}

func (m *compiledManifest) recordApproval(records *blockRecords, index int, block *Node) {
	ask, declared := m.typedBlock(askBlockType)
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
			if CheckMarksOf(node) != 0 {
				id := node.ID()
				ids = append(ids, id)
			}
		}
		return true
	})
	if declared && held != 0 {
		records.askAttributes = append(records.askAttributes, askBlockAttributes{block: int32(index), held: held})
	}
	if len(ids) > 0 {
		records.checkMarks = append(records.checkMarks, checkBlockMarks{block: int32(index), ids: ids})
	}
}

// carryApproval takes old block old's ask attributes and marked check ids into the new layout,
// under the index the new document gives the block: a block the change leaves alone holds the
// nodes it held, so it carries what the render that wrote it recorded.
func (s *splicer) carryApproval(old, index int) {
	for _, attributes := range takeBlock(s.old.askAttributes, &s.atAskAttributes, func(record askBlockAttributes) int32 { return record.block }, old) {
		s.records.askAttributes = append(s.records.askAttributes, askBlockAttributes{block: int32(index), held: attributes.held})
	}
	for _, marks := range takeBlock(s.old.checkMarks, &s.atCheckMarks, func(record checkBlockMarks) int32 { return record.block }, old) {
		s.records.checkMarks = append(s.records.checkMarks, checkBlockMarks{block: int32(index), ids: marks.ids})
	}
}

// AskAttributeBlocks is the index of each top-level block holding an ask block that carries one
// of names, in document order: the blocks an approval carry re-renders with those attributes
// taken off, and no other block of the document (docs' attributeRemovalCase). A name the
// manifest does not declare for an ask block is held by no block, since a typed block carries no
// attribute its type does not declare.
//
// ok is false where the layout cannot answer: it is nil, its records are not measured
// (MeasureBlocks), or the installed manifest declares more ask attributes than a block's record
// holds (askAttributeBits), and the caller reads the tree itself. The names are the caller's: this
// package keeps which declared attributes each block's ask blocks carry and spells no list of its
// own.
func (l *Layout) AskAttributeBlocks(names []string) (blocks []int, ok bool) {
	records := l.measuredRecords()
	if records == nil {
		return nil, false
	}
	wanted, ok := l.schemaContext().manifest.askAttributeMask(names)
	if !ok {
		return nil, false
	}
	for _, attributes := range records.askAttributes {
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
	return active.Load().askAttributeMask(names)
}

func (m *compiledManifest) askAttributeMask(names []string) (uint32, bool) {
	ask, declared := m.typedBlock(askBlockType)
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
// mark (CheckMarksOf), in document order: the blocks whose checks may hold a mark an approval
// carry takes off, where the approved version's check of the same id lacked it (docs'
// checkMarksCase), and the blocks a document holding no mark at all has none of. A layout whose
// records are not measured answers from the carry census its render recorded
// (censusMarkedChecks). ok is false where the layout is nil or holds neither, and the caller reads
// the tree itself.
func (l *Layout) MarkedCheckBlocks() (blocks []int, ok bool) {
	records := l.measuredRecords()
	if records == nil {
		return l.censusMarkedChecks()
	}
	if len(records.checkMarks) == 0 {
		return nil, true
	}
	blocks = make([]int, 0, len(records.checkMarks))
	for _, marks := range records.checkMarks {
		blocks = append(blocks, int(marks.block))
	}
	return blocks, true
}

// MarkedCheckIDs is the block ids of the check blocks top-level block index holds that carry a
// mark (CheckMarksOf), in document order: none for a block holding no marked check. A check block
// carrying no id of its own stands under "". What it answers is the layout's own slice, which the
// caller only reads. A layout whose records are not measured answers from the carry census its
// render recorded. ok is false where the layout is nil or holds neither.
func (l *Layout) MarkedCheckIDs(index int) (ids []string, ok bool) {
	records := l.measuredRecords()
	if records == nil {
		if l == nil || l.census == nil {
			return nil, false
		}
		return l.censusMarkedIDs(index), true
	}
	for _, marks := range records.checkMarks {
		if marks.block > int32(index) {
			break
		}
		if marks.block == int32(index) {
			return marks.ids, true
		}
	}
	return nil, true
}

// censusMarkedChecks is MarkedCheckBlocks over the carry census a render recorded
// (renderWithLayout), whose units hold every check block, each with its marks (carryNode.marks),
// and false for a layout holding no census either.
func (l *Layout) censusMarkedChecks() ([]int, bool) {
	if l == nil || l.census == nil {
		return nil, false
	}
	var blocks []int
	for _, held := range *l.census {
		if len(markedCheckIDsOf(held.unit)) > 0 {
			blocks = append(blocks, int(held.block))
		}
	}
	return blocks, true
}

// censusMarkedIDs is MarkedCheckIDs of top-level block index over a carry census.
func (l *Layout) censusMarkedIDs(index int) []string {
	if l == nil || l.census == nil {
		return nil
	}
	if unit := censusUnit(*l.census, index); unit != nil {
		return markedCheckIDsOf(unit)
	}
	return nil
}

// markedCheckIDsOf is the id of each check block unit holds that carries a mark, in order.
func markedCheckIDsOf(unit *carryUnit) []string {
	var ids []string
	for _, node := range unit.nodes {
		if node.typ == "check" && node.marks != 0 {
			ids = append(ids, node.id)
		}
	}
	return ids
}

// AskWording is the canonical wording extracted while rendering an ask. Its fields and Options
// are immutable. A digest mismatch rejects equality; a hit still compares every field.
type AskWording struct {
	Question string
	Options  []AskWordingOption
	Multiple bool
	Urgency  string
	Digest   [sha256.Size]byte
}

type AskWordingOption struct {
	ID, Label, Description string
}

// NewAskWording takes ownership of options and normalises text as an ask's wording reader does.
// Option ids and urgency are identifiers, not text, and keep their bytes.
func NewAskWording(question string, options []AskWordingOption, multiple bool, urgency string) *AskWording {
	wording := &AskWording{Question: LineFeeds(question), Options: options, Multiple: multiple, Urgency: urgency}
	for index := range options {
		options[index].Label = LineFeeds(options[index].Label)
		options[index].Description = LineFeeds(options[index].Description)
	}
	hash := sha256.New()
	var header [9]byte
	write := func(tag byte, value string) {
		header[0] = tag
		binary.BigEndian.PutUint64(header[1:], uint64(len(value)))
		hash.Write(header[:])
		hash.Write([]byte(value))
	}
	write('q', wording.Question)
	header[0] = 'n'
	binary.BigEndian.PutUint64(header[1:], uint64(len(options)))
	hash.Write(header[:])
	for _, option := range options {
		write('i', option.ID)
		write('l', option.Label)
		write('d', option.Description)
	}
	many := "0"
	if multiple {
		many = "1"
	}
	write('m', many)
	write('u', urgency)
	hash.Sum(wording.Digest[:0])
	return wording
}

// Equal reports whether wording and other are the same wording: a digest mismatch answers false,
// and a digest hit still compares every field.
func (wording *AskWording) Equal(other *AskWording) bool {
	return wording != nil && other != nil && wording.Digest == other.Digest &&
		wording.Question == other.Question && wording.Multiple == other.Multiple &&
		wording.Urgency == other.Urgency && slices.Equal(wording.Options, other.Options)
}
