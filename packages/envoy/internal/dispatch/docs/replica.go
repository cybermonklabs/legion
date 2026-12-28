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

type roomRendering struct {
	room      string
	deliver   sync.Mutex
	log       *crdt.UpdateLog
	delivered uint64
	classify  drainClassifier
	cursor    *roomCursor
	instance  *roomInstance
	sizeHolds *heldSizes

	rendering *layoutRendering
	fragment  *crdt.YXmlFragment
	blocks    []roomBlock
	asks      map[string]struct{}
	seq       uint64
	lastTaken takenRendering
	// Release registrationMu and the registration's mu before calling ygo or taking a room state's mu.
	registrationMu    sync.Mutex
	writeRegistration *liveWriteRegistration
	scratch           noteScratch
	notes             [][]byte
	resident          residentRendering
	reread            rereadCache
	verdict           atomic.Pointer[measuredVerdict]

	paths  *renderPathCounts
	hooks  *commitHooks
	logger *slog.Logger
	work   func() *blockWorkRecorder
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

func (v schemaVerdict) String() string {
	switch v {
	case verdictInsideSchema:
		return "inside"
	case verdictOutsideSchema:
		return "outside"
	}
	return "unknown"
}

type measuredVerdict struct {
	verdict schemaVerdict
	schema  pmdoc.SchemaContext
}

func (r *roomRendering) measureVerdict(verdict schemaVerdict, schema pmdoc.SchemaContext) {
	if held := r.verdict.Load(); held != nil && held.verdict == verdict && held.schema.EqualEffective(schema) {
		return
	}
	r.verdict.Store(&measuredVerdict{verdict: verdict, schema: schema})
}

func (s *Service) residentRendering(ctx context.Context, room string) (*crdt.Doc, *roomRendering, error) {
	live, err := s.residentRoom(ctx, room)
	if err != nil || live == nil {
		return nil, nil, err
	}
	return live, s.renderingOf(live), nil
}

func (s *Service) residentVerdict(ctx context.Context, room string, schema pmdoc.SchemaContext) (verdict schemaVerdict, installed bool, err error) {
	_, rendering, err := s.residentRendering(ctx, room)
	if err != nil || rendering == nil {
		return verdictUnknown, false, err
	}
	held := rendering.verdict.Load()
	switch {
	case held == nil:
		return verdictUnknown, false, nil
	case !held.schema.EqualEffective(schema):
		return verdictUnknown, held.verdict != verdictUnknown, nil
	}
	return held.verdict, false, nil
}

type layoutRendering struct {
	markdown string
	layout   *pmdoc.Layout
	schema   pmdoc.SchemaContext
	offsets  []pmdoc.BlockOffset
	// totalsCause and indexHeld say why the load that made this rendering, or the rendering a
	// room's splice made it from, holds no totals of its blocks where a version's state could have
	// given them (totalsAheadOf, Service.roomTotalsOf): indexHeld that a version of this build
	// indexed the document with totals the load could not carry, so the agent edit that measures
	// every block of it owes no block index (measureOwedIndexTotals), and totalsCause the label that
	// measure is counted with. A rendering holding neither owes its block index.
	totalsCause string
	indexHeld   bool
}

func layoutRenderingWith(schema pmdoc.SchemaContext, markdown string, offsets []pmdoc.BlockOffset, layout *pmdoc.Layout) *layoutRendering {
	if offsets == nil {
		offsets = []pmdoc.BlockOffset{}
	}
	return &layoutRendering{markdown: markdown, offsets: offsets, layout: layout, schema: schema}
}

func (r *layoutRendering) madeUnder(schema pmdoc.SchemaContext) bool {
	return r != nil && r.schema.EqualEffective(schema)
}

type renderPathCounts struct {
	noteReused         atomic.Uint64
	noteRendered       atomic.Uint64
	noteIncremental    atomic.Uint64
	noteUntouched      atomic.Uint64
	beforeFromRoom     atomic.Uint64
	beforeFromWrite    atomic.Uint64
	beforeRendered     atomic.Uint64
	residentReadBuilds atomic.Uint64
	residentReadJoins  atomic.Uint64
	blockPathWalks     atomic.Uint64
}

const maxTouchedBlocks = 64

const maxMemoizedTopTypes = 256

type topBlockResult struct {
	block crdt.SharedType
	under bool
}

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

type drainClassifier func(update crdt.LoggedUpdate, seq uint64, changed bool, asks map[string]struct{}) (settles, contentChanged, local bool)

type commitNote struct {
	seq            uint64
	contentChanged bool
	asks           map[string]struct{}
	verdict        schemaVerdict
	touched        []touchedBlock
}

type touchedBlock struct {
	id     string
	was    string
	kind   blockTouch
	item   crdt.ID
	placed bool
	at     int
}

func touchedOf(block roomBlock, kind blockTouch, at int) touchedBlock {
	item, placed := block.item()
	return touchedBlock{id: block.id, kind: kind, item: item, placed: placed, at: at}
}

func changedTouchOf(block roomBlock, was string, at int) touchedBlock {
	touched := touchedOf(block, blockTouchChanged, at)
	if was != block.id {
		touched.was = was
	}
	return touched
}

type blockTouch uint8

const (
	blockTouchChanged blockTouch = iota + 1
	blockTouchInserted
	blockTouchDeleted
)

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

type roomBlock struct {
	node crdt.SharedType
	id   string
	rare *roomBlockRare
}

// roomBlockRare is what a block holds where it holds a credited block, one the transaction
// reader refuses, or one that carried no block id when the room placed it: its non-empty
// credited block ids, each ask, decision and reading visited by pmdoc.WalkCreditedBlocks
// (askIDsOf), the strict reader's refusal of it, and the Yjs item of its top-level element, which
// names it to a live write's registration (recordForLiveWrite). A block that changes takes a new
// one (setAsks, setRefusal, setItem) and none is modified, since a copy of the block in the
// room's other list can share it.
type roomBlockRare struct {
	asks               []string
	refusesTransaction *transactionReaderRefusal
	item               crdt.ID
	placed             bool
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

func (b roomBlock) item() (crdt.ID, bool) {
	if b.rare == nil {
		return crdt.ID{}, false
	}
	return b.rare.item, b.rare.placed
}

func (b roomBlock) unplaced() bool {
	_, placed := b.item()
	return b.id == "" && !placed
}

func (b *roomBlock) setAsks(asks []string) {
	item, placed := b.item()
	b.rare = newRoomBlockRare(asks, b.refusesTransaction(), item, placed)
}

func (b *roomBlock) setRefusal(refusal *transactionReaderRefusal) {
	item, placed := b.item()
	b.rare = newRoomBlockRare(b.asks(), refusal, item, placed)
}

func (b *roomBlock) setItem(item crdt.ID) {
	b.rare = newRoomBlockRare(b.asks(), b.refusesTransaction(), item, true)
}

func newRoomBlockRare(asks []string, refusal *transactionReaderRefusal, item crdt.ID, placed bool) *roomBlockRare {
	if len(asks) == 0 && refusal == nil && !placed {
		return nil
	}
	return &roomBlockRare{asks: asks, refusesTransaction: refusal, item: item, placed: placed}
}

type takenRendering struct {
	mark forkReadMark
	seq  uint64
}

type noteScratch struct {
	schema      pmdoc.SchemaContext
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
	s.schema = pmdoc.SchemaContext{}
	s.path, s.reread, s.nodes, s.runs, s.spare = s.path[:0], s.reread[:0], s.nodes[:0], s.runs[:0], s.spare[:0]
}

type commitHooks struct {
	afterCommitNote            atomic.Pointer[func(room string, note []byte)]
	afterClassDelivered        atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote)]
	afterClassQueued           atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool)]
	afterForkPointPosition     atomic.Pointer[func(room string)]
	beforeReadPointDrain       atomic.Pointer[func(room string)]
	beforeResidentBuildPublish atomic.Pointer[func(room string)]
	// afterFirstSpeculation runs once a live write's first speculation has returned and let go
	// of ygo's write lock, before the write's next operation (speculateOperation,
	// SetAfterFirstSpeculationForTest).
	afterFirstSpeculation  atomic.Pointer[func()]
	beforeStoredTextCounts atomic.Pointer[func(room string)]
	beforeVersionWrite     atomic.Pointer[func(room string) error]
}

func (r *roomRendering) note(txn *crdt.Transaction, view *crdt.ApplyView) (value any) {
	r.scratch.schema = pmdoc.CurrentSchemaContext()
	r.rendering = r.heldRendering()
	r.seq++
	if r.instance != nil {
		r.instance.delivery.committed.Store(r.seq)
		r.instance.noteCommit(txn, view)
	}
	note := &commitNote{seq: r.seq}
	moved := false
	fragment := r.fragment
	defer func() {
		if recovered := recover(); recovered != nil {
			if !moved {
				r.moveGeneration()
			}
			r.rendering, r.asks = nil, nil
			r.resident.mu.Lock()
			r.resident.rendering = nil
			r.resident.mu.Unlock()
			r.measureVerdict(verdictUnknown, r.scratch.schema)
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
			r.take(note, before, published.rendering, view, blocks)
			r.lastTaken = takenRendering{mark: published.mark, seq: note.seq}
			r.finish(blocks, fragmentChanged, inFragment)
			return note
		}
	case !inFragment && before != nil:
		r.paths.noteUntouched.Add(1)
		note.asks, note.verdict = r.asks, verdictInsideSchema
		return note
	case before.madeUnder(r.scratch.schema) && len(note.touched) <= maxTouchedBlocks:
		spliced := r.splice(view, blocks, before)
		if spliced != nil && r.rereadAsks(view, blocks) {
			r.paths.noteIncremental.Add(1)
			r.take(note, before, spliced, view, blocks)
			r.finish(blocks, fragmentChanged, inFragment)
			return note
		}
	}
	touched := blocks
	if stale {
		touched, blocks = nil, r.childBlocks(view, fragment)
	}
	var write *liveWrite
	if origin, published := txn.Origin.(*liveWriteOrigin); published {
		write = origin.write
	}
	cause := ""
	if before != nil && !before.madeUnder(r.scratch.schema) {
		cause = wholeCauseSchemaInstall
		defer write.wholeRenderAt("note", cause)()
	}
	r.renderWhole(view, fragment, blocks, touched, note, before, write, cause)
	r.finish(blocks, fragmentChanged || stale, inFragment)
	return note
}

func (r *roomRendering) moveGeneration() {
	cache := &r.resident
	cache.mu.Lock()
	cache.generation++
	cache.entry, cache.rendering, cache.flight = nil, nil, nil
	cache.mu.Unlock()
}

func (r *roomRendering) heldRendering() *layoutRendering {
	r.resident.mu.Lock()
	defer r.resident.mu.Unlock()
	if held := r.resident.rendering; held != nil {
		return held
	}
	return r.rendering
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
	// last of them touched it - a block a commit gave another id under both ids, so the record
	// holds every id the block carried since the read point - and items the Yjs item of each such
	// block that carried no block id when the room placed it (roomBlockRare). A block the
	// registration holds is one no later operation of the write may touch.
	touched map[string]blockTouch
	items   map[crdt.ID]struct{}
	// caughtUp and caughtUpItems hold the ids and items of the blocks whose last touching commit
	// was a catch-up of another process's stored rows (remoteUpdateOrigin), and childrenCaughtUp
	// says the same of the last commit that changed the fragment's own children. The read point of
	// a cold write that forked the store past its room already holds what such a commit carries,
	// so a release for one is counted under releaseCountedCatchUp
	// (Service.refuseStoredStateConflict).
	caughtUp         map[string]struct{}
	caughtUpItems    map[crdt.ID]struct{}
	childrenCaughtUp bool
	// children says a commit changed the fragment's own children - a block inserted, deleted or
	// moved - so a later operation that changes them too is released.
	children bool
	// unknown marks a registration where nothing can say what a commit touched - a failed note
	// left it incomplete, or the note could not name a block it touched: every later operation of
	// the write is released.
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
	unkinded    []registeredCommit
	deletes     int64
	deletesRead bool
}

func (held *liveWriteRegistration) readAt(deletes int64) {
	held.mu.Lock()
	defer held.mu.Unlock()
	held.deletes, held.deletesRead = deletes, true
}

func (r *roomRendering) outlivedRead(held *liveWriteRegistration) bool {
	return held.deletesRead && r.instance != nil && r.instance.cursor.outlivedDelete(held.deletes)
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
	clear(held.items)
	clear(held.caughtUp)
	clear(held.caughtUpItems)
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
// it touched, by block id and, for a block that carried no block id, by the Yjs item the room
// placed it at, whether it changed the fragment's own children, whether a catch-up of another
// process's stored rows carried it (caughtUp), and the commit itself, whose kind the drain
// settles (kindForLiveWrite). A commit that touched a block it could name neither way leaves the
// registration unknown.
func (r *roomRendering) recordForLiveWrite(note *commitNote, fragmentChanged, inFragment, caughtUp bool) {
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	held := r.writeRegistration
	if held == nil {
		return
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	if r.outlivedRead(held) {
		return
	}
	held.commits++
	for _, block := range note.touched {
		if block.id == "" && !block.placed {
			held.unknown = true
			continue
		}
		if block.placed {
			if held.items == nil {
				held.items = map[crdt.ID]struct{}{}
			}
			held.items[block.item] = struct{}{}
			if !caughtUp {
				delete(held.caughtUpItems, block.item)
			} else {
				if held.caughtUpItems == nil {
					held.caughtUpItems = map[crdt.ID]struct{}{}
				}
				held.caughtUpItems[block.item] = struct{}{}
			}
		}
		held.name(block.id, block.kind, caughtUp)
		held.name(block.was, block.kind, caughtUp)
	}
	if fragmentChanged {
		held.children, held.childrenCaughtUp = true, caughtUp
	}
	held.unkinded = append(held.unkinded, registeredCommit{seq: note.seq, inFragment: inFragment})
}

func (held *liveWriteRegistration) name(id string, kind blockTouch, caughtUp bool) {
	if id == "" {
		return
	}
	held.touched[id] = kind
	if !caughtUp {
		delete(held.caughtUp, id)
		return
	}
	if held.caughtUp == nil {
		held.caughtUp = map[string]struct{}{}
	}
	held.caughtUp[id] = struct{}{}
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
		if !r.outlivedRead(held) {
			held.commits++
			held.unknown = true
		}
		held.mu.Unlock()
	}
}

func (r *roomRendering) touch(view *crdt.ApplyView, fragment *crdt.YXmlFragment, fragmentChanged bool, note *commitNote) (blocks []roomBlock, stale bool) {
	scratch := &r.scratch
	changed := scratch.changed
	old := r.blocks
	unplaced := false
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
				was := old[index].id
				old[index].id = blockIDOf(view, old[index].node)
				old[index].setRefusal(transactionRefused(old[index].node))
				unplaced = unplaced || old[index].unplaced()
				note.touched = append(note.touched, changedTouchOf(old[index], was, index))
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
		if hits != len(changed) {
			nameUnheldBlocks(view, fragment, old, changed, note)
			return old, true
		}
		if unplaced {
			placeTouched(fragment, old, note)
		}
		return old, false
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
			note.touched = append(note.touched, touchedOf(old[taken], blockTouchDeleted, -1))
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockDeleted, 1)
			if len(old[taken].asks()) > 0 {
				scratch.droppedAsks = true
			}
		}
	}
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, named := child.(crdt.SharedType)
		if !named {
			note.touched = append(note.touched, touchedBlock{kind: blockTouchChanged, at: -1})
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
				was := block.id
				block.id = blockIDOf(view, node)
				block.setRefusal(transactionRefused(node))
				unplaced = unplaced || block.unplaced()
				note.touched = append(note.touched, changedTouchOf(block, was, len(next)))
				scratch.reread = append(scratch.reread, len(next))
			}
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, edit, 1)
			next = append(next, block)
			return true
		}
		block := roomBlock{node: node, id: blockIDOf(view, node), rare: newRoomBlockRare(nil, transactionRefused(node), crdt.ID{}, false)}
		unplaced = unplaced || block.unplaced()
		note.touched = append(note.touched, touchedOf(block, blockTouchInserted, len(next)))
		scratch.reread = append(scratch.reread, len(next))
		scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockInserted, 1)
		next = append(next, block)
		return true
	})
	deleteThrough(len(old))
	if unplaced && !stale {
		placeTouched(fragment, next, note)
	}
	scratch.spare = next
	return next, stale
}

func nameUnheldBlocks(view *crdt.ApplyView, fragment *crdt.YXmlFragment, old []roomBlock, changed map[crdt.SharedType]struct{}, note *commitNote) {
	items := childItems(fragment)
	held := make(map[crdt.SharedType]struct{}, len(old))
	for _, block := range old {
		held[block.node] = struct{}{}
	}
	for index := range note.touched {
		touched := &note.touched[index]
		if touched.at >= 0 && !touched.placed && touched.id == "" {
			touched.item, touched.placed = items[old[touched.at].node]
		}
	}
	for node := range changed {
		if _, holds := held[node]; holds {
			continue
		}
		touched := touchedBlock{id: blockIDOf(view, node), kind: blockTouchChanged, at: -1}
		touched.item, touched.placed = items[node]
		note.touched = append(note.touched, touched)
	}
}

func childItems(fragment *crdt.YXmlFragment) map[crdt.SharedType]crdt.ID {
	var ids []crdt.ID
	whole := true
	fragment.EachChildItem(func(id crdt.ID, length uint64, deleted bool) bool {
		if deleted {
			return true
		}
		whole = length == 1
		ids = append(ids, id)
		return whole
	})
	if !whole {
		return nil
	}
	items := make(map[crdt.SharedType]crdt.ID, len(ids))
	fragment.EachChild(func(index int, child crdt.XMLNode) bool {
		node, named := child.(crdt.SharedType)
		if !named || index >= len(ids) {
			whole = false
			return false
		}
		items[node] = ids[index]
		return true
	})
	if !whole || len(items) != len(ids) {
		return nil
	}
	return items
}

func placeTouched(fragment *crdt.YXmlFragment, blocks []roomBlock, note *commitNote) {
	placeItems(fragment, blocks)
	for index := range note.touched {
		touched := &note.touched[index]
		if touched.at >= 0 && !touched.placed {
			touched.item, touched.placed = blocks[touched.at].item()
		}
	}
}

func placeItems(fragment *crdt.YXmlFragment, blocks []roomBlock) {
	live, whole := 0, true
	fragment.EachChildItem(func(_ crdt.ID, length uint64, deleted bool) bool {
		if deleted {
			return true
		}
		live++
		whole = length == 1
		return whole
	})
	if !whole || live != len(blocks) {
		return
	}
	index := 0
	fragment.EachChildItem(func(id crdt.ID, _ uint64, deleted bool) bool {
		if deleted {
			return true
		}
		if blocks[index].unplaced() {
			blocks[index].setItem(id)
		}
		index++
		return true
	})
}

func appendChildBlocks(dst []roomBlock, view *crdt.ApplyView, fragment *crdt.YXmlFragment) []roomBlock {
	from, unplaced := len(dst), false
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, _ := child.(crdt.SharedType)
		block := roomBlock{node: node, id: blockIDOf(view, node), rare: newRoomBlockRare(nil, transactionRefused(node), crdt.ID{}, false)}
		unplaced = unplaced || block.unplaced()
		dst = append(dst, block)
		return true
	})
	if unplaced {
		placeItems(fragment, dst[from:])
	}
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

func (r *roomRendering) childBlocks(view *crdt.ApplyView, fragment *crdt.YXmlFragment) []roomBlock {
	r.scratch.spare = appendChildBlocks(r.scratch.spare[:0], view, fragment)
	return r.scratch.spare
}

func blockIDOf(view *crdt.ApplyView, node crdt.SharedType) string {
	element, ok := node.(*crdt.YXmlElement)
	if !ok {
		return ""
	}
	value, _ := view.XMLAttribute(element, pmdoc.BlockIDAttr)
	id, _ := value.(string)
	return id
}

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
	tree, err := r.scratch.schema.ReadBlockForRenderingInView(view, element)
	if err != nil {
		return nil, err
	}
	(*nodes)[index] = tree
	return tree, nil
}

func askIDsOf(schema pmdoc.SchemaContext, tree *pmdoc.Node) []string {
	var ids []string
	schema.WalkCreditedBlocks(tree, func(id string) {
		if id != "" {
			ids = append(ids, id)
		}
	})
	return ids
}

func askUnion(blocks []roomBlock) map[string]struct{} {
	union := make(map[string]struct{})
	for _, block := range blocks {
		for _, id := range block.asks() {
			union[id] = struct{}{}
		}
	}
	return union
}

func (r *roomRendering) rereadAsks(view *crdt.ApplyView, blocks []roomBlock) bool {
	again := r.scratch.droppedAsks
	reread := func(index int) bool {
		tree, err := r.readBlock(view, blocks, index)
		if err != nil {
			return false
		}
		asks := askIDsOf(r.scratch.schema, tree)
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

type takenPublish struct {
	rendering *layoutRendering
	mark      forkReadMark
}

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

func (r *roomRendering) take(note *commitNote, before, rendering *layoutRendering, view *crdt.ApplyView, touched []roomBlock) {
	if before != nil && before != rendering && before.markdown == rendering.markdown {
		kept := *rendering
		kept.markdown = before.markdown
		rendering = &kept
	}
	switch {
	case before == nil:
		note.contentChanged = true
	case before.madeUnder(rendering.schema):
		note.contentChanged = before.markdown != rendering.markdown
	default:
		note.contentChanged = touched == nil || r.touchedChanged(view, touched, before)
	}
	note.asks, note.verdict = r.asks, verdictInsideSchema
	r.rendering = rendering
	r.measureVerdict(verdictInsideSchema, rendering.schema)
}

func (r *roomRendering) touchedChanged(view *crdt.ApplyView, touched []roomBlock, before *layoutRendering) bool {
	schema := r.scratch.schema
	parsed, err := schema.ParseRendering(before.markdown)
	if err != nil {
		return true
	}
	var was, now []*pmdoc.Node
	old, next := 0, 0
	for _, run := range r.scratch.runs {
		switch run.Edit {
		case pmdoc.BlockKept:
		case pmdoc.BlockChanged:
			for index := range run.Blocks {
				if old+index >= len(parsed.Children) {
					return true
				}
				block, err := r.readBlock(view, touched, next+index)
				if err != nil {
					return true
				}
				was, now = append(was, parsed.Children[old+index]), append(now, block)
			}
		default:
			return true
		}
		old, next = old+run.Blocks, next+run.Blocks
	}
	if old != len(parsed.Children) || next != len(touched) {
		return true
	}
	if len(was) == 0 {
		return false
	}
	wasText, err := schema.Render(&pmdoc.Node{Type: "doc", Children: was})
	if err != nil {
		return true
	}
	nowText, err := schema.Render(&pmdoc.Node{Type: "doc", Children: now})
	return err != nil || wasText != nowText
}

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
	spliced := layoutRenderingWith(r.scratch.schema, markdown, offsets, layout)
	if !layout.HoldsDocumentTotals() {
		spliced.totalsCause, spliced.indexHeld = before.totalsCause, before.indexHeld
	}
	return spliced
}

func (r *roomRendering) renderWhole(view *crdt.ApplyView, fragment *crdt.YXmlFragment, blocks, touched []roomBlock, note *commitNote, before *layoutRendering, write *liveWrite, cause string) {
	r.paths.noteRendered.Add(1)
	tree, err := r.scratch.schema.ReadInView(view, fragment)
	var rendering *layoutRendering
	if err != nil {
		err = documentSchemaError(err)
	} else {
		if write != nil {
			write.countWholeRender()
		} else if cause != "" {
			r.work().wholeDocument("note", cause)
		}
		rendering, err = layoutRenderingForSchema(r.scratch.schema, tree)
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
		r.measureVerdict(verdict, r.scratch.schema)
		note.contentChanged, note.asks, note.verdict = true, nil, verdict
		return
	}
	r.asks = asksOfTree(view, r.scratch.schema, blocks, tree)
	r.take(note, before, rendering, view, touched)
}

func asksOfTree(view *crdt.ApplyView, schema pmdoc.SchemaContext, blocks []roomBlock, tree *pmdoc.Node) map[string]struct{} {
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
			asks = askIDsOf(schema, tree.Children[index])
		} else if element, ok := blocks[index].node.(*crdt.YXmlElement); ok {
			if block, err := schema.ReadBlockForRenderingInView(view, element); err == nil {
				asks = askIDsOf(schema, block)
			}
		}
		blocks[index].setAsks(asks)
	}
	return askUnion(blocks)
}

func (r *roomRendering) finish(blocks []roomBlock, replaced, inFragment bool) {
	if replaced {
		old := r.blocks
		r.blocks = blocks
		clear(old)
		r.scratch.spare = old[:0]
	}
	if inFragment && r.rendering != nil {
		r.rendering = renderingWithReaderFlags(r.rendering, blocks)
	}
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
	refused, failures := readerRefusals(blocks)
	layout := rendering.layout.WithTransactionReaderRefusals(refused, failures)
	if layout == rendering.layout {
		return rendering
	}
	next := *rendering
	next.layout = layout
	return &next
}

func readerRefusals(blocks []roomBlock) (refused []int, failures []error) {
	for index, block := range blocks {
		if refusal := block.refusesTransaction(); refusal != nil {
			refused = append(refused, index)
			failures = append(failures, refusal.err)
		}
	}
	return refused, failures
}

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

type drainedOutcome struct {
	settles bool
	changed bool
	local   bool
}

func (r *roomRendering) drain(through uint64) (hasBase bool, before, after drainedOutcome) {
	r.deliver.Lock()
	defer r.deliver.Unlock()
	base, entries := r.log.Drain()
	before, after = r.takeEntries(entries, through)
	return base != nil, before, after
}

func (r *roomRendering) observe() drainedOutcome {
	_, got, _ := r.drain(math.MaxUint64)
	return got
}

// An empty log proves nothing while another drainer holds entries it has not classified.
func (r *roomRendering) allClassified() bool {
	if !r.deliver.TryLock() {
		return false
	}
	unclassified := r.log.Pending()
	r.deliver.Unlock()
	return unclassified == 0
}

func (r *roomRendering) position(live *crdt.Doc) uint64 {
	var seq uint64
	live.View(func(*crdt.ApplyView) {
		seq = r.seq
	})
	return seq
}

func (r *roomRendering) dropLogBase(live *crdt.Doc) {
	live.Transact(func(*crdt.Transaction) {})
	r.deliver.Lock()
	_, _ = r.log.Drain()
	r.deliver.Unlock()
}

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
		if r.classify != nil && (seq != 0 || len(entry.Parked) > 0) {
			settled, credited, made := r.classify(entry, seq, contentChanged, asks)
			target := &through
			if seq > split {
				target = &after
			}
			target.settles = target.settles || settled
			target.changed = target.changed || credited
			target.local = target.local || made
		}
		if seq != 0 {
			r.instance.classifiedThrough(seq)
		}
	}
	return through, after
}

type pointRead struct {
	mark     forkReadMark
	markdown *string
}

func (s *Service) keepRendering(room string, live *crdt.Doc, log *crdt.UpdateLog, loaded *layoutRendering, tree *pmdoc.Node, renderErr error, schema pmdoc.SchemaContext) *roomRendering {
	fragment := live.GetXmlFragment(fragmentName)
	rendering := &roomRendering{room: room, log: log, fragment: fragment, paths: &s.renderPaths, hooks: &s.commitHooks, logger: s.logger, work: s.blockWork}
	rendering.rendering, rendering.resident.rendering = loaded, loaded
	verdict := verdictUnknown
	switch {
	case loaded != nil:
		verdict, schema = verdictInsideSchema, loaded.schema
	case renderErr != nil:
		verdict = verdictOf(renderErr)
	}
	rendering.measureVerdict(verdict, schema)
	live.View(func(view *crdt.ApplyView) {
		blocks := appendChildBlocks(nil, view, fragment)
		rendering.blocks = blocks
		if loaded != nil {
			rendering.asks = asksOfTree(view, loaded.schema, blocks, tree)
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

func (r *roomRendering) arm(live *crdt.Doc) {
	live.SetCommitNote(r.note)
}

func (s *Service) fragmentOf(live *crdt.Doc) *crdt.YXmlFragment {
	if rendering := s.renderingOf(live); rendering != nil {
		return rendering.fragment
	}
	return live.GetXmlFragment(fragmentName)
}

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

func (s *Service) renderingOf(live *crdt.Doc) *roomRendering {
	if listed, ok := s.renderings.Load(weak.Make(live)); ok {
		return listed.(weak.Pointer[roomRendering]).Value()
	}
	return nil
}

func (s *Service) liveTreeForSchema(live *crdt.Doc, schema pmdoc.SchemaContext) (*pmdoc.Node, error) {
	var snapshot *pmdoc.Node
	var readErr error
	if err := s.readLive(live, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		snapshot, readErr = schema.ReadOwnedInView(view, fragment)
	}); err != nil {
		return nil, err
	}
	valid, err := validOwnedTreeForSchema(schema, snapshot, readErr)
	if err != nil {
		return nil, err
	}
	return valid.Node(), nil
}
