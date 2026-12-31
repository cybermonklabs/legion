package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const maxClientDraws = 3

var errClientCollided = errors.New("the document already holds the write's client")
var errMovedPastReadPoint = fmt.Errorf("%w: the room committed past the write's read point before the write's speculation", ErrServiceUnavailable)

func (s *Service) speculationDocument(write *liveWrite) (*crdt.Doc, error) {
	if write.storedState != nil {
		return write.storedState, nil
	}
	if write.cold {
		if write.private == nil {
			return nil, errForkReleased
		}
		return write.private, nil
	}
	live := s.residentRoomAt(write.artifactID, write.deletes)
	if live == nil {
		return nil, errForkReleased
	}
	return live, nil
}

func (s *Service) releasedSinceReadPoint(write *liveWrite, doc *crdt.Doc) error {
	if write.cold || !write.opened || write.storedState != nil {
		return nil
	}
	if s.committedSince(write.artifactID, doc, write.point) {
		return errForkReleased
	}
	return nil
}

func (s *Service) readPointRoom(write *liveWrite, doc *crdt.Doc) (*roomRendering, bool) {
	if write.cold || !write.opened || write.storedState != nil {
		return nil, false
	}
	if write.point.cursor == nil || write.point.cursor != s.cursorOf(doc) {
		return nil, true
	}
	room := s.renderingOf(doc)
	return room, room == nil
}

func (s *Service) operationDocument(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	write.pointRead = true
	return s.writeStateAt(ctx, write)
}

func (s *Service) changeDocument(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	if write.mayRetakeReadPoint() {
		if live, err := s.speculationDocument(write); err == nil && write.point.cursor != nil && write.point.cursor == s.cursorOf(live) {
			return live, nil
		}
	}
	return s.writeStateAt(ctx, write)
}

func (s *Service) writeStateAt(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	if write.storedState != nil {
		return write.storedState, nil
	}
	live, gone := s.speculationDocument(write)
	stands := gone == nil && s.releasedSinceReadPoint(write, live) == nil
	if write.replayed > 0 {
		if !stands {
			return nil, s.releaseLiveOperation(write, releaseAfterAbandon)
		}
		write.storedStateCause = "an abandoned operation"
		return s.writeStoredState(ctx, write)
	}
	if stands {
		return live, nil
	}
	if write.cold || !write.opened {
		return nil, gone
	}
	held := write.registration
	if held == nil {
		return nil, s.releaseLiveOperation(write, releaseNoRegistration)
	}
	counts := held.kindTheRest()
	if !counts.readPoint {
		return nil, s.releaseLiveOperation(write, releaseNoRegistration)
	}
	if counts.unknown {
		return nil, s.releaseLiveOperation(write, releaseUnknownCommit)
	}
	s.liveWrites.countStoredStatePath(counts)
	var causes []string
	if counts.parked > 0 {
		causes = append(causes, "parked work")
	}
	if counts.fragment > 0 {
		causes = append(causes, "a changed fragment")
	}
	if counts.margin > 0 {
		causes = append(causes, "a margin-only commit")
	}
	write.storedStateCause = strings.Join(causes, ",")
	if write.storedStateCause == "" {
		write.storedStateCause = "a replaced room"
		if gone != nil {
			write.storedStateCause = "a departed room"
		}
	}
	return s.writeStoredState(ctx, write)
}

func (w *liveWrite) mayRetakeReadPoint() bool {
	return !w.cold && w.opened && w.storedState == nil && w.replayed == 0 && !w.rebuilt &&
		len(w.updates) == 0 && !w.pointRead && !w.conditional
}

func (w *liveWrite) forkReadInSpeculation() bool {
	return w.conditionalEdit && w.mayRetakeReadPoint()
}

func (s *Service) retakeReadPoint(write *liveWrite, room *roomRendering) {
	write.point.seq = room.seq
	write.forkSeq = write.state.creditSeq.Load()
	write.forkRead = forkReadMark{roomPoint: write.point}
	write.pointRendering = room.heldRendering()
	write.parked, write.pointInside = nil, false
	room.registerLiveWrite(write.registration, write.point.seq)
	s.liveWrites.readPointsRetaken.Add(1)
}

func (s *Service) writeStoredState(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	doc, client, err := s.loadWriteState(ctx, write)
	if err != nil {
		return nil, err
	}
	write.clientID, write.storedState = client, doc
	return doc, nil
}

func (s *Service) loadWriteState(ctx context.Context, write *liveWrite) (*crdt.Doc, crdt.ClientID, error) {
	if write.rebuilt {
		doc, err := rebuiltWriteState(write)
		return doc, write.clientID, err
	}
	loaded, err := s.persistence.Load(ctx, write.artifactID)
	if err != nil {
		if store.ClientLeft(ctx, err) {
			return nil, 0, clientEndedLoad(ctx, err)
		}
		if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, 0, err
		}
		return nil, 0, fmt.Errorf("%w: read the document's rows for a live write's stored state: %w", ErrServiceUnavailable, err)
	}
	write.blockWork().loadedState("write's stored state")
	doc, err := buildFork(write.clientID, loaded.Update)
	loaded.Update = nil
	if err != nil {
		return nil, 0, fmt.Errorf("%w: decode the document's rows for a live write's stored state: %w", ErrDocumentUnloadable, err)
	}
	apply := func(what string, update []byte) error {
		if len(update) == 0 {
			return nil
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return fmt.Errorf("%w: apply %s to a live write's stored state: %w", ErrServiceUnavailable, what, err)
		}
		return nil
	}
	for _, update := range s.readPointRoomUpdates(write) {
		if err := apply("the room's updates through the read point", update); err != nil {
			return nil, 0, err
		}
	}
	if err := apply("the read point's parked work", write.parked); err != nil {
		return nil, 0, err
	}
	client := doc.ClientID()
	if err := applyWriteUpdates(doc, write.updates, write.replayed); err != nil {
		return nil, 0, fmt.Errorf("%w: rebuild a live write's stored state: %w", ErrServiceUnavailable, err)
	}
	if write.replayed > 0 {
		client = doc.ClientID()
	}
	return doc, client, nil
}

func rebuiltWriteState(write *liveWrite) (*crdt.Doc, error) {
	doc, err := buildFork(write.clientID, nil)
	if err != nil {
		return nil, err
	}
	if err := applyWriteUpdates(doc, write.priors(), max(0, write.replayed-write.rebuiltAt)); err != nil {
		return nil, fmt.Errorf("%w: rebuild a rebuilt write's state: %w", ErrServiceUnavailable, err)
	}
	return doc, nil
}

func (s *Service) readPointRoomUpdates(write *liveWrite) [][]byte {
	if len(write.updates) > 0 || write.flushed != nil {
		if write.flushed == nil {
			return nil
		}
		updates := make([][]byte, 0, len(write.flushed.classes))
		for _, class := range write.flushed.classes {
			updates = append(updates, class.update)
		}
		return updates
	}
	if write.point.cursor == nil {
		return nil
	}
	state := s.lockExistingState(write.artifactID)
	if state == nil {
		return nil
	}
	defer s.unlockState(write.artifactID, state)
	var updates [][]byte
	for _, class := range state.updateClasses {
		if class.cursor != write.point.cursor || !class.durable || class.seq > write.point.seq || class.stored.Load() {
			continue
		}
		updates = append(updates, class.update)
	}
	return updates
}

func applyWriteUpdates(doc *crdt.Doc, updates [][]byte, replayed int) error {
	for index, update := range updates {
		if len(update) == 0 {
			continue
		}
		var err error
		if index < replayed {
			err = crdt.ApplyUpdateV1(doc, update, nil)
		} else {
			err = crdt.ApplyUpdateV1With(doc, update, nil, crdt.WithoutPendingRetry())
		}
		if err != nil {
			return fmt.Errorf("apply the write's own update %d: %w", index, err)
		}
	}
	return nil
}

func (s *Service) endWriteRegistration(write *liveWrite) {
	if live := s.srv.GetDoc(write.artifactID); live != nil {
		s.renderingOf(live).endLiveWrite(write.registration)
	}
}

const (
	releaseTargetBlock    = "a commit of the target block"
	releaseStructural     = "a structural commit"
	releaseCountedCatchUp = "a counted catch-up"
	releaseAfterAbandon   = "an operation after an abandoned one"
	releaseClientCollided = "a client that collided three times"
	releaseNoRegistration = "a read point behind no room"
	releaseUnknownCommit  = "a commit the room could not read"
)

var liveWriteReleaseCauses = [...]string{
	releaseTargetBlock, releaseStructural, releaseCountedCatchUp, releaseAfterAbandon,
	releaseClientCollided, releaseNoRegistration, releaseUnknownCommit,
}

type liveWriteCounts struct {
	storedStateParked          atomic.Uint64
	storedStateChangedFragment atomic.Uint64
	storedStateMarginOnly      atomic.Uint64
	readPointsRetaken          atomic.Uint64
	releasedTouchedBlock       atomic.Uint64
	releasedFragmentChildren   atomic.Uint64
	releasedCountedCatchUp     atomic.Uint64
	releasedAfterAbandon       atomic.Uint64
	releasedClientCollided     atomic.Uint64
	releasedNoRegistration     atomic.Uint64
	releasedUnknownCommit      atomic.Uint64
}

func (c *liveWriteCounts) counter(cause string) *atomic.Uint64 {
	switch cause {
	case releaseTargetBlock:
		return &c.releasedTouchedBlock
	case releaseStructural:
		return &c.releasedFragmentChildren
	case releaseCountedCatchUp:
		return &c.releasedCountedCatchUp
	case releaseAfterAbandon:
		return &c.releasedAfterAbandon
	case releaseClientCollided:
		return &c.releasedClientCollided
	case releaseNoRegistration:
		return &c.releasedNoRegistration
	case releaseUnknownCommit:
		return &c.releasedUnknownCommit
	}
	return nil
}

func (c *liveWriteCounts) releasesByCause() map[string]uint64 {
	counts := make(map[string]uint64, len(liveWriteReleaseCauses))
	for _, cause := range liveWriteReleaseCauses {
		if counter := c.counter(cause); counter != nil {
			counts[cause] = counter.Load()
		}
	}
	return counts
}

func (c *liveWriteCounts) countStoredStatePath(counts liveWriteCommitCounts) {
	if counts.parked > 0 {
		c.storedStateParked.Add(1)
	}
	if counts.fragment > 0 {
		c.storedStateChangedFragment.Add(1)
	}
	if counts.margin > 0 {
		c.storedStateMarginOnly.Add(1)
	}
}

func (s *Service) releaseLiveOperation(write *liveWrite, cause string, about ...any) error {
	if counter := s.liveWrites.counter(cause); counter != nil {
		counter.Add(1)
	}
	s.log().Info("dispatch: release a live write's operation", append([]any{"room", write.artifactID, "cause", cause}, about...)...)
	write.released = true
	return errForkReleased
}

func (s *Service) refuseStoredStateConflict(write *liveWrite, touched operationTouch) error {
	if write.storedState == nil && !write.cold {
		return nil
	}
	held := write.registration
	if held == nil {
		return nil
	}
	cause, block := func() (string, string) {
		held.mu.Lock()
		defer held.mu.Unlock()
		if held.commits == 0 {
			return "", ""
		}
		if held.unknown {
			return releaseUnknownCommit, ""
		}
		for id := range held.touched {
			_, changed := touched.ids[id]
			if _, earlier := write.touched[id]; !changed && !earlier {
				continue
			}
			if _, carried := held.caughtUp[id]; carried {
				return releaseCountedCatchUp, id
			}
			return releaseTargetBlock, id
		}
		unplaced := touched.unplaced || write.touchedUnplaced
		for item := range held.items {
			_, changed := touched.items[item]
			if _, earlier := write.touchedItems[item]; !changed && !earlier && !unplaced {
				continue
			}
			name := fmt.Sprintf("the block with no id whose item is %d:%d", item.Client, item.Clock)
			if _, carried := held.caughtUpItems[item]; carried {
				return releaseCountedCatchUp, name
			}
			return releaseTargetBlock, name
		}
		if (touched.children || write.touchedChildren) && held.children {
			if held.childrenCaughtUp {
				return releaseCountedCatchUp, ""
			}
			return releaseStructural, ""
		}
		return "", ""
	}()
	if block != "" {
		return s.releaseLiveOperation(write, cause, "block", block)
	}
	if cause != "" {
		return s.releaseLiveOperation(write, cause)
	}
	return nil
}

func (w *liveWrite) foldTouched(touched operationTouch) {
	w.touchedChildren = w.touchedChildren || touched.children
	w.touchedUnplaced = w.touchedUnplaced || touched.unplaced
	for item := range touched.items {
		if w.touchedItems == nil {
			w.touchedItems = make(map[crdt.ID]struct{}, len(touched.items))
		}
		w.touchedItems[item] = struct{}{}
	}
	for id, held := range touched.renamed {
		if w.roomNames == nil {
			w.roomNames = make(map[string]roomName, len(touched.renamed))
		}
		w.roomNames[id] = held
	}
	for id := range touched.ids {
		if w.touched == nil {
			w.touched = make(map[string]struct{}, len(touched.ids))
		}
		w.touched[id] = struct{}{}
	}
}

type speculation struct {
	forkVector crdt.StateVector
	structs    int
}

func (s *Service) speculateOperation(write *liveWrite, doc *crdt.Doc, change func(*crdt.Transaction) error, staged ...[]byte) ([]byte, speculation, error) {
	room, moved := s.readPointRoom(write, doc)
	if moved {
		return nil, speculation{}, errMovedPastReadPoint
	}
	priors := slices.Concat(write.priors(), staged)
	unread := len(priors) == 0 && !write.pointInside
	first := unread && write.opened
	forkReadSeam := first && write.forkReadInSpeculation() && s.afterForkRead != nil
	for draw := 0; ; draw++ {
		var read speculation
		collided, retaken := false, false
		update, err := doc.Speculate(write.clientID, priors, func(txn *crdt.Transaction) error {
			if room != nil && room.seq != write.point.seq {
				if !write.mayRetakeReadPoint() {
					return errMovedPastReadPoint
				}
				s.retakeReadPoint(write, room)
				retaken = true
			}
			if unread && txn.StateVector()[write.clientID] != 0 {
				collided = true
				return errClientCollided
			}
			if first {
				write.forkRead.noPendingDeletes = txn.PendingDeleteRanges() == 0
				write.parked = txn.EncodePendingAsUpdateV1()
				write.pointInside = true
			}
			if forkReadSeam {
				s.afterForkRead(write.artifactID)
			}
			if write.opened {
				write.pointRead = true
			}
			if err := change(txn); err != nil {
				return err
			}
			read.forkVector = txn.StateVector()
			return nil
		}, crdt.WithoutFormatCleanup(), crdt.WithoutPendingRetry(), crdt.WithEncodeStructCount(func(structs int) { read.structs = structs }))
		if retaken {
			_, before, after := room.drain(write.point.seq)
			s.armDrainedSettle(write.artifactID, after)
			if before.settles {
				s.scheduleSettle(write.artifactID)
			}
		}
		if collided {
			if draw+1 >= maxClientDraws {
				return nil, speculation{}, fmt.Errorf("%w: the write's client collided with the document's %d times", s.releaseLiveOperation(write, releaseClientCollided), maxClientDraws)
			}
			write.clientID = crdt.NewClientID()
			continue
		}
		if err != nil {
			return nil, speculation{}, err
		}
		if first {
			if hook := s.afterFirstSpeculation.Load(); hook != nil {
				(*hook)()
			}
		}
		return update, read, nil
	}
}

func (s *Service) speculateWrite(ctx context.Context, write *liveWrite, doc *crdt.Doc, change func(*crdt.Transaction) error, staged ...[]byte) (*crdt.Doc, []byte, speculation, error) {
	update, read, err := s.speculateOperation(write, doc, change, staged...)
	if !errors.Is(err, errMovedPastReadPoint) {
		return doc, update, read, err
	}
	if doc, err = s.operationDocument(ctx, write); err != nil {
		return nil, nil, speculation{}, err
	}
	update, read, err = s.speculateOperation(write, doc, change, staged...)
	return doc, update, read, err
}

func (w *liveWrite) priors() [][]byte {
	if w.rebuilt {
		return w.updates[w.rebuiltAt:]
	}
	return w.updates
}

func (s *Service) readWriteState(ctx context.Context, write *liveWrite) (pmdoc.ValidDocument, error) {
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return pmdoc.ValidDocument{}, err
	}
	var valid pmdoc.ValidDocument
	_, _, _, err = s.speculateWrite(ctx, write, doc, func(txn *crdt.Transaction) error {
		var readErr error
		valid, readErr = treeInTransaction(txn)
		if readErr == nil {
			write.versionState = versionStateIn(txn)
		}
		return readErr
	})
	return valid, err
}

func (s *Service) readRendered(ctx context.Context, write *liveWrite, read func(*crdt.Transaction) error) error {
	if write.replayed > 0 && write.storedState == nil {
		doc, client, err := s.loadWriteState(ctx, write)
		if err != nil {
			return err
		}
		_, err = doc.Speculate(client, nil, read, crdt.WithoutFormatCleanup(), crdt.WithoutPendingRetry())
		return err
	}
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return err
	}
	_, _, _, err = s.speculateWrite(ctx, write, doc, read)
	return err
}

func (s *Service) readRenderedTree(ctx context.Context, write *liveWrite) (valid pmdoc.ValidDocument, err error) {
	s.forkTrees.read.Add(1)
	write.countForkTreeRead("ReadInTransaction")
	err = s.readRendered(ctx, write, func(txn *crdt.Transaction) error {
		var readErr error
		valid, readErr = treeInTransaction(txn)
		return readErr
	})
	return valid, err
}

func treeInTransaction(txn *crdt.Transaction) (pmdoc.ValidDocument, error) {
	fragment := txn.GetXmlFragment(fragmentName)
	if fragment == nil {
		return pmdoc.ValidDocument{}, errDocUnloaded
	}
	valid, err := pmdoc.ReadUnsharedInTransaction(txn, fragment)
	return valid, documentSchemaError(err)
}

func (s *Service) readOperationTree(write *liveWrite, txn *crdt.Transaction) (pmdoc.ValidDocument, error) {
	s.forkTrees.read.Add(1)
	write.countForkTreeRead("ReadInTransaction")
	return treeInTransaction(txn)
}

func sharedAnyUpdates(answers []roomAnswer) bool {
	for _, answer := range answers {
		if len(answer.updates) > 0 {
			return true
		}
	}
	return false
}

func (s *Service) prevalidationDocument(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	if write.opened {
		return s.writeStateDocument(write)
	}
	live, err := s.residentRoom(ctx, write.artifactID)
	if err != nil {
		return nil, err
	}
	if live != nil {
		return copyToJudgeRetries(live)
	}
	document, err := s.preloaded(ctx, write)
	if err != nil {
		return nil, editLoadError(clientEndedLoad(ctx, err))
	}
	if document != nil {
		return copyToJudgeRetries(document.Doc)
	}
	var loaded LoadedDocument
	err = whileLoading(ctx, func() (err error) {
		loaded, err = s.persistence.LoadDocument(ctx, write.artifactID)
		return err
	})
	if err != nil {
		if store.ClientLeft(ctx, err) {
			return nil, clientEndedLoad(ctx, err)
		}
		if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, errWaitingTransaction) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: load a document to judge placement retries: %w", ErrServiceUnavailable, err)
	}
	if loaded.Doc == nil {
		return newDocumentCopy(), nil
	}
	return loaded.Doc, nil
}

func copyToJudgeRetries(doc *crdt.Doc) (*crdt.Doc, error) {
	state := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(state, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		return nil, fmt.Errorf("copy a document to judge placement retries: %w", err)
	}
	return state, nil
}

func (s *Service) writeStateDocument(write *liveWrite) (*crdt.Doc, error) {
	write.pointRead = true
	doc, err := s.speculationDocument(write)
	if err != nil {
		return nil, err
	}
	write.blockWork().loadedState("loss")
	state := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(state, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		return nil, fmt.Errorf("copy a write's state to judge it: %w", err)
	}
	for _, update := range write.priors() {
		if err := crdt.ApplyUpdateV1(state, update, nil); err != nil {
			return nil, fmt.Errorf("apply a write's update to the state judging it: %w", err)
		}
	}
	return state, nil
}
