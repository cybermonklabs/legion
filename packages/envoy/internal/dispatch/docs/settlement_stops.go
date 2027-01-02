package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	settlementStopsLogged = 3
	settlementStopTimeout = 10 * time.Second
)

func (st *settlement) mayTry(ctx context.Context) (settleStep, settleOutcome) {
	next, err := st.readStops(ctx)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if !st.isAwaited() && next.After(st.service.clock.Now()) {
		return settleDone, settleOutcome{next: settleLater}
	}
	st.owed = st.owed || st.stops > 0
	st.limit.allow(st.stops, 0)
	return settleOn, settleOutcome{}
}

func (st *settlement) readStops(ctx context.Context) (next time.Time, err error) {
	var retryAt *time.Time
	err = st.service.store.Pool.QueryRow(ctx, `select stops, retry_at from doc_settlements_pending where artifact_id = $1`, st.room).Scan(&st.stops, &retryAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("read how often the document's settlement was stopped: %w", err)
	}
	if retryAt != nil {
		next = *retryAt
	}
	st.setNext(next)
	return next, nil
}

func (st *settlement) setNext(next time.Time) {
	st.state.mu.Lock()
	st.state.settleNext = next
	st.service.unlockState(st.room, st.state)
}

func (st *settlement) noteIfStopped(outcome settleOutcome) settleOutcome {
	if st.wasStopped(outcome) {
		st.noteStop(outcome.err)
	}
	return outcome
}

func (st *settlement) endedByTime(err error) bool {
	return st.limit.ended() != nil || st.parent.Err() == nil && store.ReadSQLState(err).Is(pgerrcode.QueryCanceled)
}

func (st *settlement) wasStopped(outcome settleOutcome) bool {
	return outcome.next == settleStopped || outcome.next == settleRoomFailed && st.limit.ended() != nil
}

func (st *settlement) overtakenLocked() bool {
	return st.state.roomGeneration != st.generation && !(st.owed && st.state.onlyEditsSinceLocked(st.generation))
}

func (st *settlement) takeUnsettled() {
	st.state.mu.Lock()
	defer st.state.mu.Unlock()
	if st.unsettledSince.IsZero() {
		st.unsettledSince = st.state.unsettledSince
	}
	st.state.unsettledSince = time.Time{}
}

func (st *settlement) endTryLocked() {
	if !st.unsettledSince.IsZero() {
		st.state.unsettledSince = st.unsettledSince
	}
	st.service.pauseOwedTryLocked(st.state)
}

func (st *settlement) noteStop(cause error) {
	s := st.service
	next := s.clock.Now().Add(s.settlementLimits.nextTry)
	ctx, cancel := s.clock.WithTimeout(poolguard.WithTransactionTracking(store.AsideFromRequest(context.WithoutCancel(st.parent))), settlementStopTimeout)
	defer cancel()
	stops := st.stops + 1
	if err := s.store.Pool.QueryRow(ctx, `
		insert into doc_settlements_pending as p (artifact_id, last_actor, stops, retry_at)
		select a.id, (select kept.last_actor from doc_closed_edit_sources kept where kept.artifact_id = a.id), 1, $2
		from artifacts a where a.id = $1
			and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		on conflict (artifact_id) do update set stops = p.stops + 1, retry_at = excluded.retry_at
		returning stops
	`, st.room, next).Scan(&stops); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.log().Warn("dispatch: store that a document's settlement was stopped", "room", st.room, "error", LoggedError(err))
	}
	st.setNext(next)
	level, message := slog.LevelWarn, "dispatch: a document's settlement was stopped at its time limit; it runs again later with more time"
	if stops >= settlementStopsLogged {
		level, message = slog.LevelError, "dispatch: a document does not get its settlement; each try was stopped at its time limit"
	}
	endedBy := "its own limit"
	if st.limit.ended() == nil {
		endedBy = "the limit of one statement in PostgreSQL"
	}
	s.log().Log(context.Background(), level, message, "room", st.room, "ended_by", endedBy, "stops_in_a_row", stops, "next_try", next, "error", LoggedError(cause))
}
