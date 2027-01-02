package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"
)

const moveFenceTimeout = 30 * time.Second

type moveFenceOutcome int

const (
	moveFenceUndecided moveFenceOutcome = iota
	moveFenceStored
	moveFenceHeld
	moveFenceRefused
	moveFencePageRefused
)

type moveFence struct {
	service   *Service
	info      websocket.PeerUpdateInfo
	instance  *roomInstance
	admission *schemaAdmission
	apply     func() error
	record    *moveRecord
	recordErr error
	kind      moveFrameKind

	outcome moveFenceOutcome
	version persistence.Version
	changed bool
	credit  *UpdateCredit
	refusal error
}

type moveAdmissionGate struct {
	mu      sync.Mutex
	moves   int
	epoch   uint64
	settled wakeSignal
}

func (g *moveAdmissionGate) reserve() func() {
	g.mu.Lock()
	g.moves++
	g.epoch++
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.moves--
		if g.moves == 0 {
			g.settled.wake()
		}
	}
}

type moveAdmissionRead struct {
	epoch   uint64
	settled <-chan struct{}
}

func (f *moveFence) moveGate() *moveAdmissionGate {
	if f.info.Context != nil {
		connection, _ := f.info.Context.Value(connectionContextKey{}).(*connectionState)
		if connection != nil && connection.held != nil {
			return &connection.held.moveAdmission
		}
	}
	state := f.service.lockState(f.info.Room)
	f.service.unlockState(f.info.Room, state)
	return &state.moveAdmission
}

func (f *moveFence) tryLiveText(gate *moveAdmissionGate, read *moveAdmissionRead) (bool, error) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	*read = moveAdmissionRead{epoch: gate.epoch}
	if gate.moves != 0 {
		read.settled = gate.settled.wait()
		return false, nil
	}
	if f.kind != moveOriginalFrame {
		return false, nil
	}
	instance := f.instance
	generation, head := instance.committed.read()
	if generation != instance.cursor.historyGeneration() || head > instance.cursor.heldInDocument() {
		return false, nil
	}
	proof := liveMoveTextAdmission(f.info.Doc, &instance.cursor, f.info.Update)
	if proof == nil {
		return false, nil
	}
	f.service.pageApplies.Store(f.info.Origin, proof)
	return true, f.apply()
}

func (f *moveFence) applyWithoutMoveArchive(gate *moveAdmissionGate, epoch uint64) (bool, error) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.moves != 0 || gate.epoch != epoch {
		return false, nil
	}
	return true, f.apply()
}

func (f *moveFence) checkWaitingPeer() error {
	if err := refuseClosedSocket(f.info.Context); err != nil {
		return err
	}
	if f.service.srv.GetDoc(f.info.Room) != f.info.Doc {
		return ErrRoomBehindHead
	}
	return nil
}

func (s *Service) fenceMoveFrame(info websocket.PeerUpdateInfo, instance *roomInstance, admission *schemaAdmission, apply func() error) (bool, error) {
	f := &moveFence{service: s, info: info, instance: instance, admission: admission, apply: apply}
	f.takeRecords()
	if instance == nil || s.persistence == nil || s.store == nil {
		return false, nil
	}
	if contained, err := crdt.DocContainsUpdateV1Limit(info.Doc, info.Update, -1); err != nil || contained {
		return false, nil
	}
	pg := s.persistence.pgVersioned()
	if pg == nil || pg.store == nil {
		return false, nil
	}
	var gate *moveAdmissionGate
	var read moveAdmissionRead
	ordinary := f.record == nil && f.recordErr == nil
	if ordinary {
		gate = f.moveGate()
		if handled, err := f.tryLiveText(gate, &read); handled {
			return true, err
		}
	}
	base := info.Context
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(WithoutRecoveryWait(context.WithoutCancel(base)), moveFenceTimeout)
	defer cancel()
	if ordinary {
		for {
			if read.settled != nil {
				select {
				case <-read.settled:
				case <-base.Done():
					return true, refuseClosedSocket(base)
				case <-ctx.Done():
					return true, ctx.Err()
				}
				if err := f.checkWaitingPeer(); err != nil {
					return true, err
				}
			} else {
				archived, err := hasMoveArchive(ctx, pg.store.Pool, info.Room)
				if err != nil {
					s.log().Warn("dispatch: check the document's move archive before taking a page's update", "room", info.Room, "error", LoggedError(err))
					return true, err
				}
				if err := f.checkWaitingPeer(); err != nil {
					return true, err
				}
				if archived {
					break
				}
				if handled, err := f.applyWithoutMoveArchive(gate, read.epoch); handled {
					return true, err
				}
			}
			if handled, err := f.tryLiveText(gate, &read); handled {
				return true, err
			}
		}
	} else if f.recordErr == nil {
		defer f.moveGate().reserve()()
	}
	appends, err := pg.store.Pool.RoomAppends()
	if err != nil {
		s.log().Warn("dispatch: reach the document store to fence a page's update", "room", info.Room, "error", LoggedError(err))
		return true, err
	}
	started := time.Now()
	err = pg.withRoomTx(ctx, info.Room, true, appends, f.underLock)
	defer f.credit.landed()
	return true, f.finish(ctx, started, err)
}

func (f *moveFence) takeRecords() {
	if f.info.Context == nil {
		return
	}
	connection, _ := f.info.Context.Value(connectionContextKey{}).(*connectionState)
	if connection == nil {
		return
	}
	raws, err := connection.moveRecords.take(f.info.Update)
	if err == nil {
		f.record, err = decodeMoveRecords(raws)
	}
	f.recordErr = err
	if connection.moveRecords.isStateTransfer() {
		f.kind = moveStateTransfer
	}
}

func (f *moveFence) underLock(ctx context.Context, tx pgx.Tx) error {
	s, room := f.service, f.info.Room
	ctx, ledger := s.Join(ctx, tx)
	defer ledger.Discard()
	ctx = withRoomCursor(ctx, &f.instance.cursor)
	pending, err := s.persistence.pgVersioned().pendingMoveRoom(ctx, tx, room)
	if err != nil {
		return err
	}
	stored := pending.head
	archive, err := readMoveArchive(ctx, tx, room)
	if err != nil {
		return err
	}
	valid := archive.validAt(pending.generation, pending.deletes)
	if f.record == nil && f.recordErr == nil && !valid {
		return f.refuseUnderLock(ctx, ledger)
	}
	if f.recordErr != nil {
		s.log().Warn("dispatch: refuse a page's update whose move record does not read", "room", room, "error", f.recordErr)
		return f.refuseUnderLock(ctx, ledger)
	}
	if !valid {
		earlier, err := earlierMoveProcesses(ctx, tx, true)
		if err != nil {
			return err
		}
		if earlier {
			s.log().Info("dispatch: refuse a page's move while a Dispatch process of an earlier release writes documents", "room", room)
			return f.refuseUnderLock(ctx, ledger)
		}
	}
	point, _, err := s.pointNow(room, f.info.Doc)
	if err != nil {
		return err
	}
	if err := ledger.flushThrough(ctx, tx, room, point); err != nil {
		return err
	}
	extras, complete := queuedRoomRows(ctx, room, stored, pending.head)
	if !complete {
		return fmt.Errorf("%w: the fence's transaction stored updates of room %s whose bytes it does not hold", errMoveArchiveUnavailable, room)
	}
	state, err := loadMoveState(ctx, tx, s.log(), room, stored, archive, pending.generation, pending.deletes, extras, s.maxPendingItems)
	if err != nil {
		return err
	}
	defer state.release()
	held, err := crdt.DocContainsUpdateV1Limit(state.live, f.info.Update, -1)
	if err != nil {
		return err
	}
	if held {
		f.outcome = moveFenceHeld
		return ledger.Commit(ctx)
	}
	projected := moveProjection{Update: f.info.Update}
	if state.shadow == nil {
		if f.record != nil || f.kind != moveOriginalFrame || !independentParagraphWithoutArchive(state.live, f.info.Update) {
			s.log().Warn("dispatch: refuse a page's update that a move archive must place, since the document has none it can read", "room", room)
			return f.refuseUnderLock(ctx, ledger)
		}
	} else {
		projected, err = projectMoveFrameWithKind(state.live, state.shadow, state.prior, f.info.Update, f.record, f.kind)
		if err != nil {
			level := slog.LevelWarn
			if errors.Is(err, errMovePrerequisite) || errors.Is(err, errMoveProjection) {
				level = slog.LevelInfo
			}
			s.log().Log(ctx, level, "dispatch: refuse a page's update that its document's moves cannot place yet", "room", room,
				"moved", f.record != nil, "state_transfer", f.kind == moveStateTransfer, "error", err)
			return f.refuseUnderLock(ctx, ledger)
		}
		defer projected.Shadow.doc.Destroy()
	}
	if err := s.checkScratchPageUpdate(state.live, projected.Update); err != nil {
		var refused *crdt.RefusedItemsError
		if errors.As(err, &refused) && len(refused.Items) > 0 {
			f.outcome, f.refusal = moveFencePageRefused, err
			return ledger.Commit(ctx)
		}
		s.log().Warn("dispatch: refuse a page's update that its document does not take", "room", room, "error", LoggedError(err))
		return f.refuseUnderLock(ctx, ledger)
	}
	f.changed = movedContentChanged(projected.Update)
	if f.changed {
		f.credit = s.creditContentChange(room, f.info.Origin, &f.instance.hold, nil)
	}
	update := BrowserUpdate{
		Update:         slices.Clone(projected.Update),
		ContentChanged: f.changed,
		Credit:         f.credit,
		Observed:       time.Now(),
		admission:      f.admission,
		instance:       f.instance,
		moveFenced:     true,
	}
	first, appended, err := s.persistence.AppendRoomUpdatesTx(ctx, tx, room, ledger.flushFor(room), []BrowserUpdate{update})
	if err != nil {
		return err
	}
	if len(appended) == 0 {
		return fmt.Errorf("%w: room %s's document took none of a page's update", ErrIssueClosed, room)
	}
	if projected.Shadow != nil {
		statement, write, err := moveArchiveWrite(room, state, projected, int64(first))
		if err != nil {
			return err
		}
		if write {
			if err := writeExec(ctx, tx, statement.what, statement.sql, statement.args...); err != nil {
				return err
			}
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return err
	}
	f.outcome, f.version = moveFenceStored, first
	return nil
}

func (f *moveFence) refuseUnderLock(ctx context.Context, ledger *Ledger) error {
	f.outcome = moveFenceRefused
	return ledger.Commit(ctx)
}

func (f *moveFence) finish(ctx context.Context, started time.Time, err error) error {
	s, room := f.service, f.info.Room
	switch f.outcome {
	case moveFenceStored:
		f.credit.held(f.version)
		s.noteStoredUpdates(room, int64(f.version))
		if f.changed {
			s.scheduleSettleAfterAppend(room)
		}
		return f.publish(ctx)
	case moveFenceHeld:
		return f.publish(ctx)
	case moveFencePageRefused:
		return f.refusal
	case moveFenceRefused:
		return f.refuseSoftly()
	}
	if err != nil {
		s.log().Warn("dispatch: a page's update was not stored in its fence", "room", room, "error", LoggedError(err))
		_ = s.appendFailed(room, f.instance, started, err)
	}
	return f.refuseSoftly()
}

func (f *moveFence) publish(ctx context.Context) error {
	s, room := f.service, f.info.Room
	rooms, err := s.store.Pool.Rooms()
	if err == nil {
		_, err = s.catchUpRoomFromPool(ctx, ctx, rooms, room, f.info.Doc)
	}
	if err != nil {
		s.log().Warn("dispatch: take a stored page update into its room", "room", room, "error", LoggedError(err))
		return err
	}
	if contained, err := crdt.DocContainsUpdateV1Limit(f.info.Doc, f.info.Update, -1); err == nil && contained {
		return f.apply()
	}
	s.catchUps.request(room, catchUpAsked)
	return f.refuseSoftly()
}

func (f *moveFence) refuseSoftly() error {
	release := refuseOrigin(f.info.Doc, f.info.Origin)
	defer release()
	return f.apply()
}

var softRefusals struct {
	mu   sync.Mutex
	docs map[*crdt.Doc]*refusedOrigins
}

type refusedOrigins struct {
	mu      sync.Mutex
	origins map[any]int
}

func (r *refusedOrigins) budget(applying any) crdt.ApplyBudget {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.origins[applying] > 0 {
		return crdt.ApplyBudget{}
	}
	return crdt.ApplyBudget{Decoded: -1, Structs: -1, Bytes: -1, Split: -1}
}

func refuseOrigin(doc *crdt.Doc, origin any) func() {
	softRefusals.mu.Lock()
	defer softRefusals.mu.Unlock()
	if softRefusals.docs == nil {
		softRefusals.docs = make(map[*crdt.Doc]*refusedOrigins)
	}
	refused := softRefusals.docs[doc]
	if refused == nil {
		refused = &refusedOrigins{origins: make(map[any]int)}
		softRefusals.docs[doc] = refused
		doc.SetApplyBudget(refused.budget)
	}
	refused.mu.Lock()
	refused.origins[origin]++
	refused.mu.Unlock()
	return func() {
		softRefusals.mu.Lock()
		defer softRefusals.mu.Unlock()
		refused.mu.Lock()
		if refused.origins[origin]--; refused.origins[origin] <= 0 {
			delete(refused.origins, origin)
		}
		empty := len(refused.origins) == 0
		refused.mu.Unlock()
		if empty {
			delete(softRefusals.docs, doc)
			doc.SetApplyBudget(nil)
		}
	}
}
