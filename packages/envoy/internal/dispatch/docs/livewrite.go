package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	// fences are where the write's versions are held unpublished from its commit until its
	// publish ends (Service.fenceWrite, Service.unfence): the cursors of the instances that take
	// them in, and the record of a load whose instance will.
	fences []versionFence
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
	if live := s.roomToForkFrom(ctx, write, head, deletes); live != nil {
		return s.warmFork(write, live)
	}
	return s.coldFork(ctx, write, head, deletes)
}

// roomToForkFrom is the one lookup of the room a write's fork is taken from, which readFork makes
// first and coldFork makes again once it has read the store, a room being free to load in
// between (a browser's load takes no lock the write holds). It answers the room resident for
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
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		s.failRoom(write.artifactID, err)
		if errors.Is(err, ErrDocumentUnloadable) {
			// A history that does not even merge (mergedThrough) is the one a decode refuses
			// below: the state a rebuild repairs, which every retry meets again, and not a fault
			// of the server. Its writer answers it as it answers that decode, so a close, reopen or
			// repair writing every document of an issue goes on without this one
			// (writeDocumentAskStates) whatever number of stored updates the history holds.
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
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
	// A cold fork was read from the store, with no room behind it, so nothing vouches for its
	// rendering and no room's state went into it: its operations' renderings are never taken
	// (publishedRendering).
	write.forkRead, write.forkMarkdown = forkReadMark{}, nil
	write.forkHold = &roomHold{loaded: int64(loaded.Version)}
	return fork, nil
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
// which a caller must never change.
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
// and is listed by ygo from before its read of the store, so it is found here and published into,
// once the load has ended and the instance it left is caught up (catchUpBeforePublish). A room
// that retires between this check and the publish's Apply is loaded again by that Apply, from a
// store that holds the write, and idles out like any room a write loads.
//
// A room that cannot take an update is failed - but not one that refused the publish because it
// had already failed (ErrServiceUnavailable). By the time such a refusal is handled the recovery
// may have finished and registered a replacement room, which holds this write: its append
// committed. Failing that room by name would fail a healthy replacement for the predecessor's
// error, and every write to the document until it recovered again would be refused. For the same
// reason a catch-up that gave up against an instance the room no longer holds fails nothing
// (errCatchUpRoomReplaced).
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
	if s.publishFenced(write) {
		s.recordPublishedLoss(write)
	}
}

// publishFenced is publishLiveWrite's publish, which lifts the write's fence however it ends
// (unfence), before the lost-edit check, whose catch-up must reach the rows stored after the
// write. It reports whether that check is owed: not after a publish the room refused.
func (s *Service) publishFenced(write *liveWrite) bool {
	defer s.unfence(write)
	if !s.roomHeld(write.artifactID) {
		if len(write.updates) > 0 {
			s.scheduleSettle(write.artifactID)
		}
		return true
	}
	if err := s.publishInOrder(write); err != nil {
		s.log().Error("dispatch: publish committed live document write", "room", write.artifactID, "error", err)
		if s.afterPublishRefused != nil {
			s.afterPublishRefused(write.artifactID)
		}
		if !errors.Is(err, ErrServiceUnavailable) && !errors.Is(err, errCatchUpRoomReplaced) {
			s.failRoom(write.artifactID, err)
		}
		return false
	}
	return true
}

// errCatchUpRoomReplaced marks a publish's catch-up, or its wait for a load, that failed while the
// room held an instance other than the one the publish was for (catchUpBeforePublish): that
// instance loaded from the store, which holds the write, and failing the room by name would fail
// it.
var errCatchUpRoomReplaced = errors.New("the room's instance the catch-up was for has gone")

// versionFence holds a committed live write's versions back from every catch-up until the write's
// publish ends: a room instance's cursor (roomCursor.fence), or the record of a load, which hands
// them to the instance it leaves (roomLoad.take). unfence reports whether a catch-up left a row
// the fence held back, and guards whether the fence holds the versions back from instance's
// catch-ups: it is instance's cursor, or the record of the load that left instance.
type versionFence interface {
	unfence(versions []persistence.Version) bool
	guards(instance *roomInstance) bool
}

// addFence lists fence as one write's versions are held back on, once.
func (write *liveWrite) addFence(fence versionFence) {
	if !slices.Contains(write.fences, fence) {
		write.fences = append(write.fences, fence)
	}
}

// loadedSince reports whether write's room holds an instance, resident or still loading, that
// write's versions were never fenced on: on its cursor, on the record of the load that left it,
// or on the record of the load under way. Every committed write that is to be published fences
// the instance resident at its commit and the load under way then (tookResidentVersions), so any
// other began its load after the commit and reads the write from the store.
func (s *Service) loadedSince(write *liveWrite) bool {
	if instance := s.instanceOf(s.srv.GetDoc(write.artifactID)); instance != nil {
		return !slices.ContainsFunc(write.fences, func(fence versionFence) bool { return fence.guards(instance) })
	}
	if loading, ok := s.roomLoads.Load(write.artifactID); ok {
		return !slices.Contains(write.fences, versionFence(loading.(*roomLoad)))
	}
	return false
}

// fenceWrite fences write's versions on the cursor of the instance its fork read before the commit
// advances that cursor (Ledger.takeRoomCursors). The resident instance and a load under way are
// fenced where their cursors take the versions in (tookResidentVersions). From here to the
// publish's end those instances' cursors name the versions while their documents may not hold
// them, so a catch-up skips their rows; the fence keeps it from applying, and sending, the rows
// stored after them first.
func (s *Service) fenceWrite(write *liveWrite) {
	if len(write.versions) == 0 || write.point.cursor == nil {
		return
	}
	write.point.cursor.fence(write.versions)
	write.addFence(write.point.cursor)
}

// unfence lifts write's fence, once, and asks for a catch-up of its room where one left a row the
// fence held back: no notification will ask again for a row whose own already woke a catch-up.
// Every way a committed write's publish ends must reach it - a fence left standing would stop its
// room's catch-ups for good - so publishFenced and Ledger.CommitReading both run it deferred.
func (s *Service) unfence(write *liveWrite) {
	fences := write.fences
	write.fences = nil
	for _, fence := range fences {
		if fence.unfence(write.versions) {
			s.catchUps.request(write.artifactID, catchUpAsked)
		}
	}
}

// publishInOrder publishes write's updates into the room this process holds for its document,
// after the room's peers have been sent every stored update the write was built on
// (catchUpBeforePublish). It stops at the first update the room does not take.
func (s *Service) publishInOrder(write *liveWrite) error {
	if err := s.catchUpBeforePublish(write); err != nil {
		return err
	}
	for index, update := range write.updates {
		var shadow *roomShadow
		if index == len(write.updates)-1 {
			shadow = write.shadow
		}
		if err := s.publishLiveUpdate(write.artifactID, update, write.versions[index], write.renderings[index], shadow); err != nil {
			return err
		}
	}
	return nil
}

// publishCatchUpTimeout bounds the catch-up a committed write's publish runs first
// (catchUpBeforePublish): the wait for a catch-up in flight, its read of the store and the batch
// it applies and broadcasts.
const publishCatchUpTimeout = 10 * time.Second

// catchUpBeforePublish sends the room's peers every stored update below write's first version
// before the write's own broadcast. A write made over an update the room lacks would otherwise
// reach the room's browsers without it: the room parks the write's items that name that update's
// and sends the rest, such as a structural edit's copy of a paragraph holding that update's text,
// and a page's structural carry (packages/proof-editor) meeting that copy without the text it
// copies can delete a letter of it. Three things send such a write. A write made while the room
// stands behind the head forks the stored document (coldFork), which holds the other process's
// rows that the room's catch-up has not taken in yet, and nothing orders its publish against that
// catch-up. A room still loading can have read the store before such a row, and its own first
// catch-up (keepInstance) is not ordered against the publish either. And a catch-up broadcasts its
// batch only after applying it, so a write forked warm from the room in between could broadcast
// first.
//
// So this waits for a room still loading to finish (awaitRoomLoad). A room whose cursor stands
// at the version before the write's first reads nothing, takes no lock and asks for no pool, so a
// closed pool fails no write such a room can take: a catch-up advances the cursor only once its
// batch is sent (catchUpLocked), so nothing at or below that version is applied and unsent, and a
// publish that waited for the mutex there would wait, up to its bound, behind a follower catch-up
// that has nothing to give it. A room short of that version takes the
// instance's catch-up mutex, which waits for a catch-up in flight to finish its broadcast, and
// applies the rows up to that version and broadcasts them (catchUpToBase), reading the store
// once, on the rooms pool, since writers waiting for this write's slot hold the shared pool's
// connections (recordPublishedLoss says the same). Rows stored after the write wait for the write
// (the fence, fenceWrite). The mutex is released before the publish, whose Server.Apply can wait
// on a failed room's eviction, which the catch-up mutex must never be held across (catchUpRoom).
// A catch-up that finds the stored history replaced under the room (catchUpReplaced) is logged
// and confirmed under the document's advisory lock, with the mutex released, as the lock order
// asks (historyReplacedUnderLock): a confirmed one leaves a room that cannot hold the write's
// base, so the caller fails the room rather than publish into it. A verdict the lock does not
// confirm came from a catch-up that applied nothing, which leaves the room short of the write's
// base, so the room is caught up to that base once more, as the follower asks for its room again
// (closeReplaced), and a second catch-up that finds the history replaced fails the room too.
//
// It takes no request context: the write is committed, and an unkeyed request's context ends when
// its client hangs up (api's outlivingTheClient). The wait for a load runs on context.Background(),
// as the publish's own Apply does, since a load this wait starts is every waiter's
// (onLoadDocument), on a goroutine of its own that the publish waits for no longer than
// publishCatchUpTimeout: a wait that gives up leaves the load to its other waiters. The same bound
// covers the rest, since a follower catch-up reads with no deadline of its own. A catch-up that
// fails or gives up leaves the write unpublishable in order, so the caller fails the room, as it
// fails one that cannot take the update: its browsers reconnect and sync the stored document,
// which holds both. It fails nothing where the room no longer holds the instance the catch-up was
// for (errCatchUpRoomReplaced), nor where a wait for a load gives up while the room holds an
// instance whose load began after the commit (loadedSince). The load under way at the commit
// can have read the store before the write, so a wait for it that gives up fails the room.
func (s *Service) catchUpBeforePublish(write *liveWrite) error {
	if len(write.versions) == 0 || s.skipPublishCatchUp {
		return nil
	}
	ctx, cancel := s.clock.WithTimeout(context.Background(), publishCatchUpTimeout)
	defer cancel()
	live := s.srv.GetDoc(write.artifactID)
	if live == nil {
		if err := s.awaitRoomLoad(ctx, write); err != nil {
			return err
		}
		live = s.srv.GetDoc(write.artifactID)
	}
	instance := s.instanceOf(live)
	if live == nil || instance == nil {
		return nil
	}
	base := int64(write.versions[0]) - 1
	if instance.cursor.heldThrough() >= base {
		return nil
	}
	gaveUp := func(err error) error {
		if s.srv.GetDoc(write.artifactID) != live {
			return fmt.Errorf("%w: %w", errCatchUpRoomReplaced, err)
		}
		return err
	}
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return gaveUp(fmt.Errorf("reach the document store to catch the room up before the write: %w", err))
	}
	outcome, err := s.catchUpToBase(ctx, rooms, write.artifactID, live, instance, base)
	if err != nil {
		return gaveUp(err)
	}
	if outcome != catchUpReplaced {
		return nil
	}
	s.log().Warn("dispatch: a committed write's catch-up found the stored history replaced under its room", "room", write.artifactID)
	replaced, err := s.historyReplacedUnderLock(ctx, rooms, write.artifactID, live)
	if err != nil {
		return gaveUp(fmt.Errorf("confirm the stored history was replaced under the room before the write: %w", err))
	}
	if replaced {
		return gaveUp(errors.New("the stored history was replaced under the room the write would be published into"))
	}
	outcome, err = s.catchUpToBase(ctx, rooms, write.artifactID, live, instance, base)
	if err != nil {
		return gaveUp(err)
	}
	if outcome == catchUpReplaced {
		return gaveUp(errors.New("the room's catch-up found the stored history replaced again, short of the stored updates the write was built on"))
	}
	return nil
}

// awaitRoomLoad waits for the load under way of write's room to end, until ctx ends
// (catchUpBeforePublish). The wait itself runs on context.Background(), so a load it starts is not
// cancelled when this gives up, and other waiters still have it. A wait that gives up, or whose
// load fails, is errCatchUpRoomReplaced where the room by then holds an instance whose load began
// after the write's commit (loadedSince), and a plain failure otherwise.
func (s *Service) awaitRoomLoad(ctx context.Context, write *liveWrite) error {
	loaded := make(chan error, 1)
	go func() { loaded <- s.warmLiveDocument(withOwnerVerified(context.Background()), write.artifactID) }()
	var err error
	select {
	case err = <-loaded:
	case <-ctx.Done():
		select {
		case err = <-loaded:
		default:
			err = ctx.Err()
		}
	}
	if err == nil {
		return nil
	}
	err = fmt.Errorf("wait for the room's load before the write: %w", err)
	if s.loadedSince(write) {
		return fmt.Errorf("%w: %w", errCatchUpRoomReplaced, err)
	}
	return err
}

// catchUpToBase is catchUpBeforePublish's catch-up of live, its room's instance, through base. It
// checks the cursor before it waits for the mutex: a catch-up moves the cursor only after it sends
// its batch, so a room already at base has nothing for this write. Under the mutex it checks again,
// since the catch-up it waited for can have sent those rows.
func (s *Service) catchUpToBase(ctx context.Context, rooms store.Queryer, room string, live *crdt.Doc, instance *roomInstance, base int64) (catchUpOutcome, error) {
	if instance.cursor.heldThrough() >= base {
		return catchUpCurrent, nil
	}
	if err := instance.catchUp.LockContext(ctx); err != nil {
		return 0, fmt.Errorf("wait for the room's catch-up in flight before the write: %w", err)
	}
	defer instance.catchUp.Unlock()
	if instance.cursor.heldThrough() >= base {
		return catchUpCurrent, nil
	}
	outcome, err := s.catchUpLocked(ctx, rooms, room, live, instance, base)
	if err != nil {
		return 0, fmt.Errorf("catch the room up to the stored updates the write was built on: %w", err)
	}
	return outcome, nil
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
