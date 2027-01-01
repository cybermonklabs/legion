package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func (st *settlement) mayGoEarly() bool {
	return settlementWaitOf(st.parent) != nil || st.service.shuttingDown(st.room)
}

func (st *settlement) takePlaceLocked() bool {
	s, state := st.service, st.state
	waiting := state.settlementWaiting
	if !st.mayGoEarly() && (state.settlementRunning != nil || waiting != nil && onPeerReadLoop(waiting.parent)) {
		state.settleDeferred = true
		return false
	}
	if waiting != nil {
		if !st.mayGoEarly() && s.unsettledTooLongLocked(state) && !waiting.overtakenLocked() {
			return false
		}
		if onPeerReadLoop(waiting.parent) {
			settlementWaitOf(waiting.parent).takenBy, st.pageWaits = st.over, true
		}
		waiting.limit.leave(errSettlementOvertaken)
	}
	if state.settlementPlace.number == 0 {
		state.settlementPlace = s.settlementSlots.newPlace(s.clock.Now())
	}
	st.slot = &settlementSlot{slots: s.settlementSlots, place: state.settlementPlace}
	state.settlementWaiting = st
	return true
}

func (st *settlement) leave(next settleNext) {
	s, state := st.service, st.state
	st.slot.giveBack()
	st.spendWait()
	state.mu.Lock()
	state.settling--
	if state.settlementWaiting == st {
		state.settlementWaiting = nil
	}
	if state.settlementRunning == st {
		state.settlementRunning = nil
	}
	close(st.over)
	if !st.outrun && state.settlementWaiting == nil {
		state.settlementPlace = settlementPlace{}
	}
	if !st.unsettledSince.IsZero() && (st.outrun || next.runsAgainUnsettled()) {
		state.unsettledSince = st.unsettledSince
	}
	if st.stored {
		state.settleNotBefore = time.Time{}
	}
	if state.settleDeferred && state.liveWriter == nil && state.settlementRunning == nil {
		state.settleDeferred = false
		delay := time.Duration(0)
		if next == settleRetry {
			delay = s.settle
		}
		s.scheduleSettleAfterLocked(st.room, state, delay)
	}
	s.unlockState(st.room, state)
}

func (st *settlement) admit(ctx context.Context, keep bool) error {
	keepFor := ""
	if keep {
		keepFor = st.ownerName()
	}
	if err := st.slot.take(ctx, keepFor, st.mayWait()); err != nil {
		st.limit.leave(err)
		return err
	}
	st.limit.hasSlot()
	st.state.mu.Lock()
	defer st.state.mu.Unlock()
	if st.service.stopping.Load() || st.state.failed != nil || st.overtakenLocked() && !onPeerReadLoop(st.parent) {
		return errSettlementOvertaken
	}
	return nil
}

func (st *settlement) giveBack() {
	st.slot.giveBack()
	st.limit.gaveSlotBack()
	if !st.mayWait() {
		st.limit.leave(errSettlementWaited)
	}
}

func (st *settlement) mayWait() bool {
	wait := settlementWaitOf(st.parent)
	return wait == nil || wait.left > 0
}

func (st *settlement) ownerName() string {
	if st.owner.IssueKey != nil {
		return store.IssueOwner(*st.owner.IssueKey).LockKey()
	}
	return store.ArtifactOwner(st.room).LockKey()
}

func (st *settlement) spendWait() {
	if wait := settlementWaitOf(st.parent); wait != nil && !st.waited {
		st.waited = true
		wait.left -= st.service.clock.Now().Sub(st.waitsSince)
	}
}

func (st *settlement) giveWay() time.Duration {
	left := st.limit.limits.giveWay - st.service.clock.Now().Sub(st.slot.place.since)
	if left <= 0 || st.mayGoEarly() {
		return -1
	}
	return left
}

func (st *settlement) hasLock() error {
	if err := st.limit.hasLock(); err != nil {
		return err
	}
	st.spendWait()
	s, state := st.service, st.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.settlementWaiting == st {
		state.settlementWaiting = nil
	}
	if (st.steady || s.unsettledTooLongLocked(state)) && state.onlyEditsSinceLocked(st.generation) {
		st.steady, st.generation = true, state.roomGeneration
	}
	st.unsettledSince, state.unsettledSince = state.unsettledSince, time.Time{}
	state.settlementRunning = st
	return nil
}

func (s *Service) unsettledTooLongLocked(state *roomState) bool {
	latest, limited := s.latestDueLocked(state)
	return limited && !s.clock.Now().Before(latest)
}

func (s *Service) latestDueLocked(state *roomState) (time.Time, bool) {
	longest := s.settlementLimits.unsettled
	return state.unsettledSince.Add(longest), !state.unsettledSince.IsZero() && s.settle < longest
}

func (st *settlement) overtakenLocked() bool {
	if st.state.roomGeneration == st.generation {
		return false
	}
	steady := st.steady || st.service.unsettledTooLongLocked(st.state)
	return !steady || !st.state.onlyEditsSinceLocked(st.generation)
}

func (st *settlement) countedGeneration() uint64 {
	st.state.mu.Lock()
	defer st.state.mu.Unlock()
	if st.overtakenLocked() {
		return st.generation
	}
	return st.state.roomGeneration
}

func (st *settlement) changes() error {
	if err := store.LiftHold(st.tx); err != nil {
		return err
	}
	return st.limit.changes()
}

func (st *settlement) writes() error {
	if err := store.LiftHold(st.tx); err != nil {
		return err
	}
	return st.limit.writes()
}

func (s *Service) settlementStops(ctx context.Context, room string) (stops int, next time.Time, err error) {
	var retryAt *time.Time
	err = s.store.Pool.QueryRow(ctx, `select stops, retry_at from doc_settlements_pending where artifact_id = $1`, room).Scan(&stops, &retryAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, time.Time{}, nil
	case err != nil:
		return 0, time.Time{}, fmt.Errorf("read how often the document's settlement was stopped: %w", err)
	case retryAt != nil:
		next = *retryAt
	}
	return stops, next, nil
}

const settlementStopTimeout = 10 * time.Second

func (st *settlement) noteStop(cause error) time.Time {
	s := st.service
	next := s.clock.Now().Add(st.limit.limits.nextTry)
	ctx, cancel := s.clock.WithTimeout(poolguard.WithTransactionTracking(context.WithoutCancel(st.parent)), settlementStopTimeout)
	defer cancel()
	stops := st.limit.stops + 1
	if err := s.store.Pool.QueryRow(ctx, `
		insert into doc_settlements_pending as p (artifact_id, last_actor, stops, retry_at)
		select a.id, (select kept.last_actor from doc_closed_edit_sources kept where kept.artifact_id = a.id), 1, $2
		from artifacts a where a.id = $1
			and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		on conflict (artifact_id) do update set stops = p.stops + 1, retry_at = excluded.retry_at
		returning stops
	`, st.room, next).Scan(&stops); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.log().Warn("dispatch: store that a document's settlement was stopped", "room", st.room, "error", err)
	}
	st.state.mu.Lock()
	st.state.settleNotBefore = next
	s.unlockState(st.room, st.state)
	level, message := slog.LevelWarn, "dispatch: a document's settlement was stopped before it changed the document; it runs again later with more time"
	if stops >= settlementStopsLogged {
		level, message = slog.LevelError, "dispatch: a document does not get its settlement; each try was stopped"
	}
	s.log().Log(context.Background(), level, message, "room", st.room, "stops_in_a_row", stops, "next_try", next, "error", LoggedError(cause))
	return next
}

func (s *Service) settleAt(room string, at time.Time) {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	state.settleNotBefore = at
	s.scheduleSettleAfterLocked(room, state, at.Sub(s.clock.Now()))
}

func (s *Service) settlementEnd(room string, orWaiting bool) <-chan struct{} {
	state := s.lockExistingState(room)
	if state == nil {
		return nil
	}
	defer s.unlockState(room, state)
	switch {
	case state.settlementRunning != nil:
		return state.settlementRunning.over
	case orWaiting && state.settlementWaiting != nil:
		return state.settlementWaiting.over
	}
	return nil
}

type settlementAwaitedKey struct{}

func (s *Service) awaitSettlement(ctx context.Context, room string) {
	if ctx.Value(settlementAwaitedKey{}) != nil || s.settlementEnd(room, true) == nil {
		return
	}
	if err := roomwork.Wait(ctx, func() error { return s.settlementOver(ctx, room) }); err != nil {
		s.log().Warn("dispatch: wait for a document's settlement before its room closes", "room", room, "error", err)
	}
}

func (s *Service) settlementOver(ctx context.Context, room string) error {
	patience := s.clock.NewTimer(s.issueSettleBudget)
	defer patience.Stop()
	orWaiting := true
	for {
		over := s.settlementEnd(room, orWaiting)
		if over == nil {
			return nil
		}
		s.serviceSeams.runAwaitingSettlement(room)
		select {
		case <-over:
		case <-patience.C():
			orWaiting = false
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

func (s *Service) besideSettlement(ctx context.Context, room string, change func(context.Context)) {
	if s.settlementEnd(room, true) == nil || !s.admit(&s.evictions) {
		change(context.WithValue(ctx, settlementAwaitedKey{}, true))
		return
	}
	go func() {
		defer s.evictions.Done()
		change(poolguard.ForConcurrentWorker(roomwork.Outside(context.WithoutCancel(ctx))))
	}()
}
