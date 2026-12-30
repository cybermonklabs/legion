package docs

import (
	"fmt"
	"slices"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const wholeCauseRefusedContent = "content the transaction reader refuses"
const wholeCauseLocatorMiss = "locator miss"

type sparseBatch struct {
	txn       *crdt.Transaction
	schema    pmdoc.Schema
	fragment  *crdt.YXmlFragment
	write     *liveWrite
	elements  []*crdt.YXmlElement
	census    pmdoc.BlockIDCensus
	doc       *pmdoc.SparseDocument
	layout    *pmdoc.Layout
	markdown  string
	wholeFill bool
	ids       []string
	named     []uint64
}

func (s *Service) newSparseBatch(write *liveWrite, txn *crdt.Transaction, fragment *crdt.YXmlFragment, schema pmdoc.Schema, layout *pmdoc.Layout, markdown string, strictRepair bool) (*sparseBatch, error) {
	if txn == nil || fragment == nil {
		return nil, errDocUnloaded
	}
	if schema != pmdoc.ServedSchema() {
		return nil, pmdoc.ErrSchemaChangedTwice
	}
	finder := pmdoc.NewLiveFinder(txn, fragment)
	census, err := finder.BlockIDCensus()
	if err != nil {
		return nil, documentSchemaError(err)
	}
	write.blockWork().streamedPass("BlockIDCensus")
	if strictRepair && census.StrictReaderRefuses() && len(census.RepairBlocks()) > 0 {
		if _, err := treeOfTransaction(txn, fragment); err != nil {
			return nil, err
		}
	}
	bounds, err := finder.BlockBounds(make([]pmdoc.Range, 0, census.Blocks()))
	if err != nil {
		return nil, documentSchemaError(err)
	}
	write.blockWork().streamedPass("BlockBounds")
	if len(bounds) != census.Blocks() {
		return nil, fmt.Errorf("%w: %d census blocks have %d bounds", pmdoc.ErrStandIn, census.Blocks(), len(bounds))
	}
	doc, err := pmdoc.NewSparseDocument(bounds)
	if err != nil {
		return nil, err
	}
	batch := &sparseBatch{txn: txn, schema: schema, fragment: fragment, write: write, census: census, doc: doc, layout: layout, markdown: markdown, elements: make([]*crdt.YXmlElement, len(bounds))}
	children := 0
	fragment.EachChild(func(index int, child crdt.XMLNode) bool {
		children++
		if element, ok := child.(*crdt.YXmlElement); ok && index < len(batch.elements) {
			batch.elements[index] = element
		}
		return true
	})
	if children != len(bounds) {
		return nil, fmt.Errorf("%w: %d live children have %d bounds", pmdoc.ErrStandIn, children, len(bounds))
	}
	s.forkTrees.read.Add(1)
	if write != nil {
		write.forkTreeReads++
	}
	if census.StrictReaderRefuses() {
		done := write.wholeRenderAt("ReadUnshared", wholeCauseRefusedContent)
		write.countWholeRead("ReadUnshared")
		err := batch.fillAll()
		done()
		if err != nil {
			return nil, err
		}
	}
	if schema != pmdoc.ServedSchema() {
		return nil, pmdoc.ErrSchemaChangedTwice
	}
	return batch, nil
}

func (b *sparseBatch) blocks() int { return len(b.elements) }

func (b *sparseBatch) fill(index int) error {
	if index < 0 || index >= len(b.elements) {
		return fmt.Errorf("%w: block %d of %d", pmdoc.ErrStandIn, index, len(b.elements))
	}
	if _, read := b.doc.Block(index); read {
		return nil
	}
	if b.schema != pmdoc.ServedSchema() {
		return pmdoc.ErrSchemaChangedTwice
	}
	element := b.elements[index]
	if element == nil {
		return fmt.Errorf("%w: top-level child %d is not an element", pmdoc.ErrStandIn, index)
	}
	block, err := pmdoc.ReadBlockInTransaction(b.txn, element)
	if err != nil {
		return documentSchemaError(err)
	}
	if err := b.doc.Fill(index, block); err != nil {
		return err
	}
	filled, _ := b.doc.Block(index)
	b.write.blockWork().readBlock(filled.ID())
	if b.layout.HoldsDocumentTotals() && !b.wholeFill {
		if err := b.layout.MeasureBlock(b.markdown, index, filled); err != nil {
			return err
		}
	}
	if b.schema != pmdoc.ServedSchema() {
		return pmdoc.ErrSchemaChangedTwice
	}
	return nil
}

func (b *sparseBatch) fillAll() error {
	b.wholeFill = true
	for index := range b.elements {
		if err := b.fill(index); err != nil {
			return err
		}
	}
	return nil
}

func (b *sparseBatch) runs(doc *pmdoc.SparseDocument) ([]pmdoc.BlockRun, []*pmdoc.Node) {
	return doc.Runs(b.blocks())
}

func (b *sparseBatch) finder(doc *pmdoc.SparseDocument) *pmdoc.LiveFinder {
	runs, blocks := b.runs(doc)
	return pmdoc.NewSubstitutedFinder(b.txn, b.fragment, runs, blocks)
}

func (b *sparseBatch) fillRange(doc *pmdoc.SparseDocument, target pmdoc.Range) error {
	first, last, err := b.finder(doc).BlockIndexes(target)
	if err != nil {
		return err
	}
	for index := first; index <= last && index < doc.Blocks(); index++ {
		if _, read := doc.Block(index); read {
			continue
		}
		if live, stands := doc.LiveIndex(index); stands {
			if err := b.fill(live); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *sparseBatch) fillBlock(doc *pmdoc.SparseDocument, id string, last bool) error {
	if id == "" {
		return pmdoc.ErrTargetNotFound
	}
	if holdsBlockID(doc, id) {
		return nil
	}
	index, held, err := b.finder(doc).BlockIndex(id, last)
	if err != nil {
		return err
	}
	if !held {
		return pmdoc.ErrTargetNotFound
	}
	if index < 0 || index >= doc.Blocks() {
		return fmt.Errorf("%w: block %q stands at %d of %d", pmdoc.ErrStandIn, id, index, doc.Blocks())
	}
	if live, stands := doc.LiveIndex(index); stands {
		return b.fill(live)
	}
	return nil
}

func holdsBlockID(doc *pmdoc.SparseDocument, id string) bool {
	found := false
	doc.WalkRead(func(node *pmdoc.Node) bool {
		if node.ID() == id {
			found = true
			return false
		}
		return true
	})
	return found
}

func (b *sparseBatch) blockIDOfStandIn(doc *pmdoc.SparseDocument, index int) string {
	if live, stands := doc.LiveIndex(index); stands {
		return b.blockIDOfLive(live)
	}
	return ""
}

func (b *sparseBatch) blockIDOfLive(index int) string {
	if index < 0 || index >= len(b.elements) || b.elements[index] == nil {
		return ""
	}
	if b.named != nil && b.named[index>>6]&(1<<(index&63)) != 0 {
		return b.ids[index]
	}
	id := ""
	if value, held := b.elements[index].GetAttributeValue(pmdoc.BlockIDAttr); held {
		id, _ = value.(string)
	}
	if b.named == nil {
		b.ids = make([]string, len(b.elements))
		b.named = make([]uint64, (len(b.elements)+63)/64)
	}
	b.ids[index] = id
	b.named[index>>6] |= 1 << (index & 63)
	return id
}

func (b *sparseBatch) touchedBlocks(doc *pmdoc.SparseDocument, runs []pmdoc.BlockRun) operationTouch {
	out := operationTouch{ids: map[string]struct{}{}}
	name := func(index int) {
		if block, read := doc.Block(index); read && block.ID() != "" {
			out.ids[block.ID()] = struct{}{}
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
				block, stamped := b.stampedOnly(doc, index, live)
				if !stamped {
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
		case pmdoc.BlockInserted:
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
	start, beforeRead := b.doc.Block(live)
	return block, read && beforeRead && block.Equal(start)
}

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
				block, read := doc.Block(index)
				if !read {
					live, stands := doc.LiveIndex(index)
					if !stands {
						return fmt.Errorf("%w: written block %d has no live source", pmdoc.ErrStandIn, index)
					}
					if err := b.fill(live); err != nil {
						return err
					}
					block, _ = doc.Block(index)
				}
				if run.Edit == pmdoc.BlockChanged {
					b.write.blockWork().copiedBlock(block.ID())
				}
				index++
			}
		}
	}
	return nil
}

func (b *sparseBatch) asStored(doc *pmdoc.SparseDocument, runs []pmdoc.BlockRun) (*pmdoc.SparseDocument, error) {
	doubled := doc.DoubledMarkWrites(runs)
	if len(doubled) == 0 {
		return doc, nil
	}
	stored := make(map[int]*pmdoc.Node, len(doubled))
	var readErr error
	b.fragment.EachChild(func(index int, child crdt.XMLNode) bool {
		element, ok := child.(*crdt.YXmlElement)
		if !ok || !slices.Contains(doubled, index) {
			return true
		}
		stored[index], readErr = pmdoc.ReadBlockInTransaction(b.txn, element)
		return readErr == nil
	})
	if readErr != nil {
		return nil, documentSchemaError(readErr)
	}
	return doc.Replacing(stored), nil
}

func (b *sparseBatch) token() (string, error) {
	token, err := pmdoc.StreamDocumentToken(b.txn, b.fragment, nil, nil)
	if err != nil {
		return "", documentSchemaError(err)
	}
	b.write.blockWork().streamedPass("token")
	return token, nil
}

func (b *sparseBatch) tokenWithMarks(visit pmdoc.MarkVisitor) (string, error) {
	token, err := pmdoc.StreamDocumentTokenAndMarks(b.txn, b.fragment, nil, nil, pmdoc.AnchorMark, visit)
	if err != nil {
		return "", documentSchemaError(err)
	}
	b.write.blockWork().streamedPass("token")
	return token, nil
}

func (b *sparseBatch) spliceRead(after *pmdoc.SparseDocument) func(int) (*pmdoc.Node, error) {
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

type editLocator interface {
	FindWritten(string, *int) (pmdoc.Range, error)
	FindSpelling(string, *int, *int) (pmdoc.Range, pmdoc.Spelling, error)
	FindListItem(string, *int) (pmdoc.Range, pmdoc.Spelling, error)
	Heading(string, *int) (pmdoc.Range, error)
}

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

type sparseLocator struct {
	finder  *pmdoc.LiveFinder
	counted *int
	batch   *sparseBatch
	doc     *pmdoc.SparseDocument
}

func (b *sparseBatch) locator(doc *pmdoc.SparseDocument) sparseLocator {
	return sparseLocator{finder: b.finder(doc), counted: new(int), batch: b, doc: doc}
}
func (l sparseLocator) count() {
	if reads := l.finder.WholeReads(); reads > *l.counted {
		for range reads - *l.counted {
			if l.batch.write != nil {
				l.batch.write.scope.countWhole("LiveFinder", wholeCauseLocatorMiss)
			}
		}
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
func (l sparseLocator) spelled(r pmdoc.Range, needle string) (pmdoc.Range, pmdoc.Spelling, error) {
	if needle == "" {
		return r, pmdoc.Spelling{}, nil
	}
	if err := l.batch.fillRange(l.doc, r); err != nil {
		return pmdoc.Range{}, pmdoc.Spelling{}, err
	}
	at, ok := l.doc.ContainingTextblock(r.From)
	if !ok {
		return pmdoc.Range{}, pmdoc.Spelling{}, fmt.Errorf("%w: a streamed markdown match has no textblock", pmdoc.ErrSchema)
	}
	spelling, ok := at.SpellingOf(r, needle)
	if !ok {
		return pmdoc.Range{}, pmdoc.Spelling{}, fmt.Errorf("%w: a streamed markdown match has no spelling", pmdoc.ErrSchema)
	}
	return r, spelling, nil
}
func (l sparseLocator) Heading(title string, occurrence *int) (pmdoc.Range, error) {
	r, err := l.finder.Heading(title, occurrence)
	l.count()
	return r, err
}
