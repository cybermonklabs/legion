package docs

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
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

	// rendering is the room's markdown, layout and block offsets as its last commit left them
	// (replicaRendering), nil while its state does not render, after a panic of the note, and
	// before the load gives it one. It is replaced whole, never written in place.
	rendering *replicaRendering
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
	// scratch is what the note reuses from one commit to the next.
	scratch noteScratch
	// notes are the JSON of the notes made while a test's commit note hook is set
	// (CommitNotesForTest), written in the note and read inside a View.
	notes [][]byte
	// resident holds the live room's read entry, by fragment generation (residentRead).
	resident residentRendering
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

// schemaVerdict is what a rendering of a document said of it against the Proof schema: inside it,
// outside it (ErrDocOutsideSchema), or unknown - a rendering that failed for another reason, or a
// note that panicked - which a socket's admission answers by reading and rendering the document
// itself.
type schemaVerdict int32

const (
	verdictUnknown schemaVerdict = iota
	verdictInsideSchema
	verdictOutsideSchema
)

// verdictOf is the schemaVerdict a rendering that ended with err gives.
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

// residentVerdict is the schemaVerdict the room's last commit, or its load, recorded. A room
// without a resident rendering state has verdictUnknown.
func (s *Service) residentVerdict(room string) schemaVerdict {
	live := s.srv.GetDoc(room)
	if live == nil {
		return verdictUnknown
	}
	rendering := s.renderingOf(live)
	if rendering == nil {
		return verdictUnknown
	}
	return schemaVerdict(rendering.verdict.Load())
}

// replicaRendering is the markdown, layout and block offsets of one immutable rendering of a
// room's document: the load's, a published live write's, a splice's or a whole render's. Its
// offsets are never nil (replicaRenderingWith), so a resident read takes them as they are.
type replicaRendering struct {
	markdown string
	layout   *pmdoc.Layout
	offsets  []pmdoc.BlockOffset
}

// replicaRenderingWith packages one rendering. A rendering that identified no blocks holds an
// empty, not a nil, slice of offsets.
func replicaRenderingWith(markdown string, offsets []pmdoc.BlockOffset, layout *pmdoc.Layout) *replicaRendering {
	if offsets == nil {
		offsets = []pmdoc.BlockOffset{}
	}
	return &replicaRendering{markdown: markdown, offsets: offsets, layout: layout}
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
	noteUntouched     atomic.Uint64
	beforeFromReplica atomic.Uint64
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
// rendered whole. noteChangedTypes records no more than it.
const maxTouchedBlocks = 64

// touchedBlocks is what a transaction touched under a document fragment, as noteChangedTypes
// records it: blocks lists the top-level blocks it changed something in, each once, and whole says
// that it changed the fragment itself, touched more blocks than blocks holds (maxTouchedBlocks),
// or changed something no walk could place in a block.
type touchedBlocks struct {
	blocks []crdt.SharedType
	whole  bool
}

// touch records block, a top-level block of the fragment, as changed by the update, unless the
// update is already rendered whole; a block past maxTouchedBlocks renders it whole.
func (t *touchedBlocks) touch(block crdt.SharedType) {
	if t.whole || slices.Contains(t.blocks, block) {
		return
	}
	if len(t.blocks) == maxTouchedBlocks {
		t.whole = true
		return
	}
	t.blocks = append(t.blocks, block)
}

// reset forgets what the last update touched, dropping its references to the blocks and keeping
// the list's array for the next update.
func (t *touchedBlocks) reset() {
	clear(t.blocks)
	t.blocks, t.whole = t.blocks[:0], false
}

// noteChangedTypes records into what txn, a transaction of fragment's document, changed under
// fragment: each type ygo says txn changed (crdt.Transaction.ChangedTypes) is fragment itself, so
// the update is rendered whole, or sits in a top-level block, the type just below fragment on its
// Parent chain, which it records as touched; a chain that ends at another root type is outside
// what the rendering reads, and touches nothing. A type more than pmdoc.MaxTreeDepth levels down
// stands deeper than any node a document in the schema holds, so the walk up from it stops there
// and the update is rendered whole: each walk costs at most the schema's depth, however deep a
// peer nested the types it changed. The commit note records the blocks a commit touched by its own
// walk, with no cap (note).
func noteChangedTypes(txn *crdt.Transaction, fragment *crdt.YXmlFragment, into *touchedBlocks) {
	if into.whole {
		return
	}
	root := crdt.SharedType(fragment)
	for _, changed := range txn.ChangedTypes() {
		block, whole := fragmentChange(root, changed)
		if whole {
			into.whole = true
			return
		}
		if block == nil {
			continue
		}
		into.touch(block)
		if into.whole {
			return
		}
	}
}

// fragmentChange is the top-level block a changed type belongs to, or nil for another root.
// whole means the fragment itself changed or the parent chain exceeded the schema's depth.
func fragmentChange(root, changed crdt.SharedType) (block crdt.SharedType, whole bool) {
	if changed == root {
		return nil, true
	}
	block, parent := changed, changed.Parent()
	for level := 1; parent != nil && parent != root; level++ {
		if level == pmdoc.MaxTreeDepth {
			return nil, true
		}
		block, parent = parent, parent.Parent()
	}
	if parent == nil {
		return nil, false
	}
	return block, false
}

// topLevelBlock is the top-level block of root, a document fragment, that changed, a type a
// commit changed, lies in, with no bound on how deep it lies: nil with under true for root itself,
// and under false for a type of another root.
func topLevelBlock(root, changed crdt.SharedType) (block crdt.SharedType, under bool) {
	if changed == root {
		return nil, true
	}
	block, parent := changed, changed.Parent()
	for parent != nil && parent != root {
		block, parent = parent, parent.Parent()
	}
	if parent == nil {
		return nil, false
	}
	return block, true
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
// block id ("" for none), and the non-empty ask block ids its tree holds, as pmdoc.WalkAskBlocks
// reads them.
type roomBlock struct {
	node crdt.SharedType
	id   string
	asks []string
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
	changed map[crdt.SharedType]struct{}
	index   map[crdt.SharedType]int
	reread  []int
	nodes   []*pmdoc.Node
	runs    []pmdoc.BlockRun
	spare   []roomBlock
}

// clear drops every reference the scratch holds, keeping its storage.
func (s *noteScratch) clear() {
	clear(s.changed)
	clear(s.index)
	clear(s.nodes)
	clear(s.spare)
	s.reread, s.nodes, s.runs, s.spare = s.reread[:0], s.nodes[:0], s.runs[:0], s.spare[:0]
}

// commitHooks are the service's test hooks of the rooms' commit notes, deliveries and queued
// classes. Each is nil outside tests; a test sets it before the room loads, and may clear it while
// rooms commit, so each is held atomically.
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
	afterClassQueued atomic.Pointer[func(room string, cursor any, seq uint64, contentChanged, stored bool)]
	// afterForkPointPosition runs inside forkPoint's live-document read, after it has read the
	// commit position and before it copies the document.
	afterForkPointPosition atomic.Pointer[func(room string)]
	// beforeReadPointDrain runs in atPoint after its live-document read has returned and before
	// its drain under deliver.
	beforeReadPointDrain atomic.Pointer[func(room string)]
	// beforeResidentBuildPublish runs in residentRead on the build's leader after live.View has
	// returned (with the snapshot taken) and before it installs its entry.
	beforeResidentBuildPublish atomic.Pointer[func(room string)]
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
	fragment := r.resident.fragment
	defer func() {
		if recovered := recover(); recovered != nil {
			if !moved {
				r.moveGeneration()
			}
			r.rendering, r.asks = nil, nil
			r.verdict.Store(int32(verdictUnknown))
			if fragment != nil {
				var blocks []roomBlock
				fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
					node, _ := child.(crdt.SharedType)
					blocks = append(blocks, roomBlock{node: node, id: blockIDOf(view, node)})
					return true
				})
				r.blocks = blocks
			} else {
				r.blocks = nil
			}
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
		block, under := topLevelBlock(root, kind)
		switch {
		case !under:
		case block == nil:
			fragmentChanged, inFragment = true, true
		default:
			changed[block], inFragment = struct{}{}, true
		}
	}
	if inFragment {
		r.moveGeneration()
	}
	moved = true

	before := r.rendering
	blocks, stale := r.touch(view, fragment, fragmentChanged, note)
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
				note.touched = append(note.touched, touchedBlock{id: old[index].id, kind: blockTouchChanged})
				scratch.reread = append(scratch.reread, index)
			}
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, edit, 1)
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
			if len(old[taken].asks) > 0 {
				// Its ask ids leave the room's set, which is made again (rereadAsks).
				scratch.reread = append(scratch.reread, -1)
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
				note.touched = append(note.touched, touchedBlock{id: block.id, kind: blockTouchChanged})
				scratch.reread = append(scratch.reread, len(next))
			}
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, edit, 1)
			next = append(next, block)
			return true
		}
		block := roomBlock{node: node, id: blockIDOf(view, node)}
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

// childBlocks is the fragment's children as blocks, with their ids and no ask ids, in the
// scratch's spare: what a whole render after a commit that left blocks stale starts from.
func (r *roomRendering) childBlocks(view *crdt.ApplyView, fragment *crdt.YXmlFragment) []roomBlock {
	blocks := r.scratch.spare[:0]
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, _ := child.(crdt.SharedType)
		blocks = append(blocks, roomBlock{node: node, id: blockIDOf(view, node)})
		return true
	})
	r.scratch.spare = blocks
	return blocks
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

// askIDsOf is the non-empty ask block ids tree holds, nil for none.
func askIDsOf(tree *pmdoc.Node) []string {
	var ids []string
	pmdoc.WalkAskBlocks(tree, func(id string) {
		if id != "" {
			ids = append(ids, id)
		}
	})
	return ids
}

// rereadAsks reads again, through view, the ask ids of each changed and inserted block the commit
// left (touch's reread) - whatever the markdown did, since an id can change while the markdown
// does not (the renderer writes U+0000 in a block id as U+FFFD) - and makes the room's set: its
// own, shared, where no block the commit changed, inserted or deleted held an ask block before it
// or holds one after, and otherwise the union of every block's. A room holding no rendering knows
// no block's ask ids (asks is nil), so every block's are read. It reports false where a block does
// not read, which only a whole render answers.
func (r *roomRendering) rereadAsks(view *crdt.ApplyView, blocks []roomBlock) bool {
	again := false
	reread := func(index int) bool {
		tree, err := r.readBlock(view, blocks, index)
		if err != nil {
			return false
		}
		asks := askIDsOf(tree)
		if len(asks) > 0 || len(blocks[index].asks) > 0 {
			again = true
		}
		blocks[index].asks = asks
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
			if index < 0 {
				again = true
			} else if !reread(index) {
				return false
			}
		}
	}
	if !again {
		return true
	}
	union := make(map[string]struct{})
	for _, block := range blocks {
		for _, id := range block.asks {
			union[id] = struct{}{}
		}
	}
	r.asks = union
	return true
}

// takenPublish is the rendering a published live write's commit takes in place of one of its own
// (publishedOn), with the write's fork read.
type takenPublish struct {
	rendering *replicaRendering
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
func (r *roomRendering) take(note *commitNote, before, rendering *replicaRendering) {
	if before != nil && before != rendering && before.markdown == rendering.markdown {
		rendering = &replicaRendering{markdown: before.markdown, layout: rendering.layout, offsets: rendering.offsets}
	}
	note.contentChanged = before == nil || before.markdown != rendering.markdown
	note.asks, note.verdict = r.asks, verdictInsideSchema
	r.rendering = rendering
	r.verdict.Store(int32(verdictInsideSchema))
}

// splice is the room's rendering after the commit, spliced from before (pmdoc.Layout.Splice) with
// the runs touch left, each block Splice reads read through view, or nil where a child is not an
// element or a guard of Splice declines.
func (r *roomRendering) splice(view *crdt.ApplyView, blocks []roomBlock, before *replicaRendering) *replicaRendering {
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
	return replicaRenderingWith(markdown, offsets, layout)
}

// renderWhole renders the room whole through view (pmdoc.ReadInView), counted as every whole
// render of a document is (renderPathCounts, countDocumentRender), and records the class on note:
// a rendering that changed the markdown or not, with the ask ids of its tree, from which every
// block's are made again; or, for a state that does not render, a content change with no ask
// blocks known and the verdict its error gives (verdictOf), which drops the room's rendering, so
// the commits after it render whole until one renders.
func (r *roomRendering) renderWhole(view *crdt.ApplyView, fragment *crdt.YXmlFragment, blocks []roomBlock, note *commitNote, before *replicaRendering) {
	r.paths.noteRendered.Add(1)
	tree, err := pmdoc.ReadInView(view, fragment)
	var rendering *replicaRendering
	if err != nil {
		err = documentSchemaError(err)
	} else {
		rendering, err = replicaRenderingOf(tree)
	}
	if err != nil {
		switch {
		case errors.Is(err, ErrDocOutsideSchema):
			logTo(r.logger).Warn("dispatch: updated document outside Proof schema", "room", r.room, "error", err)
		case errors.Is(err, ErrDocNewerContent):
			logTo(r.logger).Warn("dispatch: updated document holds an element this build cannot read", "room", r.room, "error", err)
		default:
			logTo(r.logger).Error("dispatch: read updated document", "room", r.room, "error", err)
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
	union := make(map[string]struct{})
	for index := range blocks {
		var asks []string
		if byChild {
			asks = askIDsOf(tree.Children[index])
		} else if element, ok := blocks[index].node.(*crdt.YXmlElement); ok {
			if block, err := pmdoc.ReadBlockForRenderingInView(view, element); err == nil {
				asks = askIDsOf(block)
			}
		}
		blocks[index].asks = asks
		for _, id := range asks {
			union[id] = struct{}{}
		}
	}
	return union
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
	r.resident.mu.Lock()
	r.resident.rendering = r.rendering
	r.resident.mu.Unlock()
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

// observe is a drainer's turn with the room's log: it waits for deliver and delivers every entry
// the log holds (takeEntries). It reports whether any entry it delivered is one the room's
// settlement follows, whether any changed the content, and whether any was made on this process.
func (r *roomRendering) observe() (settles, changed, local bool) {
	r.deliver.Lock()
	defer r.deliver.Unlock()
	_, entries := r.log.Drain()
	got, _ := r.takeEntries(entries, 0, false)
	return got.settles, got.changed, got.local
}

// observeWithBase runs observe and also reports whether the drain handed over a log base
// (RoomLogHoldsBaseForTest).
func (r *roomRendering) observeWithBase() (hasBase, settles, changed, local bool) {
	r.deliver.Lock()
	defer r.deliver.Unlock()
	base, entries := r.log.Drain()
	got, _ := r.takeEntries(entries, 0, false)
	return base != nil, got.settles, got.changed, got.local
}

// drainAtPoint drains the room's log under deliver and splits the settlement outcomes between
// entries at or before through (the read point's position) and entries past it, which the read
// point's caller arms as those commits' own observers would (armDrainedSettle).
func (r *roomRendering) drainAtPoint(through uint64) (before, after drainedOutcome) {
	r.deliver.Lock()
	defer r.deliver.Unlock()
	_, entries := r.log.Drain()
	return r.takeEntries(entries, through, true)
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
// and logged. Where splitBySeq is true, outcomes of entries with seq > split accumulate into
// after rather than through. The caller holds deliver.
func (r *roomRendering) takeEntries(entries []crdt.LoggedUpdate, split uint64, splitBySeq bool) (through, after drainedOutcome) {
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
		if r.classify == nil || (seq == 0 && len(entry.Parked) == 0) {
			continue
		}
		settled, credited, made := r.classify(entry, seq, contentChanged, asks)
		target := &through
		if splitBySeq && seq > split {
			target = &after
		}
		target.settles = target.settles || settled
		target.changed = target.changed || credited
		target.local = target.local || made
	}
	return through, after
}

// replicaRead is what a read of the room at an exact commit position (atPoint) knows of the state
// it copied beyond the state itself: mark, the room instance and that position (forkReadMark), and
// markdown, the room's rendering of that very state, nil where nothing vouches for one. A live
// write's fork read keeps both (warmFork).
type replicaRead struct {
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
// with the ask ids each holds, from live's fragment and tree. The caller arms the note last
// (arm). The weak listing lets reads reach only the rendering state of the document they hold, and
// live holds the note and the observers, so the state is collected with the room.
func (s *Service) keepRendering(room string, live *crdt.Doc, log *crdt.UpdateLog, loaded *replicaRendering, tree *pmdoc.Node, renderErr error) *roomRendering {
	rendering := &roomRendering{room: room, log: log, paths: &s.renderPaths, hooks: &s.commitHooks, logger: s.logger}
	fragment := live.GetXmlFragment(fragmentName)
	rendering.resident.fragment = fragment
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
		var blocks []roomBlock
		fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
			node, _ := child.(crdt.SharedType)
			blocks = append(blocks, roomBlock{node: node, id: blockIDOf(view, node)})
			return true
		})
		rendering.blocks = blocks
		if loaded != nil {
			rendering.asks = asksOfTree(view, blocks, tree)
		}
	})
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
	if rendering := s.renderingOf(live); rendering != nil && rendering.resident.fragment != nil {
		return rendering.resident.fragment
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

// liveTree is the tree-only read of a resident document: it reads an owned tree inside one
// live-document read (readLive, pmdoc.ReadOwnedInView) and validates it once the read returns
// (pmdoc.ValidateReadDocument, documentSchemaError), so a room outside the schema answers
// OutsideSchemaError and one holding an element this build cannot read answers ErrDocNewerContent.
func (s *Service) liveTree(_ string, live *crdt.Doc) (*pmdoc.Node, error) {
	var snapshot *pmdoc.Node
	var readErr error
	if err := s.readLive(live, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		snapshot, readErr = pmdoc.ReadOwnedInView(view, fragment)
	}); err != nil {
		return nil, err
	}
	if readErr == nil {
		valid, err := pmdoc.ValidateReadDocument(snapshot)
		if err == nil {
			return valid.Node(), nil
		}
		readErr = err
	}
	return nil, documentSchemaError(readErr)
}
