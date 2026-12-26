package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	unprovenRemovalTransition = "transition"
	unprovenRemovalTmux       = "tmux"
	unprovenRemovalOther      = "other"
)

func (s *server) unprovenRemovalKind(r *http.Request, named *model.Actor) string {
	if origin := named.Origin; origin != nil && (strings.TrimSpace(origin.Pane) != "" || strings.TrimSpace(origin.Tmux) != "") {
		return unprovenRemovalTmux
	}
	if presented, _ := s.credentialOf(r); presented == credentialSharedToken {
		return unprovenRemovalTransition
	}
	return unprovenRemovalOther
}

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

func unprovenSessionRemovalsOf(read UnprovenRemovals) UnprovenSessionRemovals {
	member := UnprovenSessionRemovals{State: unprovenRemovalsRead, Kinds: read.Kinds}
	if read.Since != nil {
		member.StartedAt, member.SpanStartedAt = &read.Since.StartedAt, &read.Since.SpanStartedAt
	}
	return member
}

// refuseUnprovenRemoval answers a subscriber DELETE whose credential proves no session and holds
func refuseUnprovenRemoval(w http.ResponseWriter, r *http.Request) {
	refuseMissingScope(w, r, model.ScopePerson,
		"the native removal step is on, so removing a session's subscription needs that session's own broker-issued credential or the "+
			model.ScopePerson+" scope; this request's credential proves no session")
}

func writeUnprovenRemovalUnrecorded(w http.ResponseWriter, r *http.Request) {
	writeRemovalNotRecorded(w, r, "the time of this removal by a credential that proves no session could not be stored")
}
