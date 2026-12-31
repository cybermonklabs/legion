package pmdoc

import (
	"errors"
	"fmt"
	"slices"
)

// SparseDocument is a document an agent edit's batch reads only the touched top-level blocks of:
// each block it did not read stands in it as an unfilled stand-in, which occupies that block's
// positions and holds none of its content. Its stand-ins and its tree are this package's alone, so
// no reader outside it can take a sparse document for a whole one: Whole is the one way from it to
// a *Node, and it refuses a document holding a stand-in. Every other read reads by block (Block,
// LiveIndex, WalkRead) or by position, and refuses or passes over a block the edit did not read.
//
// A tree read whole is a SparseDocument holding no stand-in (WholeDocument), so the code an edit
// runs takes one type whichever way its document was read.
type SparseDocument struct {
	doc   *Node
	slots *sparseSlots
}

// WholeDocument is doc, a tree read whole, as a sparse document holding no stand-in, and nil for
// a nil doc.
func WholeDocument(doc *Node) *SparseDocument {
	if doc == nil {
		return nil
	}
	return &SparseDocument{doc: doc}
}

// NewSparseDocument is the document an agent edit's batch starts from: an unfilled stand-in for
// each top-level block of the live document, at the range that block takes, in document order.
// Every tree an operation leaves of it shares its stand-ins, so a stand-in filled in place (Fill)
// is read in each of them. It refuses bounds that do not follow one another from position 0,
// which are no document's, and a block past what a stand-in holds.
func NewSparseDocument(bounds []Range) (*SparseDocument, error) {
	nodes := make([]Node, len(bounds))
	slots := make([]standIn, len(bounds))
	children := make([]*Node, len(bounds))
	end := 0
	for index, bound := range bounds {
		size := bound.To - bound.From
		if bound.From != end || !standInFits(index, size) {
			return nil, fmt.Errorf("%w: block %d stands at %d-%d, where the blocks before it end at %d", ErrStandIn, index, bound.From, bound.To, end)
		}
		slots[index] = standIn{live: int32(index), size: int32(size)}
		nodes[index] = Node{Type: standInType, Attrs: Attrs{Core: &slots[index]}}
		children[index] = &nodes[index]
		end = bound.To
	}
	return &SparseDocument{doc: &Node{Type: "doc", Children: children}, slots: &sparseSlots{}}, nil
}

func (d *SparseDocument) derived(doc *Node) *SparseDocument {
	if doc == nil {
		return nil
	}
	if d == nil {
		return &SparseDocument{doc: doc}
	}
	return &SparseDocument{doc: doc, slots: d.slots}
}

func (d *SparseDocument) node() *Node {
	if d == nil {
		return nil
	}
	return d.doc
}

var errWholeStandIn = fmt.Errorf("%w: a reader wants the whole document, and this edit read only the blocks it touched", ErrStandIn)

// Whole is the document as a whole tree, and ErrStandIn where it holds a block no edit read: a
// reader of the whole document would answer for another document there.
func (d *SparseDocument) Whole() (*Node, error) {
	doc := d.node()
	if holdsStandIn(doc) {
		return nil, errWholeStandIn
	}
	return doc, nil
}

// WithBlocks is d as a whole tree, each block it did not read taken from blocks by its top-level
// index: a new root sharing d's read blocks. It answers ErrStandIn where blocks lacks one.
func (d *SparseDocument) WithBlocks(blocks map[int]*Node) (*Node, error) {
	doc := d.node()
	if doc == nil {
		return nil, nil
	}
	whole := *doc
	whole.Children = slices.Clone(doc.Children)
	for index, block := range whole.Children {
		if !block.unfilled() {
			continue
		}
		read := blocks[index]
		if read == nil || read.unfilled() {
			return nil, fmt.Errorf("%w: top-level block %d was not read", ErrStandIn, index)
		}
		whole.Children[index] = read
	}
	return &whole, nil
}

// Unread is the top-level index of each block of d no edit read.
func (d *SparseDocument) Unread() map[int]struct{} {
	unread := map[int]struct{}{}
	for index := range d.Blocks() {
		if d.doc.Children[index].unfilled() {
			unread[index] = struct{}{}
		}
	}
	return unread
}

// Blocks is how many top-level blocks the document holds, read or not.
func (d *SparseDocument) Blocks() int {
	if d == nil || d.doc == nil {
		return 0
	}
	return len(d.doc.Children)
}

// Block is the top-level block at index, and false where the edit did not read it or the
// document holds no block there.
func (d *SparseDocument) Block(index int) (*Node, bool) {
	if index < 0 || index >= d.Blocks() {
		return nil, false
	}
	block := d.doc.Children[index]
	if block.unfilled() {
		return nil, false
	}
	return block, true
}

// LiveIndex is the top-level index in the live document of the block standing at index, read or
// not, and false for a block the edit changed or made, which stands for none.
func (d *SparseDocument) LiveIndex(index int) (int, bool) {
	if index < 0 || index >= d.Blocks() {
		return 0, false
	}
	return d.liveIndex(d.doc.Children[index])
}

// Equal reports whether d and o hold the same blocks: a block no edit read equals only a
// stand-in for the same live block (Node.Equal).
func (d *SparseDocument) Equal(o *SparseDocument) bool {
	return d.node().Equal(o.node())
}

// EqualWithBlockIDs is Equal comparing each node's block id as well (Node.EqualWithBlockIDs).
func (d *SparseDocument) EqualWithBlockIDs(o *SparseDocument) bool {
	return d.node().EqualWithBlockIDs(o.node())
}

// EqualOutsideServerState is Equal setting aside the attributes the server owns
// (Node.EqualOutsideServerState).
func (d *SparseDocument) EqualOutsideServerState(o *SparseDocument) bool {
	return d.node().EqualOutsideServerState(o.node())
}

// Runs is the change from the live document, of liveBlocks top-level blocks, to d, and the blocks
// it changed or inserted, in document order.
//
// The children kept (BlockKept) are the longest run of them whose live indexes increase, and of
// the runs as long, the one keeping the most blocks no move of the batch named, whether the edit
// read them or not; so a block moved is a deletion of its old place and an insertion of the block,
// every block it passes is kept, and a write re-creates the moved block rather than a block a
// browser may be typing into. A child standing for no live block - every node an operation made,
// since a copy carries no live index - or for a live block the kept run leaves out is BlockChanged
// where it stands in the place of a live block the runs have not taken yet, one for one, and
// BlockInserted beyond that; a live block no kept child stands for is BlockDeleted.
//
// It reads each child's live index and nothing under it, so it costs the document's top-level
// blocks and never their content: one pass where the children stand in their live order, and
// O(n log n) in the top-level blocks where a move broke that order. A tree read whole
// (WholeDocument) names no live block, so every block of it is changed or inserted.
func (d *SparseDocument) Runs(liveBlocks int) ([]BlockRun, []*Node) {
	return sparseRuns(d, liveBlocks)
}

// Rebase makes d's stand-ins name their places in d, the document an edit wrote, rather than in
// its input. Call it only after the batch has made every read against that input, including those
// of trees sharing the stand-ins. It changes no content and reads no block.
func (d *SparseDocument) Rebase() {
	doc := d.node()
	if doc == nil {
		return
	}
	for index, block := range doc.Children {
		if slot := d.slot(block); slot != nil {
			slot.live = int32(index)
		}
	}
}

// Appending is d with blocks after its own top-level blocks, sharing d's blocks.
func (d *SparseDocument) Appending(blocks []*Node) *SparseDocument {
	return d.derived(&Node{Type: "doc", Children: slices.Concat(d.node().Children, blocks)})
}

// Replacing is d with each top-level block of blocks in its place by index: a new root sharing
// every other block of d, read or not.
func (d *SparseDocument) Replacing(blocks map[int]*Node) *SparseDocument {
	doc := d.node()
	next := *doc
	next.Children = slices.Clone(doc.Children)
	for index, block := range blocks {
		next.Children[index] = block
	}
	return d.derived(&next)
}

// DoubledMarkWrites is the place of each block that runs writes and that carries a mark type twice
// (CarriesAMarkTwice): the document may hold another tree there than d does once the write is made.
func (d *SparseDocument) DoubledMarkWrites(runs []BlockRun) []int {
	var doubled []int
	children, next := d.node().Children, 0
	for _, run := range runs {
		if run.Edit == BlockDeleted {
			continue
		}
		for index := next; run.Edit != BlockKept && index < next+run.Blocks; index++ {
			if CarriesAMarkTwice(children[index]) {
				doubled = append(doubled, index)
			}
		}
		next += run.Blocks
	}
	return doubled
}

// WalkRead visits the nodes of the top-level blocks the edit read, in document order, as Walk
// visits a tree, and never the root or a block no edit read: it is a partial walk wherever the
// document is sparse. A visit answering false ends the walk.
func (d *SparseDocument) WalkRead(visit func(*Node) bool) {
	doc := d.node()
	if doc == nil || visit == nil {
		return
	}
	for _, block := range doc.Children {
		if !block.unfilled() && !walkNodes(block, visit) {
			return
		}
	}
}

// BlockText is BlockText over the blocks the edit read: a block no edit read carries no id to
// key its text by.
func (d *SparseDocument) BlockText() map[string]string {
	return BlockText(d.node())
}

// BlocksGainingText is BlocksGainingText over the blocks the edit read. A stand-in filled during
// an operation is filled in place in the document before it too, so prior must be that document's
// BlockText taken after the operation, or such a block reads as new text.
func (d *SparseDocument) BlocksGainingText(prior map[string]string) ([]string, map[string]string) {
	return BlocksGainingText(prior, d.node())
}

// Size is the document's size in ProseMirror positions, a block no edit read taking its own.
func (d *SparseDocument) Size() int {
	return Size(d.node())
}

// Empty is EmptyDocument of d, and read false where the answer is the content of a block no edit
// read: the document's only block.
func (d *SparseDocument) Empty() (empty, read bool) {
	doc := d.node()
	if doc == nil {
		return false, true
	}
	if len(doc.Children) == 1 && doc.Children[0].unfilled() {
		return false, false
	}
	return EmptyDocument(doc), true
}

// ContainingTextblock is ContainingTextblock over d: a position inside a block no edit read is in
// no textblock it can name. It reads the one top-level block holding position. Its last ancestor,
// the document's own node, stands for the document holding none of its blocks, so no reader takes
// it for the document.
func (d *SparseDocument) ContainingTextblock(position int) (TextblockAt, bool) {
	alone, _, start, ok := d.blockAround(position)
	if !ok {
		return TextblockAt{}, false
	}
	at, found := ContainingTextblock(alone, position-start)
	alone.Children = nil
	if !found {
		return TextblockAt{}, false
	}
	at.Content = Range{From: at.Content.From + start, To: at.Content.To + start}
	return at, true
}

// MarkerAt is the marker of the block whose text starts at position, and ErrStandIn for a position
// inside a block no edit read. The marker of a top-level list's items alternates with the lists
// before it (otherListMarkers), so read fills, by live index, each unread block back to the first
// that ends that run.
func (d *SparseDocument) MarkerAt(position int, read func(live int) error) (BlockMarker, bool, error) {
	alone, index, start, ok := d.blockAround(position)
	if !ok {
		return BlockMarker{}, false, standInWithin(d.node(), Range{From: position, To: position})
	}
	marker, depth, found := markerAt(alone, position-start)
	if !found || depth != 3 || marker.Kind != MarkerOrdered && marker.Kind != MarkerBullet {
		return marker, found, nil
	}
	other, err := d.otherListMarker(index, read)
	if err != nil {
		return BlockMarker{}, false, err
	}
	marker.Other = other
	return marker, true, nil
}

func (d *SparseDocument) blockAround(position int) (alone *Node, index, start int, ok bool) {
	doc := d.node()
	index, start, ok = topLevelAround(doc, position)
	if !ok || doc.Children[index].unfilled() {
		return nil, 0, 0, false
	}
	return &Node{Type: doc.Type, Attrs: doc.Attrs, Children: []*Node{doc.Children[index]}}, index, start, true
}

func (d *SparseDocument) otherListMarker(index int, read func(live int) error) (bool, error) {
	children := d.doc.Children
	class := markerClass(children[index])
	first := 0
scan:
	for at := index - 1; at >= 0; at-- {
		block := children[at]
		if slot := block.standIn(); slot != nil {
			if read == nil {
				return false, fmt.Errorf("%w: the marker of block %d depends on unread live block %d", ErrStandIn, index, slot.live)
			}
			if err := read(int(slot.live)); err != nil {
				return false, err
			}
			if block.unfilled() {
				return false, fmt.Errorf("%w: the marker of block %d depends on live block %d, which its read left unread", ErrStandIn, index, slot.live)
			}
		}
		switch markerClass(block) {
		case blockEmptyParagraph, class:
		default:
			first = at + 1
			break scan
		}
	}
	var markers listMarkers
	other := false
	for _, block := range children[first : index+1] {
		other = markers.next(markerClass(block))
	}
	return other, nil
}

// MarksCovering is MarksCovering over d.
func (d *SparseDocument) MarksCovering(r Range) (anchors, spans []Mark) {
	return MarksCovering(d.node(), r)
}

// TaskItemAt is TaskItemAt over d.
func (d *SparseDocument) TaskItemAt(position int) bool {
	return TaskItemAt(d.node(), position)
}

// BlockIDForRange is BlockIDForRange over d, and ErrStandIn for a range inside a block no edit
// read.
func (d *SparseDocument) BlockIDForRange(r Range) (string, error) {
	if err := standInWithin(d.node(), r); err != nil {
		return "", err
	}
	return BlockIDForRange(d.node(), r)
}

// WithoutWholeLinkWrittenAsItsText is WithoutWholeLinkWrittenAsItsText over d.
func (d *SparseDocument) WithoutWholeLinkWrittenAsItsText(spans []Mark, r Range) []Mark {
	return WithoutWholeLinkWrittenAsItsText(d.node(), spans, r)
}

// ValidSparseDocument is a SparseDocument its schema accepts. Its operations are ValidDocument's,
// each answering the document it leaves as a SparseDocument of the same batch; it has no whole
// reader but Whole.
type ValidSparseDocument struct {
	valid ValidDocument
	doc   *SparseDocument
}

// ValidateSparseDocument validates d, a document with no layout of its blocks: a tree read whole.
// A document holding a block no edit read has nothing that answers for that block's content, so
// it is refused with ErrStandIn rather than validated as if the block were empty.
func ValidateSparseDocument(d *SparseDocument, operation string) (ValidSparseDocument, error) {
	if err := wholeDocumentStandIn(d.node(), operation); err != nil {
		return ValidSparseDocument{}, err
	}
	valid, err := ValidateDocument(d.node(), operation)
	if err != nil {
		return ValidSparseDocument{}, err
	}
	return ValidSparseDocument{valid: valid, doc: d}, nil
}

// Sparse is d as a ValidSparseDocument holding no stand-in, for the code an agent edit's sparse
// documents share with whole trees.
func (d ValidDocument) Sparse() ValidSparseDocument {
	doc := WholeDocument(d.doc)
	if doc != nil && d.inexact != nil {
		doc.slots = &sparseSlots{inexact: d.inexact}
	}
	return ValidSparseDocument{valid: d, doc: doc}
}

// Document is the document d validated.
func (d ValidSparseDocument) Document() *SparseDocument {
	return d.doc
}

// Whole is d as a ValidDocument, and ErrStandIn where it holds a block no edit read
// (SparseDocument.Whole).
func (d ValidSparseDocument) Whole() (ValidDocument, error) {
	if _, err := d.doc.Whole(); err != nil {
		return ValidDocument{}, err
	}
	return d.valid, nil
}

// Splice is ValidDocument.Splice.
func (d ValidSparseDocument) Splice(r Range, with *Node) (*SparseDocument, error) {
	out, err := d.valid.Splice(r, with)
	return d.doc.derived(out), err
}

// SpliceCut is ValidDocument.SpliceCut.
func (d ValidSparseDocument) SpliceCut(r Range, with *Node) (*SparseDocument, CutRows, error) {
	out, cut, err := d.valid.SpliceCut(r, with)
	return d.doc.derived(out), cut, err
}

// InsertAt is ValidDocument.InsertAt.
func (d ValidSparseDocument) InsertAt(boundary Boundary, with *Node) (*SparseDocument, error) {
	out, err := d.valid.InsertAt(boundary, with)
	return d.doc.derived(out), err
}

// BlockBoundary is ValidDocument.BlockBoundary, its Holder and Parent never d's own root
// (rootless).
func (d ValidSparseDocument) BlockBoundary(target Range, after bool) (Boundary, error) {
	boundary, err := d.valid.BlockBoundary(target, after)
	return d.rootless(boundary), err
}

// ListBoundary is ValidDocument.ListBoundary, its Holder and Parent never d's own root
// (rootless).
func (d ValidSparseDocument) ListBoundary(target Range, after bool) (Boundary, error) {
	boundary, err := d.valid.ListBoundary(target, after)
	return d.rootless(boundary), err
}

func (d ValidSparseDocument) rootless(boundary Boundary) Boundary {
	root := d.valid.doc
	if root == nil || boundary.Holder != root && boundary.Parent != root {
		return boundary
	}
	stand := &Node{Type: root.Type, Attrs: root.Attrs}
	if boundary.Holder == root {
		boundary.Holder = stand
	}
	if boundary.Parent == root {
		boundary.Parent = stand
	}
	return boundary
}

// SetHeadingLevel is ValidDocument.SetHeadingLevel.
func (d ValidSparseDocument) SetHeadingLevel(position, level int) (*SparseDocument, error) {
	out, err := d.valid.SetHeadingLevel(position, level)
	return d.doc.derived(out), err
}

// SetTaskChecked is ValidDocument.SetTaskChecked.
func (d ValidSparseDocument) SetTaskChecked(position int, checked bool) (*SparseDocument, error) {
	out, err := d.valid.SetTaskChecked(position, checked)
	return d.doc.derived(out), err
}

// BlockIndexes is ValidDocument.BlockIndexes.
func (d ValidSparseDocument) BlockIndexes(target Range) (first, last int, err error) {
	return d.valid.BlockIndexes(target)
}

// InsertTableRows is ValidDocument.InsertTableRows.
func (d ValidSparseDocument) InsertTableRows(target Range, markdown string, after bool, labels []string, budget *WriteBudget) (*SparseDocument, bool, error) {
	out, inserted, err := d.valid.InsertTableRows(target, markdown, after, labels, budget)
	return d.doc.derived(out), inserted, err
}

// TableIndexErrorFor is the refusal of a row or column index of the table blockID. d's layout
// admitted its unread blocks, so the refusal reads no block but the table's. A table not found
// while d holds a block no edit read is ErrStandIn: the table can stand in that block.
func (d ValidSparseDocument) TableIndexErrorFor(blockID, axis, index, problem string) error {
	if d.valid.doc == nil {
		return wantsDocument("TableIndexErrorFor")
	}
	_, table, err := tableAt(d.valid.doc, blockID)
	if errors.Is(err, ErrTargetNotFound) && holdsStandIn(d.valid.doc) {
		return fmt.Errorf("%w: table %q is in no block this edit read", ErrStandIn, blockID)
	}
	if err != nil {
		return err
	}
	return tableIndexError(table, axis, index, problem)
}

// DeleteTableRow is ValidDocument.DeleteTableRow.
func (d ValidSparseDocument) DeleteTableRow(blockID string, index int) (*SparseDocument, error) {
	out, err := d.valid.DeleteTableRow(blockID, index)
	return d.doc.derived(out), err
}

// DeleteTableColumn is ValidDocument.DeleteTableColumn.
func (d ValidSparseDocument) DeleteTableColumn(blockID string, index int) (*SparseDocument, error) {
	out, err := d.valid.DeleteTableColumn(blockID, index)
	return d.doc.derived(out), err
}

// MoveBlock is ValidDocument.MoveBlock over a sparse document, without the read-back of the lists
// that the move changed: where it changed any, first and last are the blocks between which the
// moved document differs, and else last is below first. The moved block's slot is marked moved
// (markMoved), so the runs of the batch re-create that block rather than one it passed.
func (d ValidSparseDocument) MoveBlock(blockID string, target Range, after bool) (moved *SparseDocument, first, last int, err error) {
	before := d.valid.doc
	out, lists, err := d.valid.moveBlock(blockID, target, after)
	if err != nil {
		return nil, 0, -1, err
	}
	d.doc.markMoved(before, out, blockID)
	if len(lists) == 0 {
		return d.doc.derived(out), 0, -1, nil
	}
	first, last = 0, len(out.Children)-1
	for first < len(before.Children) && first <= last && out.Children[first] == before.Children[first] {
		first++
	}
	for old := len(before.Children) - 1; old >= first && last >= first && out.Children[last] == before.Children[old]; old-- {
		last--
	}
	return d.doc.derived(out), first, last, nil
}

func (d *SparseDocument) markMoved(before, after *Node, blockID string) {
	path, _, ok := findBlock(before, blockID)
	if !ok || len(path) != 1 {
		return
	}
	block := before.Children[path[0]]
	if path[0] < len(after.Children) && after.Children[path[0]] == block {
		return
	}
	if slot := d.slot(block); slot != nil {
		slot.moved = true
	}
}

// BlockDescendantIDs is ValidDocument.BlockDescendantIDs.
func (d ValidSparseDocument) BlockDescendantIDs(blockID string) ([]string, error) {
	return d.valid.BlockDescendantIDs(blockID)
}

// DeleteTextblock is ValidDocument.DeleteTextblock.
func (d ValidSparseDocument) DeleteTextblock(r Range) (*SparseDocument, bool, error) {
	out, removed, err := d.valid.DeleteTextblock(r)
	return d.doc.derived(out), removed, err
}

// DeleteBlockKeeping is ValidDocument.DeleteBlockKeeping.
func (d ValidSparseDocument) DeleteBlockKeeping(blockID string, held map[string]struct{}) (*SparseDocument, error) {
	out, err := d.valid.DeleteBlockKeeping(blockID, held)
	return d.doc.derived(out), err
}

// InsertInto is ValidDocument.InsertInto; the fragment it answers is the parsed markdown, a whole
// tree of its own.
func (d ValidSparseDocument) InsertInto(blockID string, parse func(parent string) (*Node, error)) (*SparseDocument, *Node, error) {
	out, fragment, err := d.valid.InsertInto(blockID, parse)
	return d.doc.derived(out), fragment, err
}

// BlockRange is ValidDocument.BlockRange.
func (d ValidSparseDocument) BlockRange(blockID string) (Range, error) {
	return d.valid.BlockRange(blockID)
}

// RetypeBlock is ValidDocument.RetypeBlock.
func (d ValidSparseDocument) RetypeBlock(blockID, typeName string, attributes map[string]any) (*SparseDocument, error) {
	out, err := d.valid.RetypeBlock(blockID, typeName, attributes)
	return d.doc.derived(out), err
}

// TableRowMarks is ValidDocument.TableRowMarks.
func (d ValidSparseDocument) TableRowMarks(blockID string, index int) ([]MarkRef, error) {
	return d.valid.TableRowMarks(blockID, index)
}

// TableColumnMarks is ValidDocument.TableColumnMarks.
func (d ValidSparseDocument) TableColumnMarks(blockID string, index int) ([]MarkRef, error) {
	return d.valid.TableColumnMarks(blockID, index)
}

// BlockRemoval is ValidDocument.BlockRemoval.
func (d ValidSparseDocument) BlockRemoval(blockID string, held map[string]struct{}) ([]int, error) {
	return d.valid.BlockRemoval(blockID, held)
}

// TextblockRemoval is ValidDocument.TextblockRemoval.
func (d ValidSparseDocument) TextblockRemoval(r Range) ([]int, error) {
	return d.valid.TextblockRemoval(r)
}

// UncoveredBlocks is ValidDocument.UncoveredBlocks.
func (d ValidSparseDocument) UncoveredBlocks(path []int, named map[string]struct{}) []string {
	return d.valid.UncoveredBlocks(path, named)
}
