package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type roomPoint struct {
	cursor *roomCursor
	seq    uint64
}

func (s *Service) atPoint(room string, live *crdt.Doc, take func(point roomPoint, view *crdt.ApplyView)) (point roomPoint, read pointRead, settles bool, err error) {
	if live == nil {
		return roomPoint{}, pointRead{}, false, errDocUnloaded
	}
	point = roomPoint{cursor: s.cursorOf(live)}
	rendering := s.renderingOf(live)
	if rendering == nil {
		live.View(func(view *crdt.ApplyView) {
			take(point, view)
		})
		return point, pointRead{}, false, nil
	}
	live.View(func(view *crdt.ApplyView) {
		point.seq = rendering.seq
		read.mark = forkReadMark{roomPoint: point}
		if rendering.rendering != nil {
			read.markdown = &rendering.rendering.markdown
		}
		take(point, view)
	})
	if hook := s.commitHooks.beforeReadPointDrain.Load(); hook != nil {
		(*hook)(room)
	}
	_, before, after := rendering.drain(point.seq)
	s.armDrainedSettle(room, after)
	return point, read, before.settles, nil
}

func (s *Service) readPoint(room string, live *crdt.Doc) ([]byte, roomPoint, pointRead, error) {
	var encoded []byte
	point, read, settles, err := s.atPoint(room, live, func(_ roomPoint, view *crdt.ApplyView) {
		encoded = view.EncodeStateAsUpdateV1()
	})
	if settles {
		s.scheduleSettle(room)
	}
	if err != nil {
		return nil, roomPoint{}, pointRead{}, err
	}
	return encoded, point, read, nil
}

func (s *Service) forkPoint(room string, live *crdt.Doc, client crdt.ClientID, at *roomPoint) (*crdt.Doc, roomPoint, pointRead, error) {
	var fork *crdt.Doc
	point, read, settles, err := s.atPoint(room, live, func(point roomPoint, view *crdt.ApplyView) {
		if at != nil && *at != point {
			return
		}
		if hook := s.commitHooks.afterForkPointPosition.Load(); hook != nil {
			(*hook)(room)
		}
		fork = view.Clone(forkOptions(client)...)
	})
	if settles {
		s.scheduleSettle(room)
	}
	switch {
	case err != nil:
		return nil, roomPoint{}, pointRead{}, err
	case at != nil && *at != point:
		return nil, roomPoint{}, pointRead{}, errForkReleased
	}
	read.mark.noPendingDeletes = fork.PendingStats().DeleteRanges == 0
	return fork, point, read, nil
}

func (s *Service) treePoint(room string, live *crdt.Doc) (*pmdoc.Node, roomPoint, bool, error) {
	if live == nil {
		return nil, roomPoint{}, false, errDocUnloaded
	}
	fragment := s.fragmentOf(live)
	var snapshot *pmdoc.Node
	var readErr error
	point, _, settles, err := s.atPoint(room, live, func(_ roomPoint, view *crdt.ApplyView) {
		snapshot, readErr = pmdoc.ReadOwnedInView(view, fragment)
	})
	if err != nil {
		return nil, roomPoint{}, settles, err
	}
	valid, validErr := validOwnedTree(snapshot, readErr)
	if validErr != nil {
		return nil, point, settles, validErr
	}
	return valid.Node(), point, settles, nil
}

func stateTree(state []byte) (*pmdoc.Node, error) {
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		return nil, fmt.Errorf("decode the room's read state: %w", err)
	}
	return treeOf(doc)
}

func (s *Service) committedSince(room string, live *crdt.Doc, point roomPoint) bool {
	if point.cursor == nil || point.cursor != s.cursorOf(live) {
		return true
	}
	rendering := s.renderingOf(live)
	if rendering == nil {
		return true
	}
	seq := rendering.position(live)
	s.deliverRoom(room, rendering)
	return seq != point.seq
}

// RoomFlush is what one transaction stored of one room instance - a joined transaction's
// flushThrough calls, or a room's own batch (appendRoomTx, through flushRun) - the one
// cursor names: the classes, in commit order, with the version each was appended at, the class it
// was stored with (changed) and the credit its append took (credits; storedClasses). repairs are
// the versions of the repairs a settlement wrote into the instance and stored between its flushes
// (storeRepair). state is the record whose queue the classes were last taken from, which a joined
// transaction's commit holds locked while it commits and marks them (commitConsuming). through is
// the highest cutoff flushRun has read the room's queue through for this flush, set before any of
// that run is written. cut is, for a room's own batch that committed (appendRoomTx), the classes
// of its run the closed issue's gate cut (gateAppend), left queued and unstored. caller is, for a
// room's own batch, the class of the update whose call runs it (StoreUpdateStored): the update
// that call drops when the gate refuses the run or cuts caller from it, in which case appendRoomTx
// marks the room's instance (roomCursor.dropRefused) while the batch still holds the document's
// lock. A joined transaction's flush has none. service is the service the flushed room belongs
// to, which the store calls back into to run the flush (AppendRoomFlush).
//
// It crosses VersionedStore, which a test store outside this package wraps, so it is exported
// with its fields unexported: such a store can only pass it on, as it can an UpdateCredit.
type RoomFlush struct {
	service    *Service
	room       string
	cursor     *roomCursor
	state      *roomState
	through    uint64
	classes    []*queuedClass
	versions   []persistence.Version
	changed    []bool
	credits    []*UpdateCredit
	repairs    []persistence.Version
	repairSeqs []uint64
	cut        []*queuedClass
	caller     *queuedClass
}

func (f *RoomFlush) appended(own []persistence.Version) []persistence.Version {
	if f == nil || (len(f.versions) == 0 && len(f.repairs) == 0) {
		return own
	}
	if len(f.repairs) == 0 && len(own) == 0 {
		return f.versions
	}
	appended := slices.Concat(f.versions, f.repairs, own)
	slices.Sort(appended)
	return appended
}

func (f *RoomFlush) heldThrough() int64 {
	return foldAppended(f.cursor.heldThrough(), f.appended(nil))
}

func (f *RoomFlush) droppedRefusal() bool {
	return f.cursor.droppedRefusal()
}

func (f *RoomFlush) outlivedDelete(deletes int64) bool {
	return f.cursor.outlivedDelete(deletes)
}

func (f *RoomFlush) storedContentChange() bool {
	return f != nil && slices.Contains(f.changed, true)
}

func foldAppended(base int64, versions []persistence.Version) int64 {
	for _, version := range versions {
		if int64(version) == base+1 {
			base++
		}
	}
	return base
}

func (s *Service) flushThrough(ctx context.Context, tx pgx.Tx, flush *RoomFlush, through uint64) error {
	updates, taking := s.flushRun(flush, through)
	if len(updates) == 0 {
		return nil
	}
	first, stored, err := s.persistence.AppendRoomUpdatesTx(ctx, tx, flush.room, flush, updates)
	if err != nil {
		return err
	}
	if stored < len(updates) {
		return fmt.Errorf("%w: room %s's document belongs to a closed issue, which refused %d of the %d updates this transaction flushed",
			ErrIssueClosed, flush.room, len(updates)-stored, len(updates))
	}
	flush.appendedRun(taking, updates, first)
	return nil
}

func (s *Service) flushRun(flush *RoomFlush, through uint64) ([]BrowserUpdate, []*queuedClass) {
	state := s.lockExistingState(flush.room)
	if state == nil {
		return nil, nil
	}
	var taking []*queuedClass
	for _, class := range state.updateClasses {
		if class.cursor != flush.cursor || !class.durable || class.seq > through || class.stored.Load() ||
			class.seq <= flush.through {
			continue
		}
		taking = append(taking, class)
	}
	window := state.shadowWindowLocked()
	s.unlockState(flush.room, state)
	flush.state = state
	flush.through = max(flush.through, through)
	if len(taking) == 0 {
		return nil, nil
	}
	if s.beforeFlushMeasure != nil {
		s.beforeFlushMeasure(flush.room)
	}
	stored := storedClasses(flush.room, window, taking)
	updates := make([]BrowserUpdate, len(taking))
	for index, class := range taking {
		updates[index] = BrowserUpdate{
			Update:         class.update,
			ContentChanged: stored[index].changed,
			Credit:         stored[index].credit,
			Observed:       class.observed,
			landed:         class.landed,
		}
	}
	return updates, taking
}

func (f *RoomFlush) appendedRun(taking []*queuedClass, updates []BrowserUpdate, first persistence.Version) {
	for index, class := range taking {
		f.classes = append(f.classes, class)
		f.versions = append(f.versions, first+persistence.Version(index))
		f.changed = append(f.changed, updates[index].ContentChanged)
		f.credits = append(f.credits, updates[index].Credit)
	}
}

func (f *RoomFlush) markStored(locked func(*roomState) bool) (unlanded []*UpdateCredit) {
	for index, class := range f.classes {
		class.stored.Store(true)
		f.credits[index].held(f.versions[index])
		credit := class.credit
		if credit == nil {
			continue
		}
		if locked != nil && locked(credit.state) {
			credit.landedLocked()
		} else {
			unlanded = append(unlanded, credit)
		}
	}
	f.noteReads()
	return unlanded
}

// noteReads runs where f's transaction has committed and before the writer that stored f lets
// other writers read the room's queue: the room's own batch holds the document's lock until it
// returns (appendRoomTx), and a joined transaction holds the room's state lock from before its
// commit (commitConsuming).
func (f *RoomFlush) noteReads() {
	cursor := f.cursor
	if cursor == nil {
		return
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	for _, watch := range cursor.reads {
		for index, class := range f.classes {
			watch.noteLocked(storedCommit{seq: class.seq, version: int64(f.versions[index])})
		}
		for index, seq := range f.repairSeqs {
			watch.noteLocked(storedCommit{seq: seq, version: int64(f.repairs[index])})
		}
	}
}

func (l *Ledger) flushThrough(ctx context.Context, tx pgx.Tx, room string, through roomPoint) error {
	if through.cursor == nil {
		return nil
	}
	flush := l.flushFor(room)
	if flush == nil {
		flush = &RoomFlush{service: l.service, room: room, cursor: through.cursor}
		l.flushes = append(l.flushes, flush)
		if write := l.liveWriteFor(room); write != nil {
			write.flushed = flush
		}
	} else if flush.cursor != through.cursor {
		return fmt.Errorf("%w: room %s was replaced since this transaction stored its updates", ErrRoomBehindHead, room)
	}
	return l.service.flushThrough(ctx, tx, flush, through.seq)
}

func (l *Ledger) flushFor(room string) *RoomFlush {
	if l == nil {
		return nil
	}
	for _, flush := range l.flushes {
		if flush.room == room {
			return flush
		}
	}
	return nil
}

var errUnclassifiedRepair = errors.New("the room recorded no class for a repair written into it")

func (l *Ledger) storeRepair(ctx context.Context, tx pgx.Tx, room string, cursor *roomCursor, update []byte) error {
	seq, changed, err := l.service.repairClass(room, cursor, update)
	if err != nil {
		return err
	}
	if err := l.flushThrough(ctx, tx, room, roomPoint{cursor: cursor, seq: seq - 1}); err != nil {
		return err
	}
	version, err := l.service.persistence.AppendUpdateTx(ctx, tx, room, update, changed)
	if err != nil {
		return err
	}
	flush := l.flushFor(room)
	flush.repairs = append(flush.repairs, version)
	flush.repairSeqs = append(flush.repairSeqs, seq)
	return nil
}

func (s *Service) repairClass(room string, cursor *roomCursor, update []byte) (uint64, bool, error) {
	state := s.lockExistingState(room)
	if state == nil {
		return 0, false, errUnclassifiedRepair
	}
	var repair *queuedClass
	for _, class := range state.updateClasses {
		if !class.durable && class.cursor == cursor && bytes.Equal(class.update, update) {
			repair = class
		}
	}
	window := state.shadowWindowLocked()
	s.unlockState(room, state)
	if repair == nil {
		return 0, false, errUnclassifiedRepair
	}
	if window.shadow != nil && window.provisional(cursor, repair.seq) {
		return repair.seq, window.shadow.measure(room, repair, window.repairs), nil
	}
	return repair.seq, repair.contentChanged, nil
}
