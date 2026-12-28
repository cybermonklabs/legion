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

func sessionIsStored(ctx context.Context, q store.Queryer, sessionID string) (bool, error) {
	var stored bool
	if err := store.AsOwnerIn(ctx, q, store.OwnerRecordsSessionUse, func(q store.Queryer) error {
		return q.QueryRow(ctx, sessionIsStoredStatement, sessionID).Scan(&stored)
	}); err != nil {
		return false, fmt.Errorf("read whether the session %s is stored: %w", sessionID, err)
	}
	return stored, nil
}

const noSession = " "

const (
	hiddenSessionReadScope = "A session that the caller may not see answers as an id that nobody has. " +
		"An entry whose writer the caller sees as Dispatch counts for no session. "
	hiddenAuthorReadScope = "A session that the caller may not see is an author of nothing. " +
		"An entry whose writer the caller sees as Dispatch is found by no author. "
)

func (s *server) sessionToRead(ctx context.Context, session string) (string, error) {
	if session == "" {
		return "", nil
	}
	viewer, err := s.requestViewer(asof.WithoutCut(ctx))
	if err != nil {
		return "", err
	}
	return sessionReadBy(ctx, s.deps.Store.Pool, viewer, session)
}

func sessionReadBy(ctx context.Context, q store.Queryer, viewer model.Viewer, session string) (string, error) {
	if session == "" || session == viewer.Session {
		return session, nil
	}
	ctx = asof.WithoutCut(ctx)
	seen, _, err := sessionRows(ctx, q, []string{session}, viewer)
	if err != nil {
		return "", err
	}
	if seen[session] {
		return session, nil
	}
	if !viewer.Open {
		stored, err := sessionIsStored(ctx, q, session)
		if err != nil {
			return "", err
		}
		if !stored {
			return session, nil
		}
	}
	return noSession, nil
}

const sessionFillEndedStatement = `select exists (select from public.key_fills where table_name = 'agent_sessions' and done_at is not null)`

func (s *server) sessionFillEnded(ctx context.Context) (bool, error) {
	var ended bool
	if err := s.deps.System.Pool.QueryRow(ctx, sessionFillEndedStatement).Scan(&ended); err != nil {
		return false, fmt.Errorf("read whether the fill of the stored sessions has ended: %w", err)
	}
	return ended, nil
}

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
	if access.SeesEveryRow(viewer) {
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

var everyProjectStatement = `select ` + access.EveryProjectClause("$1")

func (s *server) seesEveryProject(ctx context.Context, viewer model.Viewer) (bool, error) {
	return readSeesEveryProject(ctx, s.deps.Store.Pool, viewer)
}

func callerMissesProject(ctx context.Context, q store.Queryer) (bool, error) {
	viewer, carried := carriedViewer(ctx, true)
	if !carried {
		return false, errNoRequestViewer
	}
	if access.SeesEveryRow(viewer) {
		return false, nil
	}
	every, err := readSeesEveryProject(ctx, q, viewer)
	return !every, err
}

func readSeesEveryProject(ctx context.Context, q store.Queryer, viewer model.Viewer) (bool, error) {
	var every bool
	if err := q.QueryRow(ctx, everyProjectStatement, access.VisibilityArgument(viewer)).Scan(&every); err != nil {
		return false, fmt.Errorf("read whether the caller sees every project: %w", err)
	}
	return every, nil
}

func (s *server) sessionsInList(ctx context.Context, ids []string, viewer model.Viewer) (map[string]bool, error) {
	ctx = asof.WithoutCut(ctx)
	seen, unrecorded, err := sessionRows(ctx, s.deps.Store.Pool, ids, viewer)
	if err != nil {
		return nil, err
	}
	unrecorded = slices.DeleteFunc(unrecorded, func(id string) bool { return id == viewer.Session })
	if len(unrecorded) == 0 {
		return seen, nil
	}
	if every, err := s.seesEveryProject(ctx, viewer); err != nil || every {
		return seen, err
	}
	roster := s.routeRosterOrUnknown(ctx)
	for _, id := range unrecorded {
		if _, live := roster.entries[id]; !live {
			delete(seen, id)
		}
	}
	return seen, nil
}
