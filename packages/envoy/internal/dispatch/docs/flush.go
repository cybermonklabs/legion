package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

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
	schema := pmdoc.ServedSchema()
	live.View(func(view *crdt.ApplyView) {
		point.seq = rendering.seq
		read.mark = forkReadMark{roomPoint: point}
		if rendering.rendering.madeUnder(schema) {
			read.rendering = rendering.withSettledReading()
		}
		take(point, view)
	})
	return point, read, s.drainReadPoint(room, rendering, point.seq), nil
}

func (s *Service) pointNow(room string, live *crdt.Doc) (roomPoint, pointRead, error) {
	point, read, settles, err := s.atPoint(room, live, func(roomPoint, *crdt.ApplyView) {})
	if settles {
		s.scheduleSettle(room)
	}
	return point, read, err
}

func (s *Service) drainReadPoint(room string, rendering *roomRendering, seq uint64) (settles bool) {
	s.commitHooks.readPointDrain(room)
	_, before, after := rendering.drain(seq)
	s.armDrainedSettle(room, after)
	return before.settles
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
		s.commitHooks.forkPointPosition(room)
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

type RoomFlush struct {
	service  *Service
	room     string
	cursor   *roomCursor
	state    *roomState
	through  uint64
	classes  []*queuedClass
	versions []persistence.Version
	changed  []bool
	credits  []*UpdateCredit
	repairs  []persistence.Version
	cut      []*queuedClass
	caller   *queuedClass
	arrived  []*storedArrival
}

func (f *RoomFlush) arrivals() []*storedArrival {
	if f == nil {
		return nil
	}
	return f.arrived
}

func (f *RoomFlush) keepArrivals(arrivals []*storedArrival) {
	if f != nil {
		f.arrived = arrivals
	}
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

func (f *RoomFlush) historyGeneration() int64 {
	return f.cursor.historyGeneration()
}

func (f *RoomFlush) resolved(ctx context.Context) error {
	return f.cursor.resolved(ctx)
}

func (f *RoomFlush) droppedRefusal() bool {
	return f.cursor.droppedRefusal()
}

func (f *RoomFlush) outlivedDelete(deletes int64) bool {
	return f.cursor.outlivedDelete(deletes)
}

func (f *RoomFlush) tookOthersAfter(version int64) bool {
	return f.cursor.tookOthersAfter(version)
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
		if errors.Is(err, errSocketProjectAccess) {
			s.closeRefusedAppend(flush.room, taking[0].instance, appendCloseAccess, err, time.Time{})
		}
		return s.askCatchUpOn(flush.room, err, ErrRoomBehindHead)
	}
	if len(stored) < len(updates) {
		return fmt.Errorf("%w: room %s's document belongs to a closed issue, which refused %d of the %d updates this transaction flushed",
			ErrIssueClosed, flush.room, len(updates)-len(stored), len(updates))
	}
	flush.appendedRun(taking, stored, first)
	return nil
}

func (s *Service) flushRun(flush *RoomFlush, through uint64) ([]BrowserUpdate, []*queuedClass) {
	state, window, taking := s.unstoredClasses(flush.room, flush.cursor, flush.through, through)
	if state == nil {
		return nil, nil
	}
	flush.state = state
	flush.through = max(flush.through, through)
	if len(taking) == 0 {
		return nil, nil
	}
	s.serviceSeams.runBeforeFlushMeasure(flush.room)
	stored := storedClasses(flush.room, window, taking)
	updates := make([]BrowserUpdate, len(taking))
	for index, class := range taking {
		updates[index] = BrowserUpdate{
			Update:         class.content(),
			ContentChanged: stored[index].changed,
			Credit:         stored[index].credit,
			Observed:       class.observed,
			guarded:        class.guarded,
			message:        class.message,
			partial:        class.partial,
			continues:      class.continues,
			refusedCut:     &class.refusedCut,
			admission:      class.admission,
			instance:       class.instance,
			othersMeasured: stored[index].othersMeasured,
		}
		if !stored[index].changed {
			updates[index].unmeasuredCredit = class.unmeasuredCredit()
		}
	}
	return updates, taking
}

func (class *queuedClass) unmeasuredCredit() *UpdateCredit {
	if class.contentChanged {
		return class.credit
	}
	if class.roomCredit == nil || !wroteTextOrBlock(class.update) {
		return nil
	}
	return class.roomCredit
}

func (s *Service) unstoredClasses(room string, cursor *roomCursor, after, through uint64) (*roomState, shadowWindow, []*queuedClass) {
	state := s.lockExistingState(room)
	if state == nil {
		return nil, shadowWindow{}, nil
	}
	var classes []*queuedClass
	for _, class := range state.updateClasses {
		if class.cursor != cursor || !class.durable || class.seq <= after || class.seq > through || class.stored.Load() {
			continue
		}
		classes = append(classes, class)
	}
	window := state.shadowWindowLocked()
	s.unlockState(room, state)
	return state, window, classes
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
		if len(class.refusedCut) > 0 {
			class.instance.refuseSender(class.admission)
		}
		class.stored.Store(true)
		if class.message != nil && !class.continues {
			class.message.version.Store(int64(f.versions[index]))
		}
		for _, message := range class.partial {
			message.held = heldDeletes(message.deletes, message.record.facts.Load().held, message.held)
			message.record.facts.Store(&message)
		}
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
	return unlanded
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

func (l *Ledger) flushOf(room string, cursor *roomCursor) *RoomFlush {
	if flush := l.flushFor(room); flush != nil && flush.cursor == cursor {
		return flush
	}
	return nil
}

func (f *RoomFlush) storedThrough(seq uint64, stored func(class *queuedClass, credit *UpdateCredit)) (through uint64) {
	if f == nil {
		return 0
	}
	for index, class := range f.classes {
		if class.seq <= seq {
			stored(class, f.credits[index])
		}
	}
	return f.through
}

var errUnclassifiedRepair = errors.New("the room recorded no class for a repair written into it")

func (l *Ledger) storeRepair(ctx context.Context, tx pgx.Tx, room string, cursor *roomCursor, update []byte) error {
	if err := cursor.resolved(ctx); err != nil {
		return err
	}
	seq, changed, err := l.service.repairClass(room, cursor, update)
	if err != nil {
		return err
	}
	if err := l.flushThrough(ctx, tx, room, roomPoint{cursor: cursor, seq: seq - 1}); err != nil {
		return err
	}
	version, err := l.service.persistence.AppendUpdateTx(ctx, tx, room, update, changed)
	if err != nil {
		if errors.Is(err, ErrRoomBehindHead) {
			l.service.failRoomOf(l.attempt, room, err)
		}
		return err
	}
	flush := l.flushFor(room)
	flush.repairs = append(flush.repairs, version)
	return nil
}

func (s *Service) askCatchUpOn(room string, err, refusal error) error {
	if errors.Is(err, refusal) {
		s.catchUps.request(room, catchUpAsked)
	}
	return err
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
	changed, othersMeasured := repair.contentChanged, repair.othersMeasured
	if window.shadow != nil && window.provisional(cursor, repair.seq) {
		changed = window.shadow.measure(room, repair, window.repairs)
		othersMeasured = min(othersMeasured, window.shadow.othersMeasured)
	}
	return repair.seq, changed || cursor.tookOthersAfter(othersMeasured), nil
}
