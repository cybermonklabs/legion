package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// roomRendering is a room's rendering state, which classifies every commit into the room under
// the document's write lock, and delivers every logged commit under deliver. It keeps no copy of
// the room's document: every read of the room reads the live document inside one crdt.Doc.View.
//
// The rendering state is the room's markdown, layout and block offsets (rendering), its top-level
// blocks with the ask ids each holds (blocks), the ask set they make (asks), its commit position
// (seq), the fragment generation of the resident read (resident) and the schema verdict of its
// rendering (verdict). The commit note (note) writes them, under the document's write lock, for
// each commit ygo notes (crdt.WithCommitNote): every transaction that commits a change, a remote
// apply that only parks included, and ygo's format cleanup in a commit of its own. The load writes
// them first, before it arms the note and before ygo hands the room to anyone (keepRendering, arm).
// They are read inside the note, or inside a read of the live document (crdt.Doc.View), which
// holds the read lock no commit runs beside; the verdict alone is also read without a lock
// (residentVerdict). So a reader inside a View finds the rendering, the position and the
// generation of one commit, the last one.
//
// The note classifies the commit from the state it left, through the view's reads alone (it takes
// no lock of the document's: no ToDelta, no GetXmlFragment, no encode): the blocks it touched, the
// changed types' top-level blocks and, where the fragment itself changed, the children inserted
// and deleted against blocks; and then its class, by the first of these that applies:
//
//   - a published live write's commit takes the rendering the write made of its fork, where the
//     room's state is exactly the fork's (publishedOn says why that is exact): nothing renders;
//   - a commit that touched no block and not the fragment, in a room holding a rendering, changed
//     nothing: nothing is read;
//   - a room holding a rendering splices the changed, inserted and deleted blocks into it
//     (pmdoc.Layout.Splice), each block read through the view, unless more than maxTouchedBlocks
//     blocks changed, a top-level child is not an element, or a guard of Splice declines;
//   - anything else renders the room whole, through the view.
//
// The note answers that class as an immutable commitNote, which ygo logs beside the commit's update
// on every open update log (crdt.LoggedUpdate.Note): its position, whether it changed the
// markdown, the ask ids its state holds, its verdict and the blocks it touched.
//
// Delivery is after the lock: every drainer of the room's log - the update observer, the
// after-transaction drain, the room query's drain (observeRoomDoc) and the read points (atPoint,
// committedSince) - takes deliver, drains the log, and hands each entry in log order to the room's
// classifier (classifyDrained) with its note's facts, then releases deliver. An entry leaves the
// log only under deliver and is delivered before deliver is released, so a reader that drains
// under deliver finds every commit before it delivered, and no entry is delivered twice. Lock
// order: deliver, then a room state's mu; no drainer holds the document's lock while it delivers,
// and the note takes neither.
type roomRendering struct {
	// room is the room's name, for the lines the rendering state logs and the hooks it calls.
	room string
	// deliver is held from a drain of log until every entry that drain handed over is delivered
	// (takeEntries). It also guards delivered.
	deliver sync.Mutex
	log     *crdt.UpdateLog
	// delivered is the commit position of the entry delivered last.
	delivered uint64
	// classify records each entry a drain hands over (Service.classifyDrained), set by the room's
	// load before ygo hands the room to anyone. Nil for a rendering state nothing classifies.
	classify drainClassifier
	// cursor is the room instance (its roomCursor), set by the load before it arms the note: the
	// instance a write's fork read names (forkReadMark), nil for a rendering state no load made.
	cursor *roomCursor
	// sizeHolds is the counts the room's page update check admits as held (heldSizes), set by the
	// load before it arms the note, which keeps them current; nil for a rendering state no load made.
	sizeHolds *heldSizes

	// rendering is the room's markdown, layout and block offsets as its last commit left them
	// (layoutRendering), nil while its state does not render, after a panic of the note, and
	// before the load gives it one. It is replaced whole, never written in place.
	rendering *layoutRendering
	// fragment is the live document root resolved during load (keepRendering), before any reader
	// needs to take a view.
	fragment *crdt.YXmlFragment
	// blocks are the fragment's top-level children as of rendering, in order, each with its block
	// id and the ask ids its tree holds (roomBlock). While rendering is not nil, every block's ask
	// ids are exact.
	blocks []roomBlock
	// asks is the union of blocks' ask ids, nil while rendering is nil. A note shares it, so no one
	// writes it once a note holds it: a commit that changes the set makes another.
	asks map[string]struct{}
	// seq is the room instance's commit position: how many commits the note has noted since the
	// load armed it. ygo logs a replay with no note, so a replay takes none.
	seq uint64
	// lastTaken is the write's fork read and the position of the last commit that took its write's
	// rendering (publishedOn).
	lastTaken takenRendering
	// registrationMu guards writeRegistration. Take it before the registration's own mu,
	// and release both before calling ygo or taking a room state's mu.
	registrationMu sync.Mutex
	// writeRegistration is the open write whose registration receives this room's commits.
	writeRegistration *liveWriteRegistration
	// scratch is what the note reuses from one commit to the next.
	scratch noteScratch
	// notes are the JSON of the notes made while a test's commit note hook is set
	// (CommitNotesForTest), written in the note and read inside a View.
	notes [][]byte
	// resident holds the live room's read entry, by fragment generation (residentRead).
	resident residentRendering
	// reread is the room's re-read cache: what the version compares of this document made of
	// the stored versions they render again (rereadCache). It stands beside the rendering
	// rather than in it because a version is not the room's state: the entries outlive every
	// commit, and a commit changes none of them.
	reread rereadCache
	// verdict is what the room's rendering said of its document against the Proof schema
	// (schemaVerdict), written by the load and by the note. A socket's admission reads it without
	// the lock (residentVerdict), so admitting a socket to a warm room renders nothing. A
	// rendering the room holds is one inside the schema, so the verdict stands at inside whenever
	// rendering is not nil.
	verdict atomic.Int32

	// paths is the service's count of the way each rendering was had (renderPathCounts), hooks
	// its test hooks (commitHooks), and logger its logger (Service.logger), which keepRendering
	// hands over and each line of the rendering state resolves (logTo).
	paths  *renderPathCounts
	hooks  *commitHooks
	logger *slog.Logger
}

type schemaVerdict int32

const (
	verdictUnknown schemaVerdict = iota
	verdictInsideSchema
	verdictOutsideSchema
)

func verdictOf(err error) schemaVerdict {
	switch {
	case err == nil:
		return verdictInsideSchema
	case errors.Is(err, ErrDocOutsideSchema):
		return verdictOutsideSchema
	}
	return verdictUnknown
}

// String is the word a commit note's JSON gives the verdict.
func (v schemaVerdict) String() string {
	switch v {
	case verdictInsideSchema:
		return "inside"
	case verdictOutsideSchema:
		return "outside"
	}
	return "unknown"
}

// residentRendering is room's document and rendering state through the fenced room door
// (residentRoom). A stale room is absent, as is one that is not resident; a live document whose
// load listed no rendering state is returned with nil rendering.
func (s *Service) residentRendering(ctx context.Context, room string) (*crdt.Doc, *roomRendering, error) {
	live, err := s.residentRoom(ctx, room)
	if err != nil || live == nil {
		return nil, nil, err
	}
	return live, s.renderingOf(live), nil
}

// residentVerdict is the schemaVerdict the room's last commit, or its load, recorded. A room
// without a resident rendering state, including a stale room, has verdictUnknown.
func (s *Service) residentVerdict(ctx context.Context, room string) (schemaVerdict, error) {
	_, rendering, err := s.residentRendering(ctx, room)
	if err != nil || rendering == nil {
		return verdictUnknown, err
	}
	return schemaVerdict(rendering.verdict.Load()), nil
}

// layoutRendering is the markdown, layout and block offsets of one immutable rendering of a
// room's document: the load's, a published live write's, a splice's or a whole render's. Its
// offsets are never nil (layoutRenderingWith), so a resident read takes them as they are.
type layoutRendering struct {
	markdown string
	layout   *pmdoc.Layout
	offsets  []pmdoc.BlockOffset
	// totalsCause is why the load that made this rendering, or the rendering a room's splice
	// made it from, holds no totals of its blocks where a version's state could have given them
	// (totalsAheadOf): the cause the agent edit that measures every block of it counts that
	// measure with, in place of the owed index (measureOwedIndexTotals). "" otherwise.
	totalsCause string
}

// layoutRenderingWith packages one rendering. A rendering that identified no blocks holds an
// empty, not a nil, slice of offsets.
func layoutRenderingWith(markdown string, offsets []pmdoc.BlockOffset, layout *pmdoc.Layout) *layoutRendering {
	if offsets == nil {
		offsets = []pmdoc.BlockOffset{}
	}
	return &layoutRendering{markdown: markdown, offsets: offsets, layout: layout}
}

// renderPathCounts counts how readers, the commit notes and writes obtained their renderings. All
// rooms use the service's counters (keepRendering); tests and measurement builds read them to tell
// reuse from rendering.
type renderPathCounts struct {
	// noteReused counts the commits whose note took the rendering a published live write made of
	// the very state the commit left, in place of one of its own (publishedOn).
	noteReused atomic.Uint64
	// noteRendered counts the commits whose note rendered the room whole.
	noteRendered atomic.Uint64
	// noteIncremental counts the commits whose note rendered only the top-level blocks they
	// changed or inserted, splicing them into the room's markdown (pmdoc.Layout.Splice).
	noteIncremental atomic.Uint64
	// noteUntouched counts the commits whose note found them unchanged without rendering,
	// since they changed nothing under the document's fragment.
	noteUntouched  atomic.Uint64
	beforeFromRoom atomic.Uint64
	// beforeFromWrite counts the operations whose rendering of the fork before them was the one the
	// write's previous operation made of the fork it left.
	beforeFromWrite atomic.Uint64
	// beforeRendered counts the operations that rendered their fork before applying.
	beforeRendered atomic.Uint64
	// residentReadBuilds counts builds started by resident reads, one per cache miss shared
	// by all readers of that generation while the build is in progress.
	residentReadBuilds atomic.Uint64
	// residentReadJoins counts resident reads that found a build of their generation in
	// flight and waited for it instead of starting one.
	residentReadJoins atomic.Uint64
}

// maxTouchedBlocks is the most top-level blocks one commit may change, insert or delete and still
// be spliced into the room's rendering block by block (pmdoc.Layout.Splice): a commit past it is
// rendered whole.
const maxTouchedBlocks = 64

// maxMemoizedTopTypes is the most entries noteScratch.tops keeps between commits: a commit that
// climbs a deep chain drops the map on clear instead of leaving it on the room.
const maxMemoizedTopTypes = 256

// topBlockResult is the memoized answer of noteScratch.topLevelBlock for one visited type.
type topBlockResult struct {
	block crdt.SharedType
	under bool
}

// topLevelBlock is the top-level block of root, a document fragment, that changed, a type a
// commit changed, lies in, with no bound on how deep it lies: nil with under true for root itself,
// and under false for a type of another root. It memoizes every type it visits in s.tops for the
// duration of one note, so a deep chain of changed types costs linear rather than quadratic steps.
func (s *noteScratch) topLevelBlock(root, changed crdt.SharedType) (block crdt.SharedType, under bool) {
	if changed == root {
		return nil, true
	}
	if hit, ok := s.tops[changed]; ok {
		return hit.block, hit.under
	}
	path := s.path[:0]
	cur := changed
	var result topBlockResult
	for {
		if hit, ok := s.tops[cur]; ok {
			result = hit
			break
		}
		path = append(path, cur)
		parent := cur.Parent()
		if parent == nil {
			result = topBlockResult{under: false}
			break
		}
		if parent == root {
			result = topBlockResult{block: cur, under: true}
			break
		}
		cur = parent
	}
	if s.tops == nil {
		s.tops = make(map[crdt.SharedType]topBlockResult)
	}
	for _, node := range path {
		s.tops[node] = result
	}
	clear(path)
	s.path = path[:0]
	return result.block, result.under
}

// drainClassifier records update, which the room's log handed over at commit position seq (0 for
// a replay, which takes none), given whether it changed the room's rendered markdown and, when it
// did, the ask blocks it left: the caller's own copy of its note's set, which the classifier may
// keep (roomState.askBlocks), nil where the note knows none - a state that does not render, or a
// note that panicked - so the room's record of its ask blocks stays as it is
// (observeAskBlocksForUpdate). It reports whether the update is one the room's settlement follows,
// whether it changed the content, and whether this process made it - a peer's update or a
// published live write's, rather than another process's append a catch-up applied. It runs under
// the room's deliver, so the room's own record of what each update introduced moves forward
// in commit order.
type drainClassifier func(update crdt.LoggedUpdate, seq uint64, changed bool, asks map[string]struct{}) (settles, contentChanged, local bool)

// commitNote is the class the room's commit note gave one commit, which ygo logs beside it
// (crdt.LoggedUpdate.Note): its position, whether it changed the rendered markdown, the ask block
// ids of the state it left (nil where none is known: its state does not render, or the note
// panicked), its schema verdict, and the top-level blocks it touched. Nothing writes it once the
// note has returned it; asks is shared with the room and with the notes before and after it.
type commitNote struct {
	seq            uint64
	contentChanged bool
	asks           map[string]struct{}
	verdict        schemaVerdict
	touched        []touchedBlock
}

// touchedBlock is one top-level block a commit touched: its block id, as the rendering state
// recorded it ("" for none; a deleted block's as recorded before the commit, every other's as
// read after it), and how the commit touched it.
type touchedBlock struct {
	id   string
	kind blockTouch
}

// blockTouch is how a commit touched a top-level block. A block moved is one deleted and one
// inserted.
type blockTouch uint8

const (
	blockTouchChanged blockTouch = iota + 1
	blockTouchInserted
	blockTouchDeleted
)

// String is the word a commit note's JSON gives the touch.
func (k blockTouch) String() string {
	switch k {
	case blockTouchChanged:
		return "changed"
	case blockTouchInserted:
		return "inserted"
	case blockTouchDeleted:
		return "deleted"
	}
	return ""
}

// MarshalJSON writes the note as {"seq", "contentChanged", "asks", "verdict", "touched"}: asks
// sorted, touched sorted by kind and then id, and each an array even when empty.
func (n *commitNote) MarshalJSON() ([]byte, error) {
	type touchedJSON struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	asks := make([]string, 0, len(n.asks))
	for id := range n.asks {
		asks = append(asks, id)
	}
	slices.Sort(asks)
	touched := make([]touchedJSON, len(n.touched))
	for index, block := range n.touched {
		touched[index] = touchedJSON{ID: block.id, Kind: block.kind.String()}
	}
	slices.SortFunc(touched, func(a, b touchedJSON) int {
		if order := strings.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return json.Marshal(struct {
		Seq            uint64        `json:"seq"`
		ContentChanged bool          `json:"contentChanged"`
		Asks           []string      `json:"asks"`
		Verdict        string        `json:"verdict"`
		Touched        []touchedJSON `json:"touched"`
	}{n.seq, n.contentChanged, asks, n.verdict.String(), touched})
}

// roomBlock is one top-level child of the room's fragment as the rendering state records it: the
// child (an element, or a text, which no document inside the schema holds at its top level), its
// block id ("" for none), and what few blocks hold beside them (roomBlockRare), nil for a block
// holding none of it. A room keeps two lists of its blocks (roomRendering.blocks and its
// scratch's spare), so each word a roomBlock holds counts twice for each top-level block.
type roomBlock struct {
	node crdt.SharedType
	id   string
	rare *roomBlockRare
}

// roomBlockRare is what a block holds where it holds a credited block or one the transaction
// reader refuses: its non-empty credited block ids, each ask, decision and reading visited by
// pmdoc.WalkCreditedBlocks (askIDsOf), and the strict reader's refusal of it. A block that changes
// either takes a new one (setAsks, setRefusal) and none is modified, since a copy of the block in
// the room's other list can share it.
type roomBlockRare struct {
	asks               []string
	refusesTransaction *transactionReaderRefusal
}

func (b roomBlock) asks() []string {
	if b.rare == nil {
		return nil
	}
	return b.rare.asks
}

func (b roomBlock) refusesTransaction() *transactionReaderRefusal {
	if b.rare == nil {
		return nil
	}
	return b.rare.refusesTransaction
}

func (b *roomBlock) setAsks(asks []string) {
	b.rare = newRoomBlockRare(asks, b.refusesTransaction())
}

func (b *roomBlock) setRefusal(refusal *transactionReaderRefusal) {
	b.rare = newRoomBlockRare(b.asks(), refusal)
}

func newRoomBlockRare(asks []string, refusal *transactionReaderRefusal) *roomBlockRare {
	if len(asks) == 0 && refusal == nil {
		return nil
	}
	return &roomBlockRare{asks: asks, refusesTransaction: refusal}
}

// takenRendering is a write's fork read (forkReadMark) and the commit position of the last commit
// that took that write's rendering.
type takenRendering struct {
	mark forkReadMark
	seq  uint64
}

// noteScratch is what the note reuses from one commit to the next, under the document's write
// lock: the touched blocks, the old blocks' indices, the new blocks and the trees read of them by
// index, the runs a splice reads, and a spare list of blocks. Each is cleared when the note
// returns, so it holds no reference to a block between commits.
type noteScratch struct {
	changed     map[crdt.SharedType]struct{}
	tops        map[crdt.SharedType]topBlockResult
	path        []crdt.SharedType
	index       map[crdt.SharedType]int
	reread      []int
	droppedAsks bool
	nodes       []*pmdoc.Node
	runs        []pmdoc.BlockRun
	spare       []roomBlock
}

// clear drops every reference the scratch holds, keeping its storage unless tops grew past
// maxMemoizedTopTypes.
func (s *noteScratch) clear() {
	clear(s.changed)
	if len(s.tops) > maxMemoizedTopTypes {
		s.tops = nil
	} else {
		clear(s.tops)
	}
	clear(s.path)
	clear(s.index)
	clear(s.nodes)
	clear(s.spare)
	s.droppedAsks = false
	s.path, s.reread, s.nodes, s.runs, s.spare = s.path[:0], s.reread[:0], s.nodes[:0], s.runs[:0], s.spare[:0]
}

// commitHooks are the service's test hooks of the rooms' commit notes, deliveries and queued
// classes, and of the live writes that commit beside them. Each is nil outside tests; a test
// sets it before the room loads, and may clear it while rooms commit, so each is held
// atomically.
type commitHooks struct {
	// afterCommitNote runs inside the note, under the document's write lock, once the note is
	// complete, with the note's JSON. While it is set every note is also recorded for
	// CommitNotesForTest.
	afterCommitNote atomic.Pointer[func(room string, note []byte)]
	// afterClassDelivered runs under deliver for each entry a drain hands over, a replay too,
	// before the room's classifier queues it, with the room instance's cursor, the entry's
	// position (0 for a replay), the entry and its note (nil for a replay).
	afterClassDelivered atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote)]
	// afterClassQueued runs in queueUpdateClass, under the room state's lock, with the class it
	// queues.
	afterClassQueued atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool)]
	// afterForkPointPosition runs inside forkPoint's live-document read, after it has read the
	// commit position and before it copies the document.
	afterForkPointPosition atomic.Pointer[func(room string)]
	// beforeReadPointDrain runs in atPoint after its live-document read has returned and before
	// its drain under deliver.
	beforeReadPointDrain atomic.Pointer[func(room string)]
	// beforeResidentBuildPublish runs in residentRead on the build's leader after live.View has
	// returned (with the snapshot taken) and before it installs its entry.
	beforeResidentBuildPublish atomic.Pointer[func(room string)]
	// afterFirstSpeculation runs once a live write's first speculation has returned and let go
	// of ygo's write lock, before the write's next operation (speculateOperation,
	// SetAfterFirstSpeculationForTest).
	afterFirstSpeculation atomic.Pointer[func()]
	// beforeStoredTextCounts runs after allClassified and before the unstored counts.
	beforeStoredTextCounts atomic.Pointer[func(room string)]
}

// note is the room's commit note (crdt.WithCommitNote), which ygo runs under the document's write
// lock for each commit it notes, before it logs the commit and before any observer runs, with
// view, a read of the state the commit left. It moves the commit position and, where the commit
// changed anything under the fragment, the fragment generation of the resident read, clearing its
// entry, rendering and flight; classifies the commit (roomRendering) through view's reads
// alone; brings the rendering state to the state the commit left; offers the resident read this
// commit's rendering at the generation it moved to; and answers the commit's commitNote.
//
// A panic in it is its own to answer (ygo would raise it to the committing caller once the lock is
// released): the commit counts as a content change with no ask blocks known and an unknown
// verdict, and the room drops its rendering, so the commits after it render whole until one
// renders.
func (r *roomRendering) note(txn *crdt.Transaction, view *crdt.ApplyView) (value any) {
	r.seq++
	note := &commitNote{seq: r.seq}
	moved := false
	fragment := r.fragment
	defer func() {
		if recovered := recover(); recovered != nil {
			if !moved {
				r.moveGeneration()
			}
			r.rendering, r.asks = nil, nil
			r.verdict.Store(int32(verdictUnknown))
			r.blocks = appendChildBlocks(nil, view, fragment)
			r.forgetLiveWriteCommit()
			note.contentChanged, note.asks, note.verdict = true, nil, verdictUnknown
			logTo(r.logger).Error("dispatch: the room's commit note failed; the commit counts as a content change", "room", r.room, "panic", recovered)
		}
		r.scratch.clear()
		r.noted(note)
		value = note
	}()
	root := crdt.SharedType(fragment)
	if r.scratch.changed == nil {
		r.scratch.changed = make(map[crdt.SharedType]struct{})
	}
	changed := r.scratch.changed
	fragmentChanged, inFragment := false, false
	for _, kind := range view.ChangedTypes() {
		block, under := r.scratch.topLevelBlock(root, kind)
		switch {
		case !under:
		case block == nil:
			fragmentChanged, inFragment = true, true
		default:
			changed[block], inFragment = struct{}{}, true
		}
	}
	if inFragment {
		r.sizeHolds.noteCommit(view, fragment)
		r.moveGeneration()
	}
	moved = true

	before := r.rendering
	blocks, stale := r.touch(view, fragment, fragmentChanged, note)
	// A catch-up of another process's stored rows carries rows a cold write that forked the
	// store past this room already read (remoteUpdateOrigin, catchUpRoom), so a release for one
	// is counted under its own cause.
	_, caughtUp := txn.Origin.(*remoteUpdateOrigin)
	r.recordForLiveWrite(note, fragmentChanged, inFragment, caughtUp)
	published, taken := r.publishedOn(txn, view)
	switch {
	case stale:
	case taken:
		if r.rereadAsks(view, blocks) {
			r.paths.noteReused.Add(1)
			r.take(note, before, published.rendering)
			r.lastTaken = takenRendering{mark: published.mark, seq: note.seq}
			r.finish(blocks, fragmentChanged, inFragment)
			return note
		}
	case !inFragment && before != nil:
		r.paths.noteUntouched.Add(1)
		note.asks, note.verdict = r.asks, verdictInsideSchema
		return note
	case before != nil && len(note.touched) <= maxTouchedBlocks:
		if spliced := r.splice(view, blocks, before); spliced != nil && r.rereadAsks(view, blocks) {
			r.paths.noteIncremental.Add(1)
			r.take(note, before, spliced)
			r.finish(blocks, fragmentChanged, inFragment)
			return note
		}
	}
	if stale {
		blocks = r.childBlocks(view, fragment)
	}
	r.renderWhole(view, fragment, blocks, note, before)
	r.finish(blocks, fragmentChanged || stale, inFragment)
	return note
}

// moveGeneration moves the resident read's fragment generation and drops its entry, rendering and
// flight, which describe the generation before. The caller is the note, under the document's
// write lock.
func (r *roomRendering) moveGeneration() {
	cache := &r.resident
	cache.mu.Lock()
	cache.generation++
	cache.entry, cache.rendering, cache.flight = nil, nil, nil
	cache.mu.Unlock()
}

// liveWriteRegistration is what the rooms of a document have committed since an open live write's
// read point. The write makes it when it takes the
// document's writer slot and holds it until it ends (openLiveWrite), so the record outlives any
// one room instance; the room the write reads holds it from its read point (Service.warmPoint,
// Service.coldFork), a room that loads or replaces that instance while the write is open holds
// it from its load (keepRendering), and every commit the note makes while a room holds it adds
// to it, with no cap. A later operation of that write, which runs on the write's stored state
// or, for a cold write, on its private document rather than on the room, then knows which
// top-level blocks it may no longer touch (Service.refuseStoredStateConflict).
//
// Its mu guards every field, including reads by operations on a different document or by the
// log's drain. No caller holds it across a ygo call or a room-state lock.
type liveWriteRegistration struct {
	mu sync.Mutex
	// readPoint says a room instance registered the write at one of its read points
	// (registerLiveWrite), so what this record holds is every commit since that point. A write
	// whose read point stood behind no rendering state leaves it false, and nothing can say
	// what the room committed since.
	readPoint bool
	// from is the commit position of the write's latest read point, which the record counts the
	// room's commits from (registerLiveWrite).
	from uint64
	// commits counts the commits noted since.
	commits int
	// touched is every top-level block id those commits changed, inserted or deleted, by how the
	// last of them touched it. A block the registration holds is one no later operation of the
	// write may touch.
	touched map[string]blockTouch
	// caughtUp holds the ids of touched whose last touching commit was a catch-up of another
	// process's stored rows (remoteUpdateOrigin), and childrenCaughtUp says the same of the
	// last commit that changed the fragment's own children. The read point of a cold write that
	// forked the store past its room already holds what such a commit carries, so a release for
	// one is counted under releaseCountedCatchUp (Service.refuseStoredStateConflict).
	caughtUp         map[string]struct{}
	childrenCaughtUp bool
	// children says a commit changed the fragment's own children - a block inserted, deleted or
	// moved - so a later operation that changes them too is released.
	children bool
	// unknown marks a registration a failed note left incomplete, where nothing can say what the
	// commit touched: every later operation of the write is released.
	unknown bool
	// parked, changedFragment and marginOnly count commits by what each did: left work parked,
	// changed the fragment, or changed only the margin.
	//
	// Parking takes precedence: a commit can change the margin and park at once
	// (interleaved_peers_test.go), and what sends a later operation down the stored-state path
	// there is the parked work a prior's apply could drain, so such a commit is counted parked
	// and not by what else it changed. changedFragment counts any change under the document's
	// fragment, whether to its children or a block's text. children above distinguishes changes
	// to the fragment's children for the guard, not for the counters.
	parked, changedFragment, marginOnly int
	// unkinded are the commits the note recorded whose kind the drain has not told yet. The
	// note cannot tell a commit that parked: by the time it runs, its own transaction has
	// committed, and the reads that say what the document holds parked refuse a transaction
	// past its commit (crdt.Transaction.PendingDeleteRanges). The drain's logged entry carries
	// the parked bytes, so the kind is settled there (takeEntries, kindForLiveWrite), and a
	// commit no drain reached is counted by what its note saw (kindTheRest).
	unkinded []registeredCommit
}

// registerLiveWrite makes held the registration this room instance adds its commits to and
// starts it over at from, the commit position the write reads this instance at: the commits
// before a read point are in the state the write read, so they count for nothing. A
// registration already standing - an earlier instance's, or a write that did not end its own -
// is replaced: one document takes one live write at a time (roomState.liveWriter). The caller
// holds the document's read lock, which the commit note cannot run under.
func (r *roomRendering) registerLiveWrite(held *liveWriteRegistration, from uint64) {
	if r == nil || held == nil {
		return
	}
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	held.mu.Lock()
	defer held.mu.Unlock()
	held.readPoint, held.from = true, from
	held.commits, held.children, held.unknown, held.childrenCaughtUp = 0, false, false, false
	held.parked, held.changedFragment, held.marginOnly = 0, 0, 0
	held.unkinded = held.unkinded[:0]
	clear(held.touched)
	clear(held.caughtUp)
	r.writeRegistration = held
}

// holdLiveWrite makes held the registration this room instance adds its commits to, keeping
// what it holds: a room that loads while the write is open holds none of the write's own state,
// so its commits join whatever the instance before it recorded. It runs in the load, before the
// note is armed and before ygo hands the room to anyone (keepRendering).
func (r *roomRendering) holdLiveWrite(held *liveWriteRegistration) {
	if r == nil || held == nil {
		return
	}
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	r.writeRegistration = held
}

// endLiveWrite takes held off, which the write that owns it does when it ends however it ends:
// its commit, its discard and its release (finishLiveWrite). A registration another write holds
// stays.
func (r *roomRendering) endLiveWrite(held *liveWriteRegistration) {
	if r == nil || held == nil {
		return
	}
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	if r.writeRegistration == held {
		r.writeRegistration = nil
	}
}

// registeredCommit is one commit the note recorded on a write's registration whose kind the
// drain has not told yet: its position, and whether it changed anything under the fragment.
type registeredCommit struct {
	seq        uint64
	inFragment bool
}

// recordForLiveWrite adds one commit to the registration standing, if any: the top-level blocks
// it touched, whether it changed the fragment's own children, whether a catch-up of another
// process's stored rows carried it (caughtUp), and the commit itself, whose kind the drain
// settles (kindForLiveWrite).
func (r *roomRendering) recordForLiveWrite(note *commitNote, fragmentChanged, inFragment, caughtUp bool) {
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	held := r.writeRegistration
	if held == nil {
		return
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	held.commits++
	for _, block := range note.touched {
		if block.id == "" {
			continue
		}
		held.touched[block.id] = block.kind
		if !caughtUp {
			delete(held.caughtUp, block.id)
			continue
		}
		if held.caughtUp == nil {
			held.caughtUp = map[string]struct{}{}
		}
		held.caughtUp[block.id] = struct{}{}
	}
	if fragmentChanged {
		held.children, held.childrenCaughtUp = true, caughtUp
	}
	held.unkinded = append(held.unkinded, registeredCommit{seq: note.seq, inFragment: inFragment})
}

// kindForLiveWrite counts the commit at seq on the registration standing, if any, by its kind:
// parked where the drain's entry carries parked bytes, otherwise by what its note saw.
// It is called once per drained entry and does nothing where no write is registered.
func (r *roomRendering) kindForLiveWrite(seq uint64, parked bool) {
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	held := r.writeRegistration
	if held == nil || seq == 0 {
		return
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	for index, commit := range held.unkinded {
		if commit.seq != seq {
			continue
		}
		held.unkinded = append(held.unkinded[:index], held.unkinded[index+1:]...)
		held.count(commit.inFragment, parked)
		return
	}
}

// liveWriteCommitCounts is one locked read of the registration's commit kinds.
type liveWriteCommitCounts struct {
	readPoint, unknown                bool
	commits, parked, fragment, margin int
}

// kindTheRest counts commits the drain has not reached and returns an owned snapshot.
func (held *liveWriteRegistration) kindTheRest() liveWriteCommitCounts {
	held.mu.Lock()
	defer held.mu.Unlock()
	for _, commit := range held.unkinded {
		held.count(commit.inFragment, false)
	}
	held.unkinded = held.unkinded[:0]
	return liveWriteCommitCounts{
		readPoint: held.readPoint, unknown: held.unknown, commits: held.commits,
		parked: held.parked, fragment: held.changedFragment, margin: held.marginOnly,
	}
}

// count counts one commit under the one kind it belongs to. Parking takes precedence: a commit
// can change the margin and park at once (interleaved_peers_test.go), and what sends a later
// operation down the stored-state path there is the parked work a prior's apply could drain, so
// such a commit is counted parked and not by what else it changed.
// The caller holds held.mu.
func (held *liveWriteRegistration) count(inFragment, parked bool) {
	switch {
	case parked:
		held.parked++
	case inFragment:
		held.changedFragment++
	default:
		held.marginOnly++
	}
}

// forgetLiveWriteCommit marks the registration standing, if any, as one no commit can be read
// from: the note failed, so nothing says what that commit touched (note's recovery).
func (r *roomRendering) forgetLiveWriteCommit() {
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	if held := r.writeRegistration; held != nil {
		held.mu.Lock()
		held.commits++
		held.unknown = true
		held.mu.Unlock()
	}
}

// touch records on note the top-level blocks the commit touched - each block a changed type lies
// in, and, where the fragment itself changed, every child inserted and every one deleted, found by
// comparing each of the fragment's children (crdt.YXmlFragment.EachChild), elements and texts
// alike, with blocks - with no cap, and answers the blocks the commit left: blocks itself, written
// in place, for a commit that did not change the fragment, and otherwise a new list in the
// scratch's spare. Each changed and inserted block's id is read again, and its index listed in the
// scratch's reread for its ask ids (rereadAsks); the runs a splice reads (pmdoc.BlockRun) are left
// in the scratch. stale says blocks did not hold what the fragment held before the commit - a
// changed block that is not among them, or a child the walk cannot name - which only a whole
// render, rebuilding them, answers.
func (r *roomRendering) touch(view *crdt.ApplyView, fragment *crdt.YXmlFragment, fragmentChanged bool, note *commitNote) (blocks []roomBlock, stale bool) {
	scratch := &r.scratch
	changed := scratch.changed
	old := r.blocks
	if !fragmentChanged {
		if len(changed) == 0 {
			return old, false
		}
		hits := 0
		for index := range old {
			edit := pmdoc.BlockKept
			if _, hit := changed[old[index].node]; hit {
				hits++
				edit = pmdoc.BlockChanged
				old[index].id = blockIDOf(view, old[index].node)
				old[index].setRefusal(transactionRefused(old[index].node))
				note.touched = append(note.touched, touchedBlock{id: old[index].id, kind: blockTouchChanged})
				scratch.reread = append(scratch.reread, index)
			}
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, edit, 1)
			if hits == len(changed) {
				if rest := len(old) - index - 1; rest > 0 {
					scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockKept, rest)
				}
				break
			}
		}
		return old, hits != len(changed)
	}
	if scratch.index == nil {
		scratch.index = make(map[crdt.SharedType]int, len(old))
	}
	for index, block := range old {
		scratch.index[block.node] = index
	}
	next := scratch.spare[:0]
	taken := 0
	deleteThrough := func(end int) {
		for ; taken < end; taken++ {
			note.touched = append(note.touched, touchedBlock{id: old[taken].id, kind: blockTouchDeleted})
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockDeleted, 1)
			if len(old[taken].asks()) > 0 {
				// Its ask ids leave the room's set, which is made again (rereadAsks).
				scratch.droppedAsks = true
			}
		}
	}
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, named := child.(crdt.SharedType)
		if !named {
			stale = true
			return false
		}
		at, kept := scratch.index[node]
		if kept && at >= taken {
			deleteThrough(at)
			taken = at + 1
			block := old[at]
			edit := pmdoc.BlockKept
			if _, hit := changed[node]; hit {
				edit = pmdoc.BlockChanged
				block.id = blockIDOf(view, node)
				block.setRefusal(transactionRefused(node))
				note.touched = append(note.touched, touchedBlock{id: block.id, kind: blockTouchChanged})
				scratch.reread = append(scratch.reread, len(next))
			}
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, edit, 1)
			next = append(next, block)
			return true
		}
		block := roomBlock{node: node, id: blockIDOf(view, node), rare: newRoomBlockRare(nil, transactionRefused(node))}
		note.touched = append(note.touched, touchedBlock{id: block.id, kind: blockTouchInserted})
		scratch.reread = append(scratch.reread, len(next))
		scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockInserted, 1)
		next = append(next, block)
		return true
	})
	deleteThrough(len(old))
	scratch.spare = next
	return next, stale
}

// appendChildBlocks appends fragment's top-level children as roomBlocks, with their block ids read
// through view and no ask ids, to dst.
func appendChildBlocks(dst []roomBlock, view *crdt.ApplyView, fragment *crdt.YXmlFragment) []roomBlock {
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, _ := child.(crdt.SharedType)
		block := roomBlock{node: node, id: blockIDOf(view, node), rare: newRoomBlockRare(nil, transactionRefused(node))}
		dst = append(dst, block)
		return true
	})
	return dst
}

// transactionReaderRefusal retains the strict reader's error beside a block's
// flag. Ordinary blocks retain neither a record nor an error.
type transactionReaderRefusal struct {
	err error
}

// transactionRefused flags a top-level block while its content is already being
// read or classified at load or commit, retaining the exact strict-reader error.
func transactionRefused(node any) *transactionReaderRefusal {
	element, ok := node.(*crdt.YXmlElement)
	if !ok || !pmdoc.TransactionReaderRefuses(element) {
		return nil
	}
	return &transactionReaderRefusal{err: pmdoc.TransactionReaderError(element)}
}

// childBlocks is the fragment's children as blocks, with their ids and no ask ids, in the
// scratch's spare: what a whole render after a commit that left blocks stale starts from.
func (r *roomRendering) childBlocks(view *crdt.ApplyView, fragment *crdt.YXmlFragment) []roomBlock {
	r.scratch.spare = appendChildBlocks(r.scratch.spare[:0], view, fragment)
	return r.scratch.spare
}

// blockIDOf is node's block id, read through view: its pmdoc.BlockIDAttr attribute, "" for a block
// carrying none and for a child that is not an element.
func blockIDOf(view *crdt.ApplyView, node crdt.SharedType) string {
	element, ok := node.(*crdt.YXmlElement)
	if !ok {
		return ""
	}
	value, _ := view.XMLAttribute(element, pmdoc.BlockIDAttr)
	id, _ := value.(string)
	return id
}

// readBlock is the tree of blocks[index], read through view (pmdoc.ReadBlockForRenderingInView)
// once for the commit and kept in the scratch by index, so a splice and the ask ids read it once.
// A child that is not an element has no tree.
func (r *roomRendering) readBlock(view *crdt.ApplyView, blocks []roomBlock, index int) (*pmdoc.Node, error) {
	nodes := &r.scratch.nodes
	if len(*nodes) != len(blocks) {
		*nodes = slices.Grow((*nodes)[:0], len(blocks))[:len(blocks)]
	}
	if tree := (*nodes)[index]; tree != nil {
		return tree, nil
	}
	element, ok := blocks[index].node.(*crdt.YXmlElement)
	if !ok {
		return nil, pmdoc.ErrSchema
	}
	tree, err := pmdoc.ReadBlockForRenderingInView(view, element)
	if err != nil {
		return nil, err
	}
	(*nodes)[index] = tree
	return tree, nil
}

// askIDsOf is the non-empty credited block ids tree holds, nil for none.
func askIDsOf(tree *pmdoc.Node) []string {
	var ids []string
	pmdoc.WalkCreditedBlocks(tree, func(id string) {
		if id != "" {
			ids = append(ids, id)
		}
	})
	return ids
}

// askUnion is the union of blocks' ask block ids.
func askUnion(blocks []roomBlock) map[string]struct{} {
	union := make(map[string]struct{})
	for _, block := range blocks {
		for _, id := range block.asks() {
			union[id] = struct{}{}
		}
	}
	return union
}

// rereadAsks reads again, through view, the ask ids of each changed and inserted block the commit
// left (touch's reread) - whatever the markdown did, since an id can change while the markdown
// does not (the renderer writes U+0000 in a block id as U+FFFD) - and makes the room's set: its
// own, shared, where no block the commit changed, inserted or deleted held an ask block before it
// or holds one after, and otherwise the union of every block's. A room holding no rendering knows
// no block's ask ids (asks is nil), so every block's are read. It reports false where a block does
// not read, which only a whole render answers.
func (r *roomRendering) rereadAsks(view *crdt.ApplyView, blocks []roomBlock) bool {
	again := r.scratch.droppedAsks
	reread := func(index int) bool {
		tree, err := r.readBlock(view, blocks, index)
		if err != nil {
			return false
		}
		asks := askIDsOf(tree)
		if len(asks) > 0 || len(blocks[index].asks()) > 0 {
			again = true
		}
		blocks[index].setAsks(asks)
		return true
	}
	if r.asks == nil {
		again = true
		for index := range blocks {
			if !reread(index) {
				return false
			}
		}
	} else {
		for _, index := range r.scratch.reread {
			if !reread(index) {
				return false
			}
		}
	}
	if !again {
		return true
	}
	r.asks = askUnion(blocks)
	return true
}

// takenPublish is the rendering a published live write's commit takes in place of one of its own
// (publishedOn), with the write's fork read.
type takenPublish struct {
	rendering *layoutRendering
	mark      forkReadMark
}

// publishedOn answers the rendering the commit takes from the live write that published it, and
// whether it takes one. It takes the write's operation's rendering (liveWriteOrigin.rendering,
// which applyLive made of the fork the operation left) only when all of these hold, each read under
// the write lock and in this order, so the last runs only for a publish that met the others:
//
//   - the commit's origin is the write's *liveWriteOrigin, and the rendering holds markdown, layout
//     and block offsets;
//   - the write's fork was read warm, at position p of this room instance, where the room held no
//     pending delete range (forkReadMark);
//   - every commit of this room instance since p is an earlier publish of the same write that took
//     its rendering here: for the write's first publish the position before this commit is p, and
//     for a later one the last commit that took a rendering (lastTaken) is that write's, at the
//     position before this commit;
//   - the state vector the commit left (crdt.ApplyView.StateVector) is the fork's after the
//     operation (publishedRendering.forkVector).
//
// The room's state is then the fork's. The fork is a copy of the room at p with its pending queue
// (crdt.Doc.Clone). A state vector counts only integrated structs, a struct a drain integrates
// moves its client's clock, and the fork's own transactions never retry its pending queue, which
// only a remote apply retries: so equal vectors say the publish integrated the operation's structs
// and released no parked struct, whichever client a parked struct waits on. A parked delete range
// applies when a struct of its client integrates and moves no clock, which no vector shows, hence
// the condition on delete ranges at p. An update made on the room's own state parks nothing, and
// by induction each later publish of the write lands on the state the fork held before that
// operation. Any other commit since p - a format cleanup after a publish, a browser's keystroke -
// breaks the chain, and the commit is classified from the state it left. The rendering leaves the
// origin either way, so nothing of it outlives this note.
func (r *roomRendering) publishedOn(txn *crdt.Transaction, view *crdt.ApplyView) (takenPublish, bool) {
	published, _ := txn.Origin.(*liveWriteOrigin)
	if published == nil {
		return takenPublish{}, false
	}
	rendering := published.rendering
	published.rendering = publishedRendering{}
	rendered, mark := rendering.rendered, rendering.forkReadMark
	if rendered == nil || rendered.layout == nil || rendered.offsets == nil {
		return takenPublish{}, false
	}
	if mark.cursor == nil || mark.cursor != r.cursor || !mark.noPendingDeletes {
		return takenPublish{}, false
	}
	before := r.seq - 1
	if before != mark.seq && r.lastTaken != (takenRendering{mark: mark, seq: before}) {
		return takenPublish{}, false
	}
	if !maps.Equal(view.StateVector(), rendering.forkVector) {
		return takenPublish{}, false
	}
	return takenPublish{rendering: rendered, mark: mark}, true
}

// take makes rendering, a rendering inside the schema of the state the commit left, the room's, and
// records on note whether the markdown changed and the room's ask set. A rendering whose markdown
// equals the one before keeps that string, so the room holds one.
func (r *roomRendering) take(note *commitNote, before, rendering *layoutRendering) {
	if before != nil && before != rendering && before.markdown == rendering.markdown {
		kept := *rendering
		kept.markdown = before.markdown
		rendering = &kept
	}
	note.contentChanged = before == nil || before.markdown != rendering.markdown
	note.asks, note.verdict = r.asks, verdictInsideSchema
	r.rendering = rendering
	r.verdict.Store(int32(verdictInsideSchema))
}

// splice is the room's rendering after the commit, spliced from before (pmdoc.Layout.Splice) with
// the runs touch left, each block Splice reads read through view, or nil where a child is not an
// element or a guard of Splice declines.
func (r *roomRendering) splice(view *crdt.ApplyView, blocks []roomBlock, before *layoutRendering) *layoutRendering {
	for _, block := range blocks {
		if _, element := block.node.(*crdt.YXmlElement); !element {
			return nil
		}
	}
	read := func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= len(blocks) {
			return nil, pmdoc.ErrSchema
		}
		return r.readBlock(view, blocks, index)
	}
	markdown, offsets, layout, ok := before.layout.Splice(before.markdown, before.offsets, r.scratch.runs, read)
	if !ok {
		return nil
	}
	spliced := layoutRenderingWith(markdown, offsets, layout)
	if !layout.HoldsDocumentTotals() {
		// The splice of a rendering whose load could take no totals holds none either, for the
		// same cause.
		spliced.totalsCause = before.totalsCause
	}
	return spliced
}

// renderWhole renders the room whole through view (pmdoc.ReadInView), counted as every whole
// render of a document is (renderPathCounts, countDocumentRender), and records the class on note:
// a rendering that changed the markdown or not, with the ask ids of its tree, from which every
// block's are made again; or, for a state that does not render, a content change with no ask
// blocks known and the verdict its error gives (verdictOf), which drops the room's rendering, so
// the commits after it render whole until one renders.
func (r *roomRendering) renderWhole(view *crdt.ApplyView, fragment *crdt.YXmlFragment, blocks []roomBlock, note *commitNote, before *layoutRendering) {
	r.paths.noteRendered.Add(1)
	tree, err := pmdoc.ReadInView(view, fragment)
	var rendering *layoutRendering
	if err != nil {
		err = documentSchemaError(err)
	} else {
		rendering, err = layoutRenderingOf(tree)
	}
	if err != nil {
		switch {
		case errors.Is(err, ErrDocOutsideSchema):
			logTo(r.logger).Warn("dispatch: updated document outside Proof schema", "room", r.room, "error", LoggedError(err))
		case errors.Is(err, ErrDocNewerContent):
			logTo(r.logger).Warn("dispatch: updated document holds an element this build cannot read", "room", r.room, "error", LoggedError(err))
		default:
			logTo(r.logger).Error("dispatch: read updated document", "room", r.room, "error", LoggedError(err))
		}
		verdict := verdictOf(err)
		r.rendering, r.asks = nil, nil
		r.verdict.Store(int32(verdict))
		note.contentChanged, note.asks, note.verdict = true, nil, verdict
		return
	}
	r.asks = asksOfTree(view, blocks, tree)
	r.take(note, before, rendering)
}

// asksOfTree makes every block's ask ids again from tree, the whole tree the commit left, and
// answers their union: block by block where tree holds one top-level node for each of the
// fragment's children, each an element, and otherwise by reading each block through view.
func asksOfTree(view *crdt.ApplyView, blocks []roomBlock, tree *pmdoc.Node) map[string]struct{} {
	byChild := tree != nil && len(tree.Children) == len(blocks)
	for _, block := range blocks {
		if _, element := block.node.(*crdt.YXmlElement); !element {
			byChild = false
			break
		}
	}
	for index := range blocks {
		var asks []string
		if byChild {
			asks = askIDsOf(tree.Children[index])
		} else if element, ok := blocks[index].node.(*crdt.YXmlElement); ok {
			if block, err := pmdoc.ReadBlockForRenderingInView(view, element); err == nil {
				asks = askIDsOf(block)
			}
		}
		blocks[index].setAsks(asks)
	}
	return askUnion(blocks)
}

// finish brings the rendering state to the commit: the blocks it left, which replace the room's
// list where the commit made a new one (replaced), the old list going to the scratch for the next
// such commit; and, for a commit that changed anything under the fragment, the resident read's
// rendering at the generation the commit moved to, where the room holds one (a rendering always
// holds block offsets), so a resident read inside a View renders nothing for this version and
// shares its markdown.
func (r *roomRendering) finish(blocks []roomBlock, replaced, inFragment bool) {
	if replaced {
		old := r.blocks
		r.blocks = blocks
		clear(old)
		r.scratch.spare = old[:0]
	}
	if !inFragment || r.rendering == nil {
		return
	}
	r.rendering = renderingWithReaderFlags(r.rendering, blocks)
	r.resident.mu.Lock()
	r.resident.rendering = r.rendering
	r.resident.mu.Unlock()
}

// renderingWithReaderFlags attaches the blocks' transaction-reader refusal flags and errors to the layout.
// A nil rendering or one without a layout is returned unchanged.
// Unchanged refusal records also preserve the original rendering.
// Otherwise it shallow-copies the rendering and replaces its layout without mutating the shared rendering.
func renderingWithReaderFlags(rendering *layoutRendering, blocks []roomBlock) *layoutRendering {
	if rendering == nil || rendering.layout == nil {
		return rendering
	}
	var refused []int
	var failures []error
	for index, block := range blocks {
		if refusal := block.refusesTransaction(); refusal != nil {
			refused = append(refused, index)
			failures = append(failures, refusal.err)
		}
	}
	layout := rendering.layout.WithTransactionReaderRefusals(refused, failures)
	if layout == rendering.layout {
		return rendering
	}
	next := *rendering
	next.layout = layout
	return &next
}

// noted runs the test's commit note hook, still under the write lock, and records the note's JSON
// for CommitNotesForTest while a hook is set.
func (r *roomRendering) noted(note *commitNote) {
	if r.hooks == nil {
		return
	}
	hook := r.hooks.afterCommitNote.Load()
	if hook == nil {
		return
	}
	raw, err := json.Marshal(note)
	if err != nil {
		logTo(r.logger).Error("dispatch: encode a commit note for a test", "room", r.room, "error", err)
		return
	}
	r.notes = append(r.notes, raw)
	(*hook)(r.room, raw)
}

// drainedOutcome is what one slice of delivered log entries asks of the room's settlement: whether
// any entry is one a settlement follows, whether any changed the content, and whether any was made
// on this process.
type drainedOutcome struct {
	settles bool
	changed bool
	local   bool
}

// drain waits for deliver, drains the room's update log and delivers every entry it holds
// (takeEntries). It reports whether the drain handed over a log base and splits the settlement
// outcomes between entries at or before through and entries past it: through == math.MaxUint64
// sends every entry to before.
func (r *roomRendering) drain(through uint64) (hasBase bool, before, after drainedOutcome) {
	r.deliver.Lock()
	defer r.deliver.Unlock()
	base, entries := r.log.Drain()
	before, after = r.takeEntries(entries, through)
	return base != nil, before, after
}

// observe is a drainer's turn with the room's log: it delivers every entry the log holds and
// answers their settlement outcome.
func (r *roomRendering) observe() drainedOutcome {
	_, got, _ := r.drain(math.MaxUint64)
	return got
}

// allClassified reports whether every logged commit has reached the classifier.
// The document's write lock orders logging before readers can observe a commit.
// A drainer holds deliver while entries removed from the log still await classification.
// Thus log.Pending is sufficient only while deliver is held.
// If deliver is busy, this returns false without waiting for the drainer.
func (r *roomRendering) allClassified() bool {
	if !r.deliver.TryLock() {
		return false
	}
	unclassified := r.log.Pending()
	r.deliver.Unlock()
	return unclassified == 0
}

// position is the room's commit position (seq), read inside one read of live.
func (r *roomRendering) position(live *crdt.Doc) uint64 {
	var seq uint64
	live.View(func(*crdt.ApplyView) {
		seq = r.seq
	})
	return seq
}

// dropLogBase records the update log's initial base with one empty transaction on live and drains
// the log under deliver to drop it before the load arms the commit note: ygo's OpenUpdateLog
// records a whole-state base on the first transaction after it opens and keeps it until Drain.
func (r *roomRendering) dropLogBase(live *crdt.Doc) {
	live.Transact(func(*crdt.Transaction) {})
	r.deliver.Lock()
	_, _ = r.log.Drain()
	r.deliver.Unlock()
}

// takeEntries delivers what one drain of the room's log handed over, in commit order: each entry
// to the room's classifier (classify) with its note's facts - its position, whether it changed
// the markdown and, where it did, a copy of its ask set, which the classifier may keep - having
// first handed it to the test's delivery hook (commitHooks.afterClassDelivered). An entry with no
// note whose update is the empty update is a replay (ygo logs one for a commit that changed
// nothing and parked only delete ranges the room held parked already): it commits nothing of the
// room's state, so it takes no position and no class, and only its parked bytes are queued for
// the store (classifyDrained). An entry with no note and an update is no commit ygo leaves
// unnoted: it is delivered as a content change with no ask blocks known, at the next position,
// and logged. Outcomes of entries with seq > split accumulate into after rather than through;
// split == math.MaxUint64 sends every entry to through. The caller holds deliver.
func (r *roomRendering) takeEntries(entries []crdt.LoggedUpdate, split uint64) (through, after drainedOutcome) {
	for _, entry := range entries {
		note, _ := entry.Note.(*commitNote)
		var seq uint64
		var contentChanged bool
		var asks map[string]struct{}
		switch {
		case note != nil:
			seq, contentChanged = note.seq, note.contentChanged
			if contentChanged {
				asks = maps.Clone(note.asks)
			}
		case bytes.Equal(entry.Update, emptyUpdateV1):
		default:
			seq, contentChanged = r.delivered+1, true
			logTo(r.logger).Error("dispatch: the room logged a commit its note did not note; it counts as a content change", "room", r.room, "position", seq)
		}
		if seq != 0 {
			r.delivered = seq
		}
		if r.hooks != nil {
			if hook := r.hooks.afterClassDelivered.Load(); hook != nil {
				(*hook)(r.room, r.cursor, seq, entry, note)
			}
		}
		// The kind of the commit at seq, which the note could not tell: its own transaction
		// had committed by then, and only the logged entry says what the commit parked.
		r.kindForLiveWrite(seq, len(entry.Parked) > 0)
		if r.classify == nil || (seq == 0 && len(entry.Parked) == 0) {
			continue
		}
		settled, credited, made := r.classify(entry, seq, contentChanged, asks)
		target := &through
		if seq > split {
			target = &after
		}
		target.settles = target.settles || settled
		target.changed = target.changed || credited
		target.local = target.local || made
	}
	return through, after
}

// pointRead records a room read at an exact commit position (atPoint): the instance and position
// in mark, and that state's rendering in markdown, nil when none is vouched for.
// warmPoint retains both without copying the document.
type pointRead struct {
	mark     forkReadMark
	markdown *string
}

// keepRendering makes room's rendering state over live, whose commits log on log, before anyone can
// use live, and lists it under live (renderingOf). loaded is the load's rendering of live, nil where
// the load made none, renderErr why, and tree the tree it read, nil where it read none: the load's
// own render, or the rendering and tree a cold socket's admission made of the state that load took
// in place of reading the room itself, which is of that same state because the load takes it only
// while the durable head still stands at the version the admission read (takePreload). The room
// holds loaded as its rendering, at generation 0 of its resident read too, and reads its blocks,
// with the ask ids each holds, from live's fragment and tree. A live write open on the document
// registers here, at this room's load, so every commit of a room that loads or replaces an
// instance under an open write counts against that write's later operations
// (liveWriteRegistration); the state is read under its own lock, which this holds none of. The
// caller arms the note last (arm). The weak listing lets reads reach only the rendering state of
// the document they hold, and live holds the note and the observers, so the state is collected
// with the room.
func (s *Service) keepRendering(room string, live *crdt.Doc, log *crdt.UpdateLog, loaded *layoutRendering, tree *pmdoc.Node, renderErr error) *roomRendering {
	fragment := live.GetXmlFragment(fragmentName)
	rendering := &roomRendering{room: room, log: log, fragment: fragment, paths: &s.renderPaths, hooks: &s.commitHooks, logger: s.logger}
	rendering.rendering, rendering.resident.rendering = loaded, loaded
	verdict := verdictUnknown
	switch {
	case loaded != nil:
		verdict = verdictInsideSchema
	case renderErr != nil:
		verdict = verdictOf(renderErr)
	}
	rendering.verdict.Store(int32(verdict))
	live.View(func(view *crdt.ApplyView) {
		blocks := appendChildBlocks(nil, view, fragment)
		rendering.blocks = blocks
		if loaded != nil {
			rendering.asks = asksOfTree(view, blocks, tree)
		}
		rendering.rendering = renderingWithReaderFlags(loaded, blocks)
		rendering.resident.rendering = rendering.rendering
	})
	// The room has loaded nothing of the write open in this process's writer slot: its updates
	// reach the room at its publish (publishLiveWrite). So every commit this instance makes is
	// one that write's later operations may no longer touch, and they join the record the write
	// holds, which this load reads off the slot under the record's own lock.
	if state := s.lockExistingState(room); state != nil {
		var held *liveWriteRegistration
		if write := state.liveWriter; write != nil {
			held = write.registration
		}
		s.unlockState(room, state)
		rendering.holdLiveWrite(held)
	}
	listResident(&s.renderings, live, weak.Make(rendering))
	return rendering
}

// arm installs the room's commit note on live (crdt.Doc.SetCommitNote, outside any transaction),
// the load's last step before ygo hands the room to anyone: from here on every commit is noted.
func (r *roomRendering) arm(live *crdt.Doc) {
	live.SetCommitNote(r.note)
}

// fragmentOf returns live's document fragment: the cached one kept by its rendering state (taking
// no document lock), or live.GetXmlFragment for a document with no rendering state. The caller
// must not hold live's document lock.
func (s *Service) fragmentOf(live *crdt.Doc) *crdt.YXmlFragment {
	if rendering := s.renderingOf(live); rendering != nil {
		return rendering.fragment
	}
	return live.GetXmlFragment(fragmentName)
}

// readLive runs read against live, a room's resident document, inside one read of live
// (crdt.Doc.View), passing the view and live's fragment (cached on the room's rendering state).
// read must call nothing that takes live's lock and must not keep view past its return.
func (s *Service) readLive(live *crdt.Doc, read func(view *crdt.ApplyView, fragment *crdt.YXmlFragment)) error {
	if live == nil {
		return errDocUnloaded
	}
	fragment := s.fragmentOf(live)
	live.View(func(view *crdt.ApplyView) {
		read(view, fragment)
	})
	return nil
}

// renderingOf is the rendering state live's room keeps (keepRendering, from the room's load), or nil
// for a document no room loaded or whose state has been collected. live is a room's resident
// document, the key the state is listed under.
func (s *Service) renderingOf(live *crdt.Doc) *roomRendering {
	if listed, ok := s.renderings.Load(weak.Make(live)); ok {
		return listed.(weak.Pointer[roomRendering]).Value()
	}
	return nil
}

// validOwnedTree validates snapshot, an owned tree read from a live document (pmdoc.ReadOwnedInView),
// or wraps readErr with documentSchemaError when the read failed.
func validOwnedTree(snapshot *pmdoc.Node, readErr error) (pmdoc.ValidDocument, error) {
	if readErr != nil {
		return pmdoc.ValidDocument{}, documentSchemaError(readErr)
	}
	valid, err := pmdoc.ValidateReadDocument(snapshot)
	if err != nil {
		return pmdoc.ValidDocument{}, documentSchemaError(err)
	}
	return valid, nil
}

// liveTree is the tree-only read of a resident document: it reads an owned tree inside one
// live-document read (readLive, pmdoc.ReadOwnedInView) and validates it once the read returns
// (validOwnedTree), so a room outside the schema answers OutsideSchemaError and one holding an
// element this build cannot read answers ErrDocNewerContent.
func (s *Service) liveTree(live *crdt.Doc) (*pmdoc.Node, error) {
	var snapshot *pmdoc.Node
	var readErr error
	if err := s.readLive(live, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		snapshot, readErr = pmdoc.ReadOwnedInView(view, fragment)
	}); err != nil {
		return nil, err
	}
	valid, err := validOwnedTree(snapshot, readErr)
	if err != nil {
		return nil, err
	}
	return valid.Node(), nil
}
