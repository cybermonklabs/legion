package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type liveWrite struct {
	artifactID         string
	state              *roomState
	ownerClosed        bool
	deletes            int64
	generation         int64
	clientID           crdt.ClientID
	private            *crdt.Doc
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
	rendered           *pmdoc.RenderedDocument
	pointRendering     *layoutRendering
	forkRead           forkReadMark
	anchorsTree        *pmdoc.Node
	removedMarkBlocks  map[pmdoc.MarkRef]markRecord
	uploadVerdicts     map[anchorRowKey]markRecord
	readTree           *pmdoc.Node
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
	layout             *pmdoc.Layout
	registration       *liveWriteRegistration
	roomNames          map[string]roomName
	parked             []byte
	replayed           int
	released           bool
	storedState        *crdt.Doc
	storedStateCause   string
	spec               speculation
	touched            map[string]struct{}
	touchedItems       map[crdt.ID]struct{}
	touchedUnplaced    bool
	touchedChildren    bool
	scope              *blockWorkScope
	wholeWork          int
	wholeCauses        []string
	forkTreeReads      uint64
	loadWhole          bool
	loadCounted        bool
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
}

type publishedRendering struct {
	forkReadMark
	rendered   *layoutRendering
	forkVector crdt.StateVector
}

type stagedMarks struct {
	uploaded []anchoredMark
	decided  map[anchorRowKey]markRecord
	removed  []map[pmdoc.MarkRef]markRecord
}

func (m *stagedMarks) record(write *liveWrite) {
	write.recordUploadVerdicts(m.uploaded, m.decided)
	for _, removed := range m.removed {
		write.recordRemovedMarks(removed)
	}
}

func (l *Ledger) stagedMarksOf(write *liveWrite) *stagedMarks {
	marks := l.staged.marks[write.artifactID]
	if marks == nil {
		marks = &stagedMarks{}
		if l.staged.marks == nil {
			l.staged.marks = map[string]*stagedMarks{}
		}
		l.staged.marks[write.artifactID] = marks
	}
	return marks
}

func (l *Ledger) stageUploadVerdicts(write *liveWrite, rows []anchoredMark, decided map[anchorRowKey]markRecord) {
	if !l.stepping {
		write.recordUploadVerdicts(rows, decided)
		return
	}
	marks := l.stagedMarksOf(write)
	marks.uploaded, marks.decided = rows, decided
}

func (l *Ledger) stageRemovedMarks(write *liveWrite, removed map[pmdoc.MarkRef]markRecord) {
	if !l.stepping {
		write.recordRemovedMarks(removed)
		return
	}
	marks := l.stagedMarksOf(write)
	marks.removed = append(marks.removed, removed)
}

func (w *liveWrite) recordRemovedMarks(removed map[pmdoc.MarkRef]markRecord) {
	if len(removed) == 0 {
		return
	}
	if w.removedMarkBlocks == nil {
		w.removedMarkBlocks = make(map[pmdoc.MarkRef]markRecord, len(removed))
	}
	for ref, record := range removed {
		if _, recorded := w.removedMarkBlocks[ref]; !recorded {
			w.removedMarkBlocks[ref] = record
		}
	}
}

func (w *liveWrite) recordUploadVerdicts(rows []anchoredMark, decided map[anchorRowKey]markRecord) {
	for _, row := range rows {
		key := row.rowKey()
		verdict, judged := decided[key]
		if !judged {
			continue
		}
		if record, recorded := w.markRecordOf(row); recorded && record.kind != markUnknown {
			continue
		}
		if w.uploadVerdicts == nil {
			w.uploadVerdicts = make(map[anchorRowKey]markRecord, len(decided))
		}
		w.uploadVerdicts[key] = verdict
	}
}

func (w *liveWrite) markRecordOf(row anchoredMark) (markRecord, bool) {
	if verdict, judged := w.uploadVerdicts[row.rowKey()]; judged {
		return verdict, true
	}
	record, removed := w.removedMarkBlocks[row.markRef()]
	return record, removed
}

func joinedLiveWrite(ctx context.Context, artifactID string) *liveWrite {
	return ledgerFrom(ctx).liveWriteFor(artifactID)
}

func (s *Service) joinLiveWrite(ctx context.Context, ledger *Ledger, artifactID string) (*liveWrite, error) {
	if write := ledger.liveWriteFor(artifactID); write != nil {
		return write, nil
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

func (s *Service) openLiveWrite(ctx context.Context, ledger *Ledger, artifactID string) (*liveWrite, error) {
	write := &liveWrite{
		artifactID: artifactID, clientID: crdt.NewClientID(), done: make(chan struct{}),
		registration: &liveWriteRegistration{touched: map[string]blockTouch{}},
	}
	write.scope = &blockWorkScope{service: s, write: write}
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
		if err := s.awaitEarlierWork(ctx, previousWriter, done); err != nil {
			return nil, err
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
		if err := s.awaitEarlierWork(ctx, previousWriter, writer.done); err != nil {
			return err
		}
	}
}

const previousWriter = "the document's previous writer"

// awaitEarlierWork waits for work, the document's previous writer or the retirement of its room, to close done. After its
// commit that writer may load the room it publishes into, and then reads its text back, so a write's transaction waits for
// writerWait, one of each, at most. The session's own idle bound covers the first writerGrace of the wait: consecutive writes
// of one document wait for each other often and briefly, and the longer bound costs three statements.
func (s *Service) awaitEarlierWork(ctx context.Context, work string, done <-chan struct{}) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	err := store.Within(ctx, s.log(), s.writerWait, work, func(limited context.Context) error {
		grace := time.NewTimer(s.writerGrace)
		defer grace.Stop()
		select {
		case <-done:
			return nil
		case <-limited.Done():
			return limited.Err()
		case <-grace.C:
		}
		var gaveUp error
		lost := store.AllowIdleDuring(ctx, tx, s.writerWait, func() {
			select {
			case <-done:
			case <-limited.Done():
				gaveUp = limited.Err()
			}
		})
		if gaveUp != nil {
			return gaveUp
		}
		return lost
	})
	if errors.Is(err, store.ErrLimitReached) {
		return fmt.Errorf("%w: %v", ErrServiceUnavailable, err)
	}
	return err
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
	if forkRead != nil {
		forkRead(write.artifactID)
	}
	if s.checkRendering != nil {
		s.checkRendering("fork", write)
	}
	return s.changeDocument(ctx, write)
}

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
	stored, deletes, err := historyHeadUnderDocumentLock(ctx, tx, write.artifactID)
	if err != nil {
		return err
	}
	write.deletes = deletes
	write.registration.readAt(deletes)
	live, err := s.roomToForkFrom(ctx, write, stored, deletes)
	if err != nil {
		return err
	}
	if live != nil {
		return s.warmPoint(write, live)
	}
	return s.coldFork(ctx, write, stored, deletes)
}

func (s *Service) roomToForkFrom(ctx context.Context, write *liveWrite, stored historyHead, deletes int64) (*crdt.Doc, error) {
	if err := s.residentCursorResolved(ctx, write.artifactID); err != nil {
		return nil, err
	}
	live := s.residentRoomAt(write.artifactID, deletes)
	if live == nil {
		return nil, nil
	}
	behind, err := s.roomBehindHead(ctx, write.artifactID, live, stored)
	if err != nil || behind || closedIssueCommentMark(ctx, write) {
		return nil, err
	}
	return live, nil
}

func closedIssueCommentMark(ctx context.Context, write *liveWrite) bool {
	return write.ownerClosed && commentMarkAnchor(ctx)
}

func (s *Service) roomBehindHead(ctx context.Context, room string, live *crdt.Doc, stored historyHead) (bool, error) {
	cursor := s.cursorOf(live)
	if cursor == nil {
		return false, nil
	}
	read := transactionCursor(ctx, room, cursor)
	if err := read.resolved(ctx); err != nil {
		return false, err
	}
	stand := standOf(read)
	if !roomOffHistory(stand, stored) {
		return false, nil
	}
	if stored.generation > stand.generation {
		s.catchUps.request(room, catchUpAsked)
	}
	return true, nil
}

func (s *Service) warmPoint(write *liveWrite, live *crdt.Doc) error {
	seq := write.state.creditSeq.Load()
	if s.afterForkAuthorsTake != nil {
		s.afterForkAuthorsTake(write.artifactID)
	}
	state := s.renderingOf(live)
	var held *layoutRendering
	point, read, settles, err := s.atPoint(write.artifactID, live, func(at roomPoint, _ *crdt.ApplyView) {
		if state != nil {
			held = state.heldRendering()
			state.registerLiveWrite(write.registration, at.seq)
		}
		s.commitHooks.forkPointPosition(write.artifactID)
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
	if point.cursor != nil {
		write.generation = point.cursor.historyGeneration()
	}
	write.point, write.forkSeq, write.forkHold, write.cold = point, seq, hold, false
	write.forkRead, write.pointRendering = read.mark, held
	return nil
}

func (s *Service) loadForWrite(ctx context.Context, artifactID string) (loaded StoredLoad, err error) {
	err = whileLoading(ctx, func() (err error) {
		loaded, err = s.persistence.LoadRoom(ctx, artifactID)
		return err
	})
	return loaded, err
}

func clientEndedLoad(ctx context.Context, err error) error {
	if !errors.Is(err, context.Canceled) && store.ClientLeft(ctx, err) {
		return fmt.Errorf("%w: %w", context.Canceled, err)
	}
	return err
}

func (s *Service) coldFork(ctx context.Context, write *liveWrite, stored historyHead, deletes int64) error {
	document, err := s.coldDocument(ctx, write)
	if err != nil {
		return err
	}
	live, err := s.roomToForkFrom(ctx, write, stored, deletes)
	if err != nil {
		return err
	}
	if live != nil {
		return s.warmPoint(write, live)
	}
	write.blockWork().loadedState(blockWorkColdLoad)
	write.takeCold(document.Doc, document.Stamp.Version, document.Generation)
	if live := s.residentRoomAt(write.artifactID, deletes); live != nil {
		if rendering := s.renderingOf(live); rendering != nil {
			live.View(func(*crdt.ApplyView) { rendering.registerLiveWrite(write.registration, rendering.seq) })
		}
	}
	return nil
}

func (s *Service) coldDocument(ctx context.Context, write *liveWrite) (LoadedDocument, error) {
	document, err := s.preloaded(ctx, write)
	if err != nil {
		return LoadedDocument{}, s.coldLoadFailed(ctx, write.artifactID, err)
	}
	if document == nil && !foldsFirst(ctx, write.artifactID) {
		var loaded LoadedDocument
		err := whileLoading(ctx, func() (err error) {
			loaded, err = s.persistence.LoadForEdit(ctx, write.artifactID, write.clientID)
			return err
		})
		if err != nil {
			return LoadedDocument{}, s.coldLoadFailed(ctx, write.artifactID, err)
		}
		document = &loaded
	}
	if document != nil && document.Doc != nil {
		loaded := *document
		*document = LoadedDocument{}
		return loaded, nil
	}
	loaded, err := s.loadForWrite(ctx, write.artifactID)
	if err != nil {
		return LoadedDocument{}, s.coldLoadFailed(ctx, write.artifactID, err)
	}
	fork, err := buildFork(write.clientID, loaded.Update)
	if err != nil {
		s.failRoom(write.artifactID, fmt.Errorf("decode live document: %w", err))
		return LoadedDocument{}, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	return LoadedDocument{Doc: fork, Stamp: DocumentStamp{Version: int64(loaded.Version)}, Generation: loaded.Generation}, nil
}

func (s *Service) coldLoadFailed(ctx context.Context, room string, err error) error {
	err = clientEndedLoad(ctx, err)
	if blamesDocument(err) {
		s.failRoom(room, err)
	}
	return editLoadError(err)
}

func (w *liveWrite) takeCold(private *crdt.Doc, loaded, generation int64) {
	w.clientID = private.ClientID()
	w.private, w.point, w.forkSeq, w.cold = private, roomPoint{}, 0, true
	w.forkRead, w.pointRendering = forkReadMark{}, nil
	w.forkHold = &roomHold{loaded: loaded}
	w.generation = generation
}

func (s *Service) foldPrivate(ctx context.Context, op *liveOperation) error {
	write := op.write
	loaded, err := s.loadForWrite(ctx, write.artifactID)
	if err != nil {
		return editLoadError(clientEndedLoad(ctx, err))
	}
	folded, err := buildFork(write.clientID, loaded.Update)
	if err != nil {
		return fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	write.blockWork().loadedState(blockWorkDecodeCap)
	_, spec, err := s.speculateOperation(write, folded, func(*crdt.Transaction) error { return nil }, op.updates...)
	if err != nil {
		return err
	}
	write.private, op.doc, op.spec = folded, folded, spec
	return nil
}

func (w *liveWrite) reseatRebuilt(seed []byte, generation int64) (*crdt.Doc, error) {
	private, err := buildFork(crdt.NewClientID(), seed)
	if err != nil {
		return nil, fmt.Errorf("decode rebuilt document: %w", err)
	}
	w.clientID = private.ClientID()
	w.private, w.point, w.forkSeq, w.cold = private, roomPoint{}, 0, true
	w.forkRead, w.pointRendering = forkReadMark{}, nil
	w.rebuilt, w.rebuiltAt = true, len(w.updates)
	w.storedState = nil
	w.generation = generation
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

func (w *liveWrite) historyGeneration() int64 {
	return w.point.cursor.historyGeneration()
}

func (w *liveWrite) resolved(ctx context.Context) error {
	return w.point.cursor.resolved(ctx)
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
	if w.rendered == nil || w.rendered.Schema != pmdoc.ServedSchema() {
		return renderedTree{}, false
	}
	return w.storedRendering(), true
}

func (w *liveWrite) storedRendering() renderedTree {
	return renderedTree{tree: w.rendered.Tree, markdown: w.rendered.Markdown, offsets: w.rendered.Offsets, layout: w.rendered.Layout, schema: w.rendered.Schema}
}

func (s *Service) renderingBefore(write *liveWrite, before pmdoc.ValidDocument, schema pmdoc.Schema, startErr error) func() (*pmdoc.RenderedDocument, error) {
	var known *pmdoc.RenderedDocument
	path := &s.renderPaths.beforeFromWrite
	switch {
	case startErr != nil:
	case write.rendered != nil:
		if write.rendered.Schema == schema {
			known = write.rendered
		}
	case write.pointRendering.madeUnder(schema):
		known, path = write.pointRendering.of(before.Node()), &s.renderPaths.beforeFromRoom
	}
	return sync.OnceValues(func() (*pmdoc.RenderedDocument, error) {
		if startErr != nil {
			return nil, startErr
		}
		if known != nil {
			path.Add(1)
			return known, nil
		}
		s.renderPaths.beforeRendered.Add(1)
		return renderedDocumentOf(schema, before)
	})
}

func (w *liveWrite) releaseFork() {
	w.rendered, w.anchorsTree = nil, nil
}

func (w *liveWrite) abandoned(panicked bool) {
	if len(w.updates) == 0 {
		w.opened, w.pointInside, w.pointRead = false, false, false
		w.point, w.forkRead, w.forkSeq, w.forkHold = roomPoint{}, forkReadMark{}, 0, nil
		w.private, w.pointRendering, w.parked, w.storedState = nil, nil, nil, nil
		w.releaseFork()
		return
	}
	w.replayed, w.storedState = len(w.updates), nil
	if panicked || len(w.parked) > 0 {
		w.pointRendering = nil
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
	stored, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	var tree *pmdoc.Node
	var treeErr error
	var behind *crdt.Doc
	stale := false
	err = s.whileRoomLoads(ctx, artifactID, func() error {
		return s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
			if s.closeStaleRoom(artifactID, s.instanceOf(doc), deletes) {
				stale = true
				return
			}
			if !s.roomHoldsHead(doc, stored) {
				behind = doc
				return
			}
			tree, treeErr = s.liveTree(doc)
		})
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
	if behind != nil {
		return s.treeBehindHead(ctx, artifactID, behind)
	}
	return tree, nil
}

func (s *Service) readForkTree(ctx context.Context, write *liveWrite) (pmdoc.ValidDocument, error) {
	s.forkTrees.read.Add(1)
	write.countForkTreeRead("ReadInTransaction")
	return s.readWriteState(ctx, write)
}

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
		write.state.creditSeq.Add(1)
		write.edited = true
	}
}

func (s *Service) publishLiveWrite(write *liveWrite) {
	retire := false
	defer func() {
		s.finishLiveWrite(write)
		if retire {
			s.catchUps.request(write.artifactID, catchUpAsked)
		}
	}()
	s.hooks.parkAfterCommit(s.logger, write.artifactID)
	defer s.closeShadow(write)
	defer s.measureWindow(write)
	if s.beforePublish != nil {
		s.beforePublish(write)
	}
	write.releaseFork()
	held := s.roomHeld(write.artifactID)
	if live := s.srv.GetDoc(write.artifactID); live != nil && !s.roomAtGeneration(write.artifactID, live, write.generation) {
		held = false
		retire = true
	}
	if !held {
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
		err := s.publishLiveUpdate(write.artifactID, write.generation, update, write.versions[index], write.renderings[index], shadow)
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

func (s *Service) publishLiveUpdate(room string, generation int64, update []byte, version persistence.Version, rendering publishedRendering, shadow *roomShadow) error {
	ctx := withOwnerVerified(context.Background())
	slot := s.prepareSuppressedPersistence(room)
	origin := &liveWriteOrigin{slot: slot, rendering: rendering, shadow: shadow}
	recorded, err := s.applyCaptured(ctx, room, origin, func(doc *crdt.Doc) error {
		if !s.roomAtGeneration(room, doc, generation) {
			return nil
		}
		instance := s.instanceOf(doc)
		if instance != nil {
			instance.hold.add(int64(version))
			takeUnpublishedVersion(&instance.cursor, version)
		}
		if err := crdt.ApplyUpdateV1(doc, update, origin); err != nil {
			return err
		}
		if instance != nil {
			instance.cursor.publishedVersion(version)
		}
		return nil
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
	s.endWriteRegistration(write)
	write.private, write.pointRendering, write.parked, write.storedState = nil, nil, nil, nil
	write.touched, write.touchedItems, write.roomNames = nil, nil, nil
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
