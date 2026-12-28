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

type liveWrite struct {
	artifactID         string
	state              *roomState
	ownerClosed        bool
	deletes            int64
	clientID           crdt.ClientID
	private            *crdt.Doc
	prevalidated       *LoadedDocument
	opened             bool
	pointInside        bool
	pointRead          bool
	conditional        bool
	conditionalEdit    bool
	point              roomPoint
	forkSeq            uint64
	forkHold           *roomHold
	cold               bool
	rebuilt            bool
	rebuiltAt          int
	updates            [][]byte
	writesFragment     bool
	renderings         []publishedRendering
	versions           []persistence.Version
	flushed            *RoomFlush
	shadow             *roomShadow
	tree               *pmdoc.SparseDocument
	markdown           string
	offsets            []pmdoc.BlockOffset
	layout             *pmdoc.Layout
	tasks              pmdoc.StoredTaskIDs
	renderedSchema     pmdoc.SchemaContext
	schema             pmdoc.SchemaContext
	token              string
	versionState       *versionState
	batch              *batchResult
	pointRendering     *layoutRendering
	totals             *heldTotals
	batchLayout        *pmdoc.Layout
	owedIndex          bool
	totalsCause        string
	indexHeld          bool
	totalsMeasured     bool
	forkRead           forkReadMark
	parked             []byte
	anchorsTree        *pmdoc.SparseDocument
	readAskBlocks      map[string]struct{}
	credits            map[string]model.Actor
	creditedBy         map[string]persistence.Version
	actor              *model.Actor
	edited             bool
	addedAskBlockIDs   map[string]struct{}
	renamedAskBlockIDs map[string]struct{}
	carriedAskAuthors  map[string]model.Actor
	loss               *lossCheck
	lost               []int
	lostVerdict        bool
	done               chan struct{}
	finished           bool
	released           bool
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
	// scope is what the block-work counts of this write are recorded on: the service whose
	// recorder holds them and the site and cause a whole render is counted with (wholeRenderAt).
	// It outlives the write, since the shadow the write leaves counts its renders on it.
	scope *blockWorkScope
	// touched is every top-level block the write's recorded operations changed, inserted or
	// deleted, and touchedChildren whether any of them changed the fragment's own children: the
	// blocks the version's rendering holds from the write's own state rather than from the room
	// (operationRendering's splice), which is what a commit of the room since the read point
	// collides with (Service.refuseStoredStateConflict). touchedItems names the touched blocks
	// that had no block id by the Yjs items of their elements, and touchedUnplaced says one of
	// them had no item the write could read (operationTouch). They grow as each operation records
	// (recordLiveOperation), so an operation that was refused leaves nothing in them.
	touched         map[string]struct{}
	touchedItems    map[crdt.ID]struct{}
	touchedUnplaced bool
	touchedChildren bool
	roomNames       map[string]roomName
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

type forkReadMark struct {
	roomPoint
	noPendingDeletes bool
}

func (m forkReadMark) warm() bool {
	return m.cursor != nil
}

type liveWriteOrigin struct {
	slot      *suppressSlot
	rendering publishedRendering
	shadow    *roomShadow
	write     *liveWrite
}

type publishedRendering struct {
	forkReadMark
	rendered   *layoutRendering
	forkVector crdt.StateVector
}

func joinedLiveWrite(ctx context.Context, artifactID string) *liveWrite {
	return ledgerFrom(ctx).liveWriteFor(artifactID)
}

func (s *Service) joinLiveWrite(ctx context.Context, ledger *Ledger, artifactID string) (*liveWrite, error) {
	if write := ledger.liveWriteFor(artifactID); write != nil {
		return write, nil
	}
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

func (s *Service) newLiveWrite(artifactID string, schema pmdoc.SchemaContext) *liveWrite {
	write := &liveWrite{
		artifactID: artifactID, clientID: crdt.NewClientID(), done: make(chan struct{}), schema: schema,
		// The record the rooms of this document add their commits to while the write is open,
		// made with the write and never replaced, so a room that loads under the write reads it
		// off the writer slot under the record's own lock (keepRendering, liveWriteRegistration).
		// It counts nothing until a room holds it (registerLiveWrite).
		registration: &liveWriteRegistration{touched: map[string]blockTouch{}},
	}
	write.scope = &blockWorkScope{service: s, write: write}
	return write
}

func (w *liveWrite) takeCold(private *crdt.Doc) {
	w.clientID = private.ClientID()
	w.private, w.point, w.forkSeq, w.cold = private, roomPoint{}, 0, true
}

func (s *Service) openLiveWrite(ctx context.Context, ledger *Ledger, artifactID string) (*liveWrite, error) {
	write := s.newLiveWrite(artifactID, operationSchema(ctx))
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
			state.warmed = nil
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

func (s *Service) writeDocument(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	if err := s.openWrite(ctx, write); err != nil {
		return nil, err
	}
	if err := refuseStaleContentAt(ctx, write.deletes); err != nil {
		return nil, err
	}
	doc, err := s.changeDocument(ctx, write)
	if err != nil {
		return nil, err
	}
	forkRead := s.afterForkRead
	if write.forkReadInSpeculation() {
		forkRead = nil
	}
	if forkRead == nil && s.checkRendering == nil {
		return doc, nil
	}
	// The service's own test seams run on the read: one reads the state this write stands on
	// (render_reuse_test.go's shadow), and one lands a browser's commit in the room
	// (storedorder_test.go's edits after the fork read). A commit landed there is one this
	// operation must meet, so the document is answered again once they have run - the same
	// answer where they changed nothing, since the write keeps the state it has taken.
	if forkRead != nil {
		forkRead(write.artifactID)
	}
	if s.checkRendering != nil {
		s.checkRendering("fork", write)
	}
	return s.changeDocument(ctx, write)
}

// openWrite takes write's read point where it has none: the one read of the room or the store
// its operations and its version all run against (readFork). A finished write is released, and
// so is a write one of whose operations was released (releaseLiveOperation).
func (s *Service) openWrite(ctx context.Context, write *liveWrite) error {
	if write.finished || write.released {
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

var errForkReleased = fmt.Errorf("%w: the transaction can no longer write this document: the write has ended, or an operation failed after it changed the document and the document has changed since", ErrServiceUnavailable)

func (s *Service) readFork(ctx context.Context, write *liveWrite) error {
	tx, _ := txFromContext(ctx)
	if err := s.allowWriteInject(ctx, websocket.InjectInfo{Room: write.artifactID, Op: websocket.OpApply}, !write.ownerClosed); err != nil {
		return fmt.Errorf("%w: %w", websocket.ErrInjectRefused, err)
	}
	head, deletes, err := headUnderDocumentLock(ctx, tx, write.artifactID)
	if err != nil {
		return err
	}
	write.deletes = deletes
	write.registration.readAt(deletes)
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

func (s *Service) roomToForkFrom(ctx context.Context, write *liveWrite, head, deletes int64) (live *crdt.Doc, warm bool) {
	live = s.residentRoomAt(write.artifactID, deletes)
	warm = live != nil && !closedIssueCommentMark(ctx, write) && !s.roomBehindHead(ctx, write.artifactID, live, head)
	return live, warm
}

func closedIssueCommentMark(ctx context.Context, write *liveWrite) bool {
	return write.ownerClosed && commentMarkAnchor(ctx)
}

func (s *Service) roomBehindHead(ctx context.Context, room string, live *crdt.Doc, head int64) bool {
	cursor := s.cursorOf(live)
	if cursor == nil {
		return false
	}
	return transactionCursor(ctx, room, cursor).heldThrough() != head
}

func (s *Service) warmPoint(write *liveWrite, live *crdt.Doc) error {
	write.prevalidated = nil
	seq := write.state.creditSeq.Load()
	if s.afterForkAuthorsTake != nil {
		s.afterForkAuthorsTake(write.artifactID)
	}
	state := s.renderingOf(live)
	var held *layoutRendering
	point, read, settles, err := s.atPoint(write.artifactID, live, func(at roomPoint, _ *crdt.ApplyView) {
		if state != nil {
			held = state.heldRendering()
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
	var hold *roomHold
	point.cursor = nil
	if instance := s.instanceOf(live); instance != nil {
		hold, point.cursor = &instance.hold, &instance.cursor
	}
	write.point, write.forkSeq, write.forkHold, write.cold = point, seq, hold, false
	write.forkRead, write.pointRendering = read.mark, held
	return nil
}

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
	write.blockWork().loadedState(blockWorkColdLoad)
	private, err := buildFork(write.clientID, loaded.Update)
	loaded.Update = nil
	if err != nil {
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
	// The zero point: no cursor, so no gate. The gate is about a room (gateAppend), and
	// this write holds none. Its update is a Yjs update, which commutes with whatever its room
	// takes before the publish, and the room that loads after its publish reads the store, which
	// by then holds both. A private cursor at the head this read loaded would refuse the write
	// for an append that is no concern of its own - a browser opening the document behind this
	// read and typing into it (TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits) - and the
	// agent's edit would answer 503 for a conflict Yjs resolves.
	write.takeCold(private)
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
	rendering, err := s.loadRendering(ctx, write)
	if err != nil {
		return err
	}
	write.pointRendering = rendering
	return nil
}

// loadRendering is the one render a cold write's load makes of the document it decoded, the read
// point's rendering its first operation starts from: the read of that document and the render of
// it, as a room's own load makes them (onLoadDocument), counted with the load's one row and not
// again (countWholeLoad). A document outside the Proof schema renders none, and the write's
// first operation answers that refusal from its own read. The rendering holds the totals a room's
// load would take for it, read in the write's transaction (roomTotalsOf); a read that fails leaves
// it none, and the edit reads them itself or owes them (loadHeldTotals).
func (s *Service) loadRendering(ctx context.Context, write *liveWrite) (*layoutRendering, error) {
	schema := write.schema
	if schema.Identity() == (pmdoc.StoredTaskContext{}) {
		return nil, errSchemaUnpinned
	}
	write.countWholeRead("treeOfUnshared")
	var valid pmdoc.ValidDocument
	var err error
	write.private.Transact(func(txn *crdt.Transaction) {
		valid, err = schema.ReadUnsharedInTransaction(txn, txn.GetXmlFragment(fragmentName))
	})
	if err != nil {
		return nil, nil
	}
	done := write.wholeRenderAt("layoutRenderingOf", write.loadCause())
	defer done()
	write.countWholeRender()
	rendering, err := layoutRenderingForSchema(schema, valid.Node())
	if err != nil {
		return nil, nil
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
		withTotals, err := s.roomTotalsOf(ctx, tx, write.artifactID, write.private, valid.Node(), rendering)
		if err != nil {
			s.log().Warn("dispatch: a cold write loaded without its rendering's stored totals", "room", write.artifactID, "error", LoggedError(err))
		}
		rendering = withTotals
	}
	return rendering, nil
}

func (w *liveWrite) reseatRebuilt(seed []byte) (*crdt.Doc, error) {
	// The seed is a stored history too - the one this transaction wrote in place of the history
	// it read - and the write reads it as a cold write reads the store.
	w.blockWork().loadedState(blockWorkColdLoad)
	private, err := buildFork(crdt.NewClientID(), seed)
	if err != nil {
		return nil, fmt.Errorf("decode rebuilt document: %w", err)
	}
	w.takeCold(private)
	w.forkRead, w.pointRendering = forkReadMark{}, nil
	w.rebuilt, w.rebuiltAt = true, len(w.updates)
	return private, nil
}

func forkOptions(client crdt.ClientID) []crdt.DocOption {
	return documentCopyOptions(maxUpdateItems, crdt.WithClientID(client))
}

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

func (w *liveWrite) heldThrough() int64 {
	return w.withOwnAppends(w.point.cursor.heldThrough())
}

func (w *liveWrite) droppedRefusal() bool {
	return w.point.cursor.droppedRefusal()
}

func (w *liveWrite) outlivedDelete(deletes int64) bool {
	return w.point.cursor.outlivedDelete(deletes)
}

func (w *liveWrite) withOwnAppends(base int64) int64 {
	return foldAppended(base, w.flushed.appended(w.versions))
}

func (w *liveWrite) rendering() (renderedTree, bool) {
	if w.tree == nil {
		return renderedTree{}, false
	}
	return renderedTree{tree: w.tree, markdown: w.markdown, offsets: w.offsets, layout: w.layout, tasks: w.tasks, schema: w.renderedSchema, token: w.token, state: w.versionState}, true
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
	held, cause := w.heldRendering()
	if held != nil && !held.madeUnder(w.schema) {
		return nil, wholeCauseSchemaInstall
	}
	return held, cause
}

func (w *liveWrite) heldRendering() (*layoutRendering, string) {
	if w.tree != nil {
		if w.layout == nil {
			return nil, wholeCauseNoRendering
		}
		return layoutRenderingWith(w.renderedSchema, w.markdown, w.offsets, w.layout), ""
	}
	if w.pointRendering != nil {
		return w.pointRendering, ""
	}
	if w.noRenderingCause != "" {
		return nil, w.noRenderingCause
	}
	return nil, wholeCauseNoRendering
}

func (w *liveWrite) keepRendering(rendering *layoutRendering, tree *pmdoc.Node) {
	if w.tree == nil {
		w.pointRendering = rendering
		return
	}
	w.tree, w.token = pmdoc.WholeDocument(tree), ""
	w.markdown, w.offsets, w.layout = rendering.markdown, rendering.offsets, rendering.layout
	w.tasks, w.renderedSchema = rendering.layout.StoredTaskIDs(), rendering.schema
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
	tree     *pmdoc.SparseDocument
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
func (w *liveWrite) takeBatchResult(tree *pmdoc.SparseDocument) batchResult {
	held := w.batch
	w.batch = nil
	if held == nil || held.tree != tree {
		return batchResult{}
	}
	return *held
}

func (w *liveWrite) releaseFork() {
	w.tree, w.markdown, w.offsets, w.layout, w.anchorsTree, w.versionState = nil, "", nil, nil, nil, nil
	w.tasks, w.renderedSchema = pmdoc.StoredTaskIDs{}, pmdoc.SchemaContext{}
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
// describes, and that rendering stands. Either way the write owes no block index and has counted
// no measure of its totals: the operation after it decides and counts both again
// (measureOwedIndexTotals).
func (w *liveWrite) abandoned(panicked bool) {
	w.owedIndex, w.totalsMeasured = false, false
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

// docTree is the document whole, as the transaction reads it (documentTree): a rendering of an
// agent edit that read only the blocks it touched is read again whole from the write's state.
func (s *Service) docTree(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*pmdoc.Node, error) {
	tree, write, err := s.documentTree(ctx, artifactID, schema)
	if err != nil {
		return nil, err
	}
	if whole, err := tree.Whole(); err == nil {
		return whole, nil
	}
	valid, err := s.readForkTree(ctx, write, schema)
	return valid.Node(), err
}

// documentTree is the document as the transaction reads it, with the transaction's write of it
// where it holds one: that write's rendering where the write can take it (reuseRendering), which
// is sparse after an agent edit that read only the blocks it touched, and otherwise a whole read.
func (s *Service) documentTree(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*pmdoc.SparseDocument, *liveWrite, error) {
	fork, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return nil, nil, err
	}
	if fork != nil {
		write := joinedLiveWrite(ctx, artifactID)
		if rendering, reused := s.reuseRendering(write, "docTree"); reused {
			return rendering.tree, write, nil
		}
		valid, err := s.readForkTree(ctx, write, schema)
		return pmdoc.WholeDocument(valid.Node()), write, err
	}
	tree, err := s.roomTree(ctx, artifactID, schema)
	return pmdoc.WholeDocument(tree), nil, err
}

func (s *Service) roomTree(ctx context.Context, artifactID string, schema pmdoc.SchemaContext) (*pmdoc.Node, error) {
	ctx = withSchemaContext(ctx, schema)
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	var tree *pmdoc.Node
	var treeErr error
	var unstored []byte
	behind, stale := false, false
	err = s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		if s.closeStaleRoom(artifactID, s.instanceOf(doc), deletes) {
			stale = true
			return
		}
		if !s.roomHoldsHead(doc, head) {
			behind = true
			unstored, treeErr = s.unstoredShare(artifactID, doc)
			return
		}
		tree, treeErr = s.liveTreeForSchema(doc, schema)
	})
	if treeErr != nil {
		return nil, treeErr
	}
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return nil, err
	}
	if stale {
		return s.storedTree(ctx, artifactID, schema)
	}
	if behind {
		return s.storedWithUpdates(ctx, artifactID, unstored, schema)
	}
	return tree, nil
}

func (s *Service) readForkTree(ctx context.Context, write *liveWrite, schema pmdoc.SchemaContext) (pmdoc.ValidDocument, error) {
	s.forkTrees.read.Add(1)
	write.countForkTreeRead("ReadInTransaction")
	return s.readWriteState(ctx, write, schema)
}

func (s *Service) reuseRendering(write *liveWrite, at string) (renderedTree, bool) {
	rendering, ok := write.rendering()
	if !ok || !rendering.schema.EqualEffective(write.schema) {
		return renderedTree{}, false
	}
	s.forkTrees.renderingReused.Add(1)
	if s.checkRendering != nil {
		s.checkRendering(at, write)
	}
	return rendering, true
}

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
		// The operation moves the room's credit sequence, the change token a close compares
		// (recordClosedAt), though the write keeps no number of it; creditSeq is atomic, so that
		// needs no room lock.
		write.state.creditSeq.Add(1)
		write.edited = true
	}
}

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
	write.releaseFork()
	if !s.roomHeld(write.artifactID) {
		if len(write.updates) > 0 {
			s.scheduleSettle(write.artifactID)
		}
		s.recordPublishedLoss(write)
		return
	}
	if len(write.updates) == 0 {
		s.keepPointRendering(write)
	}
	for index, update := range write.updates {
		var shadow *roomShadow
		if index == len(write.updates)-1 {
			shadow = write.shadow
		}
		err := s.publishLiveUpdate(write.artifactID, update, write.versions[index], write.renderings[index], shadow, write)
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

func (s *Service) keepPointRendering(write *liveWrite) {
	rendering, mark := write.pointRendering, write.forkRead
	if mark.cursor == nil || !rendering.madeUnder(write.schema) {
		return
	}
	live := s.srv.GetDoc(write.artifactID)
	if live == nil {
		return
	}
	room := s.renderingOf(live)
	if room == nil {
		return
	}
	live.View(func(*crdt.ApplyView) {
		if room.cursor != mark.cursor || room.seq != mark.seq {
			return
		}
		cache := &room.resident
		cache.mu.Lock()
		defer cache.mu.Unlock()
		held := cache.rendering
		if held == nil {
			held = room.rendering
		}
		if held.madeUnder(rendering.schema) {
			return
		}
		cache.entry, cache.flight, cache.rendering = nil, nil, rendering
	})
}

func (s *Service) publishLiveUpdate(room string, update []byte, version persistence.Version, rendering publishedRendering, shadow *roomShadow, write *liveWrite) error {
	ctx := withOwnerVerified(context.Background())
	slot := s.prepareSuppressedPersistence(room)
	origin := &liveWriteOrigin{slot: slot, rendering: rendering, shadow: shadow, write: write}
	recorded, err := s.applyCaptured(ctx, room, origin, func(doc *crdt.Doc) error {
		instance := s.instanceOf(doc)
		if instance != nil {
			instance.hold.add(int64(version))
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
		if errors.Is(err, websocket.ErrRoomNotFound) {
			return nil
		}
		return fmt.Errorf("broadcast committed live document write: %w", err)
	}
	return nil
}

func (s *Service) finishLiveWrite(write *liveWrite) {
	if write.finished {
		return
	}
	write.finished = true
	write.releaseFork()
	// The write is over, so the room's commits are nobody's to record (liveWriteRegistration).
	s.endWriteRegistration(write)
	write.private, write.pointRendering, write.parked = nil, nil, nil
	write.prevalidated = nil
	write.storedState, write.touched, write.touchedItems, write.roomNames = nil, nil, nil, nil
	write.updates, write.renderings = nil, nil
	write.shadow = nil
	write.readAskBlocks = nil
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
	w.scope.mu.Lock()
	defer w.scope.mu.Unlock()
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
	write.scope.mu.Lock()
	defer write.scope.mu.Unlock()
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
