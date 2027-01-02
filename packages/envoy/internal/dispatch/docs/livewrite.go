package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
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
	fork               *crdt.Doc
	copied             preloadedEdit
	point              roomPoint
	forkSeq            uint64
	forkHold           *roomHold
	cold               bool
	coldAt             historyHead
	rebuilt            bool
	rebuiltAt          int
	updates            [][]byte
	renderings         []publishedRendering
	versions           []persistence.Version
	flushed            *RoomFlush
	shadow             *roomShadow
	rendered           *pmdoc.RenderedDocument
	renderingStored    bool
	prepared           markedTree
	forkRendering      *layoutRendering
	forkRead           forkReadMark
	anchorsTree        *pmdoc.Node
	removedMarkBlocks  map[pmdoc.MarkRef]markRecord
	uploadVerdicts     map[anchorRowKey]markRecord
	readTree           *pmdoc.Node
	written            *pmdoc.WrittenBlocks
	asRead             *crdt.Doc
	owner              *roomowner.Standing
	silent             []string
	credits            map[string]model.Actor
	creditedBy         map[string]persistence.Version
	actor              *model.Actor
	edited             bool
	keepsOpen          bool
	waited             *openRoomWaited
	passedOpenRoom     bool
	addedAskBlockIDs   map[string]struct{}
	newAskBlockIDs     map[string]struct{}
	renamedAskBlockIDs map[string]struct{}
	carriedAskAuthors  map[string]model.Actor
	loss               *lossCheck
	lost               []int
	lostVerdict        bool
	published          chan struct{}
	done               chan struct{}
	finished           bool
}

type publishedWrite struct {
	*liveWrite
	written *crdt.Doc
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
	tree       *pmdoc.Node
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
	store.WatchDocument(ledger.tx, artifactID)
	write := &liveWrite{
		artifactID: artifactID, clientID: crdt.NewClientID(), waited: openRoomWaitedOf(ctx),
		published: make(chan struct{}), done: make(chan struct{}),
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
			state.raiseByEditLocked(s.nextRoomGeneration())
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
		if writer == nil || writer.isPublished() {
			return nil
		}
		if err := s.awaitEarlierWork(ctx, previousWriter, writer.published); err != nil {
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
		fork, err = s.forkOfWritten(ctx, write)
	}
	if err != nil {
		return nil, err
	}
	if err := refuseStaleContentAt(ctx, write.deletes); err != nil {
		return nil, err
	}
	s.serviceSeams.runAfterForkRead(write.artifactID)
	s.serviceSeams.runCheckRendering("fork", write)
	return fork, nil
}

var errForkReleased = fmt.Errorf("%w: the transaction can no longer write this document: the write has ended, or an operation failed after it changed the document and the document has changed since", ErrServiceUnavailable)

func (s *Service) forkOfWritten(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	if !write.renderingStored {
		return s.rebuildFork(ctx, write)
	}
	write.clientID = crdt.NewClientID()
	fork, err := s.rebuildFork(ctx, write)
	if errors.Is(err, errForkReleased) {
		return s.forkFromTransaction(ctx, write)
	}
	return fork, err
}

func (s *Service) rebuildFork(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	var fork *crdt.Doc
	updates, generation := write.updates, write.generation
	switch {
	case write.rebuilt:
		fork, updates = crdt.New(forkOptions(write.clientID)...), write.updates[write.rebuiltAt:]
	case write.cold:
		defer accesslog.EditOf(ctx).Load()()
		var err error
		if fork, generation, err = s.storedFork(ctx, write); err != nil {
			return nil, err
		}
		updates = write.withFlushed(updates)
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
	return write.continueFork(fork, generation, updates)
}

func (s *Service) forkFromTransaction(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	defer accesslog.EditOf(ctx).Load()()
	fork, _, err := s.storedFork(ctx, write)
	if err != nil {
		return nil, err
	}
	return write.continueFork(fork, write.generation, write.withFlushed(write.updates))
}

func (w *liveWrite) withFlushed(own [][]byte) [][]byte {
	if w.flushed == nil {
		return own
	}
	updates := make([][]byte, 0, len(w.flushed.classes)+len(own))
	for _, class := range w.flushed.classes {
		updates = append(updates, class.update)
	}
	return append(updates, own...)
}

func (s *Service) storedFork(ctx context.Context, write *liveWrite) (*crdt.Doc, int64, error) {
	loaded, err := s.loadForWrite(ctx, write.artifactID)
	if err != nil {
		if store.ClientLeft(ctx, err) {
			return nil, 0, clientEndedLoad(ctx, err)
		}
		return nil, 0, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	fork, err := buildFork(write.clientID, loaded.Update)
	if err != nil {
		return nil, 0, fmt.Errorf("fork live document: %w", err)
	}
	return fork, loaded.Generation, nil
}

func (w *liveWrite) joinTypedText() *crdt.Doc {
	joined := joinedCopy(w.fork, needsDecodeCapCheck, forkOptions(w.clientID)...)
	crdt.WithClientID(w.clientID)(joined)
	w.fork, w.copied, w.forkRendering = joined, preloadedEdit{}, nil
	return joined
}

func (w *liveWrite) continueFork(fork *crdt.Doc, generation int64, updates [][]byte) (*crdt.Doc, error) {
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(fork, update, nil); err != nil {
			return nil, fmt.Errorf("fork live document with transaction writes: %w", err)
		}
	}
	w.clientID = fork.ClientID()
	w.fork, w.copied, w.forkRendering = fork, preloadedEdit{}, nil
	w.generation = generation
	return fork, nil
}

func (s *Service) readFork(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	live, stored, err := s.roomOfWrite(ctx, write)
	if err != nil {
		return nil, err
	}
	if live == nil {
		return s.coldFork(ctx, write, stored, write.deletes)
	}
	var copied preloadedEdit
	if edit := preloadedEditOf(ctx, write.artifactID); edit != nil {
		copied = edit.take()
	}
	return s.warmFork(ctx, write, live, copied)
}

func (s *Service) roomOfWrite(ctx context.Context, write *liveWrite) (live *crdt.Doc, stored historyHead, err error) {
	tx, _ := txFromContext(ctx)
	if err := s.allowWriteInject(ctx, websocket.InjectInfo{Room: write.artifactID, Op: websocket.OpApply}, !write.ownerClosed); err != nil {
		return nil, historyHead{}, fmt.Errorf("%w: %w", websocket.ErrInjectRefused, err)
	}
	stored, deletes, err := historyHeadUnderDocumentLock(ctx, tx, write.artifactID)
	if err != nil {
		return nil, historyHead{}, err
	}
	write.deletes = deletes
	if live, err = s.roomToForkFrom(ctx, write, stored, deletes); err != nil {
		return nil, historyHead{}, err
	}
	if live == nil {
		live, err = s.readyRoomToForkFrom(ctx, tx, write, stored, deletes)
	}
	return live, stored, err
}

func (s *Service) readyRoomToForkFrom(ctx context.Context, tx pgx.Tx, write *liveWrite, stored historyHead, deletes int64) (*crdt.Doc, error) {
	open := s.srv.GetDoc(write.artifactID)
	if open == nil || closedIssueCommentMark(ctx, write) || carriesLoadedDocument(ctx, write.artifactID) || !mayReadyInTransaction(ctx, tx, write.artifactID) {
		return nil, nil
	}
	ready, err := s.readyInTransaction(ctx, tx, write, open)
	if err != nil {
		return nil, editLoadError(err)
	}
	if !ready {
		return nil, nil
	}
	return s.roomToForkFrom(ctx, write, stored, deletes)
}

func (s *Service) noteDocumentOpen(ctx context.Context, artifactID string) *crdt.Doc {
	open := s.srv.GetDoc(artifactID)
	accesslog.EditOf(ctx).FoundDocument(open != nil)
	return open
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

func (s *Service) warmFork(ctx context.Context, write *liveWrite, live *crdt.Doc, copied preloadedEdit) (*crdt.Doc, error) {
	seq := write.state.creditSeq.Load()
	s.serviceSeams.runAfterForkAuthorsTake(write.artifactID)
	point, read, err := s.catchUpOpen(&copied, live)
	if err != nil {
		return nil, err
	}
	var hold *roomHold
	instance := s.instanceOf(live)
	if copied.loaded.Doc == nil {
		accesslog.EditOf(ctx).WorkedAgain(copyCase(copied))
		if instance != nil {
			copied.loaded.Stamp, copied.loaded.Generation = DocumentStamp{Version: instance.cursor.heldInDocument()}, instance.cursor.historyGeneration()
		}
		if copied.loaded.Doc, point, read, err = s.forkPoint(write.artifactID, live, write.clientID, nil); err != nil {
			return nil, err
		}
		if copied.planned || copied.room != instance || copied.seq != point.seq {
			copied.read, copied.rendered = markedTree{}, nil
		}
		copied.room, copied.seq = instance, point.seq
	}
	fork := copied.loaded.Doc
	write.clientID = fork.ClientID()
	point.cursor = nil
	if instance != nil {
		hold, point.cursor = &instance.hold, &instance.cursor
	}
	if point.cursor != nil {
		write.generation = point.cursor.historyGeneration()
	}
	write.fork, write.point, write.forkSeq, write.forkHold, write.cold = fork, point, seq, hold, false
	write.forkRead, write.forkRendering = read.mark, read.rendering
	var rendered *pmdoc.RenderedDocument
	if write.prepared, rendered = copied.prepared(); write.forkRendering == nil {
		write.rendered = rendered
	}
	write.holdCopy(copied)
	return fork, nil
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

func (s *Service) coldFork(ctx context.Context, write *liveWrite, stored historyHead, deletes int64) (*crdt.Doc, error) {
	edit, err := s.preloaded(ctx, write)
	if err != nil {
		return nil, s.coldLoadFailed(ctx, write.artifactID, err)
	}
	if edit != nil {
		if err := s.storeUnstoredText(ctx, write, edit); err != nil {
			return nil, err
		}
	}
	defer accesslog.EditOf(ctx).Load()()
	cold, err := s.coldDocument(ctx, write, edit)
	if err != nil {
		return nil, err
	}
	live, err := s.roomToForkFrom(ctx, write, stored, deletes)
	if err != nil {
		return nil, err
	}
	if live != nil {
		return s.warmFork(ctx, write, live, cold)
	}
	write.passedOpenRoom = s.srv.GetDoc(write.artifactID) != nil && !closedIssueCommentMark(ctx, write)
	write.takeCold(cold)
	write.coldAt = stored
	return write.fork, nil
}

func (s *Service) coldDocument(ctx context.Context, write *liveWrite, edit *preloadedEdit) (preloadedEdit, error) {
	if edit != nil {
		return edit.take(), nil
	}
	document, err := s.loadedUnderLock(ctx, write)
	if err != nil {
		return preloadedEdit{}, s.coldLoadFailed(ctx, write.artifactID, err)
	}
	for _, update := range write.withFlushed(nil) {
		if err := crdt.ApplyUpdateV1(document.Doc, update, nil); err != nil {
			return preloadedEdit{}, fmt.Errorf("add the text that the transaction stored to the stored document: %w", err)
		}
	}
	copied := preloadedEdit{artifactID: write.artifactID, loaded: document}
	if prepared := preloadedEditOf(ctx, write.artifactID); prepared != nil {
		copied.foldFirst = prepared.foldFirst
	}
	return copied, nil
}

func (s *Service) coldLoadFailed(ctx context.Context, room string, err error) error {
	err = clientEndedLoad(ctx, err)
	if blamesDocument(err) {
		s.failRoomOf(store.RoomAttemptFrom(ctx), room, err)
	}
	return editLoadError(err)
}

func (w *liveWrite) takeCold(edit preloadedEdit) {
	w.clientID = edit.loaded.Doc.ClientID()
	w.fork, w.point, w.forkSeq, w.cold = edit.loaded.Doc, roomPoint{}, 0, true
	w.forkRead, w.forkRendering = forkReadMark{}, nil
	w.prepared, w.rendered = edit.prepared()
	w.forkHold = &roomHold{loaded: edit.loaded.Stamp.Version}
	w.generation = edit.loaded.Generation
	w.holdCopy(edit)
}

func (w *liveWrite) holdCopy(copied preloadedEdit) {
	copied.read, copied.rendered, copied.blocks = markedTree{}, nil, nil
	w.copied = copied
}

func (w *liveWrite) reseatRebuilt(seed []byte, generation int64) (*crdt.Doc, error) {
	fork, err := buildFork(crdt.NewClientID(), seed)
	if err != nil {
		return nil, fmt.Errorf("decode rebuilt document: %w", err)
	}
	w.clientID = fork.ClientID()
	w.fork, w.point, w.forkSeq, w.cold = fork, roomPoint{}, 0, true
	w.copied, w.forkRead, w.forkRendering = preloadedEdit{}, forkReadMark{}, nil
	w.rebuilt, w.rebuiltAt = true, len(w.updates)
	w.generation = generation
	return fork, nil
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

func (w *liveWrite) tookOthersAfter(version int64) bool {
	return w.point.cursor.tookOthersAfter(version)
}

func (w *liveWrite) withOwnAppends(base int64) int64 {
	return foldAppended(base, w.flushed.appended(w.versions))
}

func (w *liveWrite) rendering(fork *crdt.Doc) (renderedTree, bool) {
	if !w.renderingStored || w.fork != fork || w.rendered.Schema != pmdoc.ServedSchema() {
		return renderedTree{}, false
	}
	return w.storedRendering(), true
}

func (w *liveWrite) renderingOf(tree *pmdoc.Node) *pmdoc.RenderedDocument {
	if w.forkRendering != nil {
		return w.forkRendering.of(tree)
	}
	return w.rendered
}

func (w *liveWrite) storedRendering() renderedTree {
	return renderedTree{tree: w.rendered.Tree, token: w.rendered.Token, markdown: w.rendered.Markdown, offsets: w.rendered.Offsets, layout: w.rendered.Layout, schema: w.rendered.Schema}
}

func (s *Service) renderingBefore(write *liveWrite, before pmdoc.ValidDocument, schema pmdoc.Schema, startErr error) func() (*pmdoc.RenderedDocument, error) {
	known, path := write.rendered, &s.renderPaths.beforeFromWrite
	if write.forkRendering != nil && startErr == nil {
		known, path = write.renderingOf(before.Node()), &s.renderPaths.beforeFromRoom
	}
	if known != nil && known.Schema != schema {
		known = nil
	}
	write.forkRendering = nil
	if known != nil && known.Schema != pmdoc.ServedSchema() {
		known = nil
	}
	if write.rendered == nil {
		write.rendered = known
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
		rendered, err := renderedDocumentOf(schema, before)
		if err == nil {
			write.rendered = rendered
		}
		return rendered, err
	})
}

func (w *liveWrite) releaseFork() {
	w.fork, w.copied, w.forkRendering, w.prepared = nil, preloadedEdit{}, nil, markedTree{}
	w.rendered, w.renderingStored, w.anchorsTree = nil, false, nil
}

func (s *Service) releasePassedFork(ctx context.Context, write *liveWrite) {
	if write == nil || write.fork == nil || len(write.updates) > 0 {
		return
	}
	if write.cold {
		if live, err := s.roomToForkFrom(ctx, write, write.coldAt, write.deletes); err == nil && live == nil {
			return
		}
	} else if live := s.srv.GetDoc(write.artifactID); live != nil && !s.committedSince(write.artifactID, live, write.point) {
		return
	}
	s.returnCopy(ctx, write)
	write.releaseFork()
}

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

func (s *Service) docTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	tree, _, err := s.docTreeAndRoom(ctx, artifactID)
	return tree, err
}

func (s *Service) docTreeAndRoom(ctx context.Context, artifactID string) (*pmdoc.Node, *roomCursor, error) {
	if write := joinedLiveWrite(ctx, artifactID); write != nil {
		if stands, err := s.renderedWithoutCopy(ctx, write); err != nil {
			return nil, nil, err
		} else if stands {
			rendering, _ := s.reuseRendering(write, nil, "docTree")
			return rendering.tree, write.point.cursor, nil
		}
	}
	fork, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return nil, nil, err
	}
	if fork != nil {
		write := joinedLiveWrite(ctx, artifactID)
		if rendering, reused := s.reuseRendering(write, fork, "docTree"); reused {
			return rendering.tree, write.point.cursor, nil
		}
		valid, err := s.readForkTree(fork)
		return valid.Node(), write.point.cursor, err
	}
	stored, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, nil, err
	}
	var tree *pmdoc.Node
	var room *roomCursor
	var treeErr error
	var behind *crdt.Doc
	stale := false
	s.noteDocumentOpen(ctx, artifactID)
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
			room = s.cursorOf(doc)
			tree, treeErr = s.liveTree(doc)
		})
	})
	if treeErr != nil {
		return nil, nil, treeErr
	}
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return nil, nil, err
	}
	if stale {
		tree, err = s.storedTree(ctx, artifactID)
		return tree, nil, err
	}
	if behind != nil {
		tree, err = s.treeBehindHead(ctx, artifactID, behind)
		return tree, s.cursorOf(behind), err
	}
	return tree, room, nil
}

func (s *Service) readForkTree(fork *crdt.Doc) (pmdoc.ValidDocument, error) {
	s.forkTrees.read.Add(1)
	return treeOfUnshared(fork)
}

func (s *Service) reuseRendering(write *liveWrite, fork *crdt.Doc, at string) (renderedTree, bool) {
	rendering, ok := write.rendering(fork)
	if !ok {
		return renderedTree{}, false
	}
	s.forkTrees.renderingReused.Add(1)
	s.serviceSeams.runCheckRendering(at, write)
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

func (s *Service) publishLiveWrite(write *liveWrite) (published publishedWrite, shown bool) {
	published.liveWrite = write
	defer func() {
		if shown {
			close(write.published)
			return
		}
		s.finishPublished(published)
	}()
	s.hooks.parkAfterCommit(s.logger, write.artifactID)
	s.serviceSeams.runBeforePublish(write)
	if write.cold {
		published.written = write.fork
	}
	write.releaseFork()
	if write.keepsOpen && len(write.updates) > 0 {
		s.keepOpen(write.artifactID)
	}
	held := s.roomHeld(write.artifactID)
	if live := s.srv.GetDoc(write.artifactID); live != nil && !s.roomAtGeneration(write.artifactID, live, write.generation) {
		held = false
		write.passedOpenRoom = true
	}
	if !held {
		if len(write.updates) > 0 {
			s.scheduleSettle(write.artifactID)
		}
		return published, true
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
		s.serviceSeams.runAfterPublishRefused(write.artifactID)
		if !errors.Is(err, ErrServiceUnavailable) {
			s.failRoom(write.artifactID, err)
		}
		return published, false
	}
	return published, true
}

func (s *Service) checkPublished(published publishedWrite) {
	defer s.finishPublished(published)
	if !published.shadow.unsharedFork() {
		published.written = nil
	}
	s.recordPublishedLoss(published.liveWrite, published.written)
}

func (s *Service) finishPublished(published publishedWrite) {
	s.closeShadow(published.liveWrite)
	s.finishLiveWrite(published.liveWrite)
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
	write.updates, write.renderings = nil, nil
	write.shadow = nil
	write.readTree, write.written, write.asRead = nil, nil, nil
	state := write.state
	state.mu.Lock()
	state.liveWriter = nil
	if state.settleDeferred {
		state.settleDeferred = false
		s.scheduleSettleLocked(write.artifactID, state)
	}
	s.unlockState(write.artifactID, state)
	if !write.isPublished() {
		close(write.published)
	}
	close(write.done)
	if write.passedOpenRoom {
		s.catchUps.request(write.artifactID, catchUpAsked)
	}
	s.closeOverLimit()
}

func (w *liveWrite) isPublished() bool {
	select {
	case <-w.published:
		return true
	default:
		return false
	}
}
