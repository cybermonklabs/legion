package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The kinds of credential that name a session but prove none, each with its own time of the last
// subscriber DELETE in unproven_session_removals (migration 20261221100943). The kind is the
// caller's own word: the shared agent token serves both a kept pod's transition and a tmux pane's
// session, which Dispatch cannot tell apart, so the actor's origin decides.
const (
	unprovenRemovalTransition = "transition"
	unprovenRemovalTmux       = "tmux"
	unprovenRemovalOther      = "other"
)

// unprovenRemovalKind is the kind of a subscriber DELETE's credential that proves no session:
// tmux where the body's actor's origin names a tmux pane, transition for the deployment's shared
// agent token otherwise, and other for every other credential, a personal token among them.
func (s *server) unprovenRemovalKind(r *http.Request, named *model.Actor) string {
	if origin := named.Origin; origin != nil && (strings.TrimSpace(origin.Pane) != "" || strings.TrimSpace(origin.Tmux) != "") {
		return unprovenRemovalTmux
	}
	if presented, _ := s.credentialOf(r); presented == credentialSharedToken {
		return unprovenRemovalTransition
	}
	return unprovenRemovalOther
}

// recordUnprovenRemoval raises kind's time of the last subscriber DELETE to the database's now(),
// never lowering it. It is one statement on the pool, outside the request's transactions, so it
// commits on its own and marks no Idempotency-Key committed (markRequestKeyCommitted): it records
// that the request was made, whatever the request writes after it, and a keyed repeat after a 503
// still runs the removal again, as at main.
func (s *server) recordUnprovenRemoval(ctx context.Context, kind string) error {
	_, err := s.deps.Store.Pool.Exec(ctx, `
		insert into unproven_session_removals (kind, last_at) values ($1, now())
		on conflict (kind) do update set last_at = greatest(unproven_session_removals.last_at, excluded.last_at)`, kind)
	return err
}

// RecordStartTime writes the start time of the record of unproven session removals, the start of
// its first span and its first heartbeat, all at the database's now(), unless the row is there
// already: a release that keeps the record writes the start time once, when it first serves, and
// no later start moves any of the three. The server calls it once the registry has admitted it and
// before it serves.
func RecordStartTime(ctx context.Context, pool *store.Pool) error {
	_, err := pool.Exec(ctx, `
		insert into unproven_session_removals_since (started_at, span_started_at, heartbeat_at)
		values (now(), now(), now())
		on conflict (id) do nothing`)
	return err
}

// writeUnprovenRemovalsHeartbeat is the minute tick's heartbeat of the record: heartbeat_at at the
// database's now(), or at at where a test sets it (Latch.factsAt), and span_started_at there too
// where the heartbeat before it is more than 10 minutes old, so a gap, as a rollback leaves, starts
// a new span. It is the only write that moves span_started_at. Where the row is absent, as after the
// end-to-end reset empties it, it changes nothing and is no error: the next start writes the row
// again.
func writeUnprovenRemovalsHeartbeat(ctx context.Context, pool *store.Pool, at *time.Time) error {
	_, err := pool.Exec(ctx, `
		update unproven_session_removals_since
		set heartbeat_at = coalesce($1::timestamptz, now()),
			span_started_at = case when heartbeat_at < coalesce($1::timestamptz, now()) - interval '10 minutes'
				then coalesce($1::timestamptz, now()) else span_started_at end`, at)
	return err
}

// UnprovenRemovalTimes is each kind's time of the last subscriber DELETE by a credential that
// names a session but proves none, nil where no such DELETE was made.
type UnprovenRemovalTimes struct {
	Transition *time.Time `json:"transition"`
	Tmux       *time.Time `json:"tmux"`
	Other      *time.Time `json:"other"`
}

// UnprovenRemovalsSince is the record's start row: the start time, the start of the latest
// unbroken span of minute heartbeats, and the newest heartbeat. The table's columns are all not
// null, so a row holds all three.
type UnprovenRemovalsSince struct {
	StartedAt     time.Time
	SpanStartedAt time.Time
	HeartbeatAt   time.Time
}

// UnprovenRemovals is the record as one statement read it: each kind's time, the database's now()
// of that statement, against which every age of the record is taken, and the start row, nil only
// where the table holds none.
type UnprovenRemovals struct {
	Now   time.Time
	Kinds UnprovenRemovalTimes
	Since *UnprovenRemovalsSince
}

// ReadUnprovenRemovals reads the record of unproven session removals through q in one statement.
func ReadUnprovenRemovals(ctx context.Context, q store.Queryer) (UnprovenRemovals, error) {
	var read UnprovenRemovals
	var startedAt, spanStartedAt, heartbeatAt *time.Time
	if err := q.QueryRow(ctx, `
		select now(),
			(select last_at from unproven_session_removals where kind = 'transition'),
			(select last_at from unproven_session_removals where kind = 'tmux'),
			(select last_at from unproven_session_removals where kind = 'other'),
			since.started_at, since.span_started_at, since.heartbeat_at
		from (values (true)) as one (id)
		left join unproven_session_removals_since since on since.id = one.id`).
		Scan(&read.Now, &read.Kinds.Transition, &read.Kinds.Tmux, &read.Kinds.Other, &startedAt, &spanStartedAt, &heartbeatAt); err != nil {
		return UnprovenRemovals{}, err
	}
	if startedAt != nil {
		read.Since = &UnprovenRemovalsSince{StartedAt: *startedAt, SpanStartedAt: *spanStartedAt, HeartbeatAt: *heartbeatAt}
	}
	return read, nil
}

// The states of UnprovenSessionRemovals.State.
const (
	unprovenRemovalsRead   = "read"
	unprovenRemovalsUnread = "unread"
)

// UnprovenSessionRemovals is /healthz's native_removal.unproven_session_removals: the record as the
// latch's minute tick last read it. State is unread, with no time, until a read succeeds and while
// the last one failed. StartedAt and SpanStartedAt are nil where the start row is absent.
type UnprovenSessionRemovals struct {
	State         string               `json:"state"`
	StartedAt     *time.Time           `json:"started_at"`
	SpanStartedAt *time.Time           `json:"span_started_at"`
	Kinds         UnprovenRemovalTimes `json:"kinds"`
}

// unprovenSessionRemovalsOf is the /healthz member of read, a read that succeeded.
func unprovenSessionRemovalsOf(read UnprovenRemovals) UnprovenSessionRemovals {
	member := UnprovenSessionRemovals{State: unprovenRemovalsRead, Kinds: read.Kinds}
	if read.Since != nil {
		member.StartedAt, member.SpanStartedAt = &read.Since.StartedAt, &read.Since.SpanStartedAt
	}
	return member
}

// refuseUnprovenRemoval answers a subscriber DELETE whose credential proves no session and holds
// no person scope, where the request's read of the turn-on record found the native removal step
// on: 403 OAUTH_SCOPE_REQUIRED naming the person scope, before any removal record or Envoy call.
func refuseUnprovenRemoval(w http.ResponseWriter, r *http.Request) {
	refuseMissingScope(w, r, model.ScopePerson,
		"the native removal step is on, so removing a session's subscription needs that session's own broker-issued credential or the "+
			model.ScopePerson+" scope; this request's credential proves no session")
}

// writeUnprovenRemovalUnrecorded answers a subscriber DELETE whose time could not be stored:
// 503 ENVOY_UNAVAILABLE, with nothing recorded and nothing removed (writeRemovalNotRecorded).
func writeUnprovenRemovalUnrecorded(w http.ResponseWriter, r *http.Request) {
	writeRemovalNotRecorded(w, r, "the time of this removal by a credential that proves no session could not be stored")
}
