package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var storedSessionsStatement = `select stored.id from public.agent_sessions stored
	where stored.id = any($1::text[]) and ` + access.SessionClause("stored.id", "$2")

func storedSessions(ctx context.Context, q store.Queryer, ids []string, viewer model.Viewer) ([]string, error) {
	rows, err := q.Query(ctx, storedSessionsStatement, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("query the stored sessions the caller sees: %w", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the stored sessions the caller sees: %w", err)
	}
	return stored, nil
}

const sessionIsStoredStatement = `select exists (select from public.agent_sessions where id = $1)`

// sessionIsStored tells a hidden session from an id that Dispatch has never seen, so only a request
// that claims the id as its own may turn on its answer.
func (s *server) sessionIsStored(ctx context.Context, sessionID string) (bool, error) {
	var stored bool
	if err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerRecordsSessionUse, func(q store.Queryer) error {
		return q.QueryRow(ctx, sessionIsStoredStatement, sessionID).Scan(&stored)
	}); err != nil {
		return false, fmt.Errorf("read whether the session %s is stored: %w", sessionID, err)
	}
	return stored, nil
}

// sessionFillEndedStatement reads the fill of agent_sessions alone. Store.KeyFillsDone also waits for every other
// table's fill, and is false again while a later repair is owed.
const sessionFillEndedStatement = `select exists (select from public.key_fills where table_name = 'agent_sessions' and done_at is not null)`

func (s *server) sessionFillEnded(ctx context.Context) (bool, error) {
	var ended bool
	if err := s.deps.System.Pool.QueryRow(ctx, sessionFillEndedStatement).Scan(&ended); err != nil {
		return false, fmt.Errorf("read whether the fill of the stored sessions has ended: %w", err)
	}
	return ended, nil
}

// seenSessions gives back each of ids that the caller of the request may name: a session with a
// stored row that the caller sees, a live session that GET /agents lists for the caller, and the
// session that the caller's credential proves. It leaves out a hidden session and an id that
// Dispatch has never seen after the same reads, so a caller that refuses both in one text shows
// nothing of the hidden one.
//
// A session that ended before agent_sessions existed has no row until the key fill makes it. So
// until that fill has ended, a caller who sees every row gets back each id. A caller from whom
// something is hidden does not: that would set such an id apart from a hidden one, and a limited
// member does not see the row that the fill makes.
//
// It costs one statement. Where ids remain after it, it costs one more for the stored copy of the
// live list, one for the fill where the caller sees every row and otherwise one for who sees those
// ids, and a call to the listener where that copy is older than routeRosterTTL. While the listener
// does not answer, such ids fail it: answer that error with writeEnvoyError. Call it with no
// transaction open.
func (s *server) seenSessions(ctx context.Context, ids []string) (map[string]bool, error) {
	ctx = asof.WithoutCut(ctx)
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	stored, err := storedSessions(ctx, s.deps.Store.Pool, ids, viewer)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range stored {
		seen[id] = true
	}
	if viewer.Session != "" && slices.Contains(ids, viewer.Session) {
		seen[viewer.Session] = true
	}
	rest := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return seen[id] })
	if len(rest) == 0 {
		return seen, nil
	}
	if viewerSeesEveryRow(viewer) {
		ended, err := s.sessionFillEnded(ctx)
		if err != nil {
			return nil, err
		}
		if !ended {
			for _, id := range rest {
				seen[id] = true
			}
			return seen, nil
		}
	}
	if s.deps.Envoy == nil {
		return seen, nil
	}
	listed, err := s.projectVisibleSessions(ctx, rest, viewer)
	if err != nil {
		return nil, err
	}
	roster, err := s.readRouteRoster(ctx)
	switch {
	case err != nil:
		return nil, err
	case !roster.answered && roster.reason == model.RouteReasonRefilling:
		return nil, &envoy.RefillingError{RetryAfter: roster.retryAfter}
	case !roster.answered:
		return nil, roster.err
	}
	for _, id := range rest {
		if _, live := roster.entries[id]; live && listed[id] {
			seen[id] = true
		}
	}
	return seen, nil
}
