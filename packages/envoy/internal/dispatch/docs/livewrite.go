package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// liveWrite is one transaction's writes to one live document. They run on a fork of the room's
// document and are appended inside the transaction; the room applies and broadcasts them only
// once the transaction has committed (Ledger.Commit). A transaction that does not commit leaves
// the room, and every browser connected to it, as they were (Ledger.Discard).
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
	// deletes is the document's count of deletes (artifact_deletions.delete_count) the transaction's one
	// read of the document found, under the document's advisory lock the transaction holds from
	// then to its end (readFork), so no delete moves it while the write runs. The room the write
	// meets after that read, its loss check's among them, is judged by it (residentRoomAt).
	deletes int64
	// clientID authors every item the transaction writes, on fork: the document as the
	// transaction's one read of it found it, with the transaction's updates applied (forkLive). A
	// rebuilt fork authors under a new one (rebuildFork), which replaces it.
	clientID crdt.ClientID
	fork     *crdt.Doc
	// point is the room the transaction's read of the document found, at an exact commit position
	// (Service.readPoint): its cursor, the durable version the fork's basis stands at, which
	// gates each append of the write (heldThrough), and seq, the room's updates the fork holds,
	// which the write stores ahead of its own (Ledger.flushThrough). The fork never takes in what the
	// room commits after that read (forkLive). A cold fork has the zero point: no room behind it,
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
	// prepared is the document whose prepared read this write's cold fork took up (adoptPrepared),
	// nil for every other fork: a fork an operation abandons is built again from what that
	// preparation keeps (rebuildFork), never by a load of the store inside the transaction.
	prepared *preparedDocument
	// rebuilt says the transaction replaced the document's stored history (rebuildUpload,
	// reseatRebuilt), whose fresh history is updates from rebuiltAt on: the store this
	// transaction reads still holds the replaced history until it commits, so a fork built again
	// (rebuildFork) starts from an empty document, not from the store.
	rebuilt   bool
	rebuiltAt int
	updates   [][]byte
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
	// describe as it was, reuses them rather than rendering again. They go with the fork when an
	// operation that changed it fails (applyLive), so while tree is set markdown is also the
	// rendering of the fork as the transaction's next operation finds it: that operation takes it
	// as its rendering before it applies, known without rendering the fork again (applyLive).
	tree     *pmdoc.Node
	markdown string
	offsets  []pmdoc.BlockOffset
	// forkMarkdown is the fork's rendering as the transaction's read of the document left it,
	// known without rendering it: the room's rendering of the very state that read copied
	// (warmFork says when that is exact), nil when nothing vouches for it - a cold fork's, and a
	// fork rebuilt with the transaction's own writes (rebuildFork). releaseFork clears it with the
	// rest of the rendering, and applyLive takes it, once, before its operation moves the fork. It
	// shares the room's string, so it holds no copy of the document of its own.
	forkMarkdown *string
	// forkRead is what the transaction's read of the document found of the room at the position
	// it copied (warmFork, forkReadMark), zero for a fork no room stood behind: a cold fork, which
	// no room's state went into. It stays as that read left it, since the fork is never read
	// again (forkLive).
	forkRead forkReadMark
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
	// this write's publish first (LEGION-503). renamedAskBlockIDs is every id one of those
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
}

// forkReadMark is what a warm fork read found of the room it copied (forkPoint): the room instance
// (its roomCursor), the commit position the copy holds, and whether the room held no pending
// delete range there, read on the copy itself, which carries the room's pending queue. The zero
// mark, a cold fork's, vouches for nothing. The room's commit note takes a write's rendering only
// against a mark of its own instance (roomRendering.publishedOn).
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
//
// A transaction whose context carries a reservation that holds the slot (LiveWriteReservation)
// flushed and took the slot before it began, holding the owner, in this same order: its write
// takes that slot over, flushes nothing again, and takes the owner's lock, which it holds already,
// for the read beside it. A refusal from there on ends the slot with the transaction's ledger.
func (s *Service) joinLiveWrite(ctx context.Context, ledger *Ledger, artifactID string) (*liveWrite, error) {
	if write := ledger.liveWriteFor(artifactID); write != nil {
		return write, nil
	}
	reserved := reservationFor(ctx, artifactID).take(ledger)
	if reserved == nil {
		// The flush runs before any lock of the document's: a per-document gate that orders this
		// process's writers goes ahead of it, never after the owner row or the advisory lock.
		if err := s.flushOtherRooms(ctx, ledger.tx, artifactID); err != nil {
			return nil, err
		}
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
	write := reserved
	if write == nil {
		if write, err = s.openLiveWrite(ctx, ledger, artifactID); err != nil {
			return nil, err
		}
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
	write, err := s.reserveLiveWrite(ctx, artifactID, true)
	if err != nil {
		return nil, err
	}
	ledger.addLiveWrite(write)
	return write, nil
}

// reserveLiveWrite takes artifactID's writer slot as openLiveWrite does, for no ledger yet: a
// reservation (LiveWriteReservation) takes it before its transaction begins, with opened false,
// and hands it to the transaction's ledger at its first write, which opens it then (openWriter).
// A slot taken unopened moves nothing of the room's but the slot: a request the reservation
// precedes that is refused before its first document write leaves the room's generation, its
// armed settlement and its warmed mark as they were.
func (s *Service) reserveLiveWrite(ctx context.Context, artifactID string, opened bool) (*liveWrite, error) {
	write := &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID(), done: make(chan struct{})}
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
			if opened {
				s.openWriterLocked(state)
			}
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
	return write, nil
}

// openWriterLocked is what a write that holds state's slot does to the room once it opens, with
// state's lock held: it moves the room's generation and takes over the settlement (openLiveWrite
// says why), and takes up a room a late departure's settlement loaded.
func (s *Service) openWriterLocked(state *roomState) {
	state.roomGeneration = s.nextRoomGeneration()
	// A writer takes up a room a late departure's settlement loaded: the room stays once that
	// settlement has ended (retireSettlementRoom). A load of that room that has not taken the
	// record yet sets no mark while this write holds the slot (onLoadDocument), so the room is
	// taken up whichever of the two comes first.
	state.warmed = nil
	// The take-over runs whatever the record already says, so it always stops an armed timer:
	// `settleDeferred || takeOver…` would skip the call on a record that already defers one, and
	// leave a timer to fire under this write.
	took := s.takeOverSettlementLocked(state)
	state.settleDeferred = state.settleDeferred || took
}

// openWriter opens a write whose slot a reservation took unopened (reserveLiveWrite), at the
// transaction's first write to the document (LiveWriteReservation.take).
func (s *Service) openWriter(write *liveWrite) {
	state := write.state
	state.mu.Lock()
	s.openWriterLocked(state)
	s.unlockState(write.artifactID, state)
}

// awaitLiveWriter waits until no other transaction holds artifactID's writer slot, so a read
// joined to a transaction sees every write committed before it. The slot the caller's own
// reservation holds (LiveWriteReservation) is the caller's, and waits on nothing: it ends only
// with the caller's request.
func (s *Service) awaitLiveWriter(ctx context.Context, artifactID string) error {
	own := reservationFor(ctx, artifactID).held()
	for {
		state := s.lockExistingState(artifactID)
		if state == nil {
			return nil
		}
		writer := state.liveWriter
		s.unlockState(artifactID, state)
		if writer == nil || writer == own {
			return nil
		}
		select {
		case <-writer.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// forkLive returns the document a transaction's operations on write's room see: the document as
// the transaction's read of it found it (readFork), with the transaction's own writes applied.
// Every later call returns that fork as the transaction's operations left it, and takes in nothing
// the room commits after the read, so each operation of the transaction, and the version it
// writes, is made on exactly the state its appends follow in the store: the room's updates through
// the read, which the write stores ahead of its own (Ledger.flushThrough), then its own. A browser
// edit the room commits after the read reaches the write at its publish, and a version at the
// settlement that follows.
//
// A room behind the durable head is forked from the store too, by the same cold path. The other
// envoy-dispatch process appended what this room's catch-up has not taken in yet, so a write made
// on this room's document would be refused at its append (the gate's derived rule in
// appendUpdateTxClass) and the agent's edit would answer 503; the stored document holds every
// update, so the write is made on that instead and succeeds against the current text. Which room
// that is has to be read exactly, under the document's advisory lock (roomBehindHead): a healthy
// room judged behind is forked from a store that holds less of the document than the room does.
// Uploads and conditional edits hold that lock from before this read until they commit
// (ReplaceText, ApplyOps), so for them the head this compares against is the head their append
// meets from the first read on.
//
// A fork an operation abandoned (applyLive) is built again for the transaction's next operation:
// read afresh while the transaction has appended nothing of its own, since nothing it stores then
// was made on the abandoned read; otherwise rebuilt on that read exactly (rebuildFork).
//
// afterForkRead runs here, once for each operation that takes the fork, however the fork was come
// by: the transaction's one read of the room or the store, a rebuild on that read, or the fork
// the transaction's earlier operations left. A caller that wants the window after the read alone
// takes the first call (onFirst in the tests).
func (s *Service) forkLive(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	var fork *crdt.Doc
	var err error
	switch {
	case write.fork != nil:
		fork = write.fork
	case write.finished:
		return nil, errForkReleased
	case len(write.updates) == 0:
		fork, err = s.readFork(ctx, write)
	default:
		fork, err = s.rebuildFork(ctx, write)
	}
	if err != nil {
		return nil, err
	}
	if s.afterForkRead != nil {
		s.afterForkRead(write.artifactID)
	}
	if s.checkRendering != nil {
		s.checkRendering("fork", write)
	}
	return fork, nil
}

// errForkReleased refuses a write to a document whose transaction's fork is gone and cannot be
// built again: the write has ended, or an operation abandoned the fork after the transaction had
// appended and the room has committed since the transaction read it, so the state its appends were
// made on is no longer anywhere to be read. It is ErrServiceUnavailable, which is what it is for a
// caller - this transaction cannot serve the write, and the retry that follows reads the room
// afresh - rather than the 500 an error that maps to no status becomes.
var errForkReleased = fmt.Errorf("%w: the transaction can no longer write this document: the write has ended, or an operation failed after it changed the document and the document has changed since", ErrServiceUnavailable)

// rebuildFork builds write's fork again, after an operation abandoned it (applyLive), on the state
// the transaction's read found and with the transaction's own writes applied: the store's for a
// cold fork, which the advisory lock the transaction holds keeps where that read found it, and the
// room's for a warm one, taken as the fork read takes it (forkPoint, warmFork) and only while
// the room still stands at the read point, which forkPoint answers errForkReleased for, without
// cloning the room it found elsewhere.
//
// A cold fork that took up its route's prepared read (adoptPrepared) is built again from that
// read, which loads nothing inside the transaction: a copy of the base the preparation keeps once
// an attempt has needed it (preparedDocument.keepBase), as a warm fork copies its room's replica.
// Without one the attempt is stale, and its next preparation keeps the base, so the attempt
// after it meets the same abandoned operation with the base in hand.
//
// The read point's own mark stays as the fork read left it (warmFork): the room has committed
// nothing since that read, so the rebuilt fork is the room at that position with this write's
// updates, as the fork it replaces was. The room's rendering does not survive, since the fork
// holds those updates and the room does not yet.
func (s *Service) rebuildFork(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	var fork *crdt.Doc
	updates := write.updates
	switch {
	case write.rebuilt:
		// The transaction's stored history is its own rebuild's seed and what followed it; the
		// store it reads still holds the history the seed replaces (reseatRebuilt).
		fork, updates = crdt.New(forkOptions(write.clientID)...), write.updates[write.rebuiltAt:]
	case write.prepared != nil:
		base := write.prepared
		if !base.stored || base.doc == nil {
			base.keepBase = true
			return nil, base.stale("an operation abandoned the fork the transaction took up from it")
		}
		fork = base.doc.Clone(forkOptions(write.clientID)...)
	case write.cold:
		loaded, err := s.persistence.Load(ctx, write.artifactID)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
		}
		if fork, err = buildFork(write.clientID, loaded.Update); err != nil {
			return nil, fmt.Errorf("fork live document: %w", err)
		}
	default:
		live := s.srv.GetDoc(write.artifactID)
		if live == nil {
			return nil, errForkReleased
		}
		var err error
		if fork, _, _, err = s.forkPoint(write.artifactID, live, write.clientID, &write.point); err != nil {
			return nil, err
		}
	}
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(fork, update, nil); err != nil {
			return nil, fmt.Errorf("fork live document with transaction writes: %w", err)
		}
	}
	// Those updates are the write's own, so applying them - not a local transaction - advances the
	// fork's own client clock, and ygo gives a document whose own clock a non-local transaction
	// advanced a new client ID at commit, as Yjs's cleanupTransactions does. The transaction's
	// later operations author their items under that ID, which the lost-write check finds them by
	// (recordInsertedText); a batch already checked keeps the ID and clock it was recorded with.
	write.clientID = fork.ClientID()
	write.fork, write.forkMarkdown = fork, nil
	return fork, nil
}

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
// A document no room holds is forked from the store (coldFork). So is one whose room stands behind
// the head: the other envoy-dispatch process appended what this room's catch-up has not taken in
// yet, so a write made on the room's document would be refused at its append (the gate's derived
// rule, gateAppend) and the agent's edit would answer 503, while the stored document holds every
// update. Otherwise the room is read at an exact commit position (warmFork).
//
// And so is the write of a comment's anchor on a closed issue (closedIssueCommentMark): a warm
// fork is made on the room's own not-yet-stored updates, which the transaction must store ahead
// of its append (warmFork, recordLiveOperation), and the gate refuses a browser update of a room
// that took it more than closeMargin after the close (gateAppend, appendBrowser) - on a process
// whose listener has not heard the close yet, the room keeps taking keystrokes, and one of them
// would turn the comment this issue takes into a 409. The room is about to be closed for its
// issue over that very refusal (refuseClosedIssueAppend), and the mark belongs on the text the
// store holds, so this write reads the store and stores nothing of the room. Its update still
// reaches the resident room at its publish (publishLiveWrite), so the anchor is visible to
// everyone in it.
//
// So is the write to a room whose instance holds an update the store never will
// (roomCursor.refusalDropped): the gate refused it, for the document's delete or its closed issue,
// and the room closes over the refusal, or ygo logged it unobserved, and the room fails over it
// (classifyDrained). A warm fork would render the write from that update, and the gate refuses
// every append of that instance (errRoomDroppedRefusal), so the write would fail where the store
// can serve it. So is the write to a room whose instance was loaded before a delete the document
// has had since (roomCursor.outlivedDelete), which this read finds by the count of deletes it
// reads with the head, under the same lock (headUnderDocumentLock), and marks as one that dropped
// an update (Service.dropOutlivedInstance): the room may hold what its browsers typed while the
// document was deleted, which the gate refuses (ErrDocumentDeleted) whether an earlier build's
// restore has cleared the mark or not; no route of this build marks or restores a document. A
// warm fork would flush the room's queue ahead of the write, and the gate would refuse that flush,
// so the write reads the store, stores nothing of the room, and its update reaches the room at its
// publish as the comment's anchor does. This read chooses what the write is rendered from; what is
// stored is the gate's to judge, whatever this reads.
//
// Where the route prepared the document (WithPrepared), a cold fork adopts that decoded state
// after checking its full stamp under the document lock. A room found behind the head is never
// caught up here: its shared catch-up mutex can belong to a large follower apply. The attempt
// returns ErrPreparationStale and catches up outside every transaction and lock. Once it has
// asked for stored state, a retry also has a private prepared fork; small deltas apply there
// within roomAppendBatchBytes, so a busy room does not force endless retries. A transaction
// whose own queued writes replaced the history (pendingRoom) still reads those writes itself.
func (s *Service) readFork(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	tx, _ := txFromContext(ctx)
	// What the room's Apply checks before it serves an injection: the document is not shutting
	// down or being rebuilt, its room has not failed, and its issue is open, as the read beside the
	// owner's lock this write holds found it (joinLiveWrite) and as the room's own record has it.
	if err := s.allowWriteInject(ctx, websocket.InjectInfo{Room: write.artifactID, Op: websocket.OpApply}, !write.ownerClosed); err != nil {
		return nil, fmt.Errorf("%w: %w", websocket.ErrInjectRefused, err)
	}
	head, deletes, err := headUnderDocumentLock(ctx, tx, write.artifactID)
	if err != nil {
		return nil, err
	}
	write.deletes = deletes
	var prepared *preparedDocument
	if pendingRoomOf(ctx, tx, write.artifactID) == nil {
		prepared = preparedDocumentFor(ctx, write.artifactID)
	}
	if live := s.residentRoomAt(write.artifactID, deletes); live != nil && !closedIssueCommentMark(ctx, write) {
		if !s.roomBehindHead(ctx, write.artifactID, live, head) {
			// The room serves the fork; a stored document the preparation read goes now, not
			// beside the fork for the rest of the transaction.
			if prepared != nil {
				prepared.dropStored()
			}
			return s.warmFork(write, live)
		}
		if prepared != nil && !prepared.stored {
			return nil, prepared.staleUnread("its room stands behind the stored head")
		}
	}
	if prepared != nil {
		return s.adoptPrepared(ctx, tx, write, prepared)
	}
	return s.coldFork(ctx, write, head, deletes)
}

// roomToForkFrom is the lookup of the room a write's fork is taken from that coldFork makes once
// it has read the store, a room being free to load since readFork's own lookup (a browser's load
// takes no lock the write holds); readFork makes that lookup first through the same door, so that
// a prepared document tells a room behind the head from no room. It answers the room resident for
// write's document, or nil where the write forks from the store: the room is asked for through
// the one door (residentRoomAt), so a stale instance is absent here, and closed. An instance
// loaded before a delete the document has had since, which deletes - the count the write read
// under the document's lock (headUnderDocumentLock) - tells, or one that holds an update the store
// never will, is stale: a room whose load read the count before the delete and was published
// after the first lookup is dropped by the second as the one published before it is dropped by
// the first, since a warm fork of it would flush its queue or append its own update, which the
// gate refuses for the count (gateAppend), and the write would fail where the store can serve
// it. The room that stands behind head (roomBehindHead) and a comment's anchor on a closed issue
// (closedIssueCommentMark) are absent too.
func (s *Service) roomToForkFrom(ctx context.Context, write *liveWrite, head, deletes int64) *crdt.Doc {
	live := s.residentRoomAt(write.artifactID, deletes)
	if live == nil {
		return nil
	}
	if closedIssueCommentMark(ctx, write) || s.roomBehindHead(ctx, write.artifactID, live, head) {
		return nil
	}
	return live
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

// warmFork is readFork's fork of live, the room resident for write's document: the room as of an
// exact commit position (forkPoint), every update through which the write stores ahead of its
// own. The fork is cloned from live inside one live-document read (ApplyView.Clone), built with
// the same options a decode builds (forkOptions).
//
// It records on write what that read found of the room (pointRead): the room instance, the
// position it copied and whether the room held a pending delete range there (forkRead), and the
// room's rendering of that very state as the fork's (forkMarkdown), nil where nothing vouches for
// one - the room holds no rendering. Both are read inside the same live-document read as the
// clone, so the rendering is the fork's:
// the fork is that copy, the read is the transaction's first (forkLive), and no write of the
// transaction has moved it. The room's commit note may take this write's operations' renderings
// in place of rendering the room after them where the room's state is the fork's
// (publishedRendering, roomRendering.publishedOn), which the mark leads its proof with. No
// pointer to the room's rendering state outlives the read.
func (s *Service) warmFork(write *liveWrite, live *crdt.Doc) (*crdt.Doc, error) {
	seq := write.state.creditSeq.Load()
	fork, point, read, err := s.forkPoint(write.artifactID, live, write.clientID, nil)
	if err != nil {
		return nil, err
	}
	// The fork's own client ID, which is write.clientID only where the room's state holds nothing
	// of that client: a clone whose copied state already has structs of it draws a fresh one, and
	// so does a decode, whose apply of that state is a non-local transaction advancing the
	// client's own clock (crdt.Doc.Clone, buildFork; reearth/ygo#340). The transaction's
	// operations author their items under the ID its fork holds, which the lost-write check finds
	// them by (recordInsertedText).
	write.clientID = fork.ClientID()
	// The instance once, rather than its hold and its cursor looked up one after the other: the
	// two are halves of one *roomInstance, and a room evicted between the lookups would leave the
	// write a hold from the gone instance beside a nil cursor, a split the gate is not written
	// for. A write whose room is gone keeps neither, and stores none of its updates.
	var hold *roomHold
	point.cursor = nil
	if instance := s.instanceOf(live); instance != nil {
		hold, point.cursor = &instance.hold, &instance.cursor
	}
	write.fork, write.point, write.forkSeq, write.forkHold, write.cold = fork, point, seq, hold, false
	write.prepared = nil
	write.forkRead, write.forkMarkdown = read.mark, read.markdown
	return fork, nil
}

// coldFork returns the fork of a write to a document no room holds, whose room stands behind head,
// or whose room's instance holds an update the store never will (readFork): the stored document,
// which is all of it the write may build on then. It loads no room, which would hold a second copy
// of the document for as long as the write runs, and the write's publish loads none either, which
// would hold the document with no reader in it (publishLiveWrite, audit finding 11): the publish
// arms the document's settlement instead (scheduleSettle), and the room loads when that
// settlement's warm-up runs (settlement.take) or a browser opens the document, from the store,
// which after the commit holds the write. A browser's room load takes no lock the write holds
// (onLoadDocument), so a room can load while this reads the store: a room found once the read is
// done, and neither behind head nor marked, is forked from instead (warmFork), and the copy read
// from the store is dropped undecoded, so the document is never held both in a room and in a fork
// read from the store. A room that loads after that and before the publish meets the write at its
// publish, which publishes into a room this process holds, resident or still loading (roomHeld).
// A comment's anchor on a closed issue keeps the store's copy whatever room it finds
// (closedIssueCommentMark), as readFork sent it here for: a warm fork would make it store the
// room's own updates, which the gate refuses on a closed issue. So does a write to a room whose
// instance holds an update the store never will (roomCursor.refusalDropped), whose appends the
// gate refuses, and one whose instance was loaded before a delete the document has had since,
// which deletes, the count readFork read under the document's lock, tells: the lookup that finds
// it drops it (roomToForkFrom), whichever of the two lookups that is.
//
// What an upload's version takes out (uploadCapture) is what this read held: the stored updates
// through the head it loaded (forkHold), and no in-flight credit (forkSeq 0), since a credit no
// room holds is a browser edit whose append may not have reached the store this read loaded.
func (s *Service) coldFork(ctx context.Context, write *liveWrite, head, deletes int64) (*crdt.Doc, error) {
	loaded, err := s.persistence.Load(ctx, write.artifactID)
	if err != nil {
		return nil, s.storedReadFailure(write.artifactID, err, true)
	}
	if live := s.roomToForkFrom(ctx, write, head, deletes); live != nil {
		loaded.Update = nil
		return s.warmFork(write, live)
	}
	fork, err := buildFork(write.clientID, loaded.Update)
	loaded.Update = nil
	if err != nil {
		// A room's load of the same history would fail it, as loadTree does.
		s.failRoom(write.artifactID, fmt.Errorf("decode live document: %w", err))
		return nil, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	write.clientID = fork.ClientID()
	// The zero point: no cursor, so no gate. The gate is about a room (gateAppend), and
	// this write holds none. Its update is a Yjs update, which commutes with whatever its room
	// takes before the publish, and the room that loads after its publish reads the store, which
	// by then holds both. A private cursor at the head this read loaded would refuse the write
	// for an append that is no concern of its own - a browser opening the document behind this
	// read and typing into it (TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits) - and the
	// agent's edit would answer 503 for a conflict Yjs resolves.
	write.fork, write.point, write.forkSeq, write.cold = fork, roomPoint{}, 0, true
	write.prepared = nil
	// A cold fork was read from the store, with no room behind it, so nothing vouches for its
	// rendering and no room's state went into it: its operations' renderings are never taken
	// (publishedRendering).
	write.forkRead, write.forkMarkdown = forkReadMark{}, nil
	write.forkHold = &roomHold{loaded: int64(loaded.Version)}
	return fork, nil
}

// Preparing a transaction's documents. A route whose transaction writes or reads a document that
// no room of this process holds, or whose room stands behind the stored head, would load the store
// inside that transaction - a whole document's fold and decode, under its owner's lock and the
// document's own - and every other writer of the owner would wait that load out inside its own
// transaction. WithPrepared does that work first, holding no transaction and no lock: it is the
// resolve-then-lock shape (api's resolveThenLock) for document work. The transaction then checks
// what was prepared under the document's lock, as the read it replaces would have read it there,
// and takes it up (adoptPrepared, preparedStoredTree) or reports it stale
// (ErrPreparationStale), and the route prepares again, outside it, and runs its transaction again.

// ErrPreparationStale is how a transaction's read of a document its route prepared before the
// transaction began (WithPrepared) reports that what was prepared no longer stands under the
// document's lock and cannot be brought there inside the transaction: the stored history no longer
// extends the stored document the preparation read (a rebuild, a deletion, a prune, or a
// compaction that rewrote the row it was read at), more was appended since than one room batch
// stores (roomAppendBatchBytes), the room it readied has gone, or the read needs what the
// preparation did not make. It never reaches a client: the route's attempt returns it as it met
// it, having rolled its transaction back, and WithPrepared prepares again and runs the attempt
// again.
var ErrPreparationStale = errors.New("docs: the document state prepared before the transaction no longer stands")

// Preparation is what WithPrepared prepared of a route's documents before the route's transaction
// began, which that transaction's reads find on its context (preparedDocumentFor). Only the request
// goroutine that runs the route reads or writes it: its preparation runs before each attempt's
// transaction, and its uses inside that transaction, one after the other.
//
// A document a room of this process holds is read through that room, which the preparation
// catches up to the stored head outside the transaction where it stands behind it (readyRoom): a
// batch the room cannot take fails the room there, as the room's own follower fails it on the
// same rows (catchUpRoom). Every other document is read from the store and decoded
// (loadPrepared), which loads no room and fails none, and the transaction's reads take that read
// up in place of a room load or a load of the store; a read that failed is answered by the
// transaction's own read of the document, after the checks that come before it. The one room a
// preparation loads is the room a browser's marker is waited for in (awaitMark), as the
// transaction's own read of the marker loaded it, and only after an attempt passed every check
// that comes before that read.
//
// What the preparation read, and the weight of the process's admission it holds for it (admit),
// lasts until the transaction it serves ends (Ledger.endPreparation), not through what the route
// does once that transaction has committed.
type Preparation struct {
	service *Service
	// documents is nil for an inactive preparation - one requested inside a transaction or already
	// released (active) - and a map, empty for no documents, for every other.
	documents map[string]*preparedDocument
	// order holds the unique document IDs. Discovery adds IDs without taking any new lock.
	order []string
	// ledger is the transaction the preparation serves since its last preparation: the first
	// joined transaction whose read found it (preparedDocumentFor). Another transaction of the same
	// request, one that begins once the attempt's own has committed, reads unprepared.
	ledger *Ledger
	// admitted is the weight of the process's admission of prepared documents this preparation
	// holds (admit), which it gives back before it waits for more (reserve) and once the
	// transaction it serves ends (drop).
	admitted int64
	// dry says the preparation serves a dry run, which commits nothing, so a rebuild it readies is
	// made but stored by no transaction of its own (readyRebuild, readyDryRebuild).
	dry bool
}

// preparedDocument is one document of a Preparation. stored says doc, stamp and err hold a read
// of the stored document made before the transaction (loadPrepared): doc decoded from the state
// stamp names, or err, the failure that read met, which the transaction's read of the document
// answers where it would have met it unprepared (storedReadFailure). doc goes to the write whose
// fork read takes it up (adoptPrepared), which owns it from then on, or is dropped: by a fork the
// room serves instead, and when the transaction ends (Preparation.drop).
type preparedDocument struct {
	artifactID  string
	needsStored bool
	stored      bool
	doc         *crdt.Doc
	stamp       DocumentStamp
	err         error
	verify      *preparedMark
	rebuild     *preparedRebuild
	// delta is what the store holds past the stored read, read beside another document's
	// (preparedDeltaOf), kept for this document's own catch-up while its stamp is the one read.
	delta *preparedDelta
	// adopted says a fork of the transaction took the stored read up since the last preparation
	// (adoptPrepared). keepBase says an attempt needed that fork again after an operation
	// abandoned it (rebuildFork, staleUnread): from then on a fork takes up a copy of the read and
	// the read stays, the base every rebuild of the fork copies, and admission weighs it twice.
	adopted, keepBase bool
}

// preparedMark is a browser's marker a transaction's read missed (VerifyMark), which the next
// preparation waits for outside every transaction (awaitMark). commentMarks says that read was
// one of a comment's anchor operations (WithCommentMarks), so the wait reads what that read read
// - a closed issue's stored document - under the same owner-verified mark. done says the wait has
// run, so the read missing the marker again answers ErrAnchorMissing, as the wait inside the
// transaction answered once its time ran out. The wait itself answers nothing.
type preparedMark struct {
	kind         MarkKind
	id           string
	commentMarks bool
	done         bool
}

// preparedRebuild is a decode-cap rebuild a write of the transaction found it needs
// (rebuildUpload), which each next preparation readies outside every transaction (readyRebuild):
// the answer of this process and of every other live one to whether a room of the document may be
// open (cause, err), so the write's transaction waits for no process's answer, and, where none
// may, the rebuild itself, committed before the write's next attempt begins (rebuildAhead), whose
// report rebuilt holds. A dry run's preparation makes the rebuild without storing it (dry), and
// rebuilt holds the report of its attempt's write of it (writeDryRebuilds). The rebuild that takes
// it up marks the document as rebuilding for its transaction (adoptRebuild).
type preparedRebuild struct {
	ready   bool
	cause   string
	err     error
	rebuilt *RebuiltDocument
	dry     *dryRebuild
}

type preparationContextKey struct{}

// preparedDocumentFor is ctx's preparation of artifactID (WithPrepared), for a read made in the
// read phase of the transaction the preparation serves (Preparation.ledger): nil where its route
// prepared none, outside a joined transaction, once the ledger is sealed (its write phase has
// begun, or it was discarded), and in any other transaction. A document discovered under the
// locks is registered for the next preparation; it is never loaded inside this transaction.
func preparedDocumentFor(ctx context.Context, artifactID string) *preparedDocument {
	prepared, _ := ctx.Value(preparationContextKey{}).(*Preparation)
	if prepared == nil || !prepared.active() {
		return nil
	}
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.tx == nil || ledger.sealed {
		return nil
	}
	if prepared.ledger == nil {
		prepared.ledger, ledger.preparation = ledger, prepared
	} else if prepared.ledger != ledger {
		return nil
	}
	d := prepared.documents[artifactID]
	if d == nil {
		d = &preparedDocument{artifactID: artifactID}
		prepared.documents[artifactID] = d
		prepared.order = append(prepared.order, artifactID)
	}
	return d
}

// stale records need for the document's next preparation and answers ErrPreparationStale naming
// why.
func (d *preparedDocument) stale(why string) error {
	d.needsStored = true
	return fmt.Errorf("%w: document %s: %s", ErrPreparationStale, d.artifactID, why)
}

// staleUnread is stale for a read that finds no stored read prepared. Where a fork of this
// transaction took that read up already (adopted), an operation abandoned the fork and the
// transaction needs it again, so the next preparation keeps the read as the fork's base
// (keepBase), and the attempt after it does not meet this again.
func (d *preparedDocument) staleUnread(why string) error {
	if d.adopted {
		d.keepBase = true
	}
	return d.stale(why)
}

// dropStored lets go of the document's stored read, which nothing then holds.
func (d *preparedDocument) dropStored() {
	d.stored, d.doc, d.stamp, d.err, d.delta = false, nil, DocumentStamp{}, nil, nil
}

// WithPrepared runs one document-mutation transaction at a time. The attempt owns its transaction
// and must roll back and return ErrPreparationStale without answering or publishing. Preparation
// and discovery are then repeated outside its locks, with no attempt cap or new client refusal.
// Other preparation failures are reported by the existing document operation, after its guards.
// What a preparation read, and its admission, go when the transaction it served ends
// (Ledger.endPreparation), and whatever is left when attempt returns. A caller already holding a
// transaction or pooled connection gets no preparation admission.
//
// A busy legacy owner row (store.HoldRowsBusy) is retried only after the whole attempt and its
// preparation have ended. RetryHeld waits with no document resources held, then creates a fresh
// preparation. These retries have no cap and do not change the caller's context or deadline.
// A caller already holding a transaction or pooled connection gets the error back unchanged.
func (s *Service) WithPrepared(ctx context.Context, artifactIDs []string, attempt func(context.Context) error) error {
	if _, joined := txFromContext(ctx); joined || poolguard.HoldsPooledConnection(ctx) {
		return s.withPreparedOnce(ctx, artifactIDs, attempt)
	}
	_, err := store.RetryHeld(ctx, s.store.Pool, func() (struct{}, error) {
		return struct{}{}, s.withPreparedOnce(ctx, artifactIDs, attempt)
	})
	return err
}

// withPreparedOnce keeps discovery across stale-input attempts, but releases the preparation
// before returning any other error, including HoldRowsBusy, to WithPrepared.
func (s *Service) withPreparedOnce(ctx context.Context, artifactIDs []string, attempt func(context.Context) error) error {
	prepared, err := s.prepare(ctx, artifactIDs)
	if err != nil {
		return err
	}
	defer prepared.Release()
	for {
		err := attempt(prepared.Context(ctx))
		if !errors.Is(err, ErrPreparationStale) || !prepared.active() {
			return err
		}
		s.log().Debug("dispatch: prepare a transaction's documents again outside it", "error", err)
		if err := prepared.Again(ctx); err != nil {
			return err
		}
	}
}

// prepare prepares artifactIDs once, outside any transaction, for WithPrepared, which runs its
// attempt on the context the preparation gives (Preparation.Context), prepares again where that
// attempt returns ErrPreparationStale (Preparation.Again), and releases the preparation once its
// last attempt has returned (Preparation.Release). Only ctx's end is an error. A caller already
// inside a transaction, or holding a pooled connection, gets a preparation of nothing, whose
// context is the caller's own.
func (s *Service) prepare(ctx context.Context, artifactIDs []string) (*Preparation, error) {
	if _, joined := txFromContext(ctx); joined || poolguard.HoldsPooledConnection(ctx) {
		return &Preparation{service: s}, nil
	}
	prepared := s.newPreparation(artifactIDs)
	if err := prepared.Again(ctx); err != nil {
		prepared.Release()
		return nil, err
	}
	return prepared, nil
}

// newPreparation is a preparation of artifactIDs, each once, that has prepared nothing yet.
func (s *Service) newPreparation(artifactIDs []string) *Preparation {
	order := slices.Compact(slices.Sorted(slices.Values(artifactIDs)))
	documents := make(map[string]*preparedDocument, len(order))
	for _, artifactID := range order {
		documents[artifactID] = &preparedDocument{artifactID: artifactID}
	}
	return &Preparation{service: s, documents: documents, order: order}
}

// active says the preparation serves a transaction: it was not requested inside one, and it has
// not been released (Release).
func (p *Preparation) active() bool {
	return p.documents != nil
}

// Context carries preparation and discovery state for one retryable transaction. An inactive
// preparation (one requested inside a transaction or already released) leaves ctx unchanged.
func (p *Preparation) Context(ctx context.Context) context.Context {
	if !p.active() {
		return ctx
	}
	return context.WithValue(ctx, preparationContextKey{}, p)
}

// Again prepares each document, outside any transaction, as its last transaction left it asking.
// It first gives back every read and all the admission the last preparation held (drop), and it
// refuses a caller holding a transaction or a pooled connection (poolguard.ErrNestedAcquire), so none
// of its waits holds any of them. For each document it then waits out a browser's marker the last
// transaction's read missed (awaitMark) and readies a decode-cap rebuild a write of it found it
// needs (readyRebuild), whose seed is a dry run's read of the document; a document whose room
// stands ready (readyRoom) is read through it, unless an earlier attempt asked for its stored
// document; every other is read from the store (loadPrepared) under the process's admission of
// prepared documents (admit). Only ctx's end stops it.
func (p *Preparation) Again(ctx context.Context) error {
	if _, joined := txFromContext(ctx); joined || poolguard.HoldsPooledConnection(ctx) {
		return poolguard.ErrNestedAcquire
	}
	if !p.active() {
		return nil
	}
	p.ledger = nil
	p.drop()
	s := p.service
	var stored []*preparedDocument
	for _, artifactID := range p.order {
		if err := ctx.Err(); err != nil {
			return err
		}
		d := p.documents[artifactID]
		d.adopted = false
		if mark := d.verify; mark != nil && !mark.done {
			s.awaitMark(ctx, artifactID, mark)
			mark.done = true
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if d.rebuild != nil {
			s.readyRebuild(ctx, d, p.dry)
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.rebuild.dry != nil {
				continue
			}
		}
		ready := false
		if live := s.srv.GetDoc(artifactID); live != nil {
			var err error
			if ready, err = s.readyRoom(ctx, artifactID, live); err != nil {
				return err
			}
		}
		if ready && !d.needsStored {
			continue
		}
		stored = append(stored, d)
	}
	if err := p.admit(ctx, stored); err != nil {
		return err
	}
	for {
		// Each read folds through the store's own bounded row buffer, spool and fold slots
		// (LoadDocument); a stamp that moves after it is the transaction's to take up or refuse.
		if err := s.loadPreparedAll(ctx, stored); err != nil {
			return err
		}
		before := p.admitted
		// History may have grown during the folds. A larger grant drops every old document
		// before waiting, and the loop loads again under the new, re-weighed admission.
		if err := p.admit(ctx, stored); err != nil {
			return err
		}
		if p.admitted == before {
			return nil
		}
	}
}

// preparedWeightStatement is the weight the documents $1 names are admitted with once read
// (Preparation.admit): each one's stored history's bytes, at least $3, times $2, how many copies
// of its read the preparation holds.
const preparedWeightStatement = `
	select coalesce(sum(greatest(weighed.bytes, $3::bigint) * weighed.copies), 0)::bigint
	from (
		select d.copies, coalesce(sum(octet_length(u.update)), 0)::bigint as bytes
		from unnest($1::uuid[], $2::int[]) with ordinality as d(artifact_id, copies, place)
		left join doc_updates u on u.artifact_id = d.artifact_id
			and u.version >= coalesce((select f.floor from doc_history_floors f where f.artifact_id = d.artifact_id), 0)
		group by d.place, d.copies
	) weighed`

// admit reserves the preparation's weight of the process's admission of prepared documents
// (documentReads.admitPrepared) for docs, the documents it is about to read from the store: each
// one's stored history's bytes, at least preparedDocumentFloor, and twice that for one whose read
// stays as a base beside the fork that copies it (keepBase). The stored bytes are a weight, not a
// bound on the heap a decoded document holds, which is some multiple of them; how many documents
// fold at once is the fold slots' bound (foldsAtOnce), not this one. A weight that cannot be read
// reserves the whole of the admission, so a failed read cannot pass it.
func (p *Preparation) admit(ctx context.Context, docs []*preparedDocument) error {
	reads := p.service.reads
	if reads == nil || len(docs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(docs))
	copies := make([]int32, 0, len(docs))
	for _, d := range docs {
		held := int32(1)
		if d.keepBase {
			held = 2
		}
		ids, copies = append(ids, d.artifactID), append(copies, held)
	}
	rooms, err := p.service.store.Pool.Rooms()
	if err != nil {
		return p.reserve(ctx, reads.preparedBudget)
	}
	var weight int64
	if err := rooms.QueryRow(ctx, preparedWeightStatement, ids, copies, int64(preparedDocumentFloor)).Scan(&weight); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return p.reserve(ctx, reads.preparedBudget)
	}
	return p.reserve(ctx, weight)
}

// reserve holds weight of the process's admission of prepared documents for the preparation, at
// most all of it (documentReads.preparedBudget), so a preparation heavier than that is admitted
// alone rather than refused. It waits for the whole weight at once, and only once it has given
// back every read and all the admission it held (drop), so no preparation waits holding a part of
// what another one waits for.
func (p *Preparation) reserve(ctx context.Context, weight int64) error {
	reads := p.service.reads
	weight = min(weight, reads.preparedBudget)
	if weight <= p.admitted {
		return nil
	}
	p.drop()
	if err := reads.admitPrepared(ctx, weight); err != nil {
		return err
	}
	p.admitted = weight
	return nil
}

// readyRoom brings live, artifactID's resident room, to the stored head outside any transaction,
// as the transaction would otherwise do under the document's lock, catching it up through the
// shared pool as the follower does, holding no lock (catchUpRoom). It reports whether the room then
// holds the head the store stood at. It loads no room. A batch the room cannot take fails the
// room, as the follower's catch-up of the same rows fails it; a read that fails leaves the room to
// the transaction, which meets the same failure where it would have met it unprepared. Only ctx's
// end is an error.
func (s *Service) readyRoom(ctx context.Context, artifactID string, live *crdt.Doc) (bool, error) {
	head, _, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return false, ctx.Err()
	}
	if s.roomHoldsHead(live, head) {
		return true, nil
	}
	if _, err := s.catchUpRoom(ctx, s.store.Pool, artifactID, live); err != nil {
		return false, ctx.Err()
	}
	return s.srv.GetDoc(artifactID) == live && s.roomHoldsHead(live, head), nil
}

// loadPrepared reads d's stored document with no transaction open: decoded once (LoadDocument),
// which is the document a cold fork's load decodes (coldFork, buildFork), at the stamp that read
// names. A document with no stored update is an empty fork's document. A read that fails is d's
// err as the read returned it, and fails nothing yet: the transaction's read of the document
// answers it where it would have met it unprepared (storedReadFailure), after the checks that come
// before that read - a room failed here would refuse the transaction's write before its read
// (awaitRoomRecovery), where a cold fork's load is answered in its own words, and a request those
// checks refuse fails no room at all.
func (s *Service) loadPrepared(ctx context.Context, d *preparedDocument) {
	loaded, err := s.persistence.LoadDocument(ctx, d.artifactID)
	if err != nil {
		d.dropStored()
		d.stored, d.err = true, err
		return
	}
	doc := loaded.Doc
	if doc == nil {
		doc = crdt.New(forkOptions(crdt.NewClientID())...)
	}
	d.stored, d.doc, d.stamp, d.err = true, doc, loaded.Stamp, nil
}

// loadPreparedAll is loadPrepared of each of docs. Several are first read together in one snapshot
// (PgVersioned.readStoredTogether), in two statements however many there are, and each load then
// folds its document from that read; a document the read leaves out - one with guarded markers, or
// whose rows the fold buffer holds no room for beside the others' - is read alone once the others'
// loads have let go of their fold slot. A read together that fails is the read of each of docs.
// Fewer than two documents are read alone. Only ctx's end is an error.
func (s *Service) loadPreparedAll(ctx context.Context, docs []*preparedDocument) error {
	if len(docs) < 2 {
		for _, d := range docs {
			s.loadPrepared(ctx, d)
		}
		return ctx.Err()
	}
	rooms := make([]string, len(docs))
	for index, d := range docs {
		rooms[index] = d.artifactID
	}
	reads, err := s.persistence.pgVersioned().readStoredTogether(ctx, rooms)
	if err != nil {
		for _, d := range docs {
			d.dropStored()
			d.stored, d.err = true, err
		}
		return ctx.Err()
	}
	together := withStoredReads(ctx, reads)
	var alone []*preparedDocument
	for _, d := range docs {
		if !reads.holds(d.artifactID) {
			alone = append(alone, d)
			continue
		}
		s.loadPrepared(together, d)
		if err := ctx.Err(); err != nil {
			reads.release()
			return err
		}
	}
	reads.release()
	for _, d := range alone {
		s.loadPrepared(ctx, d)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// storedReadFailure is what a read of artifactID's stored document that failed with err answers:
// err itself where its context ended, and otherwise, once failRoom has failed the document's room,
// err where the history does not decode (ErrDocumentUnloadable) and ErrServiceUnavailable for any
// other failure. A cold fork's load fails the room (coldFork, and adoptPrepared in its place); a
// read of the stored document in place of a room's (preparedStoredTree) fails none, as
// storedWithUpdates fails none.
func (s *Service) storedReadFailure(artifactID string, err error, failRoom bool) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if failRoom {
		s.failRoom(artifactID, err)
	}
	if errors.Is(err, ErrDocumentUnloadable) {
		// A history that does not even merge (mergedThrough) is the one a decode refuses: the
		// state a rebuild repairs, which every retry meets again, and not a fault of the server.
		// Its writer answers it as it answers that decode, so a close, reopen or repair writing
		// every document of an issue goes on without this one (writeDocumentAskStates) whatever
		// number of stored updates the history holds.
		return err
	}
	return fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
}

// catchUpPrepared brings prepared's stored read to the store's state as q reads it
// (currentPrepared), applying at most roomAppendBatchBytes of rows appended since, what one room
// batch stores under the document's lock. Where the preparation holds no stored read, or one that
// cannot be brought there inside the transaction, it answers ErrPreparationStale; a read that
// failed answers its failure (storedReadFailure), failing the room where failRoom says.
func (s *Service) catchUpPrepared(ctx context.Context, q store.Queryer, prepared *preparedDocument, failRoom bool) error {
	if !prepared.stored {
		return prepared.staleUnread("no stored document was prepared")
	}
	if prepared.err != nil {
		return s.storedReadFailure(prepared.artifactID, prepared.err, failRoom)
	}
	current, err := s.currentPrepared(ctx, q, prepared)
	if err != nil {
		return err
	}
	if !current {
		return prepared.stale("its stored history moved past what the transaction catches up")
	}
	return nil
}

// drop lets go of every stored read the preparation holds that no fork took up, and of its
// weight of the process's admission, keeping what each document's next preparation needs
// (needsStored, verify, keepBase): the transaction it served has ended (Ledger.endPreparation), or
// it is about to read again (Again, reserve).
func (p *Preparation) drop() {
	for _, d := range p.documents {
		d.dropStored()
	}
	if p.service.reads != nil {
		p.service.reads.releasePrepared(p.admitted)
	}
	p.admitted = 0
}

// Release lets go of what the preparation still holds once its caller's last attempt has returned
// (drop) and ends it: a released preparation serves no read (preparedDocumentFor) and prepares
// nothing more (Again). It may be called more than once.
func (p *Preparation) Release() {
	p.drop()
	p.documents, p.ledger = nil, nil
}

// preparedDeltaStatement reads, in one statement, what a stored document read at version $2 lacks
// of the store's state now: the store's DocumentStamp (documentStampSQL), the xmin of the row at $2,
// and the bytes of the rows past $2 through that stamp's version.
const preparedDeltaStatement = `
	select s.version, s.row_xmin,
	       coalesce((select d.xmin::text from doc_updates d where d.artifact_id = $1 and d.version >= ` + historyFloor + ` and d.version = $2), ''),
	       coalesce((select sum(octet_length(d.update)) from doc_updates d
	                 where d.artifact_id = $1 and d.version >= ` + historyFloor + ` and d.version > $2 and d.version <= s.version), 0)::bigint
	from (` + documentStampSQL + `
	) s`

// preparedDeltasStatement is preparedDeltaStatement for each document of $1 read at the version at
// its place in $2, by its place in $1.
var preparedDeltasStatement = `
	select documents.place, delta.*
	from unnest($1::uuid[], $2::bigint[]) with ordinality as documents(artifact_id, read_version, place)
	cross join lateral (` + strings.NewReplacer("$1", "documents.artifact_id", "$2", "documents.read_version").Replace(preparedDeltaStatement) + `
	) delta
	order by documents.place`

// preparedDelta is preparedDeltaStatement's answer for a stored read that stood at against: the
// store's DocumentStamp, the xmin of the row at against's version, and the bytes of the rows past
// it through that stamp's version.
type preparedDelta struct {
	against DocumentStamp
	head    DocumentStamp
	rowAt   string
	bytes   int64
}

// preparedDeltaOf reads what the store holds past d's stored read (preparedDeltaStatement) through
// q, the transaction holding d's room. A transaction that began holding d's room (reservedRoom)
// makes that read for every document of d's preparation whose room it began holding and whose
// stored read the preparation holds, in one statement (preparedDeltasStatement), and keeps each
// other document's answer for that document's own read (preparedDocument.delta). A kept answer
// stands for the rest of the transaction's read phase: no writer but the transaction stores to a
// room it holds, the transaction's own appends wait for its write phase (write), and no read of
// that phase takes a preparation up (preparedDocumentFor).
func (s *Service) preparedDeltaOf(ctx context.Context, q store.Queryer, d *preparedDocument) (preparedDelta, error) {
	if kept := d.delta; kept != nil {
		d.delta = nil
		if kept.against == d.stamp {
			return *kept, nil
		}
	}
	read := []*preparedDocument{d}
	if prepared, _ := ctx.Value(preparationContextKey{}).(*Preparation); prepared != nil && prepared.active() && reservedRoom(ctx, d.artifactID) {
		for _, artifactID := range prepared.order {
			other := prepared.documents[artifactID]
			if other != d && other.stored && other.err == nil && other.delta == nil && reservedRoom(ctx, artifactID) {
				read = append(read, other)
			}
		}
	}
	if len(read) == 1 {
		delta := preparedDelta{against: d.stamp}
		err := q.QueryRow(ctx, preparedDeltaStatement, d.artifactID, d.stamp.Version).Scan(&delta.head.Version, &delta.head.Row, &delta.rowAt, &delta.bytes)
		return delta, err
	}
	ids := make([]string, len(read))
	versions := make([]int64, len(read))
	for index, document := range read {
		ids[index], versions[index] = document.artifactID, document.stamp.Version
	}
	rows, err := q.Query(ctx, preparedDeltasStatement, ids, versions)
	if err != nil {
		return preparedDelta{}, err
	}
	deltas := make([]preparedDelta, len(read))
	for rows.Next() {
		var place int64
		var delta preparedDelta
		if err := rows.Scan(&place, &delta.head.Version, &delta.head.Row, &delta.rowAt, &delta.bytes); err != nil {
			rows.Close()
			return preparedDelta{}, err
		}
		delta.against = read[place-1].stamp
		deltas[place-1] = delta
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return preparedDelta{}, err
	}
	for index, other := range read[1:] {
		other.delta = &deltas[index+1]
	}
	return deltas[0], nil
}

// preparedRowsStatement reads room $1's rows past $2 through $3, oldest first, each with its xmin.
const preparedRowsStatement = `
	select version, update, xmin::text from doc_updates
	where artifact_id = $1 and version >= ` + historyFloor + ` and version > $2 and version <= $3
	order by version`

// currentPrepared brings d's stored read to the store's state as q reads it: the transaction
// holding the document's lock, or the pool that owns loads before one begins. It answers true
// once d stands at the store's DocumentStamp: it did already, or the stored history still extends
// what d read - the head is at or past d's version, and the row at that version is the very row d
// read there (or d read no row at all) - and the rows past d's version through the head, at most
// roomAppendBatchBytes of them, applied to d's document as one merged update, left it parking
// nothing it did not park before (parksMore): a stored history can park an item already, which a
// load of it parks as well. It answers false where the history no longer extends d's, where more
// than roomAppendBatchBytes landed since, or where the rows read cannot be told to run to the head
// the first read named (their last is not that head's row); a document the rows could not be
// applied to cleanly is dropped. A compaction that folded rows below d's version leaves the row at
// it and the state it reads as is. Only a read that fails is an error.
func (s *Service) currentPrepared(ctx context.Context, q store.Queryer, d *preparedDocument) (bool, error) {
	delta, err := s.preparedDeltaOf(ctx, q, d)
	if err != nil {
		return false, fmt.Errorf("read the document's stored state against the read prepared of it: %w", err)
	}
	head := delta.head
	if head == d.stamp {
		return true, nil
	}
	if head.Version < d.stamp.Version || (d.stamp.Version > 0 && delta.rowAt != d.stamp.Row) || delta.bytes > roomAppendBatchBytes {
		return false, nil
	}
	rows, err := q.Query(ctx, preparedRowsStatement, d.artifactID, d.stamp.Version, head.Version)
	if err != nil {
		return false, fmt.Errorf("read the stored updates past the read prepared of the document: %w", err)
	}
	var updates [][]byte
	var last DocumentStamp
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&last.Version, &update, &last.Row); err != nil {
			rows.Close()
			return false, fmt.Errorf("read the stored updates past the read prepared of the document: %w", err)
		}
		updates = append(updates, update)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read the stored updates past the read prepared of the document: %w", err)
	}
	if last != head {
		return false, nil
	}
	parked := d.doc.PendingStats()
	merged, err := mergeUpdates(updates)
	if err == nil {
		err = crdt.ApplyUpdateV1(d.doc, merged, nil)
	}
	if err != nil || parksMore(parked, d.doc.PendingStats()) {
		d.dropStored()
		return false, nil
	}
	d.stamp = head
	return true, nil
}

// adoptPrepared is readFork's cold fork where the route prepared the document (WithPrepared): the
// stored document read before the transaction, brought under the document's lock q's transaction
// holds to the stamp the store holds now (catchUpPrepared), and seated as write's fork exactly as
// coldFork seats the document it loads. Where the preparation holds no stored read, or one that
// cannot be brought there inside the transaction, the write gets ErrPreparationStale, and nothing
// is loaded here. A failed read is the fork read's failure, as coldFork answers its load's. The
// fork is the read itself, unless an earlier attempt needed the fork again after an operation
// abandoned it (keepBase): then the fork is a copy and the read stays as the base a rebuild of the
// fork copies (rebuildFork).
func (s *Service) adoptPrepared(ctx context.Context, q store.Queryer, write *liveWrite, prepared *preparedDocument) (*crdt.Doc, error) {
	if err := s.catchUpPrepared(ctx, q, prepared, true); err != nil {
		return nil, err
	}
	fork, loaded := prepared.doc, prepared.stamp.Version
	if prepared.keepBase {
		fork = prepared.doc.Clone(forkOptions(write.clientID)...)
	} else {
		prepared.doc, prepared.stored = nil, false
	}
	prepared.adopted = true
	// As coldFork: the fork's own client ID, the zero point, no replica behind it, and the hold of
	// the stored updates through the head the read stands at.
	write.clientID = fork.ClientID()
	write.fork, write.point, write.forkSeq, write.cold = fork, roomPoint{}, 0, true
	write.prepared = prepared
	write.forkRead, write.forkMarkdown = forkReadMark{}, nil
	write.forkHold = &roomHold{loaded: loaded}
	return fork, nil
}

// parksMore reports whether a document parks more after an update than before it (PendingStats):
// an item whose origin or predecessor it lacks, or a delete of an item it does not hold, that the
// update added to what the document already parked.
func parksMore(before, after crdt.PendingStats) bool {
	return after.Items > before.Items || after.DeleteRanges > before.DeleteRanges
}

// preparedStoredTree is the tree of the stored document prepared, brought to the store's state as
// q reads it (catchUpPrepared), which a read of the document takes in place of loading the store
// inside the transaction (docTree, captureLiveTextAndAuthors, prevalidationTree). The document
// stays the preparation's, for the transaction's fork read to take up; the tree is a fresh read of
// it, the caller's.
func (s *Service) preparedStoredTree(ctx context.Context, q store.Queryer, prepared *preparedDocument) (*pmdoc.Node, error) {
	if err := s.catchUpPrepared(ctx, q, prepared, false); err != nil {
		return nil, err
	}
	return treeOf(prepared.doc)
}

// preparedTree is a non-adopting pre-write read. Another append can land after its one-statement
// stamp check: adoption and version capture check again under the document lock. Taking that lock
// here would put it ahead of the later writer slot and mark locks. No room is loaded here, and no
// shared catch-up mutex is waited for inside the transaction.
func (s *Service) preparedTree(ctx context.Context, artifactID string, prepared *preparedDocument) (*pmdoc.Node, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, errUnjoined
	}
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	// A stale instance is absent through the one door (residentRoomAt), so the read answers the
	// stored document the preparation read, as it does where no room is resident.
	live := s.residentRoomAt(artifactID, deletes)
	if live == nil {
		return s.preparedStoredTree(ctx, tx, prepared)
	}
	release, open := s.srv.holdOpen(artifactID, live)
	if !open {
		return nil, prepared.stale("its room is closing")
	}
	defer release()
	if !s.roomHoldsHead(live, head) {
		if prepared.stored {
			if unstored, err := s.unstoredShare(artifactID, live); err == nil && len(unstored) == 0 {
				return s.preparedStoredTree(ctx, tx, prepared)
			}
		}
		return nil, prepared.stale("its room stands behind the stored head")
	}
	// Read this exact held-open instance, rather than Apply, which could load a replacement.
	return s.liveTree(live)
}

// reseatRebuilt seats write on the history its transaction has just stored in place of the one
// its fork was read from (rebuildUpload, RebuildTx): seed, that history's one update, decoded under
// a client of its own, since every client of the replaced history is retired. It sets every fork
// field coldFork sets, as a cold fork of the seed would: no room behind it, so no read point, no
// mark or rendering, and no in-flight credit. The fork hold stays what the transaction's
// read held, the replaced history through its head, which is what the write's version takes out
// of the pending authors (uploadCapture, captureAuthors). The seed is the next of write's updates
// once the operation records it, so rebuiltAt is that index, from which a fork built again starts
// (rebuildFork).
func (w *liveWrite) reseatRebuilt(seed []byte) (*crdt.Doc, error) {
	fork, err := buildFork(crdt.NewClientID(), seed)
	if err != nil {
		return nil, fmt.Errorf("decode rebuilt document: %w", err)
	}
	w.clientID = fork.ClientID()
	w.fork, w.point, w.forkSeq, w.cold = fork, roomPoint{}, 0, true
	w.forkRead, w.forkMarkdown = forkReadMark{}, nil
	w.rebuilt, w.rebuiltAt = true, len(w.updates)
	return fork, nil
}

// forkOptions is what a write's fork of a document is built with: client, whose items the
// fork's own writes are, and the options every copy of a room's document takes
// (newDocumentCopy). The two ways a fork is built take this one list, so they cannot drift: the
// decode of a stored state (buildFork) and the clone of the live room inside a View a warm fork
// takes instead (Service.forkPoint), which must be the document that decode builds.
func forkOptions(client crdt.ClientID) []crdt.DocOption {
	return documentCopyOptions(maxUpdateItems, crdt.WithClientID(client))
}

// buildFork is a write's fork of state, an encoded document state, whose items client authors:
// the stored history a cold write read (coldFork, rebuildFork) or the seed a rebuild wrote
// (reseatRebuilt). It decodes through decodeStoredState, so a refusal of a stored history reads
// as a room's load of the same history would log it.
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

// rendering is the write's rendering of fork - its tree, markdown and offsets - and whether it has
// one: exactly when it holds a rendering and fork is the write's own fork. The fork goes with its
// rendering whenever an operation that changed it fails (abandon, releaseFork), and an operation
// that changes the fork records the rendering of what it left or abandons both (applyLive,
// applyMargin), so while the rendering is set it describes the fork as it stands, and a margin
// write (applyMargin) or a read joined to the write's transaction takes it in place of reading and
// rendering the fork again. The tree is the write's own, which the transaction's next operation
// and its version still use, so a caller only reads it.
func (w *liveWrite) rendering(fork *crdt.Doc) (renderedTree, bool) {
	if w.tree == nil || w.fork != fork {
		return renderedTree{}, false
	}
	return renderedTree{tree: w.tree, markdown: w.markdown, offsets: w.offsets}, true
}

// releaseFork drops write's fork and the renderings taken from it - the operation's and the one
// forkLive found for the fork itself (forkMarkdown) - which serve the transaction's operations
// alone. What makes each reuse of a rendering exact (applyLive) is that it describes the fork as
// it stands, so a fork that goes keeps none: the next operation renders, or takes a rendering
// vouched for afresh. A write can outlive its transaction by a long way: whatever holds the
// transaction's context holds its ledger and so the write, and a pooled pgx connection keeps the
// context of the queries it last served. Kept, a heavy document's fork and tree stayed resident
// after the edit that built them had answered, beside the document's room.
func (w *liveWrite) releaseFork() {
	w.fork = nil
	w.tree, w.markdown, w.offsets, w.anchorsTree, w.forkMarkdown = nil, "", nil, nil, nil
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
		return s.forkLive(ctx, write)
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
// which a caller must never change. A document the route prepared (WithPrepared) is read without
// a load inside the transaction (preparedTree), and a room behind the head there is stale.
func (s *Service) docTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	fork, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if fork != nil {
		if rendering, reused := s.reuseRendering(joinedLiveWrite(ctx, artifactID), fork, "docTree"); reused {
			return rendering.tree, nil
		}
		valid, err := s.readForkTree(fork)
		return valid.Node(), err
	}
	if prepared := preparedDocumentFor(ctx, artifactID); prepared != nil {
		if err := s.allowInject(ctx, websocket.InjectInfo{Room: artifactID, Op: websocket.OpApply}); err != nil {
			return nil, fmt.Errorf("%w: %w", websocket.ErrInjectRefused, err)
		}
		return s.preparedTree(ctx, artifactID, prepared)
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

// readForkTree reads the tree of fork, a write transaction's fork, for that write's operation
// (applyLive, applyMargin) or a read joined to its transaction (docTree, heldTree, captureWrite),
// and counts the read (forkTreeCounts.read). The fork itself is read once per transaction
// (readFork); this is a read of the tree the fork holds.
//
// Every one of those reads runs on the request goroutine that holds the fork, and the fork's own
// writes run there too (forkLive, applyLive's mutate, recordLiveOperation), so nothing else reads
// or writes it while the read runs: the condition pmdoc.ReadUnshared states, which reads the live
// text without ygo's ToDelta. The tree it hands back is validated once (pmdoc.ValidDocument), so
// the renders and reads that follow do not validate it again; its Node is the very tree the reader
// made, which this transaction's write may keep (liveWrite.tree, anchorsTree), and a tree outside
// the Proof schema is the document's own refusal, as treeOf makes it.
func (s *Service) readForkTree(fork *crdt.Doc) (pmdoc.ValidDocument, error) {
	s.forkTrees.read.Add(1)
	return treeOfUnshared(fork)
}

// reuseRendering is write's rendering of fork, when it has one (liveWrite.rendering), for the
// margin write (applyMargin) or the read joined to write's transaction at site at, which takes it in
// place of reading the fork. Each reuse is counted (forkTreeCounts.renderingReused) and handed to
// the test hook (checkRendering).
func (s *Service) reuseRendering(write *liveWrite, fork *crdt.Doc, at string) (renderedTree, bool) {
	rendering, ok := write.rendering(fork)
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
// document in memory with no reader in it (audit finding 11). Its committed rows reach whatever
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
	s.hooks.parkLiveWrite(s.logger, write.artifactID, PauseAfterCommit)
	defer s.closeShadow(write)
	if s.beforePublish != nil {
		s.beforePublish(write)
	}
	// Committed, the write has no more use for its fork, so the fork goes before the publish.
	// Where no room holds the document (coldFork) the publish loads none: it arms the document's
	// settlement, whose warm-up loads the room from the store when it runs, as a browser's open of
	// the document does. A room's shadow the commit installed keeps the fork (newShadow,
	// installShadowLocked) and applies the room's later commits to it as it measures them, so from
	// the commit on the fork is the shadow's and describes no state of the write's.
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
// was asked for while it was open. It drops what the write held for its transaction's operations,
// its fork, their updates and the renderings beside them, and the tree the transaction's read of
// the document found (readTree), keeping the verdict LostOps reads. A finished write serves no
// further operation (forkLive) and no version (roomReadTree reads no tree of a write with no
// updates), while the ledger holding it outlives the request in the context a pooled connection
// keeps (releaseFork says why): kept, that tree would hold a whole copy of the document the
// write started from beside its room (TestTheDocumentAnUploadReplacedGoesWhenItsRequestEnds).
func (s *Service) finishLiveWrite(write *liveWrite) {
	if write.finished {
		return
	}
	write.finished = true
	write.releaseFork()
	write.updates, write.renderings = nil, nil
	write.shadow, write.prepared = nil, nil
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
