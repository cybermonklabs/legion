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
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type DocumentStamp struct {
	Version int64
	Row     string
}

const documentStampSQL = `
		select h.version, coalesce(u.xmin::text, '') as row_xmin
		from (select ` + headVersion + ` as version) h
		left join doc_updates u on u.artifact_id = $1 and u.version = h.version`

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

type stampedText struct {
	before, loaded DocumentStamp
	markdown       string
	blocks         []pmdoc.BlockOffset
	hasState       bool
}

func (s *Service) stampedText(ctx context.Context, artifactID string) (text stampedText, err error) {
	if text.before, err = readDocumentStamp(ctx, s.store.Pool, artifactID); err != nil {
		return text, err
	}
	text.loaded, text.markdown, text.blocks, text.hasState, err = s.loadedRead(ctx, artifactID)
	return text, err
}

func documentReplaced(ctx context.Context, tx pgx.Tx, artifactID string, read DocumentStamp) (bool, error) {
	now, err := readDocumentStamp(ctx, tx, artifactID)
	return now != read, err
}

func loadedAtVersion(ctx context.Context, tx pgx.Tx, artifactID string, loaded DocumentStamp, cursor int64) (bool, error) {
	if loaded.Version == 0 || loaded.Version < cursor {
		return false, nil
	}
	changed, err := contentChangedSinceVersion(ctx, tx, artifactID, cursor)
	return !changed, err
}

const (
	ColdReadBudgetDefault = 256 << 20
	ColdReadBudgetDivisor = memorybudget.Divisor
	ColdReadBudgetMin     = 64 << 20
	ColdReadBudgetMax     = memorybudget.Ceiling
)

func readBudgetFor(memoryLimit int64) int64 {
	if memoryLimit == math.MaxInt64 {
		return ColdReadBudgetDefault
	}
	return memorybudget.Share(memoryLimit, ColdReadBudgetMin, ColdReadBudgetMax)
}

// coldReadTimeout is the longest that one load of a stored document takes, its wait for a connection and for a fold slot
// included. A load that it ends answers ErrServiceUnavailable, and says nothing against the document's room.
var coldReadTimeout = 60 * time.Second

// errWaitingTransaction is a failure of the transaction that waits for a load, and not of the load or of its document.
var errWaitingTransaction = errors.New("the transaction that waits for a stored document failed")

var errLoadTimedOut = fmt.Errorf("%w: the load of a stored document reached its limit", ErrServiceUnavailable)

// loadTimedOut makes errLoadTimedOut of store.Within's answer. It drops the deadline inside: that was the load's, and a
// caller reads one as the end of its own request.
func loadTimedOut(err error) error {
	if errors.Is(err, store.ErrLimitReached) {
		return fmt.Errorf("%w: %v", errLoadTimedOut, err)
	}
	return err
}

// blamesDocument is whether the error of a load says something against the document, so that its room has to fail. The end
// of the load's limit, of the request and of the transaction that waits do not.
func blamesDocument(err error) bool {
	return !errors.Is(err, errLoadTimedOut) && !errors.Is(err, errWaitingTransaction) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// whileLoading runs load, a wait for one load of a stored document, which ends within coldReadTimeout. Where ctx carries a
// write's transaction, that transaction may sit idle meanwhile. It runs on the write's own goroutine: a load that several
// readers share may not touch the transaction of one of them.
func whileLoading(ctx context.Context, load func() error) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return load()
	}
	return idleWhileLoading(ctx, tx, load)
}

func idleWhileLoading(ctx context.Context, tx store.OpenTransaction, load func() error) error {
	var loadErr error
	lost := store.AllowIdleDuring(ctx, tx, coldReadTimeout, func() { loadErr = load() })
	switch {
	case loadErr != nil:
		return loadErr
	case lost != nil:
		return fmt.Errorf("%w: %w", errWaitingTransaction, lost)
	}
	return nil
}

// whileRoomLoads runs apply, a call of srv.Apply on room by a caller whose ctx can carry a write's transaction. srv.Apply
// loads a room that it does not hold.
func (s *Service) whileRoomLoads(ctx context.Context, room string, apply func() error) error {
	if s.srv.GetDoc(room) != nil {
		return apply()
	}
	return whileLoading(ctx, apply)
}

type documentRead struct {
	artifactID string
	stamp      DocumentStamp
	schema     pmdoc.Schema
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
}

func newDocumentReads(budget int64) *documentReads {
	return &documentReads{entries: make(map[string]*list.Element), order: list.New(), budget: budget}
}

func (r *documentReads) figures() ReadCacheFigures {
	r.mu.Lock()
	defer r.mu.Unlock()
	return ReadCacheFigures{Bytes: r.bytes, Entries: len(r.entries), Budget: r.budget}
}

func (r *documentReads) get(artifactID string, stamp DocumentStamp, schema pmdoc.Schema) *documentRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	element, ok := r.entries[artifactID]
	if !ok {
		return nil
	}
	read := element.Value.(*documentRead)
	if read.stamp != stamp || read.schema != schema {
		return nil
	}
	r.order.MoveToFront(element)
	return read
}

func (r *documentReads) put(read *documentRead) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pmdoc.ServedSchema() != read.schema {
		return
	}
	if element, ok := r.entries[read.artifactID]; ok {
		r.removeLocked(element)
	}
	if read.weight > r.budget/8 {
		return
	}
	r.entries[read.artifactID] = r.order.PushFront(read)
	r.bytes += read.weight
	for r.bytes > r.budget {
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
		weight += int64(cap(block.Attributes)) * int64(unsafe.Sizeof(blockwire.BlockAttributeValue{}))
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

func buildDocumentRead(artifactID string, stamp DocumentStamp, schema pmdoc.Schema, tree pmdoc.ValidDocument) (*documentRead, error) {
	read, err := assembleDocumentRead(tree, nil)
	if err != nil {
		return nil, err
	}
	read.artifactID, read.stamp, read.schema = artifactID, stamp, schema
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
	var stamp DocumentStamp
	err := whileLoading(ctx, func() error {
		return loadTimedOut(store.Within(ctx, s.log(), coldReadTimeout, "a stored document's head", func(ctx context.Context) (err error) {
			stamp, err = s.persistence.DocumentStamp(ctx, artifactID)
			return err
		}))
	})
	return s.coldReadAt(ctx, artifactID, stamp, err)
}

func (s *Service) coldReadAt(ctx context.Context, artifactID string, stamp DocumentStamp, stampErr error) (*documentRead, *pmdoc.Node, error) {
	if stampErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, ctxErr
		}
		if blamesDocument(stampErr) {
			s.failRoom(artifactID, stampErr)
		}
		return nil, nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, stampErr)
	}
	if stamp.Version == 0 {
		return nil, nil, nil
	}
	fold, err := underOneSchema(ctx, func(ctx context.Context, schema pmdoc.Schema) (coldFold, error) {
		return s.coldReadUnder(ctx, artifactID, stamp, schema)
	})
	if err != nil {
		return nil, nil, err
	}
	return fold.read, fold.tree, fold.treeErr
}

func (s *Service) coldReadUnder(ctx context.Context, artifactID string, stamp DocumentStamp, schema pmdoc.Schema) (coldFold, error) {
	if read := s.reads.get(artifactID, stamp, schema); read != nil {
		return coldFold{read: read}, nil
	}
	key := artifactID + "@" + strconv.FormatInt(stamp.Version, 10) + "/" + stamp.Row + "#" + strconv.FormatUint(schema.Serial(), 10)
	flight := s.reads.flights.DoChan(key, func() (any, error) {
		fold, err := s.foldDocument(ctx, artifactID, schema)
		if err != nil && !errors.Is(err, errLoadTimedOut) && !errors.Is(err, errSchemaMoved) {
			s.failRoom(artifactID, err)
		}
		return fold, err
	})
	var fold coldFold
	err := whileLoading(ctx, func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-flight:
			switch {
			case result.Err == nil:
				fold = result.Val.(coldFold)
				return nil
			case errors.Is(result.Err, ErrDocumentUnloadable), errors.Is(result.Err, errSchemaMoved):
				return result.Err
			}
			return fmt.Errorf("%w: %w", ErrServiceUnavailable, result.Err)
		}
	})
	if err != nil {
		return coldFold{}, err
	}
	return fold, nil
}

func (s *Service) foldDocument(ctx context.Context, artifactID string, schema pmdoc.Schema) (fold coldFold, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("cold document read panicked: %v\n%s", recovered, debug.Stack())
			s.log().Error("dispatch: cold document read panicked", "room", artifactID, "error", err)
		}
	}()
	loaded, err := s.persistence.LoadDocument(context.WithoutCancel(ctx), artifactID)
	if err != nil {
		return coldFold{}, err
	}
	s.requestOlderRoomCatchUp(artifactID, loaded.Generation)
	fold, _ = foldLoaded(artifactID, loaded, schema)
	if moved := schemaMovedFrom(schema); moved != nil {
		return coldFold{}, moved
	}
	if fold.read != nil {
		s.reads.put(fold.read)
	}
	return fold, nil
}

func foldLoaded(artifactID string, loaded LoadedDocument, schema pmdoc.Schema) (fold coldFold, renderErr error) {
	if loaded.Doc == nil {
		return coldFold{}, nil
	}
	valid, err := pmdoc.ReadUnshared(loaded.Doc.GetXmlFragment(fragmentName))
	if err != nil {
		return coldFold{treeErr: documentSchemaError(err)}, nil
	}
	read, err := buildDocumentRead(artifactID, loaded.Stamp, schema, valid)
	if err != nil {
		return coldFold{tree: valid.Node()}, err
	}
	return coldFold{read: read, tree: valid.Node()}, nil
}
