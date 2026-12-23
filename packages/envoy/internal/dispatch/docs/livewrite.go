package docs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// liveWrite is one transaction's writes to one document. Each operation speculates on the room
// or a private stored state and appends its update inside the transaction. Ledger.Commit applies
// and broadcasts those updates only after commit; Ledger.Discard leaves the room and browsers
// unchanged.
//
// While a liveWrite is open it holds its room's writer slot, so another transaction's joined
// operation on the same document waits for this one to be published or discarded before it
// forks: it then sees exactly the committed writes. It also holds off the room's settlement,
// which would otherwise version the room between this transaction's commit and its publish:
// none is armed while the write is open, and one already running writes no version
// (settleRoom).
//
// Locks. A transaction takes a live document's locks in one order and holds each until it
// commits, the slot until it publishes: the document owner's advisory lock (lockArtifactOwner,
// store.LockOwner: its issue's, or a project document's own artifact's; several owners sorted by
// lock key), the transaction's first lock; then the writer slot; then the copy lock
// (lockProjectCopies) where a settlement or an answer takes one; then the document's advisory lock
// (lockDocumentRoom, which the transaction's one read of the document takes with the head,
// readFork). None of these is a row lock, so none gives the transaction a transaction id. The
// owner row itself is locked only by a write - the events' lockEventOwner, `for no key update`,
// when the transaction appends, or an update of the row - always under the owner's advisory lock,
// so no other Dispatch writer holds it then. A joined read, which waits for the slot but writes
// nothing, takes the owner lock alone. Postgres cannot see a wait for the slot, which is in
// memory. Every transaction that waits for or holds it holds the owner lock first, so a
// transaction waiting for the slot waits only for a committed write's publish, which takes no
// database lock; and it holds no document lock while it waits, so a failed room's eviction, whose
// compaction takes that lock, is never held up by a waiter. Durable writers outside a transaction
// (ygo's persistence worker, compaction) take the document lock and then only the foreign-key
// share lock on the owner row, which neither the owner's advisory lock nor the append's `for no
// key update` blocks.
//
// A failed room. Its eviction flushes and compacts the document under the advisory lock, so a
// transaction never waits for it (awaitRoomRecovery): an operation that meets a failed room
// fails with ErrServiceUnavailable, and the transaction rolls back. A write whose room fails
// after it opened fails at its next append; its advisory lock, held from its read, holds off any
// eviction until it ends (recordLiveOperation): its slot is on the failed room, which neither the
// reloaded room's settlement nor its next writer sees.
//
// The write's actor, who made its content changes, is credited to the room once the transaction
// commits (Ledger.Commit), never while it may still roll back.
type liveWrite struct {
	artifactID string
	state      *roomState
	// ownerClosed is whether the read beside the document owner's lock, which this transaction
	// took and holds (joinLiveWrite, lockArtifactOwner), said its issue is closed. The fork read
	// refuses a write on a closed issue by it (readFork, allowWriteInject), and a comment's anchor
	// on a closed issue forks cold for it (closedIssueCommentMark, readFork): the room's updates a
	// warm fork would store ahead of its own are what the append gate refuses on a closed issue
	// (gateAppend, appendBrowser). Every write reads the owner as it opens (joinLiveWrite).
	ownerClosed bool
	// deletes is the document's delete count read under the advisory lock readFork holds until
	// this transaction ends. Every later room lookup rejects an instance from before that count.
	deletes int64
	// clientID authors every item the transaction writes, inside the speculation each of its
	// operations runs (speculateOperation). It is drawn before the first speculation that
	// writes, and drawn again where the read point already holds it, so no operation writes
	// under a client the document it speculates on knows.
	clientID crdt.ClientID
	// private is the document a cold write's operations speculate on: the stored history it
	// decoded, which no room of this process holds (coldFork, reseatRebuilt). A warm write has
	// none and speculates on the room's own document (writeDocument).
	private *crdt.Doc
	// prevalidated is the cold table check's decoded state, read before the document lock.
	// coldFork reuses it only while its full stamp still matches under that lock.
	prevalidated *LoadedDocument
	// opened says the write has taken its read point (readFork). The point may move until the
	// first read or operation uses it; later operations keep that state.
	opened bool
	// pointInside says the write's first speculation at its read point has run, the first once
	// opened is set, which is where the read point's pending delete ranges and parked bytes were
	// read: the one read of them that takes no lock of the room's (speculateOperation). A
	// speculation before the write's read - a conditional edit's table-anchor prevalidation
	// (prevalidateLiveOperations) - sets none of them, since the room it reads is not yet the
	// read point's.
	pointInside bool
	// pointRead fixes the point once a read or operation has used it, including one that made
	// no update. conditional fixes it before a guarded edit opens, so taking a newer point
	// cannot change the precondition's verdict.
	pointRead   bool
	conditional bool
	// point is the room the transaction's read of the document found, at an exact commit position
	// (Service.readPoint): its cursor, the durable version the fork's basis stands at, which
	// gates each append of the write (heldThrough), and seq, the room's updates the fork holds,
	// which the write stores ahead of its own (Ledger.flushThrough). The write's state excludes
	// room commits after that read (readFork). A cold write has the zero point: no room behind it,
	// no update to store, and no cursor to gate its appends (coldFork, appendingCursor). forkSeq
	// is the room's credit sequence just before the read: each in-flight credit observed by then
	// is for a change the fork holds. forkHold is which durable updates that room instance held
	// (roomHold). A version of the write takes out the credits through forkSeq (captureAuthors),
	// an upload's both (uploadCapture). cold says fork was built from the stored document
	// (coldFork).
	point    roomPoint
	forkSeq  uint64
	forkHold *roomHold
	cold     bool
	// rebuilt says the transaction replaced the document's stored history (rebuildUpload,
	// reseatRebuilt), whose fresh history is updates from rebuiltAt on: the store this
	// transaction reads still holds the replaced history until it commits, so writeStoredState
	// starts from an empty document, not from the store.
	rebuilt   bool
	rebuiltAt int
	updates   [][]byte
	// writesFragment says an operation recorded in updates wrote the document's fragment
	// (applyLive), and not the marks map alone (applyMargin). A write that wrote the marks map
	// alone leaves its room no shadow (newShadow).
	writesFragment bool
	// renderings are, one for each of updates and index for index, what the room's commit note
	// may take in place of rendering the room after that update (publishedRendering): the
	// operation's own rendering of the fork it left, for an operation whose fork was read warm,
	// and the zero value, which vouches for nothing, for one read cold and for a margin write.
	// They go with updates (finishLiveWrite).
	renderings []publishedRendering
	// versions are the doc_updates versions updates were appended at, one each. flushed is the
	// room updates the write's transaction stored ahead of its own appends (Ledger.flushThrough),
	// nil while it has stored none: the room holds them already, so they are never published, but
	// they are this transaction's appends all the same (withOwnAppends).
	versions []persistence.Version
	flushed  *RoomFlush
	// shadow is the shadow the write's commit left its room (newShadow), until its publish ends:
	// the publish of its last update names it, so the drain that hands that update over closes
	// its window (reachShadow).
	shadow *roomShadow
	// tree and markdown are the document as this transaction's latest operation left it,
	// rendered once for the version its transaction may write - by applyLive, or by a margin
	// write (applyMargin) that found none kept - and offsets each identified block's byte range
	// in markdown from that same render. A later margin write, which leaves the fragment they
	// describe as it was, reuses those three rather than rendering again. They go with the fork
	// when an operation that changed it fails (applyLive), so while tree is set markdown is also
	// the rendering of the fork as the transaction's next operation finds it: that operation takes
	// it as its rendering before it applies, known without rendering the fork again (applyLive).
	// layout is what applyLive's warm render recorded of markdown's top-level blocks, which the
	// next operation splices its own blocks into rather than rendering the document again
	// (spliceWritten), and nil where no such render made markdown: a cold fork's render, and a
	// margin write's, which records no layout.
	// token is the document token of tree, streamed from the transaction once that operation's
	// write landed in it (finishBatch), and "" where the operation encoded none: a version
	// write of tree stamps its row with it (renderStampOf), which an agent edit's sparse tree
	// can be given no other way - its untouched blocks hold none of their content, so no encode
	// of that tree answers a token.
	tree     *pmdoc.Node
	markdown string
	offsets  []pmdoc.BlockOffset
	layout   *pmdoc.Layout
	token    string
	// versionState is the Yjs state tree is the rendering of (versionState), read inside the
	// speculation of the operation that recorded tree, so a version written of this rendering
	// records it with no read of the document of its own (captureWrite, Ledger.queueVersionState).
	// It goes with tree.
	versionState *versionState
	// batch is what the agent edit running now already computed of the document its change left
	// (batchResult), which the operation recording it takes rather than computing again. It is
	// the operation's own: each operation starts with none (openLiveOperation) and takes it
	// where it records (operationRendering).
	batch *batchResult
	// pointRendering is the rendering of the state the write's read point stands at: the room's
	// own rendering of that very position (readFork says when that is exact), and for a cold
	// write the one its load made. It is nil where nothing vouches for one - a room holding no
	// rendering - and the operation then renders the document whole. It holds no copy of the
	// document: a warm write shares the room's own strings.
	pointRendering *layoutRendering
	// totals is the parser totals a stored version holds of the rendering the write's next batch
	// starts from, read before that batch's speculation (loadHeldTotals), with the markdown they
	// are the totals of, and nil where none was read or none is stored. batchLayout is the
	// layout that batch read its verdicts from (heldBatchLayout): the held one, holding totals
	// and the blocks it measured, which the operation's growth weigh and stored verdict take as
	// the layout of the document the batch started from (beforeLayoutOf). owedIndex says a batch
	// of the write met a rendering no version stored totals of, whose block index the write's
	// version then pays as an owed one (measureOwedIndexTotals, indexDocument), counted once.
	// totalsCause is the cause the held rendering's load gave for holding no totals
	// (layoutRendering.totalsCause), and totalsMeasured says a batch of the write measured every
	// block for that cause, counted once.
	totals         *heldTotals
	batchLayout    *pmdoc.Layout
	owedIndex      bool
	totalsCause    string
	totalsMeasured bool
	// forkRead is what the write's read of the document found of the room at the position it
	// read (readFork, forkReadMark), zero for a read no room stood behind: a cold write's,
	// which no room's state went into. It stays as that read left it, since the read point
	// never moves.
	forkRead forkReadMark
	// parked is what the room held parked at the read point, encoded as one update inside the
	// first speculation (crdt.Transaction.EncodePendingAsUpdateV1) and nil where nothing was
	// parked. The shadow's rebuild applies it to reach the state the write was made on
	// (roomShadow.rebuilt), in proportion to what is parked and not to the document.
	parked []byte
	// anchorsTree is the tree the transaction's anchors were last refreshed against, so the
	// version write does not refresh the same tree's anchors a second time.
	anchorsTree *pmdoc.Node
	// readTree is the document as the transaction's read of it found it, the tree its first
	// operation started from (applyLiveOperation), nil until one ran: the tree a version of the
	// write compares with the block index for the room's removals no settlement holds
	// (roomReadTree, holdRoomRemovals), since what the transaction's own operations took out is
	// theirs to hold or refuse (answerDroppedAnsweredAsks). It outlives a fork an operation
	// abandons (releaseFork), since the transaction's later versions still compare against it, and
	// goes when the write ends (finishLiveWrite).
	readTree *pmdoc.Node
	// credits are the authors of the transaction's content changes no version the transaction
	// wrote lists (Ledger.recordVersion takes out each author a version lists), and creditedBy the
	// append that recorded each one's latest change, which its pending row names; actor made the
	// latest content change, and is nil while the transaction has made none. A server lifecycle
	// write (WriteIssueAskStates, withLifecycleWrite) is no edit, so it leaves credits, creditedBy
	// and actor as they were (applyLive).
	// addedAskBlockIDs is every ask block id a readable operation of this transaction introduced,
	// over its own before/after trees (applyLive), credited to actor at commit (Ledger.creditRooms,
	// registerAskAuthors) rather than guessed from whichever update's observer happens to render
	// this write's publish first. renamedAskBlockIDs is every id one of those
	// operations' own block-id repair re-minted (registerStampedAskBlocks), excluded from
	// addedAskBlockIDs: a rename is never a genuinely new block, whether or not an author could be
	// carried forward for it, and must not be claimed for this write's actor just because
	// applyLive's own before/after diff cannot otherwise tell a rename from an insertion.
	// carriedAskAuthors is the author carried forward (registerStampedAskBlocks,
	// roomState.carriedAskAuthors) for each id in renamedAskBlockIDs that has one, credited at
	// commit the same way (Ledger.creditRooms, roomState.registerCarriedAskAuthors) rather than
	// written into the room's own bookkeeping as soon as the stamp runs: a write refused after the
	// stamp but before commit (growth, a later validation failure) must not leave the room
	// holding a trace of it. liveOperation.abandon, which applyLive and applyMargin both defer,
	// clears all three maps whenever its one operation changed the fork but was never recorded, or
	// panicked - the same guard that drops the fork's rendering - so a growth-refused edit's own
	// stamp never reaches Ledger.creditRooms. It runs per operation, so it does not distinguish
	// this operation's own stamp from an earlier, already-recorded one's on the same liveWrite; no
	// production caller invokes ApplyOps or ReplaceText more than once per Join (every api/ call
	// site joins once per request), so two calls never share one liveWrite today, and a future
	// one that did would need its own guard.
	credits    map[string]model.Actor
	creditedBy map[string]persistence.Version
	actor      *model.Actor
	// creditSeq is the room's credit sequence this write's latest content operation took
	// (roomState.creditSeq), 0 while it has made none: the one ordering that compares its own
	// edits with the browser edits the room observed beside them (latestEditSource).
	creditSeq          uint64
	addedAskBlockIDs   map[string]struct{}
	renamedAskBlockIDs map[string]struct{}
	carriedAskAuthors  map[string]model.Actor
	// loss records what this write's latest batch of operations inserted, so a merge with the
	// room's concurrent changes can be told from a clean one (see lossCheck). A later operation
	// of the same transaction that inserts nothing an operation claims - an accept's margin
	// projection, an anchor refresh - leaves the earlier batch's record in place.
	loss *lossCheck
	// lost names the operations whose text the room did not hold once this write was published,
	// and lostVerdict says the check ran at all: a publish that failed, or a room holding a tree
	// too deep to read, reaches no verdict, which is reported as undetermined rather than as
	// survival.
	lost        []int
	lostVerdict bool
	done        chan struct{}
	finished    bool
	// What one agent edit of this write cost, which its publish logs (logAgentEdit):
	// agentEdit says a batch of an agent's edit changed the document on this write
	// (noteAgentEdit), and the counts below are that edit's, taken from its start
	// (startAgentEdit). wholeWork counts the whole reads and whole renders of the document the
	// edit made, at the very places the block-work recorder counts `whole`
	// (testhooks_block_work.go), and wholeCauses holds the cause of each, once each in the order
	// they were made; forkTreeReads counts the trees read off the fork, beside the service-wide
	// count (forkTreeCounts.read). They are kept here rather than on the recorder so a server,
	// which records no block work, holds them all the same.
	agentEdit bool
	// roomResident says a room of this process held the document when the write read it, read
	// where that read looks the room up (readFork, coldFork) and not from the path the write
	// then took, so a resident room whose catch-up left it behind - a write that forks the store
	// with a room resident - cannot pass for an absent one.
	roomResident  bool
	wholeWork     int
	wholeCauses   []string
	forkTreeReads uint64
	// loadWhole says a cold write's load has been counted, as one whole row holding both its
	// read and its render (countWholeLoad), so neither is counted again where it runs;
	// loadCounted says that read has run, so the reads its operations make afterwards are their
	// own work (wholeCause).
	loadWhole   bool
	loadCounted bool
	// scope is this write's registration on the goroutine that opened it, which says the whole
	// renders made inside pmdoc for it are its own (enterBlockWork).
	scope *blockWorkScope
	// touched is every top-level block the write's recorded operations changed, inserted or
	// deleted, and touchedChildren whether any of them changed the fragment's own children: the
	// blocks the version's rendering holds from the write's own state rather than from the room
	// (operationRendering's splice), which is what a commit of the room since the read point
	// collides with (Service.refuseStoredStateConflict). They grow as each operation records
	// (recordLiveOperation), so an operation that was refused leaves nothing in them.
	touched         map[string]struct{}
	touchedChildren bool
	// registration is the record the rooms of this document add their commits to while this
	// write is open (liveWriteRegistration), made with the write (openLiveWrite) and never
	// replaced: the room the write reads holds it from its read point (registerLiveWrite), a
	// room that loads or replaces that one under the write holds it from its load
	// (keepRendering), and the write takes it off the room it stands on when it ends
	// (endWriteRegistration). It counts the commits since the write's latest read point alone.
	registration *liveWriteRegistration
	// storedState is the write's read point with its own updates applied, built once from the
	// store, the room's updates its transaction stored or the room still holds queued, the work
	// the room held parked at the read point and the write's updates (Service.writeStoredState).
	// A later operation runs on it where the room has committed since the read point.
	// It is nil while the write's operations still run on the room's own document.
	storedState *crdt.Doc
	// storedStateCause names the commit kinds that sent this write to its stored state.
	storedStateCause string
	// replayed is where the write's last abandon rebuild stands in updates: the updates before
	// it use the default apply and retry pending work; later updates leave parked work as
	// their local operations left it (applyWriteUpdates). It is 0 when no operation abandoned,
	// so every update then preserves its pending work (liveOperation.abandon).
	replayed int
	// spec is what the speculation of the write's latest recorded operation read of the state it
	// left (speculation): the state vector of the read point with the write's own updates, which
	// is the state its decode check weighs and its version is made on (ReadPointClockForTest).
	spec speculation
	// noRenderingCause is the cause a whole render is counted with while the write holds no
	// rendering to splice into and the read point vouches for none: set where an abandon's
	// replay dropped them (wholeCauseAbandonReplay, abandoned), and cleared as the next
	// operation records a rendering of its own (recordLiveOperation).
	noRenderingCause string
}

// forkReadMark records a room read's instance, commit position and whether it held no pending
// delete range. warmPoint captures the instance and position; speculateOperation reads the
// pending-range flag inside the first speculation at that point. The zero mark, used by a cold
// write, vouches for no room. roomRendering.publishedOn accepts only its own instance's mark.
type forkReadMark struct {
	roomPoint
	noPendingDeletes bool
}

// warm says the mark is a warm fork read's: a room instance stood behind the read.
func (m forkReadMark) warm() bool {
	return m.cursor != nil
}

// liveWriteOrigin tags the room transaction that applies a committed live write, so the room's
// update observer credits it to no one: Ledger.Commit credited it when its transaction
// committed, and registered the ask ids it introduced before this write's publish could reach any
// observer (Ledger.creditRooms, registerAskAuthors). It carries the write's
// persistence-suppression slot, which that observer finishes (onLoadDocument). It must remain
// non-zero sized because ygo compares origins by interface equality.
//
// It also carries what lets the room's commit note classify the commit without rendering the
// room (roomRendering.publishedOn): rendering, the operation's own rendering of the state the
// update leaves, which the note takes out of the origin whether or not it takes it, so no
// markdown outlives the commit.
type liveWriteOrigin struct {
	slot      *suppressSlot
	rendering publishedRendering
	// shadow is the write's shadow on the publish of its last update, nil on the others
	// (reachShadow).
	shadow *roomShadow
}

// publishedRendering is one operation's rendering of the fork it left, kept for the room's commit
// note (roomRendering.publishedOn): rendered, the markdown, block offsets and layout of the same
// render (layoutRendering), nil for a cold operation and for a margin write (applyMargin); the
// embedded forkReadMark, what the operation's own fork read found of the room; and forkVector, the
// fork's state vector once the operation ran on it. The note takes the rendering only where the
// room's state after the commit is the fork's, which the mark and the vector prove. The zero value,
// a cold operation's, vouches for nothing, since a cold fork was read from the store and no room's
// state went into it.
type publishedRendering struct {
	forkReadMark
	rendered   *layoutRendering
	forkVector crdt.StateVector
}

// joinedLiveWrite is the calling transaction's open write to artifactID, if it has one.
func joinedLiveWrite(ctx context.Context, artifactID string) *liveWrite {
	return ledgerFrom(ctx).liveWriteFor(artifactID)
}

// joinLiveWrite returns the transaction's write to artifactID. When the transaction has no write
// to it yet, it first has every other process holding a room of the document make that room's
// updates durable (flushOtherRooms), then takes the document owner's lock, refuses a failed room,
// and then takes the writer slot (see liveWrite). The read beside that lock says whether the
// document's issue is closed, which the write keeps (liveWrite.ownerClosed) for its fork read: a
// comment's anchor on a closed issue forks cold (closedIssueCommentMark, readFork). It also says
// whether the document is retired (artifactOwner.Retired), which takes no new text
// (RetireDocument): such a write is refused with a RetiredDocumentError (retiredWriteRefusal)
// before it takes the writer slot.
func (s *Service) joinLiveWrite(ctx context.Context, ledger *Ledger, artifactID string) (*liveWrite, error) {
	if write := ledger.liveWriteFor(artifactID); write != nil {
		return write, nil
	}
	// The flush runs before any lock of the document's: a per-document gate that orders this
	// process's writers goes ahead of it, never after the owner row or the advisory lock.
	if err := s.flushOtherRooms(ctx, ledger, artifactID); err != nil {
		return nil, err
	}
	owner, open, err := lockArtifactOwner(ctx, ledger.tx, artifactID)
	if err != nil {
		return nil, err
	}
	if err := s.retiredWriteRefusal(ctx, ledger.tx, artifactID, owner); err != nil {
		return nil, err
	}
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		return nil, err
	}
	write, err := s.openLiveWrite(ctx, ledger, artifactID)
	if err != nil {
		return nil, err
	}
	write.ownerClosed = !open
	return write, nil
}

// openLiveWrite takes artifactID's writer slot for the transaction, first waiting for the
// transaction holding it, if one does. A room a close has reserved because its stored history was
// replaced under it (reserveRoomCloseLocked) gives its slot to no one: a write admitted then would be
// forgotten with the room's state, and the room that replaces it would load knowing nothing of the
// write. The transaction does not wait for that close, whose persistence flush takes the
// document's advisory lock (awaitRoomRecovery says why no transaction waits for such work): it
// fails with ErrServiceUnavailable, as on a failed room, and its caller retries once the room has
// reloaded.
//
// Taking the slot moves the room's generation, which ends a settlement already running or about to
// run: one whose timer fired whose settleRoomWithin has not yet read the generation, or one past
// that read whose supersession check or reload (reloadReplacedRoom) then meets the moved
// generation and writes nothing. The write takes that settlement over (settleDeferred), as it takes
// over an armed timer it stops, and finishing it arms the settlement again, whether or not the write
// changed anything: a write that changed nothing publishes no update whose observer would arm one.
// A settlement that got past its supersession check before the write opened commits its own work,
// and the one the write arms then finds nothing new.
//
// A retirement of the room a late departure's settlement loaded that has reserved the record
// (roomState.retiring) gives the slot to no one until ygo's close of that room has returned: the
// write waits for it (awaitRetirement), and forks from the room the close was refused, or from the
// store once it closed, never from a room the close then takes away under it.
func (s *Service) openLiveWrite(ctx context.Context, ledger *Ledger, artifactID string) (*liveWrite, error) {
	write := &liveWrite{
		artifactID: artifactID, clientID: crdt.NewClientID(), done: make(chan struct{}),
		// The record the rooms of this document add their commits to while the write is open,
		// made with the write and never replaced, so a room that loads under the write reads it
		// off the writer slot under the record's own lock (keepRendering, liveWriteRegistration).
		// It counts nothing until a room holds it (registerLiveWrite).
		registration: &liveWriteRegistration{touched: map[string]blockTouch{}},
	}
	for {
		state := s.lockState(artifactID)
		if state.reloading {
			s.unlockState(artifactID, state)
			s.log().Warn("dispatch: refuse a write on a document room closing on a replaced stored history", "room", artifactID)
			return nil, fmt.Errorf("%w: room %s", errRoomReloading, artifactID)
		}
		if retiring := state.retiring; retiring != nil {
			s.unlockState(artifactID, state)
			if err := s.awaitRetirement(ctx, artifactID, retiring); err != nil {
				return nil, err
			}
			continue
		}
		if state.liveWriter == nil {
			state.liveWriter = write
			state.roomGeneration = s.nextRoomGeneration()
			// A writer takes up a room a late departure's settlement loaded: the room stays once
			// that settlement has ended (retireSettlementRoom). A load of that room that has not
			// taken the record yet sets no mark while this write holds the slot (onLoadDocument),
			// so the room is taken up whichever of the two comes first.
			state.warmed = nil
			// The take-over runs whatever the record already says, so it always stops an
			// armed timer: `settleDeferred || takeOver…` would skip the call on a record
			// that already defers one, and leave a timer to fire under this write.
			took := s.takeOverSettlementLocked(state)
			state.settleDeferred = state.settleDeferred || took
			s.unlockState(artifactID, state)
			write.state = state
			break
		}
		done := state.liveWriter.done
		s.unlockState(artifactID, state)
		select {
		case <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	// The write is registered on the goroutine opening it, which is the one its operations, its
	// commit and its publish run on, so a whole render made for it inside pmdoc is counted on it
	// (enterBlockWork).
	s.enterBlockWork(write)
	ledger.addLiveWrite(write)
	return write, nil
}

// awaitLiveWriter waits until no other transaction holds artifactID's writer slot, so a read
// joined to a transaction sees every write committed before it.
func (s *Service) awaitLiveWriter(ctx context.Context, artifactID string) error {
	for {
		state := s.lockExistingState(artifactID)
		if state == nil {
			return nil
		}
		writer := state.liveWriter
		s.unlockState(artifactID, state)
		if writer == nil {
			return nil
		}
		select {
		case <-writer.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// writeDocument is the document write's operations speculate on: for a warm write the room's own
// document, which each speculation leaves byte-identical (speculateOperation), for a cold write
// the private document it decoded from the store (coldFork), and for either the write's stored
// state where the room no longer holds what the write stands on (operationDocument). The write
// reads the room once, at its first operation (readFork), and every operation after that runs
// against the read point that read found, with the write's own updates as the speculation's
// priors, so each operation, and the version the transaction writes, is made on exactly the
// state its appends follow in the store: the room's updates through the read point, which the
// write stores ahead of its own (Ledger.flushThrough), then its own. A browser edit the room
// commits after the read reaches the write at its publish, and a version at the settlement that
// follows.
//
// A room behind the durable head is read from the store, by the same cold path. The other
// envoy-dispatch process appended what this room's catch-up has not taken in yet, so a write made
// on this room's document would be refused at its append (the gate's derived rule in
// appendUpdateTxClass) and the agent's edit would answer 503; the stored document holds every
// update, so the write is made on that instead and succeeds against the current text. Which room
// that is has to be read exactly, under the document's advisory lock (roomBehindHead): a healthy
// room judged behind is read from a store that holds less of the document than the room does.
// Uploads and conditional edits hold that lock from before this read until they commit
// (ReplaceText, ApplyOps), so for them the head this compares against is the head their append
// meets from the first read on.
//
// afterForkRead runs here, once for each operation that takes the document, however it was come
// by: the write's one read of the room or the store, or the read point its earlier operations
// ran against. A caller that wants the window after the read alone takes the first call (onFirst
// in the tests).
//
// A joined read fixes the point before entering here (joinRead); an operation may still take
// the room's current point before its speculation reads anything (changeDocument).
func (s *Service) writeDocument(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	if err := s.openWrite(ctx, write); err != nil {
		return nil, err
	}
	doc, err := s.changeDocument(ctx, write)
	if err != nil {
		return nil, err
	}
	if s.afterForkRead == nil && s.checkRendering == nil {
		return doc, nil
	}
	// The service's own test seams run on the read: one reads the state this write stands on
	// (render_reuse_test.go's shadow), and one lands a browser's commit in the room
	// (storedorder_test.go's edits after the fork read). A commit landed there is one this
	// operation must meet, so the document is answered again once they have run - the same
	// answer where they changed nothing, since the write keeps the state it has taken.
	if s.afterForkRead != nil {
		s.afterForkRead(write.artifactID)
	}
	if s.checkRendering != nil {
		s.checkRendering("fork", write)
	}
	return s.changeDocument(ctx, write)
}

// openWrite takes write's read point where it has none: the one read of the room or the store
// its operations and its version all run against (readFork). A finished write is released.
func (s *Service) openWrite(ctx context.Context, write *liveWrite) error {
	if write.finished {
		return errForkReleased
	}
	if !write.opened {
		if err := s.readFork(ctx, write); err != nil {
			return err
		}
		write.opened = true
	}
	return nil
}

// errForkReleased refuses a write to a document whose transaction's fork is gone and cannot be
// built again: the write has ended, or an operation abandoned the fork after the transaction had
// appended and the room has committed since the transaction read it, so the state its appends were
// made on is no longer anywhere to be read. It is ErrServiceUnavailable, which is what it is for a
// caller - this transaction cannot serve the write, and the retry that follows reads the room
// afresh - rather than the 500 an error that maps to no status becomes.
var errForkReleased = fmt.Errorf("%w: the transaction can no longer write this document: the write has ended, or an operation failed after it changed the document and the document has changed since", ErrServiceUnavailable)

// readFork is a transaction's one read of write's document. It first takes the document's
// advisory lock with the head (headUnderDocumentLock), which the transaction then holds until it
// ends, as every durable writer of the document takes it before it appends: no append of this
// process or another lands between this read and the transaction's commit, so the head read here
// is the one every append of the transaction meets, and the room's cursor beside it is exact - a
// writer of this process advances it inside that lock, after the commit that raised the head, and
// what this transaction stored of the room itself is folded in (roomBehindHead,
// transactionCursor). The lock assigns the transaction no transaction id (pg_advisory_xact_lock),
// and the head counts the appends the transaction has queued for its write phase, which the table
// does not hold yet (transactionHead). Only the room's own durable writers wait for the lock -
// its persistence, a settlement - never a browser's keystroke, which the room applies without it.
//
// A document no room holds is read from the store (coldFork), which is the one document such a
// write speculates on. So is one whose room stands behind the head: the other envoy-dispatch
// process appended what this room's catch-up has not taken in yet, so a write made on the room's
// document would be refused at its append (the gate's derived rule, gateAppend) and the agent's
// edit would answer 503, while the stored document holds every update. Otherwise the room's own
// document is the one the write speculates on, at an exact commit position (warmPoint).
//
// And so is the write of a comment's anchor on a closed issue (closedIssueCommentMark): a warm
// read point is one the room's own not-yet-stored updates stand at, which the transaction must
// store ahead of its append (warmPoint, recordLiveOperation), and the gate refuses a browser
// update of a room that took it more than closeMargin after the close (gateAppend,
// appendBrowser) - on a process whose listener has not heard the close yet, the room keeps
// taking keystrokes, and one of them would turn the comment this issue takes into a 409. The
// room is about to be closed for its issue over that very refusal (refuseClosedIssueAppend), and
// the mark belongs on the text the store holds, so this write reads the store and stores nothing
// of the room. Its update still reaches the resident room at its publish (publishLiveWrite), so
// the anchor is visible to everyone in it.
//
// A room whose instance holds an update the store never will (the gate refused it, or ygo logged
// it unobserved) or that outlived the document's delete is stale too (residentRoomAt). It can hold
// browser updates the gate will never store, even after a restore clears the deleted mark. The
// write reads the store rather than building on those updates.
func (s *Service) readFork(ctx context.Context, write *liveWrite) error {
	tx, _ := txFromContext(ctx)
	// What the room's Apply checks before it serves an injection: the document is not shutting
	// down or being rebuilt, its room has not failed, and its issue is open, as the read beside the
	// owner's lock this write holds found it (joinLiveWrite) and as the room's own record has it.
	if err := s.allowWriteInject(ctx, websocket.InjectInfo{Room: write.artifactID, Op: websocket.OpApply}, !write.ownerClosed); err != nil {
		return fmt.Errorf("%w: %w", websocket.ErrInjectRefused, err)
	}
	head, deletes, err := headUnderDocumentLock(ctx, tx, write.artifactID)
	if err != nil {
		return err
	}
	write.deletes = deletes
	// Do not wait for catchUpRoom here while holding the document lock and the
	// transaction's shared-pool connection. The follower takes instance.catchUp
	// before acquiring a shared-pool connection in readCatchUp. If the pool is
	// occupied by this transaction and writers waiting for its owner lock, waiting
	// for that mutex closes a cycle: transaction -> catchUp -> pool -> transaction.
	// holdOpen's TryRLock avoids the close-gate/document-lock cycle, but does not
	// break this pool cycle. The cold load uses the separate document-load pool.
	live, warm := s.roomToForkFrom(ctx, write, head, deletes)
	write.roomResident = live != nil
	if warm {
		return s.warmPoint(write, live)
	}
	return s.coldFork(ctx, write, head, deletes)
}

// roomToForkFrom also retains a valid room the write cannot build on: a cold write registers
// against its later commits, so another operation cannot miss a concurrent change
// (takeColdFork). A stale instance is absent through residentRoomAt instead: no part of the
// write may use browser state that the document's deletion or an append refusal excluded.
func (s *Service) roomToForkFrom(ctx context.Context, write *liveWrite, head, deletes int64) (live *crdt.Doc, warm bool) {
	live = s.residentRoomAt(write.artifactID, deletes)
	warm = live != nil && !closedIssueCommentMark(ctx, write) && !s.roomBehindHead(ctx, write.artifactID, live, head)
	return live, warm
}

// closedIssueCommentMark is whether write is a comment's anchor on a closed issue: the read
// beside the owner's lock the transaction took says the issue is closed (joinLiveWrite,
// liveWrite.ownerClosed), and ctx is one of that comment's anchor operations (commentMarkAnchor,
// the same test the version and the mark read make, closedIssueCommentAnchor) - the reject of the
// pending suggestion of a comment its author is deleting among them
// (RejectDeletedCommentSuggestion), which runs under the mark the delete made and takes that
// suggestion's text out of a closed issue's document with the comment's body. It is the write
// that forks cold there (readFork says why), and it needs no read of its own for the issue: the
// owner's answer is already in hand.
// The other write a closed issue's document takes, the ask states its issue's lifecycle writes
// (WriteIssueAskStates), forks as every write does: its asks are the room's business, and the
// close that makes them writes them before it stamps closed_at.
func closedIssueCommentMark(ctx context.Context, write *liveWrite) bool {
	return write.ownerClosed && commentMarkAnchor(ctx)
}

// roomBehindHead reports whether live, the room resident for a document, stands behind head, the
// document's durable head read under its advisory lock (headUnderDocumentLock): an update the
// other process appended that this room's catch-up has not taken in yet. Under that lock no other
// write of this process sits between its commit and its cursor advance, so a difference from the
// cursor this transaction sees (below) is the answer, not a reader landing in that window. A room
// that kept no cursor is not judged behind: nothing says it is.
//
// The head counts what this transaction has stored of the room itself and not yet committed: the
// run an earlier operation of it flushed (Ledger.flushThrough - a version's capture, a snapshot)
// is the room's own, advancing the instance's cursor only at the commit. So the cursor compared is
// the one the transaction sees, with its flush's versions folded in (transactionCursor,
// RoomFlush.heldThrough), as its appends' gate compares it (appendingCursor). Compared bare, a
// room whose update a batch still lingered over when the transaction's snapshot stored it reads as
// behind, and the write forks the committed store, which holds neither that update nor anything
// after it.
//
// Why a false verdict would matter. It sends the write down the cold path, which reads the stored
// document - and the store of a room still writing is behind the room by whatever its persistence
// worker has not appended yet. A version prefix of that need not be a state the document ever held:
// an update whose deletes landed without the inserts they replaced leaves a tree with no block in
// it at all, which every write starting from it refuses (ErrDocOutsideSchema). A room truly behind
// the head forks from that same store, which its own browsers' appends still reach (the gate
// admits them, appendBrowser), so the cold path costs it the same exposure for the moment until
// its catch-up lands; a warm fork from a room missing the other process's rows would instead be
// refused at its append.
func (s *Service) roomBehindHead(ctx context.Context, room string, live *crdt.Doc, head int64) bool {
	cursor := s.cursorOf(live)
	if cursor == nil {
		return false
	}
	return transactionCursor(ctx, room, cursor).heldThrough() != head
}

// warmPoint is readFork's read point in live, the room resident for write's document: the room
// at an exact commit position (atPoint), every update through which the write stores ahead of
// its own (Ledger.flushThrough). It copies nothing - the write's operations speculate on the
// room's own document (writeDocument) - and it holds no pointer to the room's rendering state
// beyond the read.
//
// It records on write what that read found of the room (pointRead): the room instance and the
// position it stands at (forkRead), and the room's rendering of that very state, which the
// write's first operation starts from, nil where nothing vouches for one - the room holds no
// rendering - and the operation then renders the document whole. Whether the room held a pending
// delete range there is read inside the first speculation, the one read of it that takes no lock
// of the room's (speculateOperation, forkReadMark.noPendingDeletes). The room's commit note may
// take this write's operations' renderings in place of rendering the room after them where the
// room's state is the write's (publishedRendering, roomRendering.publishedOn), which the mark
// leads its proof with.
func (s *Service) warmPoint(write *liveWrite, live *crdt.Doc) error {
	write.prevalidated = nil
	seq := write.state.creditSeq.Load()
	state := s.renderingOf(live)
	var held *layoutRendering
	point, read, settles, err := s.atPoint(write.artifactID, live, func(at roomPoint, _ *crdt.ApplyView) {
		if state != nil {
			held = state.rendering
			// The write registers on the room's state under the write lock this read holds, so
			// every commit from here on is one its later operations know about
			// (liveWriteRegistration).
			state.registerLiveWrite(write.registration, at.seq)
		}
		if hook := s.commitHooks.afterForkPointPosition.Load(); hook != nil {
			(*hook)(write.artifactID)
		}
	})
	if settles {
		s.scheduleSettle(write.artifactID)
	}
	if err != nil {
		return err
	}
	// The instance once, rather than its hold and its cursor looked up one after the other: the
	// two are halves of one *roomInstance, and a room evicted between the lookups would leave the
	// write a hold from the gone instance beside a nil cursor, a split the gate is not written
	// for. A write whose room is gone keeps neither, and stores none of its updates.
	var hold *roomHold
	point.cursor = nil
	if instance := s.instanceOf(live); instance != nil {
		hold, point.cursor = &instance.hold, &instance.cursor
	}
	write.point, write.forkSeq, write.forkHold, write.cold = point, seq, hold, false
	write.forkRead, write.pointRendering = read.mark, held
	return nil
}

// coldFork reads the stored document when no valid resident room can supply the read point.
// Its operations speculate on that private document without loading a second room.
// A room found after the store read takes the write instead, unless it is stale, behind the
// durable head, or belongs to a closed issue whose comment mark must leave pending updates
// alone (roomToForkFrom).
//
// What an upload's version takes out (uploadCapture) is what this read held: the stored updates
// through the head it loaded (forkHold), and no in-flight credit (forkSeq 0), since a credit no
// room holds is a browser edit whose append may not have reached the store this read loaded.
func (s *Service) coldFork(ctx context.Context, write *liveWrite, head, deletes int64) error {
	// A conditional table check already decoded a state before this lock was
	// taken. Its version alone is insufficient after a prune and re-append:
	// compare the row identity too, using this transaction's connection.
	prior := write.prevalidated
	write.prevalidated = nil
	if prior != nil {
		tx, _ := txFromContext(ctx)
		stamp, err := readDocumentStamp(ctx, tx, write.artifactID)
		if err != nil {
			return err
		}
		if stamp == prior.Stamp {
			live, warm := s.roomToForkFrom(ctx, write, head, deletes)
			if warm {
				write.roomResident = true
				return s.warmPoint(write, live)
			}
			return s.takeColdFork(ctx, write, prior.Doc, persistence.Version(stamp.Version), live)
		}
	}
	loaded, err := s.persistence.Load(ctx, write.artifactID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		s.failRoom(write.artifactID, err)
		if errors.Is(err, ErrDocumentUnloadable) {
			// A history that does not even merge (mergedThrough) is the one a decode refuses
			// below: the state a rebuild repairs, which every retry meets again, and not a fault
			// of the server. Its writer answers it as it answers that decode, so a close, reopen or
			// repair writing every document of an issue goes on without this one
			// (writeDocumentAskStates) whatever number of stored updates the history holds.
			return err
		}
		return fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	live, warm := s.roomToForkFrom(ctx, write, head, deletes)
	if warm {
		loaded.Update = nil
		// A room loaded while the store was read: the write takes it, and its log line says a
		// room held the document (liveWrite.roomResident).
		write.roomResident = true
		return s.warmPoint(write, live)
	}
	// The one decode of a stored history a cold write makes (the recorder's `loaded`).
	currentBlockWork().loadedState(blockWorkColdLoad)
	private, err := buildFork(write.clientID, loaded.Update)
	loaded.Update = nil
	if err != nil {
		// A room's load of the same history would fail it, as loadTree does.
		s.failRoom(write.artifactID, fmt.Errorf("decode live document: %w", err))
		return fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	return s.takeColdFork(ctx, write, private, loaded.Version, live)
}

// takeColdFork records the decoded state shared by a cold load and a cold
// prevalidation whose stamp still matches. A room that opened before readFork
// took its lock was selected there instead; one opening later meets the usual
// cold-to-warm registration guards.
func (s *Service) takeColdFork(ctx context.Context, write *liveWrite, private *crdt.Doc, version persistence.Version, live *crdt.Doc) error {
	write.clientID = private.ClientID()
	// The zero point: no cursor, so no gate. The gate is about a room (gateAppend), and
	// this write holds none. Its update is a Yjs update, which commutes with whatever its room
	// takes before the publish, and the room that loads after its publish reads the store, which
	// by then holds both. A private cursor at the head this read loaded would refuse the write
	// for an append that is no concern of its own - a browser opening the document behind this
	// read and typing into it (TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits) - and the
	// agent's edit would answer 503 for a conflict Yjs resolves.
	write.private, write.point, write.forkSeq, write.cold = private, roomPoint{}, 0, true
	// A cold read was made on the store, with no room behind it, so nothing vouches for the
	// room's rendering of it and no room's state went into it: its operations' renderings are
	// never taken (publishedRendering).
	write.forkRead = forkReadMark{}
	write.forkHold = &roomHold{loaded: int64(version)}
	// A room resident behind this read - one standing behind the head, which this read forked the
	// store past, and the room a closed issue's comment mark leaves alone (readFork) - holds none
	// of the state this write stands on, so its commits count against the write's later
	// operations, as those of a room that loads under the write do (liveWriteRegistration). The
	// registration is written inside a read of the room's document, which the commit note cannot
	// run inside.
	if live != nil {
		if rendering := s.renderingOf(live); rendering != nil {
			live.View(func(*crdt.ApplyView) { rendering.registerLiveWrite(write.registration, rendering.seq) })
		}
	}
	// The load is one whole row of the recorder, its read of the document it decoded and the one
	// render it makes of that same document together (countWholeLoad): what follows them on this
	// write is its operations' own work.
	countWholeLoad(write)
	write.pointRendering = s.loadRendering(ctx, write)
	return nil
}

// loadRendering is the one render a cold write's load makes of the document it decoded, the read
// point's rendering its first operation starts from: the read of that document and the render of
// it, as a room's own load makes them (onLoadDocument), counted with the load's one row and not
// again (countWholeLoad). A document outside the Proof schema renders none, and the write's
// first operation answers that refusal from its own read. The rendering holds the totals a room's
// load would take for it, read in the write's transaction (roomTotalsOf); a read that fails leaves
// it none, and the edit reads them itself or owes them (loadHeldTotals).
func (s *Service) loadRendering(ctx context.Context, write *liveWrite) *layoutRendering {
	countWholeRead("treeOfUnshared")
	valid, err := treeOfUnshared(write.private)
	if err != nil {
		return nil
	}
	done := wholeRenderAt("layoutRenderingOf", write.loadCause())
	defer done()
	rendering, err := layoutRenderingOf(valid.Node())
	if err != nil {
		return nil
	}
	var refused []int
	var failures []error
	write.private.GetXmlFragment(fragmentName).EachChild(func(index int, child crdt.XMLNode) bool {
		if refusal := transactionRefused(child); refusal != nil {
			refused = append(refused, index)
			failures = append(failures, refusal.err)
		}
		return true
	})
	rendering.layout = rendering.layout.WithTransactionReaderRefusals(refused, failures)
	if tx, joined := txFromContext(ctx); joined {
		withTotals, err := roomTotalsOf(ctx, tx, write.artifactID, write.private, valid.Node(), rendering)
		if err != nil {
			s.log().Warn("dispatch: a cold write loaded without its rendering's stored totals", "room", write.artifactID, "error", LoggedError(err))
		}
		rendering = withTotals
	}
	return rendering
}

// reseatRebuilt seats write on the history its transaction has just stored in place of the one
// it read (rebuildUpload, RebuildTx): seed, that history's one update, decoded under a client of
// its own, since every client of the replaced history is retired. It sets every field coldFork
// sets, as a cold read of the seed would: no room behind it, so no read point, no mark and no
// in-flight credit. The hold stays what the transaction's read held, the replaced history
// through its head, which is what the upload's version takes out of the pending authors
// (uploadCapture). The seed is the next of write's updates once the operation records it, so
// rebuiltAt is that index: the write's later speculations take the updates from there as their
// priors, the seed holding everything before it.
func (w *liveWrite) reseatRebuilt(seed []byte) (*crdt.Doc, error) {
	// The seed is a stored history too - the one this transaction wrote in place of the history
	// it read - and the write reads it as a cold write reads the store.
	currentBlockWork().loadedState(blockWorkColdLoad)
	private, err := buildFork(crdt.NewClientID(), seed)
	if err != nil {
		return nil, fmt.Errorf("decode rebuilt document: %w", err)
	}
	w.clientID = private.ClientID()
	w.private, w.point, w.forkSeq, w.cold = private, roomPoint{}, 0, true
	w.forkRead, w.pointRendering = forkReadMark{}, nil
	w.rebuilt, w.rebuiltAt = true, len(w.updates)
	return private, nil
}

// forkOptions is what a write's private document is built with: client, whose items the write's
// own speculations author, and the options every copy of a room's document takes
// (newDocumentCopy). Only a decode of a stored state builds one (buildFork): a warm write
// copies nothing and speculates on the room's own document (writeDocument).
func forkOptions(client crdt.ClientID) []crdt.DocOption {
	return documentCopyOptions(maxUpdateItems, crdt.WithClientID(client))
}

// buildFork is the private document of a write to a document no room holds, decoded from state,
// an encoded document state whose items client authors: the stored history a cold write read
// (coldFork) or the seed a rebuild wrote (reseatRebuilt). It decodes through decodeStoredState,
// so a refusal of a stored history reads as a room's load of the same history would log it.
func buildFork(client crdt.ClientID, state []byte) (*crdt.Doc, error) {
	fork := crdt.New(forkOptions(client)...)
	if len(state) == 0 {
		return fork, nil
	}
	if err := decodeStoredState(fork, state); err != nil {
		return nil, err
	}
	return fork, nil
}

// heldThrough is the durable version the document this write's operations run on holds every
// update through, which gates each of its appends (gateAppend, appendDerived): the cursor of the
// room instance its fork was read from, with the versions this transaction has appended itself
// folded in (withOwnAppends). Only appendingCursor reads it, which hands the gate no cursor at
// all for a cold write (coldFork).
func (w *liveWrite) heldThrough() int64 {
	return w.withOwnAppends(w.point.cursor.heldThrough())
}

// droppedRefusal is the mark of the room instance this write's fork was read from
// (roomCursor.refusalDropped), which the gate reads for each of its appends. A cold write has no
// instance and is not gated.
func (w *liveWrite) droppedRefusal() bool {
	return w.point.cursor.droppedRefusal()
}

// outlivedDelete is whether the document has been deleted since the room instance this write's
// fork was read from loaded (roomCursor.outlivedDelete). A cold write has no instance and is not
// gated.
func (w *liveWrite) outlivedDelete(deletes int64) bool {
	return w.point.cursor.outlivedDelete(deletes)
}

// withOwnAppends folds into base, the version the document a write is made on stands at, the
// versions this transaction has appended itself - its own rows and the room updates it stored
// ahead of them (Ledger.flushThrough): they are in its fork, and in no room's cursor until the
// write commits, so every head read inside its transaction counts them and no cursor does. An
// accept writes its text change and its margin projection as two appends of one transaction, so
// without this the second would find the head one past the fork and be refused. The room updates
// the transaction flushed are its appends too, interleaved with its own by version
// (RoomFlush.appended).
func (w *liveWrite) withOwnAppends(base int64) int64 {
	return foldAppended(base, w.flushed.appended(w.versions))
}

// rendering is the write's rendering of the state its operations left - its tree, markdown and
// offsets - and whether it has one. The rendering goes whenever an operation that changed the
// document fails (abandon, releaseFork), and an operation that changes it records the rendering
// of what it left or drops it, so while the rendering is set it describes the write's state as
// it stands, and a margin write (applyMargin) or a read joined to the write's transaction takes
// it in place of reading that state again. The tree is the write's own, which the transaction's
// next operation and its version still use, so a caller only reads it.
func (w *liveWrite) rendering() (renderedTree, bool) {
	if w.tree == nil {
		return renderedTree{}, false
	}
	return renderedTree{tree: w.tree, markdown: w.markdown, offsets: w.offsets, layout: w.layout, token: w.token, state: w.versionState}, true
}

// spliceInto is the rendering an operation of this write splices its own blocks into: the one
// the operation before it left, and the read point's own where it is the write's first
// (pointRendering). It is nil where nothing vouches for one, where the operation renders the
// document whole instead, counted with the cause answered beside it: the write's own where an
// abandon's replay dropped the rendering (wholeCauseAbandonReplay), and otherwise that nothing
// vouches for one at all (wholeCauseNoRendering).
//
// An operation that recorded a rendering with no layout of its own - a cold operation, which is
// offered to no room and so renders without one (writtenRendering) - leaves the write a
// rendering nothing can splice into, and the read point's own describes the document as it
// stood before that operation. So a write holding a tree splices into that tree's own rendering
// or into none at all: the read point's is taken only by the write's first operation.
func (w *liveWrite) spliceInto() (*layoutRendering, string) {
	if w.tree != nil {
		if w.layout == nil {
			return nil, wholeCauseNoRendering
		}
		return layoutRenderingWith(w.markdown, w.offsets, w.layout), ""
	}
	if w.pointRendering != nil {
		return w.pointRendering, ""
	}
	if w.noRenderingCause != "" {
		return nil, w.noRenderingCause
	}
	return nil, wholeCauseNoRendering
}

// ReadRendering is the markdown of artifactID as this transaction's write read it - the rendering
// of the state its read point stands at (pointRendering), the room's own string, which nothing
// copies - with that markdown's SHA-256, and false where the transaction holds no such rendering.
// A reader of a stored version whose bytes those may be (api's namedVersionDiff, which reads the
// version before the one this transaction names) asks the table for the version's sum and
// takes this markdown where the sums are one, rather than reading a document's worth of text
// the transaction already holds.
func (l *Ledger) ReadRendering(artifactID string) (string, [sha256.Size]byte, bool) {
	write := l.liveWriteFor(artifactID)
	if write == nil || write.pointRendering == nil {
		return "", [sha256.Size]byte{}, false
	}
	markdown := write.pointRendering.markdown
	return markdown, markdownSHA256(markdown), true
}

// batchResult is what an agent edit's batch already computed of the document it left, for the
// operation that records it to take rather than computing it again (finishBatch,
// operationRendering): tree, the document the batch left, which says the result is that
// operation's own; rendered, the rendering its blocks spliced into the one the write held, nil
// where the splice declined; cause, what it declined for, which the whole render that follows
// is counted with; and token, the document token the batch's own verdict encoded of tree, which
// the version's render stamp takes in place of encoding it again (renderStampOf).
type batchResult struct {
	tree     *pmdoc.Node
	rendered *renderedTree
	cause    string
	token    string
}

// keepBatchResult records what the batch running now computed, for its operation to take
// (takeBatchResult).
func (w *liveWrite) keepBatchResult(result *batchResult) {
	w.batch = result
}

// takeBatchResult is what the batch of the operation running now computed of tree, the document
// its change left, cleared as it is taken: a result of another tree is no result of this
// operation's and is dropped with it.
func (w *liveWrite) takeBatchResult(tree *pmdoc.Node) batchResult {
	held := w.batch
	w.batch = nil
	if held == nil || held.tree != tree {
		return batchResult{}
	}
	return *held
}

// releaseFork drops the rendering the write holds of the state its operations left, which serves
// the transaction's operations alone. What makes each reuse of a rendering exact (applyLive) is
// that it describes that state, so an operation that changed the document and was not recorded
// takes the rendering with it: the next operation renders, or takes a rendering vouched for
// afresh. A write can outlive its transaction: its context holds the ledger, and a pooled pgx
// connection retains the context of the queries it last served. Dropping the rendering prevents
// that retained context from keeping a heavy document tree beside the room.
func (w *liveWrite) releaseFork() {
	w.tree, w.markdown, w.offsets, w.layout, w.anchorsTree, w.versionState = nil, "", nil, nil, nil, nil
}

// abandoned records where liveOperation.abandon left an unrecorded change.
//
// A write with no recorded update discards its read point and everything learned only from
// that point, so its next operation reads the room or store afresh (readFork). A write with
// recorded updates keeps them and records the abandon boundary. Its next operation runs on
// writeStoredState: updates before the boundary retry pending work, and later updates preserve
// what their local operations left, under the client the replay takes (applyWriteUpdates).
// Any stored state built before this boundary is discarded and built again.
//
// The rendering the write holds of its recorded state stands or goes by what the read point held
// parked and by whether the change panicked: where the read point held pending work, the replay
// of the updates before the boundary retries it and can change what those updates leave, and a
// panicked change can have left the state holding a change no update carries (abandon), so
// nothing vouches for the rebuilt state's rendering. The write drops that rendering,
// its read-point rendering and offsets, so the next operation renders the rebuilt state whole
// with wholeCauseAbandonReplay. Otherwise replay rebuilds the state the held rendering
// describes, and that rendering stands.
func (w *liveWrite) abandoned(panicked bool) {
	if len(w.updates) == 0 {
		w.opened, w.pointInside = false, false
		w.point, w.forkRead, w.forkSeq, w.forkHold = roomPoint{}, forkReadMark{}, 0, nil
		w.private, w.pointRendering, w.parked, w.storedState = nil, nil, nil, nil
		w.releaseFork()
		return
	}
	w.replayed, w.storedState = len(w.updates), nil
	if panicked || len(w.parked) > 0 {
		w.pointRendering, w.noRenderingCause = nil, wholeCauseAbandonReplay
		w.releaseFork()
	}
}

// joinRead joins a read of artifactID to the calling transaction, as joinLiveWrite joins a write.
// With a write of its own open it returns the fork holding that write. Otherwise, for a caller in
// a transaction, it takes the document owner's lock and waits until no other transaction's write
// to artifactID is open on this process, then returns nil: what the caller reads next includes
// every committed write, the head it reads next (readStoredHeadAndDeletes) included. Outside a transaction
// it takes nothing and returns nil. It never waits for a room's catch-up: a read of a room behind
// the stored head reads the store instead (heldTree, docTree).
func (s *Service) joinRead(ctx context.Context, artifactID string) (*crdt.Doc, error) {
	if write := joinedLiveWrite(ctx, artifactID); write != nil {
		write.pointRead = true
		return s.writeDocument(ctx, write)
	}
	if tx, joined := txFromContext(ctx); joined {
		if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
			return nil, err
		}
		return nil, s.awaitLiveWriter(ctx, artifactID)
	}
	return nil, nil
}

// docTree is the tree of the document the caller sees: the transaction's fork's when there is one
// (joinRead), otherwise the live room's, which it loads, read as of one moment (liveTree): the
// room's peers and the service write the room while a walk reads it. It is older than neither the
// stored head read before the room (readStoredHeadAndDeletes) nor the room itself: a room behind that head,
// one another process wrote past and whose catch-up has not landed, is read as the stored document
// merged with the updates only that room holds (storedWithUpdates), so the read holds both the
// other process's committed write and the keystroke whose append is still in flight, and waits for
// no catch-up. Inside a write transaction the tree may be the write's own rendering of
// the fork (reuseRendering), which every caller - VerifyMark, BlockForQuote, SuggestionKind,
// prevalidateLiveOperations, currentToken and an ApplyOps with no operation - only reads, and
// which a caller must never change.
func (s *Service) docTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	fork, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if fork != nil {
		write := joinedLiveWrite(ctx, artifactID)
		if rendering, reused := s.reuseRendering(write, "docTree"); reused {
			return rendering.tree, nil
		}
		valid, err := s.readForkTree(ctx, write)
		return valid.Node(), err
	}
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	var tree *pmdoc.Node
	var treeErr error
	var unstored []byte
	behind, stale := false, false
	err = s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		// The room the Apply found, or loaded, is read through the one door: a stale instance is
		// absent, and the stored document is what the read answers (residentRoomAt).
		if s.closeStaleRoom(artifactID, s.instanceOf(doc), deletes) {
			stale = true
			return
		}
		if !s.roomHoldsHead(doc, head) {
			behind = true
			unstored, treeErr = s.unstoredShare(artifactID, doc)
			return
		}
		tree, treeErr = s.liveTree(doc)
	})
	if treeErr != nil {
		return nil, treeErr
	}
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return nil, err
	}
	if stale {
		return s.storedTree(ctx, artifactID)
	}
	if behind {
		return s.storedWithUpdates(ctx, artifactID, unstored)
	}
	return tree, nil
}

// readForkTree is the whole tree of the state write's transaction stands at, read for a read
// joined to that transaction (docTree, heldTree, captureWrite) and counted (forkTreeCounts.read).
// The write holds no document of its own, so the read runs inside a speculation on the document
// its operations speculate on, with the write's own updates as priors (readWriteState): the
// state the write's operations left, which no standing document holds.
//
// Nothing else reads or writes that state while the read runs - the speculation holds the
// document's write lock - so the tree is read without ygo's ToDelta, the condition
// pmdoc.ReadInTransaction states. The tree it hands back is validated once (pmdoc.ValidDocument),
// so the renders and reads that follow do not validate it again; its Node is the very tree the
// reader made, which this transaction's write may keep (liveWrite.tree, anchorsTree), and a tree
// outside the Proof schema is the document's own refusal, as treeOf makes it.
//
// It is a whole read of the document and a read of the write's state, and is counted as both on
// the write running on this goroutine, whose log line reports them (countForkTreeRead).
func (s *Service) readForkTree(ctx context.Context, write *liveWrite) (pmdoc.ValidDocument, error) {
	s.forkTrees.read.Add(1)
	countForkTreeRead("ReadInTransaction")
	return s.readWriteState(ctx, write)
}

// reuseRendering is write's rendering of the state its operations left, when it has one
// (liveWrite.rendering), for the margin write (applyMargin) or the read joined to write's
// transaction at site at, which takes it in place of reading that state. Each reuse is counted
// (forkTreeCounts.renderingReused) and handed to the test hook (checkRendering).
func (s *Service) reuseRendering(write *liveWrite, at string) (renderedTree, bool) {
	rendering, ok := write.rendering()
	if !ok {
		return renderedTree{}, false
	}
	s.forkTrees.renderingReused.Add(1)
	if s.checkRendering != nil {
		s.checkRendering(at, write)
	}
	return rendering, true
}

// creditLiveWrite records whom a joined content change is credited to once its transaction
// commits: its actor alone, as a service mutation that reaches the room directly is credited
// (creditContentChange). A browser connected to the room made none of it, and no version the
// transaction wrote before holds it.
//
// It also takes the room's next credit sequence, so this operation is ordered against the browser
// edits the room observes while the transaction is open: a browser edit that lands after it is
// the later one, and names the person the notice carries (latestEditSource).
func (s *Service) creditLiveWrite(write *liveWrite, actor model.Actor) {
	if write.credits == nil {
		write.credits = make(map[string]model.Actor)
		write.creditedBy = make(map[string]persistence.Version)
	}
	mergeAuthor(write.credits, actor)
	key := actorKey(actor)
	write.creditedBy[key] = write.versions[len(write.versions)-1]
	write.actor = new(actor)
	if write.state != nil {
		// creditSeq is atomic, so taking this operation's number needs no room lock; the capture
		// that compares it with the in-flight credits holds state.mu (captureAuthors).
		write.creditSeq = write.state.creditSeq.Add(1)
	}
}

// publishLiveWrite applies write's updates to the room one operation at a time, in the order
// they were made, as a room transaction and a broadcast each. A browser editor then receives
// them as it would have received the operations themselves: an accepted suggestion's text
// change before the margin projection that closes it, never both in one update. Each update
// travels with its operation's rendering (liveWrite.renderings), which the room's update observer
// may take in place of rendering the room after it.
//
// It publishes only into a room this process holds, resident or loading (roomHeld): a write to a
// document no room holds here - a cold write (coldFork) - loads none, which would hold the
// document in memory with no reader in it. Its committed rows reach whatever
// room loads next, from the store, and every other process's room through its catch-up
// (roomCatchUps). The settlement the room's update observer would have armed for the published
// update is armed here instead (scheduleSettle; the write's slot defers it to finishLiveWrite), so
// the write is versioned a settle delay on, as a published one is; that settlement loads the room
// it settles, and so does Shutdown's when a shutdown stops the armed timer (settleRoomWithin's
// mayLoad). A closed issue's document loads its room the same way: the warm-up's load carries the
// service's own mark (withOwnerVerified), which allowInject admits, and the settlement saves the
// write as it saves any closed issue's document (settleRoomWithin). A load already under way when
// the write committed was told of the write's versions before the commit (Ledger.takeRoomCursors)
// and is listed by ygo from before its read of the store, so it is found here and published into:
// Server.Apply waits for its load. A room that retires between this check and the publish's
// Apply is loaded again by that Apply, from a store that holds the write, and idles out like any
// room a write loads.
//
// A room that cannot take an update is failed - but not one that refused the publish because it
// had already failed (ErrServiceUnavailable). By the time such a refusal is handled the recovery
// may have finished and registered a replacement room, which holds this write: its append
// committed. Failing that room by name would fail a healthy replacement for the predecessor's
// error, and every write to the document until it recovered again would be refused.
func (s *Service) publishLiveWrite(write *liveWrite) {
	defer s.finishLiveWrite(write)
	// The line an agent's committed edit leaves, written once the publish is done so it reports
	// every whole read and render the edit made, the room's own work on the published update
	// among them. It runs before finishLiveWrite, which this defer was registered after.
	defer s.logAgentEdit(write)
	s.hooks.parkLiveWrite(s.logger, write.artifactID, PauseAfterCommit)
	defer s.closeShadow(write)
	// Registered after closeShadow, so it runs before it: every class of the shadow's window
	// the flushes have not measured is measured here, once the drain of the write's last
	// update has closed that window, and the write's prefix goes with the last of them
	// (measureWindow).
	defer s.measureWindow(write)
	if s.beforePublish != nil {
		s.beforePublish(write)
	}
	// The write no longer needs its rendering. Its shadow keeps the update prefix, not a
	// document copy, and rebuilds the state it measures only where a later commit needs it.
	// A publish into no held room arms settlement without loading a room for the write.
	write.releaseFork()
	if !s.roomHeld(write.artifactID) {
		if len(write.updates) > 0 {
			s.scheduleSettle(write.artifactID)
		}
		s.recordPublishedLoss(write)
		return
	}
	for index, update := range write.updates {
		var shadow *roomShadow
		if index == len(write.updates)-1 {
			shadow = write.shadow
		}
		err := s.publishLiveUpdate(write.artifactID, update, write.versions[index], write.renderings[index], shadow)
		if err == nil {
			continue
		}
		s.log().Error("dispatch: publish committed live document write", "room", write.artifactID, "error", err)
		if s.afterPublishRefused != nil {
			s.afterPublishRefused(write.artifactID)
		}
		if !errors.Is(err, ErrServiceUnavailable) {
			s.failRoom(write.artifactID, err)
		}
		return
	}
	s.recordPublishedLoss(write)
}

// publishLiveUpdate applies one committed update to the room and broadcasts it. It reads nothing
// from the shared pool: the transaction that wrote the update checked the document's owner and
// held its row until it committed, so the injections are owner-verified. Other transactions'
// writes to the document hold pooled connections while they wait for this write's slot, so a
// publish that asked the shared pool for the issue state could wait on them for good.
//
// The update is already durable, so the room's persistence must not append it again: the
// suppression slot the publish queues is finished by the room's own update observer, with the
// bytes ygo's persistence observer is handed next (onLoadDocument), never after Apply returns, so
// the room's worker never waits on it for the rest of this Apply. No close retires the room's
// worker under this Apply: ygo refuses a close while a caller is inside the room (roomServer).
//
// The origin carries rendering, the operation's own rendering of what the update leaves, which the
// room's commit note takes where the room's state is the fork's (roomRendering.publishedOn). An
// update the room already held is no commit: ygo notes and logs nothing for it, so there is
// nothing to classify. shadow, on the write's last update, is the shadow whose window the
// update's drain closes.
func (s *Service) publishLiveUpdate(room string, update []byte, version persistence.Version, rendering publishedRendering, shadow *roomShadow) error {
	ctx := withOwnerVerified(context.Background())
	slot := s.prepareSuppressedPersistence(room)
	origin := &liveWriteOrigin{slot: slot, rendering: rendering, shadow: shadow}
	recorded, err := s.applyCaptured(ctx, room, origin, func(doc *crdt.Doc) error {
		instance := s.instanceOf(doc)
		if instance != nil {
			instance.hold.add(int64(version))
			// The room takes the update this version is stored at, here, where it reaches the
			// room's document: the write appended it outside the room, so nothing else advances
			// this instance's cursor for it, and a room left behind by its own committed write
			// would be refused everything until it reloaded.
			advanceRoomCursor(&instance.cursor, version)
		}
		return crdt.ApplyUpdateV1(doc, update, origin)
	})
	if err != nil {
		s.cancelSuppressedPersistence(room, slot)
		return fmt.Errorf("apply committed live document write: %w", err)
	}
	if len(recorded) == 0 {
		s.cancelSuppressedPersistence(room, slot)
		return nil
	}
	applied, err := mergeUpdates(recorded)
	if err != nil {
		s.cancelSuppressedPersistence(room, slot)
		return fmt.Errorf("merge committed live document write: %w", err)
	}
	if err := s.srv.BroadcastUpdate(ctx, room, applied); err != nil {
		// A room the publish's Apply left, and a close retired before this broadcast, has no peer
		// left to tell.
		if errors.Is(err, websocket.ErrRoomNotFound) {
			return nil
		}
		// Connected browsers did not receive the write the room now holds; failing the room
		// closes them, and they sync the durable document when they reconnect.
		return fmt.Errorf("broadcast committed live document write: %w", err)
	}
	return nil
}

// finishLiveWrite releases write's room: its writer slot, and the settlement it suppressed, which
// is armed again when opening the write took one over (takeOverSettlementLocked) or a settlement
// was asked for while it was open. It drops the operation rendering, read-point rendering,
// private document, parked bytes, updates and readTree, keeping the verdict LostOps reads.
// The ledger can outlive the request in a pooled connection's context, so retaining any of
// those values would retain the document after the write ends.
func (s *Service) finishLiveWrite(write *liveWrite) {
	if write.finished {
		return
	}
	write.finished = true
	// The write is over, so nothing more a render reaches belongs to it (enterBlockWork).
	leaveBlockWork(write)
	write.releaseFork()
	// The write is over, so the room's commits are nobody's to record (liveWriteRegistration).
	s.endWriteRegistration(write)
	write.private, write.pointRendering, write.parked = nil, nil, nil
	write.prevalidated = nil
	write.storedState, write.touched = nil, nil
	write.updates, write.renderings = nil, nil
	write.shadow = nil
	write.readTree = nil
	state := write.state
	state.mu.Lock()
	state.liveWriter = nil
	if state.settleDeferred {
		state.settleDeferred = false
		s.scheduleSettleLocked(write.artifactID, state)
	}
	s.unlockState(write.artifactID, state)
	close(write.done)
}

// startAgentEdit starts the count of one agent edit on this write: an edit reports what it
// itself read and rendered, not what the operations of its transaction before it did
// (logAgentEdit).
func (w *liveWrite) startAgentEdit() {
	w.wholeWork, w.wholeCauses, w.forkTreeReads = 0, nil, 0
}

// noteAgentEdit records that an agent's edit changed the document on this write, so its publish
// logs the line that says what the edit cost (logAgentEdit). A refused edit never reaches it,
// and an edit that changed nothing commits nothing to report.
func (w *liveWrite) noteAgentEdit() {
	w.agentEdit = true
}

// countWholeWork counts one whole read or whole render of the document on this write, with the
// cause the whole path was taken for, which is reported once however many times it was taken.
// The block-work recorder counts the same work at the same places (blockWorkScope.countWhole),
// and this count is kept whether or not it records, since the log line is a server's.
func (w *liveWrite) countWholeWork(cause string) {
	w.wholeWork++
	if cause == "" || slices.Contains(w.wholeCauses, cause) {
		return
	}
	w.wholeCauses = append(w.wholeCauses, cause)
}

// wholeCause is the cause the whole work this write makes now is counted with: `load` while the
// document a cold write decoded from the store has not been read yet (loadCounted), which marks
// that read as the load's own work, already counted with it (countWholeLoad); and none
// afterwards, where the work is the write's own.
func (w *liveWrite) wholeCause() string {
	if w.loadCounted {
		return ""
	}
	return w.loadCause()
}

// loadCause marks the whole work of a cold write's load - the read of the document it decoded
// from the store and the render of that same document - which a caller doing one of the two
// names it with (wholeRenderAt). The load is one row of its own (countWholeLoad), so work this
// marks is counted there and not again. A warm write speculates on the room and loads nothing.
func (w *liveWrite) loadCause() string {
	if w.cold {
		return "load"
	}
	return ""
}

// logAgentEdit writes one Info line for a committed agent edit: the room it edited, whether this
// process held the document at its read point, the path taken, the whole reads and renders
// with their causes, and the reads of the write's state. It carries no document text.
// A write that made no agent edit logs nothing, and repeated publish calls log no second line.
func (s *Service) logAgentEdit(write *liveWrite) {
	if !write.agentEdit {
		return
	}
	write.agentEdit = false
	path := "warm"
	if write.cold {
		path = "cold"
	}
	fields := []any{
		"room", write.artifactID,
		"room_resident", write.roomResident,
		"path", path,
		"whole_renders", write.wholeWork,
		"fork_reads", write.forkTreeReads,
	}
	if len(write.wholeCauses) > 0 {
		fields = append(fields, "whole_causes", strings.Join(write.wholeCauses, ","))
	}
	if write.storedStateCause != "" {
		fields = append(fields, "stored_state_cause", write.storedStateCause)
	}
	s.log().Info("dispatch: agent edit", fields...)
}
