package docs

import (
	"context"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The sparse document an agent edit's batch runs on (dispatch://INFRA-7453, section 6). An edit
// used to read the whole document into a tree inside its speculation, run its operations on that
// tree and write the whole of it back. The head reads only the top-level blocks its operations
// touch: the batch starts from a document whose children are stand-ins (pmdoc.StandIn), nodes
// holding none of their block's content that occupy exactly its ProseMirror positions, and fills
// a stand-in with the block itself (pmdoc.ReadBlockInTransaction, pmdoc.Node.Fill) as an
// operation's locator reaches it.
//
// Every position of such a document is a position of the live document, so each range the
// locators answer applies to it unchanged, and an operation's path copy shares every stand-in it
// did not touch by pointer: one block is read once however many of the batch's trees stand it in.
//
// What a step would otherwise read of the whole document comes from three streamed passes made
// once each: the block bounds the stand-ins are built from, the block-id census the stamp and the
// repeated-id verdict are taken over (pmdoc.BlockIDCensus), and the document token
// (pmdoc.StreamDocumentToken). None of them holds a block or allocates in proportion to the
// document's text.

// sparseBatch is the live document as one agent edit's batch sees it: its top-level blocks'
// bounds and ids, the stand-in of each of them, and the transaction the batch reads a block in.
// It is built once per batch, inside that batch's speculation, and the trees the batch's
// operations leave share its stand-ins.
type sparseBatch struct {
	txn      *crdt.Transaction
	fragment *crdt.YXmlFragment
	// elements is the live document's top-level children, by index: what a fill reads its block
	// from. A child that is no element - a text run of the fragment's own - is nil, and filling
	// it is this layer's fault rather than a document's refusal.
	elements []*crdt.YXmlElement
	// stand is the stand-in of each live top-level block, shared by every tree of the batch, so
	// a fill reaches all of them.
	stand []*pmdoc.Node
	// census is every block id of the live document, which the stamp and the repeated-id verdict
	// read in place of walking the blocks the batch did not read.
	census pmdoc.BlockIDCensus
	// doc is the document the batch starts from: one stand-in for each live top-level block.
	doc *pmdoc.Node
	// layout is the layout of the rendering the write holds of that document, which the
	// per-block read-back verdicts are taken over, and nil where the write holds none.
	layout *pmdoc.Layout
	// filled counts the blocks read into the document, for the batch's own bookkeeping.
	filled int
	// ids is the block id of each live top-level block the read-back has had to name, read off
	// the element's own attribute and kept so no index is read twice (blockIDOfStandIn).
	ids map[int]string
}

// newSparseBatch is the sparse document of the document fragment holds, read inside txn: three
// streamed passes and no block. layout is the layout of the rendering the write holds of that
// document, which the batch takes its per-block read-back verdicts over.
//
// The read of the batch's blocks is counted once on the write's fork reads, whatever it fills
// afterwards (countSparseBatchRead): one agent edit reads its state once.
func (s *Service) newSparseBatch(txn *crdt.Transaction, fragment *crdt.YXmlFragment, layout *pmdoc.Layout) (*sparseBatch, error) {
	if fragment == nil {
		return nil, errDocUnloaded
	}
	finder := pmdoc.NewLiveFinder(txn, fragment)
	census, err := finder.BlockIDCensus()
	if err != nil {
		return nil, documentSchemaError(err)
	}
	currentBlockWork().streamedPass("BlockIDCensus")
	bounds, err := finder.BlockBounds(make([]pmdoc.Range, 0, census.Blocks()))
	if err != nil {
		return nil, documentSchemaError(err)
	}
	currentBlockWork().streamedPass("BlockBounds")
	children := fragment.Children()
	if len(children) != len(bounds) {
		return nil, fmt.Errorf("%w: the document holds %d top-level children and %d block bounds",
			pmdoc.ErrStandIn, len(children), len(bounds))
	}
	batch := &sparseBatch{
		txn:      txn,
		fragment: fragment,
		elements: make([]*crdt.YXmlElement, len(bounds)),
		stand:    make([]*pmdoc.Node, len(bounds)),
		census:   census,
		layout:   layout,
	}
	for index, bound := range bounds {
		element, isElement := children[index].(*crdt.YXmlElement)
		if isElement {
			batch.elements[index] = element
		}
		stand := pmdoc.StandIn(index, bound.To-bound.From)
		if stand == nil {
			return nil, fmt.Errorf("%w: block %d stands for %d positions", pmdoc.ErrStandIn, index, bound.To-bound.From)
		}
		batch.stand[index] = stand
	}
	batch.doc = &pmdoc.Node{Type: "doc", Children: batch.stand}
	s.countSparseBatchRead()
	if layout.TransactionReaderRefused() {
		done := wholeRenderAt("ReadUnshared", "refused content")
		countWholeRead("ReadUnshared")
		err := batch.fillAll()
		done()
		if err != nil {
			return nil, err
		}
	}
	return batch, nil
}

// countSparseBatchRead counts the one read of its state an agent edit's batch makes, beside the
// service-wide count its tests read (forkTreeCounts.read) and the write's own, which its log line
// reports as fork_reads. It records no whole row: the batch reads the blocks it touches, each
// counted where it is filled, and never the whole document.
func (s *Service) countSparseBatchRead() {
	s.forkTrees.read.Add(1)
	if scope := currentBlockWorkScope(); scope != nil {
		scope.write.forkTreeReads++
	}
}

// blocks is how many top-level blocks the live document holds.
func (b *sparseBatch) blocks() int {
	return len(b.stand)
}

// fill reads the live document's top-level block at index into the sparse document, in place, so
// every tree of the batch that shares its stand-in holds it from then on. A block already read,
// and one an operation replaced, is left as it is: a block is read once.
func (b *sparseBatch) fill(index int) error {
	if index < 0 || index >= len(b.stand) {
		return fmt.Errorf("%w: block %d of %d", pmdoc.ErrStandIn, index, len(b.stand))
	}
	stand := b.stand[index]
	if !stand.Unfilled() {
		return nil
	}
	element := b.elements[index]
	if element == nil {
		return fmt.Errorf("%w: top-level child %d is no element", pmdoc.ErrStandIn, index)
	}
	block, _, err := pmdoc.ReadBlockInTransaction(b.txn, element)
	if err != nil {
		return documentSchemaError(err)
	}
	if err := stand.Fill(block); err != nil {
		return err
	}
	b.filled++
	id := stand.ID()
	currentBlockWork().readBlock(id)
	return nil
}

// fillAll reads every block the batch has not read. It is the refusal paths' own step: a quote
// that matched nothing names the document's nearest blocks, and a block id no block carries names
// the block holding the operation's text, each of which the base reads the whole document for. A
// batch that is taken reads none of it.
func (b *sparseBatch) fillAll() error {
	for index := range b.stand {
		if err := b.fill(index); err != nil {
			return err
		}
	}
	return nil
}

// runs is the change from the live document to doc, a tree the batch's operations left, as every
// per-block primitive takes it (pmdoc.SparseRuns).
func (b *sparseBatch) runs(doc *pmdoc.Node) ([]pmdoc.BlockRun, []*pmdoc.Node) {
	return pmdoc.SparseRuns(doc, b.blocks())
}

// finder locates an operation's targets over the document as the batch then stands: the blocks
// the operations before it touched as they left them, every other block streamed from the live
// document (pmdoc.NewSubstitutedFinder). It reads no block of its own.
func (b *sparseBatch) finder(doc *pmdoc.Node) *pmdoc.LiveFinder {
	runs, blocks := b.runs(doc)
	return pmdoc.NewSubstitutedFinder(b.txn, b.fragment, runs, blocks)
}

// fillRange reads the blocks r spans in doc, the tree the operation about to run starts from, so
// that the operation finds them read. The blocks are found by one streamed pass of positions over
// the document as the batch stands (pmdoc.LiveFinder.BlockIndexes), which reads no block.
//
// A range lying in no top-level node is the locator's own refusal, which the operation answers.
func (b *sparseBatch) fillRange(doc *pmdoc.Node, r pmdoc.Range) error {
	first, last, err := b.finder(doc).BlockIndexes(r)
	if err != nil {
		return err
	}
	for index := first; index <= last && index < len(doc.Children); index++ {
		live, stands := doc.Children[index].LiveIndex()
		if !stands || !doc.Children[index].Unfilled() {
			continue
		}
		if err := b.fill(live); err != nil {
			return err
		}
	}
	return nil
}

// fillBlock reads the block holding blockID into doc, the tree the operation about to run starts
// from: a block the batch already holds - one it read or one an operation wrote - needs no read,
// and otherwise the live document's holder is read, the first in document order or, with last,
// the last in pre-order, as the caller's own rule is.
//
// It answers pmdoc.ErrTargetNotFound where no block of either document carries the id, which is
// the refusal every lookup by id has always given, so the caller dresses it as it dresses the
// refusal of the pmdoc call it was about to make. A pmdoc call answering pmdoc.ErrStandIn is this
// layer's fault - a block it was told to read and did not - and is never read as a miss.
func (b *sparseBatch) fillBlock(doc *pmdoc.Node, blockID string, last bool) error {
	if blockID == "" {
		return pmdoc.ErrTargetNotFound
	}
	if holdsBlockID(doc, blockID) {
		return nil
	}
	index, held := b.finder(doc).BlockIndex(blockID, last)
	if !held {
		return pmdoc.ErrTargetNotFound
	}
	if index < 0 || index >= len(doc.Children) {
		return fmt.Errorf("%w: block %q stands at %d of %d", pmdoc.ErrStandIn, blockID, index, len(doc.Children))
	}
	live, stands := doc.Children[index].LiveIndex()
	if !stands {
		return nil
	}
	return b.fill(live)
}

// holdsBlockID reports whether any node of doc the batch holds carries blockID: a block it read
// or one an operation wrote. An unfilled stand-in carries no attribute of its own and the walk
// does not enter it (pmdoc.Walk), so a block the batch has not read is never taken for a holder.
func holdsBlockID(doc *pmdoc.Node, blockID string) bool {
	found := false
	pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
		if id := node.ID(); id == blockID {
			found = true
			return false
		}
		return true
	})
	return found
}

// blockIDOfStandIn is the block id the live document carries at the top-level index block stands
// for, and "" for a node that stands for none: the read-back names an untouched block it must
// place a move against without reading it (blockIDNamer).
func (b *sparseBatch) blockIDOfStandIn(block *pmdoc.Node) string {
	index, stands := block.LiveIndex()
	if !stands {
		return ""
	}
	return b.blockIDOfLive(index)
}

// blockIDOfLive is the block id the live document's top-level block index carries, and "" where
// it carries none or the document has no block there. It reads the element's own block-id
// attribute, which holds no block of the document and costs one attribute, and keeps what it
// read so no index is read twice.
func (b *sparseBatch) blockIDOfLive(index int) string {
	if index < 0 || index >= len(b.elements) {
		return ""
	}
	if id, held := b.ids[index]; held {
		return id
	}
	element := b.elements[index]
	if element == nil {
		return ""
	}
	id := ""
	if value, held := element.GetAttributeValue(pmdoc.BlockIDAttr); held {
		id, _ = value.(string)
	}
	if b.ids == nil {
		b.ids = make(map[int]string)
	}
	b.ids[index] = id
	return id
}

// operationTouch is what one change did to the document's own blocks: the id of each top-level
// block it changed, inserted or deleted, and whether it changed the fragment's own children -
// an insertion or a deletion, which a move is both of. A deleted block is named by the live
// document's own id at its index, since the new document holds it nowhere.
//
// It is what the stored-state guard weighs against the room's commits
// (Service.refuseStoredStateConflict) and what the lost-write record reads the authored runs of
// (recordInsertedText).
func (b *sparseBatch) touchedBlocks(doc *pmdoc.Node, runs []pmdoc.BlockRun) operationTouch {
	out := operationTouch{ids: map[string]struct{}{}}
	name := func(block *pmdoc.Node) {
		if id := block.ID(); id != "" {
			out.ids[id] = struct{}{}
		}
	}
	index, live := 0, 0
	for _, run := range runs {
		switch run.Edit {
		case pmdoc.BlockKept:
			index += run.Blocks
			live += run.Blocks
		case pmdoc.BlockDeleted:
			out.children = true
			for range run.Blocks {
				if id := b.blockIDOfLive(live); id != "" {
					out.ids[id] = struct{}{}
				}
				live++
			}
		case pmdoc.BlockChanged:
			for range run.Blocks {
				if index < len(doc.Children) {
					name(doc.Children[index])
				}
				index++
				live++
			}
		default:
			out.children = true
			for range run.Blocks {
				if index < len(doc.Children) {
					name(doc.Children[index])
				}
				index++
			}
		}
	}
	return out
}

// operationTouch is what one operation did to the document's own blocks: the ids it changed,
// inserted or deleted, and whether it changed the fragment's own children. A later operation of
// a write running on its stored state is released where a commit since the read point touched
// any of them (Service.refuseStoredStateConflict).
type operationTouch struct {
	ids      map[string]struct{}
	children bool
}

// touchedTopLevel is operationTouch over two whole trees, for an operation that read the document
// whole: a block id one tree holds and the other does not, and a block whose node changed, with
// the children changed where the two lists of ids differ.
func touchedTopLevel(before, after *pmdoc.Node) operationTouch {
	out := operationTouch{ids: map[string]struct{}{}}
	if before == nil || after == nil {
		return out
	}
	was := make(map[string]*pmdoc.Node, len(before.Children))
	for _, child := range before.Children {
		if id := child.ID(); id != "" {
			was[id] = child
		}
	}
	stands := make(map[string]struct{}, len(after.Children))
	for index, child := range after.Children {
		id := child.ID()
		if id == "" {
			out.children = true
			continue
		}
		stands[id] = struct{}{}
		held, kept := was[id]
		if !kept {
			out.children, out.ids[id] = true, struct{}{}
			continue
		}
		if held != child && !child.Equal(held) {
			out.ids[id] = struct{}{}
		}
		if index >= len(before.Children) || before.Children[index] != held {
			out.children = true
		}
	}
	for id := range was {
		if _, held := stands[id]; !held {
			out.children, out.ids[id] = true, struct{}{}
		}
	}
	return out
}

// fillWritten reads every block of doc the change marks changed or inserted that the batch has
// not read, and records each block the operation copied: a move leaves an untouched block
// standing where the runs read it as a deletion and an insertion, and only a block the edit read
// can be written back (pmdoc.UpdateDocumentBlocks refuses a write of a stand-in).
//
// A block the runs read as changed is one the operation's path copy made a node of its own
// (the plan's P5), which the recorder holds in `copied`; an inserted block is new and no copy of
// anything.
func (b *sparseBatch) fillWritten(doc *pmdoc.Node) error {
	runs, _ := b.runs(doc)
	index := 0
	for _, run := range runs {
		switch run.Edit {
		case pmdoc.BlockDeleted:
		case pmdoc.BlockKept:
			index += run.Blocks
		default:
			for range run.Blocks {
				if index >= len(doc.Children) {
					index++
					continue
				}
				block := doc.Children[index]
				if block.Unfilled() {
					live, stands := block.LiveIndex()
					if !stands {
						return fmt.Errorf("%w: block %d of the change stands for none", pmdoc.ErrStandIn, index)
					}
					if err := b.fill(live); err != nil {
						return err
					}
				}
				if run.Edit == pmdoc.BlockChanged {
					id := block.ID()
					currentBlockWork().copiedBlock(id)
				}
				index++
			}
		}
	}
	return nil
}

// touchedBlockIDs is the id of each block of doc the batch changed or wrote - the blocks runs
// names changed and inserted - which is the set the lost-write record reads the authored runs of
// (recordInsertedText, pmdoc.AuthoredTextRuns): the blocks the write inserted into are among
// them, and no untouched block is walked for them.
func touchedBlockIDs(doc *pmdoc.Node, runs []pmdoc.BlockRun) map[string]struct{} {
	touched := make(map[string]struct{})
	index := 0
	for _, run := range runs {
		switch run.Edit {
		case pmdoc.BlockDeleted:
		case pmdoc.BlockKept:
			index += run.Blocks
		default:
			for range run.Blocks {
				if index >= 0 && index < len(doc.Children) {
					if id := doc.Children[index].ID(); id != "" {
						touched[id] = struct{}{}
					}
				}
				index++
			}
		}
	}
	return touched
}

// streamWriteToken is the document token of the state write's transaction stands at: a streamed
// pass inside a speculation on the document its operations run on, taken by the rule those
// operations take it by (operationDocument), with the write's own updates as priors and no
// change of its own, which answers the token a read of that whole state would encode and holds
// no block of it.
func (s *Service) streamWriteToken(ctx context.Context, write *liveWrite) (string, error) {
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return "", err
	}
	var token string
	if _, _, err := s.speculateOperation(write, doc, func(txn *crdt.Transaction) error {
		currentBlockWork().streamedPass("token")
		var streamErr error
		token, streamErr = pmdoc.StreamDocumentToken(txn, txn.GetXmlFragment(fragmentName), nil, nil)
		return streamErr
	}); err != nil {
		return "", err
	}
	return token, nil
}

// editLocator finds an operation's targets: over an agent edit's sparse document the substituted
// finder (pmdoc.LiveFinder), which answers what a finder over the whole document answers and
// reads no block of its own, and over a tree read whole that tree's own finder (wholeLocator).
type editLocator interface {
	FindWritten(quote string, occurrence *int) (pmdoc.Range, error)
	FindSpelling(quote string, occurrence, near *int) (pmdoc.Range, pmdoc.Spelling, error)
	FindListItem(quote string, occurrence *int) (pmdoc.Range, pmdoc.Spelling, error)
	// Heading is the range of the heading a `heading:` anchor names.
	Heading(title string, occurrence *int) (pmdoc.Range, error)
}

// wholeLocator is editLocator over a whole tree, the one every path outside an agent edit's batch
// holds: the batch's own quote finder over that tree, and the tree's heading search.
type wholeLocator struct {
	valid  pmdoc.ValidDocument
	quotes *pmdoc.QuoteFinder
}

func (w wholeLocator) FindWritten(quote string, occurrence *int) (pmdoc.Range, error) {
	return w.quotes.FindWritten(quote, occurrence)
}

func (w wholeLocator) FindSpelling(quote string, occurrence, near *int) (pmdoc.Range, pmdoc.Spelling, error) {
	return w.quotes.FindSpelling(quote, occurrence, near)
}

func (w wholeLocator) FindListItem(quote string, occurrence *int) (pmdoc.Range, pmdoc.Spelling, error) {
	return w.quotes.FindListItem(quote, occurrence)
}

// Heading is FindHeading over the whole tree.
func (w wholeLocator) Heading(title string, occurrence *int) (pmdoc.Range, error) {
	return w.valid.FindHeading(title, occurrence)
}

// wholeCauseLocatorMiss marks the whole read pmdoc.LiveFinder makes for an answer the streamed
// passes cannot give: a quote that matches nothing, whose miss names the document's nearest
// blocks, an occurrence out of range, and an ambiguity whose candidates carry the text around
// every match. It is work the edit did, so the recorder holds it with this cause.
const wholeCauseLocatorMiss = "locator miss"

// countLocatorWholeRead records reads whole reads the locator made, each with the cause it was
// made for. A read made outside a write is counted on no write, as every whole read is.
func countLocatorWholeRead(reads int) {
	scope := currentBlockWorkScope()
	if scope == nil {
		return
	}
	for range reads {
		scope.countWhole("LiveFinder", wholeCauseLocatorMiss)
	}
}

// sparseLocator is editLocator over a sparse document: the substituted finder, with the whole
// reads it makes for a miss, an out-of-range occurrence or an ambiguity counted as they are made.
type sparseLocator struct {
	finder  *pmdoc.LiveFinder
	counted *int
	batch   *sparseBatch
	doc     *pmdoc.Node
}

// newSparseLocator is the locator over the document doc stands for.
func (b *sparseBatch) locator(doc *pmdoc.Node) sparseLocator {
	return sparseLocator{finder: b.finder(doc), counted: new(int), batch: b, doc: doc}
}

// count records the whole reads the finder has made since the last count.
func (l sparseLocator) count() {
	if reads := l.finder.WholeReads(); reads > *l.counted {
		countLocatorWholeRead(reads - *l.counted)
		*l.counted = reads
	}
}

func (l sparseLocator) FindWritten(quote string, occurrence *int) (pmdoc.Range, error) {
	r, err := l.finder.FindWritten(quote, occurrence)
	l.count()
	return r, err
}

func (l sparseLocator) FindSpelling(quote string, occurrence, near *int) (pmdoc.Range, pmdoc.Spelling, error) {
	r, needle, err := l.finder.FindSpelling(quote, occurrence, near)
	l.count()
	if err != nil {
		return r, pmdoc.Spelling{}, err
	}
	return l.spelled(r, needle)
}

func (l sparseLocator) FindListItem(quote string, occurrence *int) (pmdoc.Range, pmdoc.Spelling, error) {
	r, needle, err := l.finder.FindListItem(quote, occurrence)
	l.count()
	if err != nil {
		return r, pmdoc.Spelling{}, err
	}
	return l.spelled(r, needle)
}

// spelled fills only the selected block. Written matches carry no markdown needle
// and need no read here; the operation reads their block when it uses the range.
func (l sparseLocator) spelled(r pmdoc.Range, needle string) (pmdoc.Range, pmdoc.Spelling, error) {
	if needle == "" {
		return r, pmdoc.Spelling{}, nil
	}
	if err := l.batch.fillRange(l.doc, r); err != nil {
		return pmdoc.Range{}, pmdoc.Spelling{}, err
	}
	at, ok := pmdoc.ContainingTextblock(l.doc, r.From)
	if !ok {
		return pmdoc.Range{}, pmdoc.Spelling{}, fmt.Errorf("%w: streamed markdown match has no textblock", pmdoc.ErrSchema)
	}
	spelling, ok := at.SpellingOf(r, needle)
	if !ok {
		return pmdoc.Range{}, pmdoc.Spelling{}, fmt.Errorf("%w: streamed markdown match has no spelling", pmdoc.ErrSchema)
	}
	return r, spelling, nil
}

// Heading is the range of the heading a `heading:` anchor names.
func (l sparseLocator) Heading(title string, occurrence *int) (pmdoc.Range, error) {
	r, err := l.finder.Heading(title, occurrence)
	l.count()
	return r, err
}

// token is the document token of the live document as the transaction now holds it, from one
// streamed pass that holds no block (pmdoc.StreamDocumentToken). The batch takes it before its
// operations run and again once its write has landed in the transaction, so an insert or a
// delete of a top-level block is in the second one.
func (b *sparseBatch) token() (string, error) {
	token, err := pmdoc.StreamDocumentToken(b.txn, b.fragment, nil, nil)
	if err != nil {
		return "", documentSchemaError(err)
	}
	currentBlockWork().streamedPass("token")
	return token, nil
}

// tokenWithMarks is token with every mark the document's text carries handed to visit in the
// same pass (pmdoc.StreamDocumentTokenAndMarks), which is how the anchor weigh sums the marks of
// a document whose blocks the edit did not read.
func (b *sparseBatch) tokenWithMarks(visit pmdoc.MarkVisitor) (string, error) {
	token, err := pmdoc.StreamDocumentTokenAndMarks(b.txn, b.fragment, nil, nil, visit)
	if err != nil {
		return "", documentSchemaError(err)
	}
	currentBlockWork().streamedPass("token")
	return token, nil
}

// checkPrecondition is checkEditPrecondition over a live document the edit has not read: the
// document's own token is the one the batch already streamed, and each block token a blocks
// precondition names is the span of that block alone (pmdoc.StreamBlockToken), so a precondition
// reads the blocks it names and no other. The refusals are checkEditPrecondition's own.
func (b *sparseBatch) checkPrecondition(document string, precondition model.EditPrecondition) (string, error) {
	if err := validateEditPrecondition(precondition); err != nil {
		return "", err
	}
	if precondition.Document != "" {
		if precondition.Document == document {
			return document, nil
		}
		current := document
		return "", &ErrPreconditionFailed{
			CurrentDocument: document,
			Mismatches: []model.EditPreconditionMismatch{{
				Scope: "document", Expected: precondition.Document, Current: &current,
			}},
		}
	}
	mismatches := make([]model.EditPreconditionMismatch, 0)
	for _, expected := range precondition.Blocks {
		token, found, err := pmdoc.StreamBlockToken(b.txn, b.fragment, expected.ID)
		if err != nil {
			return "", documentSchemaError(err)
		}
		currentBlockWork().streamedPass("block token")
		if !found {
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token,
			})
			continue
		}
		if expected.Token != token {
			current := token
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token, Current: &current,
			})
		}
	}
	if len(mismatches) == 0 {
		return document, nil
	}
	return "", &ErrPreconditionFailed{CurrentDocument: document, Mismatches: mismatches}
}

// spliceRead is the block the splice asks for by its index in the document the batch left: a
// block it wrote, or one it never read, which is read here and counted (pmdoc.Layout.AgentSplice
// renders a kept block again where the change flipped its list-marker flag).
func (b *sparseBatch) spliceRead(after *pmdoc.Node) func(index int) (*pmdoc.Node, error) {
	return func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= len(after.Children) {
			return nil, pmdoc.ErrSchema
		}
		block := after.Children[index]
		if block.Unfilled() {
			live, stands := block.LiveIndex()
			if !stands {
				return nil, pmdoc.ErrStandIn
			}
			if err := b.fill(live); err != nil {
				return nil, err
			}
		}
		return block, nil
	}
}
