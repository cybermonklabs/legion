package docs

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"time"
	"unsafe"
	"weak"

	"github.com/reearth/ygo/crdt"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

// documentStampSQL selects the room $1's DocumentStamp, its version and then its row, in one
// statement, so the version and the xmin of the row standing there are of one snapshot: the head as
// head reads it (headVersion), then the row at it by its primary key. A load reads it as a subquery
// of its own statement (readStoredLog), so its stamp is this one.
const documentStampSQL = `
		select h.version, coalesce(u.xmin::text, '') as row_xmin
		from (select ` + headVersion + ` as version) h
		left join doc_updates u on u.artifact_id = $1 and u.version = h.version`

// readDocumentStamp is the room's DocumentStamp, read through q (documentStampSQL).
func readDocumentStamp(ctx context.Context, q Queryer, room string) (DocumentStamp, error) {
	var stamp DocumentStamp
	if err := q.QueryRow(ctx, documentStampSQL, room).Scan(&stamp.Version, &stamp.Row); err != nil {
		return DocumentStamp{}, fmt.Errorf("read document stamp: %w", err)
	}
	return stamp, nil
}

// documentReadBudget is the most weight (documentRead.weight) the cold reads' cache holds in a
// process that runs with no Go memory limit, where nothing says how much memory it has: 256 MiB.
// An entry heavier than an eighth of the budget is never stored.
const documentReadBudget = 256 << 20

// readBudgetFor is the cold reads' cache budget for a process whose Go memory limit is memoryLimit
// (debug.SetMemoryLimit(-1), math.MaxInt64 when none is set): a sixteenth of the limit, so the
// cache follows the memory the process is given, at least 64 MiB, so the cache still stores a
// document of 8 MiB, and at most 1 GiB; documentReadBudget with no limit.
func readBudgetFor(memoryLimit int64) int64 {
	if memoryLimit == math.MaxInt64 {
		return documentReadBudget
	}
	return min(max(memoryLimit/16, 64<<20), 1<<30)
}

// coldReadTimeout bounds a cold read's fold of the stored history (LoadDocument), which belongs to
// the document rather than to the request that started it, so no request's end cancels it. It runs
// on the service's clock (Deps.Clock), so a test drives it with a fake.
var coldReadTimeout = 60 * time.Second

// documentRead is the rendering, tokens, blocks and paths of one document tree. A cold entry
// belongs to the stored state its stamp names; a resident entry belongs to a room's fragment
// generation. Nothing writes the entry once built. Reads hand out its strings, a copy of its
// blocks (a caller writes References into its slice) and a copy of a path's entries. Table
// metadata is shared with later reads of the same entry and must not be written through.
//
// tree is the tree the entry was rendered from, kept only for a document holding an ask block
// (TextWithAsks). It is shared too: the attributes are taken off a copy of the path to each
// block that holds one (withoutAskServerAttributes).
type documentRead struct {
	artifactID string
	stamp      DocumentStamp
	markdown   string
	token      string
	blocks     []model.ArtifactBlock
	paths      map[string]pmdoc.BlockPath
	tree       *pmdoc.Node
	weight     int64
}

// residentRendering belongs to one live room. entry, rendering and flight can describe only
// generation, which the commit note moves under the live document's write lock. mu protects
// those fields, and no holder takes the live document's or replica's lock. fragment is the
// live root resolved during load, before any reader needs to take a view.
type residentRendering struct {
	fragment   *crdt.YXmlFragment
	mu         sync.Mutex
	generation uint64
	entry      *documentRead
	rendering  *replicaRendering
	flight     *residentReadFlight
	// base keeps the markdown and layout from a successful generation-zero read until the
	// replica starts. The first log base has that fragment even if the live room has moved
	// on, and the independent base holder does not keep the load's weak wrapper alive.
	base      *replicaRendering
	baseTaken bool
}

// residentReadFlight shares one snapshot and build between the readers of one generation.
// Result fields are published by closing done. A new generation can start its own flight
// without waiting for the old one, whose readers still get the version they asked for.
type residentReadFlight struct {
	done       chan struct{}
	read       *documentRead
	tree       *pmdoc.Node
	err        error
	panicValue any
}

// noteFragmentCommit runs before the live document releases its write lock. A changed
// fragment, including a delete that leaves the state vector alone, drops the previous entry.
// The returned generation travels with exactly this commit in the ordered update log.
func (r *renderedReplica) noteFragmentCommit(_ *crdt.Transaction, view *crdt.ApplyView) any {
	cache := &r.resident
	root := crdt.SharedType(cache.fragment)
	changed := slices.ContainsFunc(view.ChangedTypes(), func(kind crdt.SharedType) bool {
		block, whole := fragmentChange(root, kind)
		return block != nil || whole
	})
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if changed {
		cache.generation++
		cache.entry, cache.rendering, cache.flight = nil, nil, nil
	}
	return cache.generation
}

// keepResidentRendering offers the replica's rendering as of a logged commit. It belongs
// to the live fragment only while the two generations match. A splice has no block offsets
// to offer, even when its markdown did not change. The caller holds the replica's lock.
func (r *renderedReplica) keepResidentRendering(generation uint64) {
	cache := &r.resident
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if generation != cache.generation {
		return
	}
	cache.rendering = nil
	if rendering := r.rendering; rendering != nil && rendering.offsets != nil {
		cache.rendering = rendering
	}
}

// dropReplicaRendering clears rendering sources when the replica loses its footing. It
// leaves the read entry alone because that entry was built from live, not from the replica.
// The caller holds the replica's lock.
func (r *renderedReplica) dropReplicaRendering() {
	r.resident.mu.Lock()
	r.loaded = weak.Pointer[replicaRendering]{}
	r.resident.rendering = nil
	r.resident.base, r.resident.baseTaken = nil, true
	r.resident.mu.Unlock()
}

// residentRead returns the current room entry or shares one build of a miss. It joins or
// starts the flight under the live view, the same view the leader reads the tree from.
// Validation and rendering run after releasing that view. If the generation changed,
// the old result answers its readers but cannot replace the room's current entry.
func (r *renderedReplica) residentRead(ctx context.Context, live *crdt.Doc) (read *documentRead, tree *pmdoc.Node, err error) {
	cache := &r.resident
	cache.mu.Lock()
	read = cache.entry
	cache.mu.Unlock()
	if read != nil {
		return read, nil, nil
	}

	var flight *residentReadFlight
	var lead bool
	var base *replicaRendering
	defer func() {
		if !lead {
			return
		}
		flight.read, flight.tree, flight.err = read, tree, err
		flight.panicValue = recover()
		cache.mu.Lock()
		if cache.flight == flight {
			cache.entry, cache.flight = read, nil
		}
		if read != nil && base != nil && !cache.baseTaken {
			cache.base = base
		}
		close(flight.done)
		cache.mu.Unlock()
		if flight.panicValue != nil {
			panic(flight.panicValue)
		}
	}()

	var snapshot *pmdoc.Node
	var rendered *replicaRendering
	var prepareBase bool
	live.View(func(view *crdt.ApplyView) {
		cache.mu.Lock()
		read, flight = cache.entry, cache.flight
		if read != nil || flight != nil {
			cache.mu.Unlock()
			return
		}
		flight = &residentReadFlight{done: make(chan struct{})}
		cache.flight, lead = flight, true
		rendered = cache.rendering
		if rendered == nil && cache.generation == 0 {
			rendered = r.loaded.Value()
		}
		prepareBase = cache.generation == 0 && !cache.baseTaken
		cache.mu.Unlock()
		r.paths.residentReadBuilds.Add(1)
		snapshot, err = pmdoc.ReadOwnedInView(view, cache.fragment)
	})
	if read != nil {
		return read, nil, nil
	}
	if !lead {
		r.paths.residentReadJoins.Add(1)
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-flight.done:
			if flight.panicValue != nil {
				panic(flight.panicValue)
			}
			return flight.read, flight.tree, flight.err
		}
	}
	var valid pmdoc.ValidDocument
	if err == nil {
		valid, err = pmdoc.ValidateReadDocument(snapshot)
	}
	if err != nil {
		return nil, nil, documentSchemaError(err)
	}
	if prepareBase {
		if rendered == nil {
			markdown, offsets, layout, renderErr := documentRenderingValidWithLayout(valid)
			if renderErr != nil {
				return nil, valid.Node(), nil
			}
			rendered = wholeReplicaRendering(markdown, offsets, layout)
		}
		// The replica will need the base's layout after a first commit invalidates this
		// entry. Save its immutable parts, not the load's weakly held rendering itself.
		base = &replicaRendering{markdown: rendered.markdown, layout: rendered.layout}
	}
	read, err = assembleDocumentRead(valid, rendered)
	if err != nil {
		return nil, valid.Node(), nil
	}
	return read, nil, nil
}

// documentReads holds a documentRead for each document a cold read rendered, the most recently
// read first, while their weights together stay within budget: one entry for a document, a
// rendering of a newer stamp replacing the older. A read uses an entry only while the store's stamp
// is still its stamp, so an entry another task's write has moved past is never served.
type documentReads struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   *list.List
	bytes   int64
	budget  int64
	// flights folds each (document, stamp) once however many reads miss it at once.
	flights singleflight.Group
}

func newDocumentReads(budget int64) *documentReads {
	return &documentReads{entries: make(map[string]*list.Element), order: list.New(), budget: budget}
}

// figures is the cache's weight, its entry count and its budget, for the room figures.
func (r *documentReads) figures() ReadCacheFigures {
	r.mu.Lock()
	defer r.mu.Unlock()
	return ReadCacheFigures{Bytes: r.bytes, Entries: len(r.entries), Budget: r.budget}
}

// get is artifactID's rendering when it was rendered from the state stamp names, which it marks the
// most recently read; nil otherwise.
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

// put stores read as its document's rendering in place of any it held, then drops the least
// recently read renderings until the cache's weight is within its budget. A rendering heavier than
// an eighth of the budget is not stored, and the one it replaces goes. put does not compare stamps:
// a slow fold of an older stamp can replace a newer rendering, which costs the next read a refold,
// never a stale read, since get serves an entry only at the stamp its caller just read.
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
	for r.bytes > r.budget {
		r.removeLocked(r.order.Back())
	}
}

func (r *documentReads) removeLocked(element *list.Element) {
	read := r.order.Remove(element).(*documentRead)
	delete(r.entries, read.artifactID)
	r.bytes -= read.weight
}

// Overheads documentRead.weight counts beside the bytes its strings and slices hold: the entry's
// own struct with its list element and its slot in the cache's map; and a path's slot in the paths
// map, its key and value and the slot's control byte, at the load a map's table holds just after it
// grows (7/16 of its slots), so no map is counted as holding fewer slots than it allocated.
// TestADocumentReadWeighsAboutTheHeapItHolds (read_cache_weight_test.go) holds the weight they make
// within 0.97-1.25x of the heap a read holds. The LEGION-530 replay measured the cache's heap at
// 1.04-1.14x its weight under production's documents, at d91051ba, before a table's headers, its
// ordinals and a block's DescendantIDs were counted
// (dispatch://LEGION-530/artifact/replay-before-after-md).
const (
	readEntryOverhead = int64(unsafe.Sizeof(documentRead{})) + 128
	readPathOverhead  = (int64(unsafe.Sizeof("")+unsafe.Sizeof(pmdoc.BlockPath{})) + 1) * 16 / 7
)

// measure is the bytes the rendering's strings and slices hold, and its fixed overheads. A block id
// is counted where each part of the rendering holds it - a block, a path's key, a table's list of
// the blocks it holds - but not again on the path entries that name it. Storage that paths share
// is counted once however many share it (tablePositionsWeight), and so is a table block's rows
// (blockTableWeight). A kept tree is counted whole (treeWeight).
func (read *documentRead) measure() int64 {
	weight := readEntryOverhead + int64(len(read.artifactID)+len(read.stamp.Row)+len(read.markdown)+len(read.token))
	weight += int64(cap(read.blocks)) * int64(unsafe.Sizeof(model.ArtifactBlock{}))
	tables := make(map[*model.BlockTable]struct{})
	for _, block := range read.blocks {
		weight += int64(len(block.ID)+len(block.Type)+len(block.Token)) + int64(cap(block.DescendantIDs))*int64(unsafe.Sizeof(""))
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

// Overheads treeWeight counts: a node's struct; a mark's slot; a child's slot; an attribute map's
// header, and each group of eight slots its table holds, each slot a string key and an interface
// value, beside the group's control word; and the header of a string or a list an interface value
// boxes.
const (
	treeNodeOverhead  = int64(unsafe.Sizeof(pmdoc.Node{}))
	treeMarkOverhead  = int64(unsafe.Sizeof(pmdoc.Mark{}))
	treeChildOverhead = int64(unsafe.Sizeof((*pmdoc.Node)(nil)))
	treeMapOverhead   = 48
	treeGroupOverhead = 8 + 8*int64(unsafe.Sizeof("")+unsafe.Sizeof(any(nil)))
	treeStringBoxed   = int64(unsafe.Sizeof(""))
	treeListBoxed     = int64(unsafe.Sizeof([]any(nil)))
)

// treeWeight is the heap a kept tree holds (documentRead.tree): each node's struct, its type and
// its text, its marks and its children's slots, and its attributes and its marks' attributes
// (attrsWeight). A nil tree holds none.
func treeWeight(node *pmdoc.Node) int64 {
	if node == nil {
		return 0
	}
	weight := treeNodeOverhead + int64(len(node.Type)+len(node.Text)) + attrsWeight(node.Attrs)
	weight += int64(cap(node.Marks)) * treeMarkOverhead
	for _, mark := range node.Marks {
		weight += int64(len(mark.Type)) + attrsWeight(mark.Attrs)
	}
	weight += int64(cap(node.Children)) * treeChildOverhead
	for _, child := range node.Children {
		weight += treeWeight(child)
	}
	return weight
}

// attrsWeight is the heap an attribute map holds: its header and groups - one for up to eight
// attributes, and past that a table of a power of two slots at most 7/8 full - each key's bytes,
// and what each value boxes (boxedWeight).
func attrsWeight(attrs pmdoc.Attrs) int64 {
	if attrs == nil {
		return 0
	}
	slots := int64(8)
	for slots*7 < int64(len(attrs))*8 && len(attrs) > 8 {
		slots *= 2
	}
	weight := treeMapOverhead + slots/8*treeGroupOverhead
	for name, value := range attrs {
		weight += int64(len(name)) + boxedWeight(value)
	}
	return weight
}

// boxedWeight is what value, an attribute's, boxes beside its interface slot: a string's header
// and bytes, and a list's header, its slots and what each holds. A bool, a number or a nil boxes
// nothing Go allocates for a value that small.
func boxedWeight(value any) int64 {
	switch value := value.(type) {
	case string:
		return treeStringBoxed + int64(len(value))
	case []string:
		weight := treeListBoxed + int64(cap(value))*treeStringBoxed
		for _, item := range value {
			weight += int64(len(item))
		}
		return weight
	case []any:
		weight := treeListBoxed + int64(cap(value))*int64(unsafe.Sizeof(any(nil)))
		for _, item := range value {
			weight += boxedWeight(item)
		}
		return weight
	}
	return 0
}

// blockTableWeight is the bytes a table block's rows hold beside the strings they name: a cell's
// id and opening words, and its header's (the header row's), are the strings the table's paths
// hold (pmdoc.BlockPathsAndTableRows lists them from the same layout), which a path's key and its
// table position count. A stored tree carries a block id on every row and cell, since settlement
// mints them before it persists.
func blockTableWeight(table *model.BlockTable) int64 {
	weight := int64(unsafe.Sizeof(model.BlockTable{})) + int64(cap(table.Rows))*int64(unsafe.Sizeof(model.BlockTableRow{}))
	for _, row := range table.Rows {
		weight += int64(cap(row.Cells)) * int64(unsafe.Sizeof(model.BlockTableCell{}))
	}
	return weight
}

// tablePositionsWeight is the bytes the distinct table positions hold, each once however many paths
// share it (every block in a cell shares its cell's), and the storage they point into, each once
// however many positions point at it (pmdoc.BlockPathsAndTableRows shares it within a table): a row's cells'
// opening words, a header's text and its slot in the table's array of headers, and the slots of the
// table's array of ordinals that Row and Column point at.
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

// buildDocumentRead makes the cold cache's entry, named by artifactID and the stored stamp,
// and measures its weight. A refusal leaves the caller to answer from the tree.
func buildDocumentRead(artifactID string, stamp DocumentStamp, tree pmdoc.ValidDocument) (*documentRead, error) {
	read, err := assembleDocumentRead(tree, nil)
	if err != nil {
		return nil, err
	}
	read.artifactID, read.stamp = artifactID, stamp
	read.weight = read.measure()
	return read, nil
}

// assembleDocumentRead reads tree's placement once for all paths and table rows, then makes
// the blocks and their tokens. rendered may supply the markdown and offsets of that exact
// tree; otherwise this renders it. A refusal preserves each read's own error from the tree.
func assembleDocumentRead(tree pmdoc.ValidDocument, rendered *replicaRendering) (*documentRead, error) {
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
	read := &documentRead{markdown: content.markdown, token: content.token, blocks: content.blocks, paths: paths}
	if pmdoc.HoldsAskBlock(tree.Node()) {
		read.tree = tree.Node()
	}
	return read, nil
}

// coldFold is a fold of a document's stored history: read, its rendering, which it stored; tree,
// the tree it was rendered from, which a read computes its answer from when read is nil because
// the tree is outside what the rendering takes; treeErr, why the stored document has no tree. All
// three are zero for a document with no stored state.
type coldFold struct {
	read    *documentRead
	tree    *pmdoc.Node
	treeErr error
}

// coldRead is the read of artifactID when neither a transaction's fork nor a resident room holds
// it: the rendering of the stored state the store's stamp names now, from the cache, or else from
// one fold of the history (foldDocument) that every read missing that state at once shares. It
// returns the rendering, or a nil rendering and the tree when the tree is outside what the
// rendering takes, or neither for a document with no stored state.
//
// The fold is the document's: it runs on a context no request's end cancels, bounded by the
// cache's timeout, so a read whose request ends gets its own context's error at once and leaves
// the fold to the others. Only the read's own context decides that it ended. A fold that fails
// fails the room, as a failed room load does, and reaches each read as ErrServiceUnavailable,
// unless the history does not decode, which is ErrDocumentUnloadable, the state a rebuild repairs.
func (s *Service) coldRead(ctx context.Context, artifactID string) (*documentRead, *pmdoc.Node, error) {
	stamp, err := s.persistence.DocumentStamp(ctx, artifactID)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, ctxErr
		}
		s.failRoom(artifactID, err)
		return nil, nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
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

// foldDocument loads artifactID's stored history decoded once (LoadDocument), reads its tree and
// renders it (foldLoaded), storing the rendering under the stamp the load read in its own
// transaction, never the one read before the miss, so a write between the two cannot store old
// content under a new stamp.
// Its error is the load's, or a panic recovered from any of it: singleflight re-panics an
// unrecovered panic of a call it has waiters for in a goroutine nothing can recover, where a read
// panicking on the request's own goroutine would fail that one request.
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
	// A rendering refused leaves the fold its tree, from which each read computes its own answer
	// and refusal, as it would without the cache.
	fold, _ = foldLoaded(artifactID, loaded)
	if fold.read != nil {
		s.reads.put(fold.read)
	}
	return fold, nil
}

// foldLoaded is the fold of loaded, a document its caller has just decoded and holds alone: its
// tree read once and validated once (pmdoc.ReadUnshared) and rendered without validating it again
// (buildDocumentRead). A tree the read refuses is the fold's treeErr, the read's error through
// documentSchemaError as treeOf gives it; a tree the rendering refuses is the fold's tree without
// a read, and renderErr is the rendering's refusal. A loaded state without a document is the
// empty fold.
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
