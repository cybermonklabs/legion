package docs

import (
	"context"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// An agent edit's batch reads only the top-level blocks its operations touch.
// It starts from a sparse document (pmdoc.NewSparseDocument) whose children are stand-ins, nodes
// holding none of their block's content that occupy exactly its ProseMirror positions, and fills
// a stand-in with the block itself (pmdoc.ReadBlockInTransaction, pmdoc.SparseDocument.Fill) as
// an operation's locator reaches it.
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
// ids, the sparse document of them, and the transaction the batch reads a block in. It is built
// once per batch, inside that batch's speculation, and the trees the batch's operations leave
// share its sparse document's stand-ins.
type sparseBatch struct {
	txn      *crdt.Transaction
	schema   pmdoc.SchemaContext
	fragment *crdt.YXmlFragment
	write    *liveWrite
	// elements is the live document's top-level children, by index: what a fill reads its block
	// from. A child that is no element - a text run of the fragment's own - is nil, and filling
	// it is this layer's fault rather than a document's refusal.
	elements []*crdt.YXmlElement
	// census is every block id of the live document, which the stamp and the repeated-id verdict
	// read in place of walking the blocks the batch did not read.
	census pmdoc.BlockIDCensus
	// doc is the document the batch starts from: one stand-in for each live top-level block.
	doc *pmdoc.SparseDocument
	// layout is the layout of the rendering the write holds of that document, which the
	// per-block read-back verdicts are taken over, and nil where the write holds none. Where it is
	// an edit's copy holding totals (pmdoc.Layout.WithDocumentTotals), each block the batch reads
	// is measured into it (fill), so its verdicts take every other block's share from the totals.
	// markdown is that rendering.
	layout   *pmdoc.Layout
	markdown string
	// wholeFill says the batch has read every block (fillAll), after which fill measures none.
	wholeFill bool
	// ids is the block id of each live top-level block the read-back has had to name, by index,
	// read off the element's own attribute and kept so no index is read twice
	// (blockIDOfStandIn); named holds a bit for each index ids holds. Both are made at the first
	// name, as one string and one bit a block, where a map of them costs several words an entry.
	ids   []string
	named []uint64
}

// newSparseBatch is the sparse document of the document fragment holds, read inside txn: three
// streamed passes and no block. layout is the layout of the rendering the write holds of that
// document, which the batch takes its per-block read-back verdicts over.
//
// The read of the batch's blocks is counted once on the write's fork reads, whatever it fills
// afterwards (countSparseBatchRead): one agent edit reads its state once.
func (s *Service) newSparseBatch(write *liveWrite, txn *crdt.Transaction, fragment *crdt.YXmlFragment, schema pmdoc.SchemaContext, layout *pmdoc.Layout, markdown string, strictRepair bool) (*sparseBatch, error) {
	if fragment == nil {
		return nil, errDocUnloaded
	}
	finder := schema.NewSubstitutedFinder(txn, fragment, nil, nil)
	census, err := finder.BlockIDCensus()
	if err != nil {
		return nil, documentSchemaError(err)
	}
	// A conditional ID repair uses the strict transaction reader's verdict,
	// unlike an ordinary edit. The layout already holds the exact refusal of
	// each flagged block; no block is read again to decide this guarded path.
	if strictRepair && len(census.RepairBlocks()) > 0 {
		if err := layout.TransactionReaderError(); err != nil {
			return nil, documentSchemaError(err)
		}
	}
	write.blockWork().streamedPass("BlockIDCensus")
	batch := &sparseBatch{
		txn:      txn,
		schema:   schema,
		fragment: fragment,
		write:    write,
		elements: make([]*crdt.YXmlElement, census.Blocks()),
		census:   census,
		layout:   layout,
		markdown: markdown,
	}
	bounds, err := finder.BlockBounds(make([]pmdoc.Range, 0, census.Blocks()))
	if err != nil {
		return nil, documentSchemaError(err)
	}
	write.blockWork().streamedPass("BlockBounds")
	if len(bounds) != len(batch.elements) {
		return nil, fmt.Errorf("%w: the census holds %d top-level blocks and %d block bounds", pmdoc.ErrStandIn, len(batch.elements), len(bounds))
	}
	// The fragment's children are read through EachChild, which builds no slice of them: a child
	// that is no element - a text run of the fragment's own - stays nil.
	children := 0
	fragment.EachChild(func(index int, child crdt.XMLNode) bool {
		children++
		if element, isElement := child.(*crdt.YXmlElement); isElement && index < len(bounds) {
			batch.elements[index] = element
		}
		return true
	})
	if children != len(bounds) {
		return nil, fmt.Errorf("%w: the document holds %d top-level children and %d block bounds",
			pmdoc.ErrStandIn, children, len(bounds))
	}
	if batch.doc, err = pmdoc.NewSparseDocument(bounds); err != nil {
		return nil, err
	}
	s.countSparseBatchRead(write)
	if layout.TransactionReaderRefused() {
		done := write.wholeRenderAt("ReadUnshared", wholeCauseRefusedContent)
		write.countWholeRead("ReadUnshared")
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
func (s *Service) countSparseBatchRead(write *liveWrite) {
	s.forkTrees.read.Add(1)
	if write != nil {
		write.forkTreeReads++
	}
}

// blocks is how many top-level blocks the live document holds.
func (b *sparseBatch) blocks() int {
	return len(b.elements)
}

// fill reads the live document's top-level block at index into the sparse document, in place, so
// every tree of the batch that shares its stand-in holds it from then on. A block already read,
// and one an operation replaced, is left as it is: a block is read once.
func (b *sparseBatch) fill(index int) error {
	if index < 0 || index >= len(b.elements) {
		return fmt.Errorf("%w: block %d of %d", pmdoc.ErrStandIn, index, len(b.elements))
	}
	if _, read := b.doc.Block(index); read {
		return nil
	}
	element := b.elements[index]
	if element == nil {
		return fmt.Errorf("%w: top-level child %d is no element", pmdoc.ErrStandIn, index)
	}
	block, _, err := b.schema.ReadBlockInTransaction(b.txn, element)
	if err != nil {
		return documentSchemaError(err)
	}
	if err := b.doc.Fill(index, block); err != nil {
		return err
	}
	filled, _ := b.doc.Block(index)
	b.write.blockWork().readBlock(filled.ID())
	if b.layout.HoldsDocumentTotals() && !b.wholeFill {
		// The block is measured as the batch reads it, so the verdicts over the document take its
		// record from the edit and every other block's share from the totals. A block whose bytes
		// are not the rendering's stays unmeasured, and each verdict that needs its record then
		// takes its whole path (pmdoc.Layout.keptTotals answers false for it).
		_ = b.layout.MeasureBlock(b.markdown, index, filled)
	}
	return nil
}

// fillAll reads every block the batch has not read for refusal diagnostics: a quote
// that matched nothing names the document's nearest blocks, and a block id no block carries names
// the block holding the operation's text. A successful batch needs neither whole-document read.
func (b *sparseBatch) fillAll() error {
	// A whole fill is the path of a verdict that reads every block, which needs no record of
	// one, so no block it reads is measured (fill).
	b.wholeFill = true
	for index := range b.elements {
		if err := b.fill(index); err != nil {
			return err
		}
	}
	return nil
}

// runs is the change from the live document to doc, a tree the batch's operations left, as every
// per-block primitive takes it (pmdoc.SparseDocument.Runs).
func (b *sparseBatch) runs(doc *pmdoc.SparseDocument) ([]pmdoc.BlockRun, []*pmdoc.Node) {
	return doc.Runs(b.blocks())
}

// finder locates an operation's targets over the document as the batch then stands: the blocks
// the operations before it touched as they left them, every other block streamed from the live
// document (pmdoc.NewSubstitutedFinder). It reads no block of its own.
func (b *sparseBatch) finder(doc *pmdoc.SparseDocument) *pmdoc.LiveFinder {
	runs, blocks := b.runs(doc)
	return b.schema.NewSubstitutedFinder(b.txn, b.fragment, runs, blocks)
}

// fillRange reads the blocks r spans in doc, the tree the operation about to run starts from, so
// that the operation finds them read. The blocks are found by one streamed pass of positions over
// the document as the batch stands (pmdoc.LiveFinder.BlockIndexes), which reads no block.
//
// A range lying in no top-level node is the locator's own refusal, which the operation answers.
func (b *sparseBatch) fillRange(doc *pmdoc.SparseDocument, r pmdoc.Range) error {
	first, last, err := b.finder(doc).BlockIndexes(r)
	if err != nil {
		return err
	}
	for index := first; index <= last && index < doc.Blocks(); index++ {
		if _, read := doc.Block(index); read {
			continue
		}
		live, stands := doc.LiveIndex(index)
		if !stands {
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
// the refusal every lookup by id gives, so the caller dresses it as it dresses the
// refusal of the pmdoc call it was about to make. A pmdoc call answering pmdoc.ErrStandIn is this
// layer's fault - a block it was told to read and did not - and is never read as a miss.
func (b *sparseBatch) fillBlock(doc *pmdoc.SparseDocument, blockID string, last bool) error {
	if blockID == "" {
		return pmdoc.ErrTargetNotFound
	}
	if holdsBlockID(doc, blockID) {
		return nil
	}
	index, held, err := b.finder(doc).BlockIndex(blockID, last)
	if err != nil {
		return err
	}
	if !held {
		return pmdoc.ErrTargetNotFound
	}
	if index < 0 || index >= doc.Blocks() {
		return fmt.Errorf("%w: block %q stands at %d of %d", pmdoc.ErrStandIn, blockID, index, doc.Blocks())
	}
	live, stands := doc.LiveIndex(index)
	if !stands {
		return nil
	}
	return b.fill(live)
}

// holdsBlockID reports whether any node of doc the batch holds carries blockID: a block it read
// or one an operation wrote. A block the batch has not read is never taken for a holder
// (pmdoc.SparseDocument.WalkRead).
func holdsBlockID(doc *pmdoc.SparseDocument, blockID string) bool {
	found := false
	doc.WalkRead(func(node *pmdoc.Node) bool {
		if id := node.ID(); id == blockID {
			found = true
			return false
		}
		return true
	})
	return found
}

// blockIDOfStandIn is the block id the live document carries at the top-level index the block at
// index of doc stands for, and "" for a block that stands for none: the read-back names an
// untouched block it must place a move against without reading it (blockIDNamer).
func (b *sparseBatch) blockIDOfStandIn(doc *pmdoc.SparseDocument, index int) string {
	live, stands := doc.LiveIndex(index)
	if !stands {
		return ""
	}
	return b.blockIDOfLive(live)
}

// blockIDOfLive is the block id the live document's top-level block index carries, and "" where
// it carries none or the document has no block there. It reads the element's own block-id
// attribute, which holds no block of the document and costs one attribute, and keeps what it
// read so no index is read twice.
func (b *sparseBatch) blockIDOfLive(index int) string {
	if index < 0 || index >= len(b.elements) {
		return ""
	}
	if b.named != nil && b.named[index>>6]&(1<<(index&63)) != 0 {
		return b.ids[index]
	}
	element := b.elements[index]
	if element == nil {
		return ""
	}
	id := ""
	if value, held := element.GetAttributeValue(pmdoc.BlockIDAttr); held {
		id, _ = value.(string)
	}
	if b.named == nil {
		b.ids, b.named = make([]string, len(b.elements)), make([]uint64, (len(b.elements)+63)/64)
	}
	b.ids[index] = id
	b.named[index>>6] |= 1 << (index & 63)
	return id
}

// touchedBlocks records the id of each top-level block doc changed, inserted or deleted,
// and whether it changed the fragment's own children: an insertion or a deletion,
// which a move is both of. A deleted block is named by the live document's own id at
// its index, since the new document holds it nowhere, and a changed block by that id as well as
// its new one, since a retype gives the block a new id and element in its place. A changed or
// deleted block whose live element carries no block id - one the batch's stamp then gave an id
// the room never holds - is named by the Yjs item of that element as well (childItemsAt), read
// before the batch writes. A block whose only change is the id the batch's stamp gave it is none
// the operation touched: it is recorded under that id with what the room names it by
// (operationTouch.renamed).
//
// It is what the stored-state guard weighs against the room's commits
// (Service.refuseStoredStateConflict) and what the lost-write record reads the authored runs of
// (recordInsertedText).
func (b *sparseBatch) touchedBlocks(doc *pmdoc.SparseDocument, runs []pmdoc.BlockRun) operationTouch {
	out := operationTouch{ids: map[string]struct{}{}}
	name := func(index int) {
		if block, read := doc.Block(index); read {
			if id := block.ID(); id != "" {
				out.ids[id] = struct{}{}
			}
		}
	}
	var idless []int
	var renamed []string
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
				} else {
					idless, renamed = append(idless, live), append(renamed, "")
				}
				live++
			}
		case pmdoc.BlockChanged:
			for range run.Blocks {
				was := b.blockIDOfLive(live)
				if block, stamped := b.stampedOnly(doc, index, live); !stamped {
					name(index)
					if was != "" {
						out.ids[was] = struct{}{}
					} else {
						idless, renamed = append(idless, live), append(renamed, "")
					}
				} else if id := block.ID(); id != was && was != "" {
					out.rename(id, roomName{id: was})
				} else if id != was {
					idless, renamed = append(idless, live), append(renamed, id)
				}
				index++
				live++
			}
		default:
			out.children = true
			for range run.Blocks {
				name(index)
				index++
			}
		}
	}
	if len(idless) > 0 {
		items, placed := childItemsAt(b.fragment, idless, len(b.elements))
		for at, id := range renamed {
			held := roomName{placed: placed}
			if placed {
				held.item = items[at]
			}
			if id != "" {
				out.rename(id, held)
			} else {
				out.name(held)
			}
		}
	}
	return out
}

func (b *sparseBatch) stampedOnly(doc *pmdoc.SparseDocument, index, live int) (*pmdoc.Node, bool) {
	block, read := doc.Block(index)
	if !read {
		return nil, false
	}
	start, _ := b.doc.Block(live)
	return block, block == start
}

func childItemsAt(fragment *crdt.YXmlFragment, indexes []int, children int) ([]crdt.ID, bool) {
	items := make([]crdt.ID, 0, len(indexes))
	live, whole := 0, true
	fragment.EachChildItem(func(id crdt.ID, length uint64, deleted bool) bool {
		if deleted {
			return true
		}
		if length != 1 {
			whole = false
			return false
		}
		if len(items) < len(indexes) && indexes[len(items)] == live {
			items = append(items, id)
		}
		live++
		return true
	})
	if !whole || live != children || len(items) != len(indexes) {
		return nil, false
	}
	return items, true
}

// operationTouch is what one operation did to the document's own blocks: the ids it changed,
// inserted or deleted, the Yjs items of the blocks among them that carried no block id before it,
// and whether it changed the fragment's own children. unplaced says such a block's item could not
// be read, which the guard weighs as a touch of every block a commit named by its item. A later
// operation of a write running on its stored state is released where a commit since the read
// point touched any of them (Service.refuseStoredStateConflict). renamed holds, by the id the
// operation gave it, each block whose only change is that id, with what the room names it by: no
// block the operation touched, though a later operation that touches it names it that way too
// (liveWrite.nameAsTheRoomDoes).
type operationTouch struct {
	ids      map[string]struct{}
	items    map[crdt.ID]struct{}
	unplaced bool
	children bool
	renamed  map[string]roomName
	// repaired says the batch's stamp gave a typed block the id it lacked (stampSparseAskBlockIDs,
	// typedBlockWithoutID): the document the batch started from was outside the Proof schema,
	// which a write leaving it readable repairs (applyLiveOperation). A stamp of any other block
	// leaves it false, since that block renders without its id.
	repaired bool
}

type roomName struct {
	id     string
	item   crdt.ID
	placed bool
}

func (out *operationTouch) rename(id string, held roomName) {
	if out.renamed == nil {
		out.renamed = map[string]roomName{}
	}
	out.renamed[id] = held
}

func (out *operationTouch) name(held roomName) {
	switch {
	case held.id != "":
		out.ids[held.id] = struct{}{}
	case held.placed:
		if out.items == nil {
			out.items = map[crdt.ID]struct{}{}
		}
		out.items[held.item] = struct{}{}
	default:
		out.unplaced = true
	}
}

func (w *liveWrite) nameAsTheRoomDoes(touched *operationTouch) {
	if len(w.roomNames) == 0 {
		return
	}
	pending := make([]string, 0, len(touched.ids))
	for id := range touched.ids {
		pending = append(pending, id)
	}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		held, renamed := w.roomNames[id]
		if !renamed {
			continue
		}
		if _, named := touched.ids[held.id]; held.id != "" && !named {
			pending = append(pending, held.id)
		}
		touched.name(held)
	}
}

type idlessBlocks struct {
	indexes []int
	items   []crdt.ID
	placed  bool
	unread  []string
}

func idlessTopLevel(fragment *crdt.YXmlFragment, tree *pmdoc.Node) idlessBlocks {
	var found idlessBlocks
	children := 0
	if tree != nil {
		children = len(tree.Children)
		for index, child := range tree.Children {
			if child.ID() == "" {
				found.indexes = append(found.indexes, index)
			}
		}
	} else {
		fragment.EachChild(func(index int, child crdt.XMLNode) bool {
			children++
			id := ""
			if element, ok := child.(*crdt.YXmlElement); ok {
				if value, held := element.GetAttributeValue(pmdoc.BlockIDAttr); held {
					id, _ = value.(string)
				}
			}
			if id == "" {
				found.indexes = append(found.indexes, index)
			} else {
				found.unread = append(found.unread, id)
			}
			return true
		})
	}
	if len(found.indexes) > 0 {
		found.items, found.placed = childItemsAt(fragment, found.indexes, children)
	}
	return found
}

// touchedTopLevel is operationTouch over two whole trees, for an operation that read the document
// whole: a block id one tree holds and the other does not, and a block whose node changed, with
// children the operation's own answer of whether it changed the fragment's child list. A block of
// before that carries no id is named by its item (idless) unless after holds it unchanged at its
// index. A block after holds at its index with nothing changed but an id the operation minted -
// one no block of before held, in place of none, of a repeated one or of one after holds nowhere -
// is renamed, not touched. An operation that read no tree of the document it changed - one outside
// the Proof schema, which a replacement repairs - names every block the fragment held before it
// (idless), since nothing says which of them it left as they were.
func touchedTopLevel(before, after *pmdoc.Node, idless idlessBlocks, children bool) operationTouch {
	out := operationTouch{ids: map[string]struct{}{}, children: children}
	if after == nil {
		return out
	}
	if before == nil {
		for _, id := range idless.unread {
			out.ids[id] = struct{}{}
		}
		for _, child := range after.Children {
			if id := child.ID(); id != "" {
				out.ids[id] = struct{}{}
			}
		}
		for at := range idless.indexes {
			out.nameIdless(idless, at)
		}
		return out
	}
	renamed := remintedInPlace(before, after)
	was := make(map[string]*pmdoc.Node, len(before.Children))
	for index, child := range before.Children {
		if _, inPlace := renamed[index]; inPlace {
			continue
		}
		if id := child.ID(); id != "" {
			was[id] = child
		}
	}
	stands := make(map[string]struct{}, len(after.Children))
	for index, child := range after.Children {
		id := child.ID()
		if id == "" {
			continue
		}
		stands[id] = struct{}{}
		if _, inPlace := renamed[index]; inPlace {
			if held := before.Children[index].ID(); held != "" {
				out.rename(id, roomName{id: held})
			}
			continue
		}
		if held, kept := was[id]; !kept || (held != child && !child.Equal(held)) {
			out.ids[id] = struct{}{}
		}
	}
	for id := range was {
		if _, held := stands[id]; !held {
			out.ids[id] = struct{}{}
		}
	}
	for at, index := range idless.indexes {
		if index >= len(before.Children) {
			continue
		}
		if _, inPlace := renamed[index]; inPlace {
			out.rename(after.Children[index].ID(), idless.named(at))
			continue
		}
		block := before.Children[index]
		if index < len(after.Children) {
			if kept := after.Children[index]; kept.ID() == "" && (kept == block || kept.Equal(block)) {
				continue
			}
		}
		out.nameIdless(idless, at)
	}
	return out
}

func remintedInPlace(before, after *pmdoc.Node) map[int]struct{} {
	var candidates []int
	for index := range min(len(before.Children), len(after.Children)) {
		held, child := before.Children[index], after.Children[index]
		if id := child.ID(); id != "" && id != held.ID() && child.Equal(held) {
			candidates = append(candidates, index)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	holders := make(map[string]int, len(before.Children))
	for _, child := range before.Children {
		if id := child.ID(); id != "" {
			holders[id]++
		}
	}
	stands := make(map[string]struct{}, len(after.Children))
	for _, child := range after.Children {
		if id := child.ID(); id != "" {
			stands[id] = struct{}{}
		}
	}
	reminted := make(map[int]struct{}, len(candidates))
	for _, index := range candidates {
		if holders[after.Children[index].ID()] > 0 {
			continue
		}
		was := before.Children[index].ID()
		if _, kept := stands[was]; was != "" && kept && holders[was] == 1 {
			continue
		}
		reminted[index] = struct{}{}
	}
	return reminted
}

func (out *operationTouch) nameIdless(idless idlessBlocks, at int) {
	out.name(idless.named(at))
}

func (idless idlessBlocks) named(at int) roomName {
	if !idless.placed {
		return roomName{}
	}
	return roomName{item: idless.items[at], placed: true}
}

// fillWritten reads every block of doc the change marks changed or inserted that the batch has
// not read, and records each block the operation copied: a move leaves an untouched block
// standing where the runs read it as a deletion and an insertion, and only a block the edit read
// can be written back (pmdoc.UpdateDocumentBlocks refuses a write of a stand-in).
//
// A block the runs read as changed is one the operation's path copy made a node of its own,
// which the recorder holds in `copied`; an inserted block is new and no copy of anything.
func (b *sparseBatch) fillWritten(doc *pmdoc.SparseDocument) error {
	runs, _ := b.runs(doc)
	index := 0
	for _, run := range runs {
		switch run.Edit {
		case pmdoc.BlockDeleted:
		case pmdoc.BlockKept:
			index += run.Blocks
		default:
			for range run.Blocks {
				if index >= doc.Blocks() {
					index++
					continue
				}
				block, read := doc.Block(index)
				if !read {
					live, stands := doc.LiveIndex(index)
					if !stands {
						return fmt.Errorf("%w: block %d of the change stands for none", pmdoc.ErrStandIn, index)
					}
					if err := b.fill(live); err != nil {
						return err
					}
					block, _ = doc.Block(index)
				}
				if run.Edit == pmdoc.BlockChanged {
					id := block.ID()
					b.write.blockWork().copiedBlock(id)
				}
				index++
			}
		}
	}
	return nil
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
	if _, _, _, err := s.speculateWrite(ctx, write, doc, func(txn *crdt.Transaction) error {
		write.blockWork().streamedPass("token")
		var streamErr error
		token, streamErr = write.schema.StreamDocumentToken(txn, txn.GetXmlFragment(fragmentName), nil, nil)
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
func countLocatorWholeRead(write *liveWrite, reads int) {
	if write == nil {
		return
	}
	for range reads {
		write.scope.countWhole("LiveFinder", wholeCauseLocatorMiss)
	}
}

// sparseLocator is editLocator over a sparse document: the substituted finder, with the whole
// reads it makes for a miss, an out-of-range occurrence or an ambiguity counted as they are made.
type sparseLocator struct {
	finder  *pmdoc.LiveFinder
	counted *int
	batch   *sparseBatch
	doc     *pmdoc.SparseDocument
}

func (b *sparseBatch) locator(doc *pmdoc.SparseDocument) sparseLocator {
	return sparseLocator{finder: b.finder(doc), counted: new(int), batch: b, doc: doc}
}

// count records the whole reads the finder has made since the last count.
func (l sparseLocator) count() {
	if reads := l.finder.WholeReads(); reads > *l.counted {
		countLocatorWholeRead(l.batch.write, reads-*l.counted)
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
	at, ok := l.doc.ContainingTextblock(r.From)
	if !ok {
		return pmdoc.Range{}, pmdoc.Spelling{}, fmt.Errorf("%w: streamed markdown match has no textblock", pmdoc.ErrSchema)
	}
	spelling, ok := at.SpellingOf(l.batch.schema, r, needle)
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
	token, err := b.schema.StreamDocumentToken(b.txn, b.fragment, nil, nil)
	if err != nil {
		return "", documentSchemaError(err)
	}
	b.write.blockWork().streamedPass("token")
	return token, nil
}

// tokenWithMarks is token with every anchor mark the document's text carries (pmdoc.AnchorMark)
// handed to visit in the same pass (pmdoc.StreamDocumentTokenAndMarks), which is how the anchor
// weigh sums the marks of a document whose blocks the edit did not read; a run carrying no anchor
// mark is decoded for nothing.
func (b *sparseBatch) tokenWithMarks(visit pmdoc.MarkVisitor) (string, error) {
	token, err := b.schema.StreamDocumentTokenAndMarks(b.txn, b.fragment, nil, nil, pmdoc.AnchorMark, visit)
	if err != nil {
		return "", documentSchemaError(err)
	}
	b.write.blockWork().streamedPass("token")
	return token, nil
}

// spliceRead is the block the splice asks for by its index in the document the batch left: a
// block it wrote, or one it never read, which is read here and counted (pmdoc.Layout.AgentSplice
// renders a kept block again where the change flipped its list-marker flag).
func (b *sparseBatch) spliceRead(after *pmdoc.SparseDocument) func(index int) (*pmdoc.Node, error) {
	return func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= after.Blocks() {
			return nil, pmdoc.ErrSchema
		}
		if block, read := after.Block(index); read {
			return block, nil
		}
		live, stands := after.LiveIndex(index)
		if !stands {
			return nil, pmdoc.ErrStandIn
		}
		if err := b.fill(live); err != nil {
			return nil, err
		}
		block, _ := after.Block(index)
		return block, nil
	}
}
