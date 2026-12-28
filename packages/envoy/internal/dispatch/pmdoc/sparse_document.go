package pmdoc

import (
	"fmt"
	"slices"
)

// SparseDocument is a document an agent edit's batch reads only the touched top-level blocks of:
// each block it did not read stands in it as an unfilled stand-in (StandIn), which occupies that
// block's positions and holds none of its content. Its tree is this package's alone, so no reader
// outside it can take a sparse document for a whole one: Whole is the one way from it to a *Node,
// and it refuses a document holding a stand-in. Every other read reads by block (Block,
// LiveIndex, WalkRead) or by position, and refuses or passes over a block the edit did not read.
//
// A tree read whole is a SparseDocument holding no stand-in (WholeDocument), so the code an edit
// runs takes one type whichever way its document was read.
type SparseDocument struct {
	doc *Node
}

// WholeDocument is doc, a tree read whole, as a sparse document holding no stand-in, and nil for
// a nil doc.
func WholeDocument(doc *Node) *SparseDocument {
	if doc == nil {
		return nil
	}
	return &SparseDocument{doc: doc}
}

// NewSparseDocument is the document whose top-level blocks are blocks: an agent edit's stand-ins
// (StandIn), which every tree an operation leaves shares, so a stand-in filled in place (Fill) is
// read in each of them.
func NewSparseDocument(blocks []*Node) *SparseDocument {
	return &SparseDocument{doc: &Node{Type: "doc", Children: blocks}}
}

// sparseDocument is doc as a SparseDocument, and nil for a nil doc.
func sparseDocument(doc *Node) *SparseDocument {
	if doc == nil {
		return nil
	}
	return &SparseDocument{doc: doc}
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
		if !block.Unfilled() {
			continue
		}
		read := blocks[index]
		if read == nil || read.Unfilled() {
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
		if d.doc.Children[index].Unfilled() {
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
	if block.Unfilled() {
		return nil, false
	}
	return block, true
}

// LiveIndex is the top-level index in the live document of the block standing at index, read or
// not, and false for a block the edit changed or made, which stands for none (Node.LiveIndex).
func (d *SparseDocument) LiveIndex(index int) (int, bool) {
	if index < 0 || index >= d.Blocks() {
		return 0, false
	}
	return d.doc.Children[index].LiveIndex()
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
	return sparseRuns(d.node(), liveBlocks)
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
		if block != nil && block.live != 0 {
			block.live = int32(index) + 1
		}
	}
}

// Appending is d with blocks after its own top-level blocks: the document a verdict over every
// block a write would hold beside d's own weighs (RepeatedBlockIDSparse), sharing d's blocks.
func (d *SparseDocument) Appending(blocks []*Node) *SparseDocument {
	return &SparseDocument{doc: &Node{Type: "doc", Children: slices.Concat(d.node().Children, blocks)}}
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
	return &SparseDocument{doc: &next}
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
		if !block.Unfilled() && !walkNodes(block, visit) {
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
	if len(doc.Children) == 1 && doc.Children[0].Unfilled() {
		return false, false
	}
	return EmptyDocument(doc), true
}

// ContainingTextblock is ContainingTextblock over d: a position inside a block no edit read is in
// no textblock it can name.
func (d *SparseDocument) ContainingTextblock(position int) (TextblockAt, bool) {
	return ContainingTextblock(d.node(), position)
}

// MarkerAt is MarkerAt over d.
func (d *SparseDocument) MarkerAt(position int) (BlockMarker, bool) {
	return MarkerAt(d.node(), position)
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
	return ValidSparseDocument{valid: d, doc: sparseDocument(d.doc)}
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
	return sparseDocument(out), err
}

// InsertAt is ValidDocument.InsertAt.
func (d ValidSparseDocument) InsertAt(boundary Boundary, with *Node) (*SparseDocument, error) {
	out, err := d.valid.InsertAt(boundary, with)
	return sparseDocument(out), err
}

// BlockBoundary is ValidDocument.BlockBoundary.
func (d ValidSparseDocument) BlockBoundary(target Range, after bool) (Boundary, error) {
	return d.valid.BlockBoundary(target, after)
}

// ListBoundary is ValidDocument.ListBoundary.
func (d ValidSparseDocument) ListBoundary(target Range, after bool) (Boundary, error) {
	return d.valid.ListBoundary(target, after)
}

// BlockIndexes is ValidDocument.BlockIndexes.
func (d ValidSparseDocument) BlockIndexes(target Range) (first, last int, err error) {
	return d.valid.BlockIndexes(target)
}

// InsertTableRows is ValidDocument.InsertTableRows.
func (d ValidSparseDocument) InsertTableRows(target Range, markdown string, after bool, budget *WriteBudget) (*SparseDocument, bool, error) {
	out, inserted, err := d.valid.InsertTableRows(target, markdown, after, budget)
	return sparseDocument(out), inserted, err
}

// DeleteTableRow is ValidDocument.DeleteTableRow.
func (d ValidSparseDocument) DeleteTableRow(blockID string, index int) (*SparseDocument, error) {
	out, err := d.valid.DeleteTableRow(blockID, index)
	return sparseDocument(out), err
}

// DeleteTableColumn is ValidDocument.DeleteTableColumn.
func (d ValidSparseDocument) DeleteTableColumn(blockID string, index int) (*SparseDocument, error) {
	out, err := d.valid.DeleteTableColumn(blockID, index)
	return sparseDocument(out), err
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
		return sparseDocument(agreed), nil
	}
	if holdsStandIn(d.valid.doc) {
		return nil, fmt.Errorf("%w: the blocks a move touched do not decide how its lists read back, and the edit did not read them all", ErrStandIn)
	}
	return sparseDocument(d.SchemaContext().manifest.agreeAtTops(d.valid.doc, out, count, tops[:]...)), nil
}

// BlockDescendantIDs is ValidDocument.BlockDescendantIDs.
func (d ValidSparseDocument) BlockDescendantIDs(blockID string) ([]string, error) {
	return d.valid.BlockDescendantIDs(blockID)
}

// DeleteTextblock is ValidDocument.DeleteTextblock.
func (d ValidSparseDocument) DeleteTextblock(r Range) (*SparseDocument, bool, error) {
	out, removed, err := d.valid.DeleteTextblock(r)
	return sparseDocument(out), removed, err
}

// DeleteBlockKeeping is ValidDocument.DeleteBlockKeeping.
func (d ValidSparseDocument) DeleteBlockKeeping(blockID string, held map[string]struct{}) (*SparseDocument, error) {
	out, err := d.valid.DeleteBlockKeeping(blockID, held)
	return sparseDocument(out), err
}

// InsertInto is ValidDocument.InsertInto; the fragment it answers is the parsed markdown, a whole
// tree of its own.
func (d ValidSparseDocument) InsertInto(blockID string, parse func(parent string) (*Node, error)) (*SparseDocument, *Node, error) {
	out, fragment, err := d.valid.InsertInto(blockID, parse)
	return sparseDocument(out), fragment, err
}

// BlockRange is ValidDocument.BlockRange.
func (d ValidSparseDocument) BlockRange(blockID string) (Range, error) {
	return d.valid.BlockRange(blockID)
}

// RetypeBlock is ValidDocument.RetypeBlock.
func (d ValidSparseDocument) RetypeBlock(blockID, typeName string, attributes map[string]any) (*SparseDocument, error) {
	out, err := d.valid.RetypeBlock(blockID, typeName, attributes)
	return sparseDocument(out), err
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
