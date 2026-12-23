package docs

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DocumentStamp names one stored state of a document: Version is the head Load folds the stored
// updates through (PgVersioned.head: a pending prune's ceiling, else the newest update's version,
// else 0, a document with no stored update), and Row is the id of the transaction that wrote the
// update row at that version, Postgres's xmin ("" where no row stands there).
//
// The version alone does not name a state: a prune deletes the updates past its target, and the
// next append takes the number the first of them had (appendUpdateTxClass), with other content.
// The row's transaction does: every writer of doc_updates either adds a row above the head (an
// append, a rebuild's seed), deletes every row (a rebuild, Delete), deletes rows above a target and
// leaves the target's row as it was (a prune), or rewrites one row with the state the rows it
// deletes below it made, which gives it a new transaction id over the same state (a compaction,
// compactRoom). The row a compaction rewrites is its fold point, which is the head row only when
// every row at or below the head is older than compactTail; a young head row keeps its xmin, and
// the stamp does not move. So two reads of one stamp read one state, on any task sharing the
// database. xmin is 32 bits and wraps: a false match needs a row re-appended at the same version
// exactly 2^32 transactions after the one it replaced, while a reading of the old row is still
// held.
type DocumentStamp struct {
	Version int64
	Row     string
}

const documentStampSQL = `
		select h.version, coalesce(u.xmin::text, '') as row_xmin
		from (select ` + headVersion + ` as version) h
		left join doc_updates u on u.artifact_id = $1 and u.version >= ` + historyFloor + ` and u.version = h.version`

func readDocumentStamp(ctx context.Context, q store.Queryer, room string) (DocumentStamp, error) {
	stamp, err := scanDocumentStamp(q.QueryRow(ctx, documentStampSQL, room))
	if err != nil {
		return DocumentStamp{}, fmt.Errorf("read document stamp: %w", err)
	}
	return stamp, nil
}

func scanDocumentStamp(row pgx.Row) (DocumentStamp, error) {
	var stamp DocumentStamp
	err := row.Scan(&stamp.Version, &stamp.Row)
	return stamp, err
}

const (
	// ColdReadBudgetDefault is the cache budget in bytes without a Go memory limit.
	ColdReadBudgetDefault = 256 << 20
	// ColdReadBudgetDivisor is the divisor applied to the Go memory limit (memorybudget.Share).
	ColdReadBudgetDivisor = memorybudget.Divisor
	// ColdReadBudgetMin is the floor in bytes. It lets the cache hold an 8 MiB document.
	ColdReadBudgetMin = 64 << 20
	// ColdReadBudgetMax is the ceiling in bytes.
	ColdReadBudgetMax = memorybudget.Ceiling
)

func readBudgetFor(memoryLimit int64) int64 {
	if memoryLimit == math.MaxInt64 {
		return ColdReadBudgetDefault
	}
	return memorybudget.Share(memoryLimit, ColdReadBudgetMin, ColdReadBudgetMax)
}

var coldReadTimeout = 60 * time.Second

type documentRead struct {
	artifactID string
	stamp      DocumentStamp
	markdown   string
	token      string
	blocks     []model.ArtifactBlock
	paths      map[string]pmdoc.BlockPath
	tree       *pmdoc.Node
	holdsAsk   bool
	weight     int64
}

type documentReads struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   *list.List
	bytes   int64
	budget  int64
	flights singleflight.Group
	// prepared admits the weight of prepared documents (Preparation.admit), at most
	// preparedBudget at once, across all documents and for as long as each is held, not just
	// while it folds. preparedBytes is what it has admitted, under mu, which leaves that much less
	// of the budget to the cached renderings.
	prepared       *semaphore.Weighted
	preparedBudget int64
	preparedBytes  int64
}

// preparedDocumentFloor is the least weight a prepared document is admitted with
// (Preparation.admit), however small its stored history: the rows its transaction may still apply
// to it under the document's lock (roomAppendBatchBytes, currentPrepared). The admission so holds
// at most preparedBudget over this many documents at once, 32 at the smallest budget (64 MiB),
// while how many of them fold at once stays the fold slots' bound (foldsAtOnce).
const preparedDocumentFloor = roomAppendBatchBytes

func newDocumentReads(budget int64) *documentReads {
	preparedBudget := budget - budget/2
	return &documentReads{
		entries: make(map[string]*list.Element), order: list.New(), budget: budget,
		prepared: semaphore.NewWeighted(preparedBudget), preparedBudget: preparedBudget,
	}
}

// admitPrepared waits for weight of the admission of prepared documents, at most preparedBudget,
// and then drops the least recently read renderings while the cache and what is admitted together
// pass the budget.
func (r *documentReads) admitPrepared(ctx context.Context, weight int64) error {
	// A preparation waits here before its transaction begins, holding no document, connection or admission of its own.
	if err := r.prepared.Acquire(ctx, weight); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.preparedBytes += weight
	r.evictLocked()
	return nil
}

// releasePrepared gives back weight of the admission of prepared documents (admitPrepared).
func (r *documentReads) releasePrepared(weight int64) {
	if weight == 0 {
		return
	}
	r.mu.Lock()
	r.preparedBytes -= weight
	r.mu.Unlock()
	r.prepared.Release(weight)
}

func (r *documentReads) figures() ReadCacheFigures {
	r.mu.Lock()
	defer r.mu.Unlock()
	return ReadCacheFigures{Bytes: r.bytes, Entries: len(r.entries), Budget: r.budget}
}

func (r *documentReads) get(artifactID string, stamp DocumentStamp) *documentRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	element, ok := r.entries[artifactID]
	if !ok {
		return nil
	}
	read := element.Value.(*documentRead)
	if read.stamp != stamp {
		return nil
	}
	r.order.MoveToFront(element)
	return read
}

func (r *documentReads) put(read *documentRead) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if element, ok := r.entries[read.artifactID]; ok {
		r.removeLocked(element)
	}
	if read.weight > r.budget/8 {
		return
	}
	r.entries[read.artifactID] = r.order.PushFront(read)
	r.bytes += read.weight
	r.evictLocked()
}

// evictLocked drops the least recently read renderings while the cache and what is admitted of
// prepared documents together pass the budget. Its caller holds mu.
func (r *documentReads) evictLocked() {
	for r.bytes+r.preparedBytes > r.budget && r.order.Len() > 0 {
		r.removeLocked(r.order.Back())
	}
}

func (r *documentReads) removeLocked(element *list.Element) {
	read := r.order.Remove(element).(*documentRead)
	delete(r.entries, read.artifactID)
	r.bytes -= read.weight
}

const (
	readEntryOverhead = int64(unsafe.Sizeof(documentRead{})) + 128
	readPathOverhead  = (int64(unsafe.Sizeof("")+unsafe.Sizeof(pmdoc.BlockPath{})) + 1) * 16 / 7
)

func (read *documentRead) measure() int64 {
	weight := readEntryOverhead + int64(len(read.artifactID)+len(read.stamp.Row)+len(read.markdown)+len(read.token))
	weight += int64(cap(read.blocks)) * int64(unsafe.Sizeof(model.ArtifactBlock{}))
	tables := make(map[*model.BlockTable]struct{})
	for _, block := range read.blocks {
		weight += int64(len(block.ID)+len(block.Type)+len(block.Token)) + int64(cap(block.DescendantIDs))*int64(unsafe.Sizeof(""))
		weight += int64(cap(block.Attributes)) * int64(unsafe.Sizeof(model.BlockAttributeValue{}))
		for index := range block.Attributes {
			attribute := &block.Attributes[index]
			weight += int64(len(attribute.Name) + len(attribute.Value) + len(attribute.Kind) + len(attribute.Minutes))
		}
		for _, id := range block.DescendantIDs {
			weight += int64(len(id))
		}
		if block.Table != nil {
			if _, seen := tables[block.Table]; !seen {
				tables[block.Table] = struct{}{}
				weight += blockTableWeight(block.Table)
			}
		}
	}
	positions := make(map[*pmdoc.TablePosition]struct{})
	for id, path := range read.paths {
		weight += readPathOverhead + int64(len(id)+len(path.Type)) + int64(cap(path.Path))*int64(unsafe.Sizeof(pmdoc.BlockPathEntry{}))
		if path.Table != nil {
			positions[path.Table] = struct{}{}
		}
	}
	return weight + tablePositionsWeight(positions) + treeWeight(read.tree)
}

const (
	treeNodeOverhead  = int64(unsafe.Sizeof(pmdoc.Node{}))
	treeMarkOverhead  = int64(unsafe.Sizeof(pmdoc.Mark{}))
	treeChildOverhead = int64(unsafe.Sizeof((*pmdoc.Node)(nil)))
)

func treeWeight(node *pmdoc.Node) int64 {
	if node == nil {
		return 0
	}
	weight := treeNodeOverhead + int64(len(node.Type)+len(node.Text)) + node.Attrs.HeapBytes()
	weight += int64(cap(node.Marks)) * treeMarkOverhead
	for _, mark := range node.Marks {
		weight += int64(len(mark.Type)) + mark.Attrs.HeapBytes()
	}
	weight += int64(cap(node.Children)) * treeChildOverhead
	for _, child := range node.Children {
		weight += treeWeight(child)
	}
	return weight
}

func blockTableWeight(table *model.BlockTable) int64 {
	weight := int64(unsafe.Sizeof(model.BlockTable{})) + int64(cap(table.Rows))*int64(unsafe.Sizeof(model.BlockTableRow{}))
	for _, row := range table.Rows {
		weight += int64(cap(row.Cells)) * int64(unsafe.Sizeof(model.BlockTableCell{}))
	}
	return weight
}

func tablePositionsWeight(positions map[*pmdoc.TablePosition]struct{}) int64 {
	weight := int64(len(positions)) * int64(unsafe.Sizeof(pmdoc.TablePosition{}))
	cells := make(map[*string]struct{})
	headers := make(map[*string]struct{})
	ordinals := make(map[*int]struct{})
	for position := range positions {
		if len(position.Cells) > 0 {
			if _, seen := cells[&position.Cells[0]]; !seen {
				cells[&position.Cells[0]] = struct{}{}
				weight += int64(cap(position.Cells)) * int64(unsafe.Sizeof(""))
				for _, cell := range position.Cells {
					weight += int64(len(cell))
				}
			}
		}
		if header := position.Header; header != nil {
			if _, seen := headers[header]; !seen {
				headers[header] = struct{}{}
				weight += int64(unsafe.Sizeof("")) + int64(len(*header))
			}
		}
		for _, ordinal := range [...]*int{position.Row, position.Column} {
			if ordinal == nil {
				continue
			}
			if _, seen := ordinals[ordinal]; !seen {
				ordinals[ordinal] = struct{}{}
				weight += int64(unsafe.Sizeof(0))
			}
		}
	}
	return weight
}

func buildDocumentRead(artifactID string, stamp DocumentStamp, tree pmdoc.ValidDocument) (*documentRead, error) {
	read, err := assembleDocumentRead(tree, nil)
	if err != nil {
		return nil, err
	}
	read.artifactID, read.stamp = artifactID, stamp
	if read.holdsAsk {
		read.tree = tree.Node()
	}
	read.weight = read.measure()
	return read, nil
}

func assembleDocumentRead(tree pmdoc.ValidDocument, rendered *layoutRendering) (*documentRead, error) {
	paths, rows, err := tree.BlockPathsAndTableRows()
	if err != nil {
		return nil, err
	}
	content, err := assembleRenderedBlocks(tree, rows, rendered)
	if err != nil {
		return nil, err
	}
	if content.tokenErr != nil {
		return nil, content.tokenErr
	}
	holdsAsk := pmdoc.HoldsAskBlock(tree.Node())
	return &documentRead{markdown: content.markdown, token: content.token, blocks: content.blocks, paths: paths, holdsAsk: holdsAsk}, nil
}

type coldFold struct {
	read    *documentRead
	tree    *pmdoc.Node
	treeErr error
}

func (s *Service) coldRead(ctx context.Context, artifactID string) (*documentRead, *pmdoc.Node, error) {
	stamp, err := s.persistence.DocumentStamp(ctx, artifactID)
	return s.coldReadAt(ctx, artifactID, stamp, err)
}

func (s *Service) coldReadAt(ctx context.Context, artifactID string, stamp DocumentStamp, stampErr error) (*documentRead, *pmdoc.Node, error) {
	if stampErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, ctxErr
		}
		s.failRoom(artifactID, stampErr)
		return nil, nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, stampErr)
	}
	if stamp.Version == 0 {
		return nil, nil, nil
	}
	if read := s.reads.get(artifactID, stamp); read != nil {
		return read, nil, nil
	}
	key := artifactID + "@" + strconv.FormatInt(stamp.Version, 10) + "/" + stamp.Row
	flight := s.reads.flights.DoChan(key, func() (any, error) {
		fold, err := s.foldDocument(ctx, artifactID)
		if err != nil {
			s.failRoom(artifactID, err)
		}
		return fold, err
	})
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case result := <-flight:
		if result.Err != nil {
			if errors.Is(result.Err, ErrDocumentUnloadable) {
				return nil, nil, result.Err
			}
			return nil, nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, result.Err)
		}
		fold := result.Val.(coldFold)
		return fold.read, fold.tree, fold.treeErr
	}
}

func (s *Service) foldDocument(ctx context.Context, artifactID string) (fold coldFold, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("cold document read panicked: %v\n%s", recovered, debug.Stack())
			s.log().Error("dispatch: cold document read panicked", "room", artifactID, "error", err)
		}
	}()
	foldCtx, cancel := s.clock.WithTimeout(context.WithoutCancel(ctx), coldReadTimeout)
	defer cancel()
	loaded, err := s.persistence.LoadDocument(foldCtx, artifactID)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && errors.Is(foldCtx.Err(), context.DeadlineExceeded) {
			return coldFold{}, fmt.Errorf("cold document read timed out after %s", coldReadTimeout)
		}
		return coldFold{}, err
	}
	fold, _ = foldLoaded(artifactID, loaded)
	if fold.read != nil {
		s.reads.put(fold.read)
	}
	return fold, nil
}

func foldLoaded(artifactID string, loaded LoadedDocument) (fold coldFold, renderErr error) {
	if loaded.Doc == nil {
		return coldFold{}, nil
	}
	valid, err := pmdoc.ReadUnshared(loaded.Doc.GetXmlFragment(fragmentName))
	if err != nil {
		return coldFold{treeErr: documentSchemaError(err)}, nil
	}
	read, err := buildDocumentRead(artifactID, loaded.Stamp, valid)
	if err != nil {
		return coldFold{tree: valid.Node()}, err
	}
	return coldFold{read: read, tree: valid.Node()}, nil
}
