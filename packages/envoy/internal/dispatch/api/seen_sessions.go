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

// seenSessions gives back each of ids that the caller of the request may name: a session with a
// stored row that the caller sees, a live session that GET /agents lists for the caller, and the
// session that the caller's credential proves. It leaves out a hidden session and an id that
// Dispatch has never seen after the same reads, so a caller that refuses both in one text shows
// nothing of the hidden one.
//
// It costs one statement. Where ids remain after it, it costs one more for the stored copy of the
// live list, one for who sees those ids unless the caller sees every row, and a call to the
// listener where that copy is older than routeRosterTTL. While the listener does not answer, such
// ids fail it: answer that error with writeEnvoyError. Call it with no transaction open.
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
	if len(rest) == 0 || s.deps.Envoy == nil {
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
