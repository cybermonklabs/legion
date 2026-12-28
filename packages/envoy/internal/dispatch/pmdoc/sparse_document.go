package pmdoc

import (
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
	doc *Node
	// slots is what the documents of one batch share of their stand-ins, and nil for a tree read
	// whole.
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
// each top-level block of the live document, at the range that block takes (LiveFinder.BlockBounds),
// in document order. Every tree an operation leaves of it shares its stand-ins, so a stand-in
// filled in place (Fill) is read in each of them. It refuses bounds that do not follow one another
// from position 0, which are no document's, and a block past what a stand-in holds.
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

// derived is doc, a tree an operation made of d, as a document of d's batch, and nil for a nil
// doc.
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

// errWholeStandIn is Whole's refusal. Callers probe Whole to choose between the whole path and a
// read by block, so the refusal is made once rather than on every edit that read in part.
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
// it changed or inserted, which NewSubstitutedFinder, UpdateDocumentBlocks, StreamDocumentToken
// and Layout.AgentSplice take (sparseRuns).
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

// Appending is d with blocks after its own top-level blocks: the document a verdict over every
// block a write would hold beside d's own weighs (RepeatedBlockIDSparse), sharing d's blocks.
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

// MarkerAt is MarkerAt over d: a position inside a block no edit read has no marker it can name.
// The marker of a top-level list's item depends on the blocks before that list, which the renderer
// alternates markers over (otherListMarkers), so those of them no edit read are read through read,
// which fills the stand-in of the live top-level block it is given, and refused (ErrStandIn) where
// read is nil.
func (d *SparseDocument) MarkerAt(position int, read func(live int) error) (BlockMarker, bool, error) {
	alone, index, start, ok := d.blockAround(position)
	if !ok {
		return BlockMarker{}, false, nil
	}
	marker, depth, found := markerAt(alone, position-start)
	if !found || depth != topLevelItemDepth || (marker.Kind != MarkerOrdered && marker.Kind != MarkerBullet) {
		return marker, found, nil
	}
	other, err := d.otherListMarker(index, read)
	if err != nil {
		return BlockMarker{}, false, err
	}
	marker.Other = other
	return marker, true, nil
}

// blockAround is the top-level block of d that position lies inside, past its opening and before
// its closing, as the one block of a document of its own, with its index and the position it
// starts at in d, so a position reader answers over that block alone and never over d's root. It
// is false where position lies in no block or in one no edit read.
func (d *SparseDocument) blockAround(position int) (alone *Node, index, start int, ok bool) {
	pos := 0
	for index, child := range d.node().Children {
		end := pos + nodeSize(child)
		if pos < position && position < end {
			if child.unfilled() {
				return nil, 0, 0, false
			}
			return &Node{Type: d.doc.Type, Attrs: d.doc.Attrs, Children: []*Node{child}}, index, pos, true
		}
		pos = end
	}
	return nil, 0, 0, false
}

// otherListMarker is otherListMarkers' answer for the top-level list at index of d: whether the
// renderer writes its items with the other marker. It reads the blocks before the list back to
// the first that ends the run of lists the renderer alternates over, filling each of them no edit
// read through read.
func (d *SparseDocument) otherListMarker(index int, read func(live int) error) (bool, error) {
	children := d.doc.Children
	class := markerClass(children[index])
	first := 0
scan:
	for at := index - 1; at >= 0; at-- {
		block := children[at]
		if slot := block.standIn(); slot != nil {
			if read == nil {
				return false, fmt.Errorf("%w: the marker of block %d depends on block %d, which this edit did not read", ErrStandIn, index, slot.live)
			}
			if err := read(int(slot.live)); err != nil {
				return false, err
			}
			if block.unfilled() {
				return false, fmt.Errorf("%w: the marker of block %d depends on block %d, which its read left unread", ErrStandIn, index, slot.live)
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

// BlockIDForRange is BlockIDForRange over d.
func (d *SparseDocument) BlockIDForRange(r Range) (string, error) {
	return BlockIDForRange(d.node(), r)
}

// WithoutWholeLinkWrittenAsItsText is WithoutWholeLinkWrittenAsItsText over d.
func (d *SparseDocument) WithoutWholeLinkWrittenAsItsText(spans []Mark, r Range) []Mark {
	return WithoutWholeLinkWrittenAsItsText(d.node(), spans, r)
}

// ValidSparseDocument is a SparseDocument its schema accepts, and the layout of the rendering its
// stand-ins' blocks were measured in, which answers for those blocks where an operation needs
// what they hold. Its operations are ValidDocument's, each answering the document it leaves as a
// SparseDocument; it has no whole reader.
type ValidSparseDocument struct {
	valid ValidDocument
	doc   *SparseDocument
}

// ValidateSparseDocument validates d with l, the layout of its unread stand-ins, so transforms
// make the same staged-element check as a fragment parsed beside that sparse document.
func (l *Layout) ValidateSparseDocument(d *SparseDocument, operation string) (ValidSparseDocument, error) {
	valid, err := l.schemaContext().ValidateDocument(d.node(), operation)
	if err != nil {
		return ValidSparseDocument{}, err
	}
	valid.layout = l
	return ValidSparseDocument{valid: valid, doc: d}, nil
}

// ValidateSparseDocument validates d, a document with no layout of its blocks: a tree read whole.
func (c SchemaContext) ValidateSparseDocument(d *SparseDocument, operation string) (ValidSparseDocument, error) {
	valid, err := c.ValidateDocument(d.node(), operation)
	if err != nil {
		return ValidSparseDocument{}, err
	}
	return ValidSparseDocument{valid: valid, doc: d}, nil
}

// Sparse is d as a ValidSparseDocument holding no stand-in, for the code an agent edit's sparse
// documents share with whole trees.
func (d ValidDocument) Sparse() ValidSparseDocument {
	return ValidSparseDocument{valid: d, doc: WholeDocument(d.doc)}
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

// SchemaContext identifies the manifest that validated d.
func (d ValidSparseDocument) SchemaContext() SchemaContext {
	return d.valid.SchemaContext()
}

// Splice is ValidDocument.Splice.
func (d ValidSparseDocument) Splice(r Range, with *Node) (*SparseDocument, error) {
	out, err := d.valid.Splice(r, with)
	return d.doc.derived(out), err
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

// rootless is boundary with d's own root, where it is the boundary's Holder or Parent, replaced by
// a node standing for the document holding none of its blocks, as ContainingTextblock's last
// ancestor is, so no reader takes it for the document. InsertAt finds the holder by the
// boundary's path, never by Holder.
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

// BlockIndexes is ValidDocument.BlockIndexes.
func (d ValidSparseDocument) BlockIndexes(target Range) (first, last int, err error) {
	return d.valid.BlockIndexes(target)
}

// InsertTableRows is ValidDocument.InsertTableRows.
func (d ValidSparseDocument) InsertTableRows(target Range, markdown string, after bool, budget *WriteBudget) (*SparseDocument, bool, error) {
	out, inserted, err := d.valid.InsertTableRows(target, markdown, after, budget)
	return d.doc.derived(out), inserted, err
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

// MoveBlock is ValidDocument.MoveBlock over a sparse document. A move into, out of or within a
// list makes each list it touches agree with how its markdown reads back. Where the layout
// decides that from the touched top-level blocks alone (Layout.agreeWithReadBackAt), they are read
// back by themselves; otherwise a whole document agrees as ValidDocument.MoveBlock does, telling
// count of each whole render, and a document holding a block no edit read answers ErrStandIn,
// which its caller answers by reading every block and moving again.
func (d ValidSparseDocument) MoveBlock(blockID string, target Range, after bool, count WholeRenderCount) (*SparseDocument, error) {
	out, tops, err := d.valid.moveBlock(blockID, target, after)
	if err != nil {
		return nil, err
	}
	if agreed, decided := d.valid.layout.agreeWithReadBackAt(d.valid.doc, out, tops); decided {
		d.doc.markMoved(d.valid.doc, out, blockID)
		return d.doc.derived(agreed), nil
	}
	if holdsStandIn(d.valid.doc) {
		return nil, fmt.Errorf("%w: the blocks a move touched do not decide how its lists read back, and the edit did not read them all", ErrStandIn)
	}
	d.doc.markMoved(d.valid.doc, out, blockID)
	return d.doc.derived(d.SchemaContext().manifest.agreeAtTops(d.valid.doc, out, count, tops[:]...)), nil
}

// markMoved marks the slot of before's top-level block blockID names as one a move of the batch
// named, where the move left it at another place in after, so sparseRuns re-creates it rather than
// a block it passed (longestIncreasingChildren).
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
